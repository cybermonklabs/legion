package config

import (
	"strings"
	"testing"
)

func TestHoldReadersUseTheProviderAccountParser(t *testing.T) {
	const reader = "google:example-reader@example-project.iam.gserviceaccount.com"
	for _, raw := range []string{"", reader, " " + reader + " , google:second-reader@example-project.iam.gserviceaccount.com "} {
		t.Run("valid "+raw, func(t *testing.T) {
			e := validEnv()
			e["BROKER_NATS_HOLD_READERS"] = raw
			if strings.TrimSpace(raw) != "" {
				e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "broker-readers"
			}
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatalf("a reader-only Google caller cannot start: %v", err)
			}
			wantReaders := 0
			if strings.TrimSpace(raw) != "" {
				wantReaders = len(strings.Split(raw, ","))
			}
			if len(cfg.NATSHoldReaders) != wantReaders {
				t.Fatalf("parsed %d readers, want %d", len(cfg.NATSHoldReaders), wantReaders)
			}
			if wantReaders > 0 && cfg.NATSHoldReaders[0].Address != "example-reader@example-project.iam.gserviceaccount.com" {
				t.Fatalf("provider parser changed reader identity: %+v", cfg.NATSHoldReaders)
			}
			if len(cfg.APIAccounts) != 0 || len(cfg.NATS.Services) != 0 || cfg.NATS.Enabled() {
				t.Fatalf("hold readers acquired ordinary API or NATS admission: API=%v NATS=%+v", cfg.APIAccounts, cfg.NATS)
			}
		})
	}
	for _, raw := range []string{
		"system:serviceaccount:example:example-reader",
		"example-reader@example-project.iam.gserviceaccount.com",
		"google:EXAMPLE-reader@example-project.iam.gserviceaccount.com",
		"google:123456789-compute@developer.gserviceaccount.com",
		"google:service-123456789@gcp-sa-example.iam.gserviceaccount.com",
		"google:not-an-email",
		reader + "," + reader,
		reader + ",",
		"," + reader,
		reader + ",," + reader,
		reader + " " + reader,
	} {
		t.Run("refused "+raw, func(t *testing.T) {
			e := validEnv()
			e["BROKER_NATS_HOLD_READERS"] = raw
			e["BROKER_GOOGLE_OIDC_AUDIENCE"] = "broker-readers"
			if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_NATS_HOLD_READERS") {
				t.Fatalf("reader entry %q = %v, want its setting's refusal", raw, err)
			}
		})
	}
	t.Run("reader requires API audience", func(t *testing.T) {
		e := validEnv()
		e["BROKER_NATS_HOLD_READERS"] = reader
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_NATS_HOLD_READERS") || !strings.Contains(err.Error(), "BROKER_GOOGLE_OIDC_AUDIENCE") {
			t.Fatalf("reader without API audience = %v, want both settings named", err)
		}
	})
}
