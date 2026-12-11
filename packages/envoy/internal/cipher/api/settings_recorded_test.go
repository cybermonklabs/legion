package api_test

// This file holds GET /v1/settings to what main answered for one broker on each store, before the
// store packages moved: an AWS or a GCP deployment upgrades with no change to the fields its CLIs
// read. testdata/settings-recorded-on-main-<store>.json was written at main 67bcd7c78393 by this
// file as it was at 414d2709f4b4, in a worktree of that commit, from the root of the checkout that
// holds this file:
//
//	git worktree add --detach <tmp>/main 67bcd7c78393
//	git show 414d2709f4b4:packages/envoy/internal/cipher/api/settings_recorded_test.go > <tmp>/main/packages/envoy/internal/cipher/api/settings_recorded_test.go
//	go test -C <tmp>/main/packages/envoy ./internal/cipher/api/ -run TestSettingsRecordedOnMain -args -record
//	cp <tmp>/main/packages/envoy/internal/cipher/api/testdata/settings-recorded-on-main-*.json packages/envoy/internal/cipher/api/testdata/
//	git worktree remove --force <tmp>/main
//
// Historical records stay unchanged. Their deployed fields still compare exactly, except that
// judge_keys is projected to the old entry fields. New effective tier and cap fields compare
// against separate settings-judge-tier-<store>.json captures from a broker with a judge runner.
// The judge member is additive too: neither kind of record is from a broker that writes it, so
// it is compared only where a record holds it, and judge_hold_test.go holds its value.
// A record is observed output, never a body authored to make this comparison pass.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
	"github.com/sjawhar/envoy/internal/oidc"
)

// identityFields is the providers' own fields of GET /v1/settings, built from the environment a
// broker that lists a machine fleet sets, through the identity registry the broker itself opens.
// They are read from the registry rather than written out here so that a provider that stopped
// answering its field, or renamed it, drops the field from this body and fails this test.
func identityFields(t *testing.T) map[string]string {
	t.Helper()
	env := map[string]string{
		"BROKER_GOOGLE_OIDC_ISSUER":   "https://accounts.google.com",
		"BROKER_GOOGLE_OIDC_AUDIENCE": "agent-secrets-vm",
		"BROKER_VM_SERVICES":          "example-fleet=example-fleet@example-project.iam.gserviceaccount.com",
	}
	settings, err := boot.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("boot.Load: %v", err)
	}
	// No token is verified here, so the issuer's keys are never read: the registry asks for them
	// once per issuer, and this answers an empty set rather than reaching Google.
	built, err := boot.Open(t.Context(), settings, func(context.Context, string) (*oidc.Keys, error) { return &oidc.Keys{}, nil })
	if err != nil {
		t.Fatalf("boot.Open: %v", err)
	}
	if built.SettingsFields["google_exchange_audience"] == "" {
		t.Fatal("the identity registry answers no google_exchange_audience for a broker that lists a machine fleet, so this test would compare a body the record's field is missing from")
	}
	return built.SettingsFields
}

// TestSettingsRecordedOnMain preserves the old store fields and deployed judge entry fields.
func TestSettingsRecordedOnMain(t *testing.T) {
	t.Parallel()
	testSettingsRecord(t, false)
}

func TestSettingsRecordedWithJudgeTier(t *testing.T) {
	t.Parallel()
	testSettingsRecord(t, true)
}

func testSettingsRecord(t *testing.T, current bool) {
	t.Helper()
	judged := &requests.Machine{Policy: judgedPolicy(t), Judge: func(requests.PendingRequest) {}}
	for _, row := range []struct {
		store, name, prefix string
		env                 map[string]string
	}{
		{"aws", aws.Name, "example/agent-secrets/",
			map[string]string{"BROKER_SECRETS_KMS_KEY_ARN": "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"}},
		{"gcp", gcp.Name, "projects/000000000000/secrets/agent-secrets-",
			map[string]string{"BROKER_SECRETS_KMS_KEY_NAME": "projects/example/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"}},
	} {
		t.Run(row.store, func(t *testing.T) {
			record := filepath.Join("testdata", "settings-recorded-on-main-"+row.store+".json")
			if current {
				record = filepath.Join("testdata", "settings-judge-tier-"+row.store+".json")
			}
			b, err := backends.Lookup(row.name)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := b.ParseConfig(row.prefix, func(name string) string { return row.env[name] })
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			fields := cfg.Settings()
			if err := settingsfields.Merge(fields, identityFields(t)); err != nil {
				t.Fatal(err)
			}
			api.Register(mux, api.Deps{SecretsStore: b.Name(), SecretsPrefix: cfg.Prefix(), SettingsFields: fields, Machine: judged})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			resp, err := http.Get(srv.URL + "/v1/settings")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /v1/settings = %d %s, want 200", resp.StatusCode, body)
			}
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("decode GET /v1/settings %s: %v", body, err)
			}
			raw, err := os.ReadFile(record)
			if err != nil {
				t.Fatalf("read %s: %v", record, err)
			}
			var want map[string]any
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatalf("decode %s: %v", record, err)
			}
			if len(want) == 0 {
				t.Fatalf("UNKNOWN: %s records no field, so the check compares nothing", record)
			}
			if again, err := json.MarshalIndent(want, "", "  "); err != nil || !bytes.Equal(append(again, '\n'), raw) {
				t.Fatalf("%s holds an entry or a form -record did not write (%s), which the comparison would not read; write it as -record did", record, recordForm(raw, "field"))
			}
			var keys []string
			for key := range got {
				keys = append(keys, key)
			}
			for key := range want {
				if _, both := got[key]; !both {
					keys = append(keys, key)
				}
			}
			slices.Sort(keys)
			for _, key := range keys {
				gotValue, answered := got[key]
				wantValue, recorded := want[key]
				if key == "judge" && answered && !recorded {
					continue
				}
				if key == "judge_keys" && !current && answered && recorded {
					// New fields are additive. Preserve every old member and name, without
					// inventing a missing instruction in the historical body.
					legacy := map[string]any{}
					for name, value := range gotValue.(map[string]any) {
						entry := value.(map[string]any)
						old := map[string]any{"seconds": entry["seconds"]}
						if source, ok := entry["source"]; ok {
							old["source"] = source
						}
						if recordedEntry, ok := wantValue.(map[string]any)[name].(map[string]any); ok {
							if _, held := recordedEntry["guidance"]; held {
								old["guidance"] = entry["guidance"]
							}
						}
						legacy[name] = old
					}
					gotValue = legacy
				}
				if answered != recorded || !reflect.DeepEqual(gotValue, wantValue) {
					t.Errorf("settings field %q = %s, recorded on main %s", key, fieldText(gotValue, answered), fieldText(wantValue, recorded))
				}
			}
		})
	}
}

// judgedPolicy serves one inherited profile and one direct judge key from the memory store.
// The settings' store configuration is independent of the store that supplies this policy.
func judgedPolicy(t *testing.T) *policy.Current {
	t.Helper()
	source := policytest.Judged(policytest.Secret("DEEL_API_KEY", "ada@example.com", policy.TierJudge, "deel-v1"), 900, "grant for the payroll export job")
	source.Tags[policy.TagProxy] = "example"
	local := memory.New(source,
		policytest.Judged(policytest.Secret("SHARED_KEY", policy.OwnerShared, policy.TierJudge, "shared-v1"), 300, "shared guidance"))
	return policytest.ProfiledCurrent(t, local, policytest.KindsFile(`{"name": "DEEL_READ", "source": "DEEL_API_KEY", "proxy": "example"}`))
}

// fieldText is a settings field's value as a failure prints it, and "absent" for a field the body
// does not hold, which a JSON null would otherwise print the same as.
func fieldText(value any, present bool) string {
	if !present {
		return "absent"
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

// recordForm names what makes a record other than what -record wrote: each top-level key it holds
// more than once, of which decoding keeps the last, or else a form written by hand.
func recordForm(raw []byte, entry string) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return err.Error()
	}
	seen, repeated := map[string]bool{}, []string{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err.Error()
		}
		if name, _ := key.(string); seen[name] {
			repeated = append(repeated, fmt.Sprintf("the %s %q more than once", entry, name))
		} else {
			seen[name] = true
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err.Error()
		}
	}
	if len(repeated) == 0 {
		return "an entry or a layout written by hand"
	}
	return strings.Join(repeated, ", ")
}
