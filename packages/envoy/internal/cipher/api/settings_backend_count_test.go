package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/backends"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/settingsfields"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

func TestSettingsNameTheGoogleExchangeAudienceOnEitherStore(t *testing.T) {
	t.Parallel()
	const audience = "agent-secrets-vm"
	identityFields := func(env map[string]string) map[string]string {
		t.Helper()
		settings, err := boot.Load(func(name string) string { return env[name] })
		if err != nil {
			t.Fatalf("boot.Load: %v", err)
		}
		identity, err := boot.Open(t.Context(), settings, func(context.Context, string) (*oidc.Keys, error) {
			return &oidc.Keys{}, nil
		})
		if err != nil {
			t.Fatalf("boot.Open: %v", err)
		}
		return identity.SettingsFields
	}
	withGoogle := identityFields(map[string]string{
		"BROKER_GOOGLE_OIDC_ISSUER":   "https://accounts.google.com",
		"BROKER_GOOGLE_OIDC_AUDIENCE": audience,
		"BROKER_VM_SERVICES":          "example-fleet=example-fleet@example-project.iam.gserviceaccount.com",
	})
	withoutIdentity := identityFields(nil)
	for _, b := range backends.All() {
		t.Run(b.ID(), func(t *testing.T) {
			store := storeEnvs[b.ID()]
			read := func(fields map[string]string) map[string]any {
				t.Helper()
				cur, err := policy.NewCurrent(t.Context(), policytest.Loader(memory.New()), time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				deps := storeDeps(t, b.ID())
				deps.Policy = cur
				if err := settingsfields.Merge(deps.SettingsFields, fields); err != nil {
					t.Fatal(err)
				}
				mux := http.NewServeMux()
				api.Register(mux, deps)
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/settings", nil))
				if w.Code != http.StatusOK {
					t.Fatalf("GET /v1/settings = %d %s, want 200", w.Code, w.Body)
				}
				var got map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode GET /v1/settings: %v", err)
				}
				return got
			}

			got := read(withGoogle)
			if got["google_exchange_audience"] != audience {
				t.Fatalf("settings = %v; want google_exchange_audience %s", got, audience)
			}
			if got["store"] != b.Name() || got["secrets_prefix"] != store.prefix || got[store.keyField] != store.key {
				t.Fatalf("settings = %v; want store %s, prefix %s and %s = %s beside the audience", got, b.Name(), store.prefix, store.keyField, store.key)
			}
			if _, present := got["kubernetes_exchange_audience"]; present {
				t.Fatalf("the broker advertised a Kubernetes exchange audience: %v", got)
			}

			got = read(withoutIdentity)
			for _, field := range []string{"google_exchange_audience", "kubernetes_exchange_audience"} {
				if _, present := got[field]; present {
					t.Fatalf("a broker that accepts no machine identity names %s: %v", field, got)
				}
			}
		})
	}
}
