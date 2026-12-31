package config

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/backends"
)

func TestLoadTestGiveUpReadsOnlyItsAdmissionInputs(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "none", "2020-01-01T00:00:00Z", " ", "12s", "0001-01-01T00:00:00Z"} {
		t.Run(raw, func(t *testing.T) {
			var read []string
			deadline, err := LoadTestGiveUp(func(name string) string {
				read = append(read, name)
				if name == "BROKER_TEST_GIVE_UP" {
					return raw
				}
				return ""
			})
			want := []string{"BROKER_TEST_GIVE_UP"}
			if raw != "" {
				want = append(want, "KUBERNETES_SERVICE_HOST")
			}
			if !slices.Equal(read, want) {
				t.Fatalf("read %v; want only %v", read, want)
			}
			valid := raw == "" || raw == "none" || raw == "2020-01-01T00:00:00Z"
			if (err == nil) != valid || valid && deadline.String() != raw {
				t.Fatalf("deadline=%q error=%v for %q", deadline, err, raw)
			}
			if !valid && !strings.Contains(err.Error(), "BROKER_TEST_GIVE_UP") {
				t.Fatalf("invalid value was not attributed to its setting: %v", err)
			}
		})
	}
}

//nolint:paralleltest // This test changes the package's test-only cluster link.
func TestLoadTestGiveUpKeepsTheExistingClusterException(t *testing.T) {
	previous := testGiveUpInCluster
	t.Cleanup(func() { testGiveUpInCluster = previous })
	for _, link := range []string{"", "on"} {
		testGiveUpInCluster = link
		for _, raw := range []string{"", "none", " ", "2020-01-01T00:00:00Z"} {
			deadline, err := LoadTestGiveUp(env(map[string]string{
				"BROKER_TEST_GIVE_UP": raw, "KUBERNETES_SERVICE_HOST": "cluster.example",
			}))
			switch {
			case raw == "":
				if err != nil || !deadline.IsZero() {
					t.Fatalf("unset in cluster with link %q: %q, %v", link, deadline, err)
				}
			case link == "":
				if err == nil || !strings.Contains(err.Error(), "KUBERNETES_SERVICE_HOST") {
					t.Fatalf("cluster gate must precede syntax with link %q, raw %q: %v", link, raw, err)
				}
			case raw == " ":
				if err == nil || !strings.Contains(err.Error(), "RFC 3339") {
					t.Fatalf("test-only cluster link bypassed deadline parsing: %v", err)
				}
			default:
				if err != nil || deadline.String() != raw {
					t.Fatalf("existing cluster exception: %q, %v", deadline, err)
				}
			}
		}
	}
}

func TestDeclaredStoreUsesTheRealRegistryWithoutLoadingStoreConfiguration(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "memory", "aws-secrets-manager", "gcp-secret-manager", "onepassword", "unknown", " "} {
		t.Run(raw, func(t *testing.T) {
			backend, err := DeclaredStore(func(name string) string {
				if name != "BROKER_SECRETS_STORE" {
					t.Fatalf("narrow lookup read unrelated configuration %s", name)
				}
				return raw
			})
			name := raw
			if name == "" {
				name = "aws-secrets-manager"
			}
			_, lookupErr := backends.Lookup(name)
			if lookupErr != nil {
				if err == nil || backend != nil {
					t.Fatalf("unregistered %q: backend=%v error=%v", raw, backend, err)
				}
				return
			}
			if err != nil || backend.Name() != name || backend.Development() != (name == "memory") {
				t.Fatalf("%q: backend=%v error=%v; want actual registered %s", raw, backend, err, name)
			}
		})
	}
}

//nolint:paralleltest // This test changes the package's backend lookup seam.
func TestDeclaredStorePreservesOmittedBackendErrors(t *testing.T) {
	previous := lookupStore
	t.Cleanup(func() { lookupStore = previous })
	missing := errors.New("this build has no selected backend")
	for _, raw := range []string{"", "memory", " "} {
		var lookedUp []string
		lookupStore = func(name string) (secretstore.Backend, error) {
			lookedUp = append(lookedUp, name)
			return nil, missing
		}
		backend, err := DeclaredStore(env(map[string]string{"BROKER_SECRETS_STORE": raw}))
		wantName := raw
		if wantName == "" {
			wantName = "aws-secrets-manager"
		}
		if backend != nil || !slices.Equal(lookedUp, []string{wantName}) {
			t.Fatalf("%q: backend=%v lookups=%v", raw, backend, lookedUp)
		}
		if raw == "" {
			if err == nil || err.Error() != "BROKER_SECRETS_STORE is unset, and this build holds no aws-secrets-manager store, the default" {
				t.Fatalf("missing default: %v", err)
			}
		} else if !errors.Is(err, missing) {
			t.Fatalf("declared backend error changed: %v", err)
		}
	}
}
