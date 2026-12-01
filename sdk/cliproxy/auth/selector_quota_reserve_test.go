package auth

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"testing"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func claudeWeeklyAuth(id, email string, used float64, resetAt time.Time) *Auth {
	return &Auth{
		ID:       id,
		Provider: "claude",
		Metadata: map[string]any{"email": email},
		Quota: QuotaState{
			ObservedAt: resetAt.Add(-24 * time.Hour),
			Signals: map[string]string{
				"Anthropic-Ratelimit-Unified-7d-Utilization": strconv.FormatFloat(used, 'f', -1, 64),
				"Anthropic-Ratelimit-Unified-7d-Reset":       strconv.FormatInt(resetAt.Unix(), 10),
				"Anthropic-Ratelimit-Unified-7d-Status":      "allowed",
			},
		},
	}
}

func reserveSelector(now time.Time, reserves map[string]float64) *SoonestResetSelector {
	selector := NewSoonestResetSelector(reserves)
	selector.nowFunc = func() time.Time { return now }
	return selector
}

func pickID(t *testing.T, selector *SoonestResetSelector, provider string, auths []*Auth) string {
	t.Helper()
	got, err := selector.Pick(context.Background(), provider, "", cliproxyexecutor.Options{}, auths)
	if err != nil {
		t.Fatalf("Pick() error = %v", err)
	}
	if got == nil {
		t.Fatal("Pick() = nil")
	}
	return got.ID
}

func TestSoonestResetReserve_SwitchesAtTheReserveLine(t *testing.T) {
	t.Parallel()

	now := time.Unix(1790000000, 0)
	reserves := map[string]float64{" Claude@Example.dev ": 15}
	for _, tc := range []struct {
		used float64
		want string
	}{
		{used: 0.82, want: "personal"},
		{used: 0.849, want: "personal"},
		{used: 0.85, want: "work"},
		{used: 0.97, want: "work"},
	} {
		selector := reserveSelector(now, reserves)
		auths := []*Auth{
			claudeWeeklyAuth("personal", "claude@example.dev", tc.used, now.Add(64*time.Hour)),
			claudeWeeklyAuth("work", "work@example.io", 0, now.Add(156*time.Hour)),
		}
		if got := pickID(t, selector, "claude", auths); got != tc.want {
			t.Fatalf("used %.3f: Pick() = %s, want %s", tc.used, got, tc.want)
		}
	}
}

func TestSoonestResetReserve_WithoutReservePrefersSoonestReset(t *testing.T) {
	t.Parallel()

	now := time.Unix(1790000000, 0)
	selector := reserveSelector(now, nil)
	auths := []*Auth{
		claudeWeeklyAuth("personal", "claude@example.dev", 0.99, now.Add(64*time.Hour)),
		claudeWeeklyAuth("work", "work@example.io", 0, now.Add(156*time.Hour)),
	}
	if got := pickID(t, selector, "claude", auths); got != "personal" {
		t.Fatalf("Pick() = %s, want personal", got)
	}
}

func TestSoonestResetReserve_StaleReadingAfterWeeklyResetIsKept(t *testing.T) {
	t.Parallel()

	now := time.Unix(1790000000, 0)
	selector := reserveSelector(now, map[string]float64{"claude@example.dev": 15})
	auths := []*Auth{claudeWeeklyAuth("personal", "claude@example.dev", 0.99, now.Add(-time.Minute))}
	if got := pickID(t, selector, "claude", auths); got != "personal" {
		t.Fatalf("Pick() = %s, want personal (its weekly window already reset)", got)
	}
}

func TestSoonestResetReserve_UnreadUseIsKept(t *testing.T) {
	t.Parallel()

	now := time.Unix(1790000000, 0)
	selector := reserveSelector(now, map[string]float64{"claude@example.dev": 15})
	noUse := claudeWeeklyAuth("personal", "claude@example.dev", 0.99, now.Add(time.Hour))
	delete(noUse.Quota.Signals, "Anthropic-Ratelimit-Unified-7d-Utilization")
	noReset := claudeWeeklyAuth("other", "claude@example.dev", 0.99, now.Add(time.Hour))
	delete(noReset.Quota.Signals, "Anthropic-Ratelimit-Unified-7d-Reset")
	for _, auth := range []*Auth{noUse, noReset} {
		if got := pickID(t, selector, "claude", []*Auth{auth}); got != auth.ID {
			t.Fatalf("Pick() = %s, want %s", got, auth.ID)
		}
	}
}

func TestSoonestResetReserve_AllReservedReturnsCooldown(t *testing.T) {
	t.Parallel()

	now := time.Unix(1790000000, 0)
	selector := reserveSelector(now, map[string]float64{"claude@example.dev": 15, "work@example.io": 10})
	auths := []*Auth{
		claudeWeeklyAuth("personal", "claude@example.dev", 0.90, now.Add(64*time.Hour)),
		claudeWeeklyAuth("work", "work@example.io", 0.95, now.Add(5*time.Hour)),
	}
	got, err := selector.Pick(context.Background(), "claude", "", cliproxyexecutor.Options{}, auths)
	if got != nil {
		t.Fatalf("Pick() = %s, want no credential", got.ID)
	}
	var cooldown *modelCooldownError
	if !errors.As(err, &cooldown) {
		t.Fatalf("Pick() error = %T %v, want *modelCooldownError", err, err)
	}
	if cooldown.resetIn != 5*time.Hour {
		t.Fatalf("resetIn = %s, want 5h (the earliest reserved weekly reset)", cooldown.resetIn)
	}
	if cooldown.StatusCode() != http.StatusTooManyRequests {
		t.Fatalf("StatusCode() = %d, want 429", cooldown.StatusCode())
	}
	if !shouldRewriteClaudeThreadOwnerUnavailable(err) {
		t.Fatal("a Claude Thread pinned to a reserved owner should be replayed on another credential")
	}
}

func TestSoonestResetReserve_ReservedHigherTierFallsToLowerTier(t *testing.T) {
	t.Parallel()

	now := time.Unix(1790000000, 0)
	high := claudeWeeklyAuth("high", "claude@example.dev", 0.90, now.Add(64*time.Hour))
	high.Attributes = map[string]string{"priority": "10"}
	low := claudeWeeklyAuth("low", "work@example.io", 0, now.Add(156*time.Hour))

	selector := reserveSelector(now, map[string]float64{"claude@example.dev": 15})
	if got := pickID(t, selector, "claude", []*Auth{high, low}); got != "low" {
		t.Fatalf("Pick() = %s, want low", got)
	}

	high.Quota.Signals["Anthropic-Ratelimit-Unified-7d-Utilization"] = "0.50"
	if got := pickID(t, selector, "claude", []*Auth{high, low}); got != "high" {
		t.Fatalf("Pick() = %s, want high once it is below the reserve line", got)
	}
}

func TestSoonestResetReserve_OnlyCoversConfiguredClaudeAccounts(t *testing.T) {
	t.Parallel()

	now := time.Unix(1790000000, 0)
	selector := reserveSelector(now, map[string]float64{"claude@example.dev": 15})

	other := claudeWeeklyAuth("other", "other@example.dev", 0.99, now.Add(time.Hour))
	if got := pickID(t, selector, "claude", []*Auth{other}); got != "other" {
		t.Fatalf("Pick() = %s, want other (no reserve configured)", got)
	}

	codex := &Auth{ID: "codex", Provider: "codex", Metadata: map[string]any{"email": "claude@example.dev"}, Quota: codexWeeklySignals(now.Add(time.Hour))}
	codex.Quota.Signals["Anthropic-Ratelimit-Unified-7d-Utilization"] = "0.99"
	codex.Quota.Signals["Anthropic-Ratelimit-Unified-7d-Reset"] = strconv.FormatInt(now.Add(time.Hour).Unix(), 10)
	if got := pickID(t, selector, "codex", []*Auth{codex}); got != "codex" {
		t.Fatalf("Pick() = %s, want codex (the reserve covers Claude only)", got)
	}
}

func TestSoonestResetReserve_HoldIsLoggedOncePerChange(t *testing.T) {
	t.Parallel()

	now := time.Unix(1790000000, 0)
	selector := reserveSelector(now, map[string]float64{"claude@example.dev": 15})
	personal := claudeWeeklyAuth("personal", "claude@example.dev", 0.90, now.Add(64*time.Hour))
	work := claudeWeeklyAuth("work", "work@example.io", 0, now.Add(156*time.Hour))

	_ = pickID(t, selector, "claude", []*Auth{personal, work})
	if !selector.reserveHeld["personal"] {
		t.Fatal("reserveHeld should record the held account")
	}
	personal.Quota.Signals["Anthropic-Ratelimit-Unified-7d-Utilization"] = "0.10"
	_ = pickID(t, selector, "claude", []*Auth{personal, work})
	if len(selector.reserveHeld) != 0 {
		t.Fatalf("reserveHeld = %v, want empty once the account is released", selector.reserveHeld)
	}
}

func TestNormalizeQuotaReserves(t *testing.T) {
	t.Parallel()

	got := NormalizeQuotaReserves(map[string]float64{
		" Claude@Example.dev ": 15,
		"full@example.dev":     100,
		"zero@example.dev":     0,
		"negative@example.dev": -5,
		"over@example.dev":     101,
		"nan@example.dev":      math.NaN(),
		"  ":                   20,
	})
	if len(got) != 2 || got["claude@example.dev"] != 15 || got["full@example.dev"] != 100 {
		t.Fatalf("NormalizeQuotaReserves() = %v, want claude@example.dev=15 and full@example.dev=100", got)
	}
	if NormalizeQuotaReserves(map[string]float64{"x@example.dev": 0}) != nil {
		t.Fatal("NormalizeQuotaReserves() should return nil when no entry is valid")
	}
}
