package auth

import (
	"math"
	"strconv"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
)

// quotaReserveEpsilon absorbs float rounding when weekly use is compared with
// the reserve line, so 0.85 used with a 15% reserve counts as reached.
const quotaReserveEpsilon = 1e-9

// NormalizeQuotaReserves returns the reserves keyed by trimmed, lowercase
// account email. Entries without an email, or whose percent is not greater
// than 0 and at most 100, are dropped. It returns nil when nothing is left.
func NormalizeQuotaReserves(reserves map[string]float64) map[string]float64 {
	var normalized map[string]float64
	for account, percent := range reserves {
		account = strings.ToLower(strings.TrimSpace(account))
		if account == "" || math.IsNaN(percent) || percent <= 0 || percent > 100 {
			continue
		}
		if normalized == nil {
			normalized = make(map[string]float64, len(reserves))
		}
		normalized[account] = percent
	}
	return normalized
}

// reservePercentFor returns the weekly reserve configured for auth's account.
// Only Claude credentials are covered: their responses carry the weekly use.
func (s *SoonestResetSelector) reservePercentFor(auth *Auth) (string, float64, bool) {
	if s == nil || len(s.reserves) == 0 || auth == nil ||
		!strings.EqualFold(strings.TrimSpace(auth.Provider), "claude") {
		return "", 0, false
	}
	_, account := auth.AccountInfo()
	account = strings.ToLower(strings.TrimSpace(account))
	if account == "" {
		return "", 0, false
	}
	percent, ok := s.reserves[account]
	return account, percent, ok
}

// claudeWeeklyUse reads the weekly (7d) use fraction and that window's reset
// time from the auth's passive quota snapshot, as last sent by Anthropic.
func claudeWeeklyUse(auth *Auth) (float64, time.Time, bool) {
	if auth == nil || len(auth.Quota.Signals) == 0 {
		return 0, time.Time{}, false
	}
	signals := auth.Quota.Signals
	used, err := strconv.ParseFloat(strings.TrimSpace(signals["Anthropic-Ratelimit-Unified-7d-Utilization"]), 64)
	if err != nil || math.IsNaN(used) || math.IsInf(used, 0) || used < 0 {
		return 0, time.Time{}, false
	}
	reset, ok := parseResetTimestamp(signals["Anthropic-Ratelimit-Unified-7d-Reset"])
	if !ok {
		return 0, time.Time{}, false
	}
	return used, reset, true
}

// withoutReservedAuths drops the credentials whose observed weekly use has
// reached their account's reserve. It returns the kept credentials, in input
// order, and the earliest weekly reset among the dropped ones.
//
// A reading whose weekly window has already reset is stale: the account is
// kept so its next response reports the new week. A credential without a
// reading is kept too, because only a response can show its use.
func (s *SoonestResetSelector) withoutReservedAuths(auths []*Auth, now time.Time) ([]*Auth, time.Time) {
	kept := make([]*Auth, 0, len(auths))
	var earliest time.Time
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, candidate := range auths {
		account, percent, hasReserve := s.reservePercentFor(candidate)
		if !hasReserve {
			kept = append(kept, candidate)
			continue
		}
		used, reset, known := claudeWeeklyUse(candidate)
		reached := known && reset.After(now) && used*100 >= 100-percent-quotaReserveEpsilon
		s.logReserveChange(candidate.ID, account, reached, percent, used, reset)
		if !reached {
			kept = append(kept, candidate)
			continue
		}
		if earliest.IsZero() || reset.Before(earliest) {
			earliest = reset
		}
	}
	return kept, earliest
}

// logReserveChange logs when an account starts or stops being held for its
// reserve. The caller holds s.mu.
func (s *SoonestResetSelector) logReserveChange(authID, account string, reached bool, percent, used float64, reset time.Time) {
	if s.reserveHeld[authID] == reached {
		return
	}
	if reached {
		if s.reserveHeld == nil {
			s.reserveHeld = make(map[string]bool)
		}
		s.reserveHeld[authID] = true
		log.Infof("soonest-reset: keeping %g%% of the weekly quota on %s (%.1f%% used); other accounts serve requests until %s",
			percent, account, used*100, reset.Local().Format(time.RFC3339))
		return
	}
	delete(s.reserveHeld, authID)
	log.Infof("soonest-reset: %s is no longer held for its weekly reserve and can serve requests", account)
}

// quotaReserveError reports that every available credential is held back for
// its weekly reserve. It is a cooldown error so clients see 429 with the time
// the earliest reserved window resets, and a Claude Thread continuation on a
// reserved owner is replayed on another credential.
func quotaReserveError(model, provider string, resetIn time.Duration) error {
	if provider == "mixed" {
		provider = ""
	}
	return newModelCooldownError(model, provider, resetIn)
}
