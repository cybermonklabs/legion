package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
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

func clusterReadersEnv(t *testing.T, readers string) map[string]string {
	t.Helper()
	user, account, curve, _ := natsSeeds(t)
	e := validEnv()
	e["BROKER_K8S_OIDC_ISSUER"] = "example-cluster=https://one.example.invalid,other-cluster=https://two.example.invalid"
	e["BROKER_K8S_OIDC_AUDIENCE"], e["BROKER_NATS_K8S_AUDIENCE"] = "broker", "envoy-nats"
	e["BROKER_NATS_URLS"], e["BROKER_NATS_SEED_FILE"] = "nats://hub.example.invalid:4222", user
	e["BROKER_NATS_ISSUER_SEED_FILE"], e["BROKER_NATS_XKEY_SEED_FILE"] = account, curve
	e["BROKER_NATS_LEGION_PROJECTS"], e["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "example-hub"
	e["BROKER_NATS_HOLD_CLUSTER_READERS"] = readers
	return e
}

func TestHoldClusterReadersEachNameOneIssuer(t *testing.T) {
	const (
		first  = "system:serviceaccount:example:first-reader"
		second = "system:serviceaccount:example:second-reader"
	)
	read := func(address, issuer string) api.HoldClusterReader {
		return api.HoldClusterReader{Account: identity.Account{Kind: kubernetes.Kind, Address: address}, Issuer: issuer}
	}
	for raw, want := range map[string][]api.HoldClusterReader{
		"":                         nil,
		" \n":                      nil,
		first + "=example-cluster": {read(first, "example-cluster")},
		" " + first + "=other-cluster\n" + second + "=example-cluster ": {read(first, "other-cluster"), read(second, "example-cluster")},
	} {
		t.Run("read "+raw, func(t *testing.T) {
			cfg, err := Load(env(clusterReadersEnv(t, raw)))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.NATSHoldClusterReaders, want) {
				t.Fatalf("readers %q = %+v, want %+v", raw, cfg.NATSHoldClusterReaders, want)
			}
			if len(cfg.NATSHoldReaders) != 0 || len(cfg.APIAccounts) != 0 || len(cfg.NATS.Services) != 0 {
				t.Fatalf("readers %q also gave Google readers %v, API accounts %v and NATS services %v", raw, cfg.NATSHoldReaders, cfg.APIAccounts, cfg.NATS.Services)
			}
		})
	}
	for raw, want := range map[string]string{
		first:                          "=<issuer name> entries",
		first + "=":                    "=<issuer name> entries",
		first + ",":                    "=<issuer name> entries",
		"first-reader=example-cluster": "=<issuer name> entries",
		"google:example-reader@example-project.iam.gserviceaccount.com=example-cluster": "=<issuer name> entries",
		"system:serviceaccount:example:default=example-cluster":                         "default",
		"system:serviceaccount:example:topology..check=example-cluster":                 "=<issuer name> entries",
		first + "=example-cluster,other-cluster":                                        "more than one issuer",
		first + "=example-cluster,":                                                     "BROKER_K8S_OIDC_ISSUER does not hold",
		first + "=third-cluster":                                                        "BROKER_K8S_OIDC_ISSUER does not hold",
		first + "=example-cluster=other-cluster":                                        "BROKER_K8S_OIDC_ISSUER does not hold",
		first + "=example-cluster " + first + "=example-cluster":                        "the same account twice",
		first + "=example-cluster " + first + "=other-cluster":                          "the same account twice",
	} {
		t.Run("refused "+raw, func(t *testing.T) {
			_, err := Load(env(clusterReadersEnv(t, raw)))
			if err == nil || !strings.Contains(err.Error(), "BROKER_NATS_HOLD_CLUSTER_READERS") || !strings.Contains(err.Error(), want) {
				t.Fatalf("readers %q = %v, want a refusal of the setting that says %q", raw, err, want)
			}
		})
	}
	t.Run("the only issuer has no name", func(t *testing.T) {
		e := clusterReadersEnv(t, first+"=example-cluster")
		e["BROKER_K8S_OIDC_ISSUER"] = "https://one.example.invalid"
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_NATS_HOLD_CLUSTER_READERS") {
			t.Fatalf("a reader of an issuer without a name = %v, want the setting's refusal", err)
		}
	})
	t.Run("no audience", func(t *testing.T) {
		e := clusterReadersEnv(t, first+"=example-cluster")
		delete(e, "BROKER_NATS_K8S_AUDIENCE")
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_NATS_HOLD_CLUSTER_READERS") || !strings.Contains(err.Error(), "BROKER_NATS_K8S_AUDIENCE") {
			t.Fatalf("a reader without the NATS audience = %v, want both settings named", err)
		}
	})
}
