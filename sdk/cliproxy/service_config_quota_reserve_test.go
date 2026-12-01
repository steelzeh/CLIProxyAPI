package cliproxy

import (
	"testing"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestQuotaReserveRoutingState(t *testing.T) {
	reserve := map[string]float64{"Claude@Example.dev": 15}
	soonest := normalizedRoutingRuntimeState(&internalconfig.Config{
		Routing: internalconfig.RoutingConfig{Strategy: "soonest-reset", QuotaReserve: reserve},
	})
	if got := soonest.quotaReserve["claude@example.dev"]; got != 15 {
		t.Fatalf("quotaReserve = %v, want claude@example.dev=15", soonest.quotaReserve)
	}

	fillFirst := normalizedRoutingRuntimeState(&internalconfig.Config{
		Routing: internalconfig.RoutingConfig{Strategy: "fill-first", QuotaReserve: reserve},
	})
	if fillFirst.quotaReserve != nil {
		t.Fatalf("fill-first quotaReserve = %v, want nil (only soonest-reset applies it)", fillFirst.quotaReserve)
	}

	changed := normalizedRoutingRuntimeState(&internalconfig.Config{
		Routing: internalconfig.RoutingConfig{Strategy: "soonest-reset", QuotaReserve: map[string]float64{"claude@example.dev": 20}},
	})
	if soonest.equal(changed) {
		t.Fatal("a changed reserve must rebuild the selector")
	}
	same := normalizedRoutingRuntimeState(&internalconfig.Config{
		Routing: internalconfig.RoutingConfig{Strategy: "soonest-reset", QuotaReserve: map[string]float64{" claude@example.dev ": 15}},
	})
	if !soonest.equal(same) {
		t.Fatal("an equivalent reserve must not rebuild the selector")
	}
}
