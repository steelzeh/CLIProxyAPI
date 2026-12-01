package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigReadsRoutingQuotaReserve(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte("routing:\n  strategy: soonest-reset\n  quota-reserve:\n    \"claude@example.dev\": 15\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if got := cfg.Routing.QuotaReserve["claude@example.dev"]; got != 15 {
		t.Fatalf("Routing.QuotaReserve = %v, want claude@example.dev=15", cfg.Routing.QuotaReserve)
	}
	clone := cfg.CloneForRuntime()
	clone.Routing.QuotaReserve["claude@example.dev"] = 50
	if cfg.Routing.QuotaReserve["claude@example.dev"] != 15 {
		t.Fatal("CloneForRuntime() must not share the reserve map")
	}
}
