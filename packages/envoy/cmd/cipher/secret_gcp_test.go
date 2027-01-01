package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"golang.org/x/oauth2/google"
	"google.golang.org/grpc/codes"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	testGCPProject = "100000000001"
	testKMSKeyName = "projects/acme-deployment/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"
	testGCPPrefix  = "projects/100000000001/secrets/agent-secrets-"
)

func gcpTestSettings() Settings {
	return Settings{
		Store:         gcp.Name,
		SecretsPrefix: testGCPPrefix,
		SecretTypeTag: true,
		answeredBy:    cipheraddr.New("https://broker.example"),
		Fields:        map[string]string{"kms_key_name": testKMSKeyName, "gcp_project": testGCPProject},
	}
}

func gcpServedBy(f *gcptest.FakeSecretManager, settings Settings) func(name string) Reread {
	return func(name string) Reread {
		slug, err := policy.NameToSlug(name)
		if err != nil {
			return Reread{Name: name, Reason: policy.ReasonAbsent}
		}
		f.Mu.Lock()
		defer f.Mu.Unlock()
		entry, ok := f.Secrets[settings.SecretsPrefix+slug]
		switch {
		case !ok:
			return Reread{Name: name, Reason: policy.ReasonAbsent}
		case entry.Secret.GetExpireTime() != nil:
			return Reread{Name: name, Reason: policy.ReasonAbsent}
		case len(entry.Versions) == 0 && entry.Secret.GetLabels()[secretstore.CreateLabel] != "":
			return Reread{Name: name, Reason: policy.ReasonPendingValue}
		case len(entry.Versions) == 0:
			return Reread{Name: name, Reason: policy.ReasonNoCurrentValue}
		}
		return servedAs(name, entry.Secret.GetAnnotations())
	}
}

const machineEmail = "robot@acme-deployment.iam.gserviceaccount.com"

func refuseValueReads(t *testing.T) {
	t.Helper()
	restore := secretStdin
	secretStdin = failingStdin{t}
	t.Cleanup(func() { secretStdin = restore })
}

func alwaysServed(name string) Reread { return Reread{Name: name, Served: true} }

//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseIdentity, t.Setenv at use.go:116); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretCreateShowSetRetagDeleteRestoreLifecycle(t *testing.T) {
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	useStdin(t, "shh")
	stdout, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "me", "--tier", "agent")
	if code != 0 {
		t.Fatalf("create: exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "created SCRATCH_TEST in GCP Secret Manager project ") || !strings.Contains(stdout, "(owner=ada@example.com, tier=agent)") {
		t.Fatalf("create stdout: %q", stdout)
	}

	stdout, stderr, code = runSecretOn(t, stores, "show", "SCRATCH_TEST")
	if code != 0 {
		t.Fatalf("show: exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "owner: ada@example.com") || !strings.Contains(stdout, "tier: agent") {
		t.Fatalf("show stdout: %q", stdout)
	}
	if strings.Contains(stdout, "shh") {
		t.Fatalf("show printed the value: %q", stdout)
	}

	useStdin(t, "shh2")
	stdout, stderr, code = runSecretOn(t, stores, "set", "SCRATCH_TEST")
	if code != 0 {
		t.Fatalf("set: exit %d, stderr %q", code, stderr)
	}
	if !slices.Contains(strings.Split(stdout, "\n"), "version: projects/100000000001/secrets/agent-secrets-scratch-test/versions/2") {
		t.Errorf("set stdout = %q; want the exact Secret Manager version it wrote", stdout)
	}

	stdout, stderr, code = runSecretOn(t, stores, "retag", "SCRATCH_TEST", "--tier", "human")
	if code != 0 {
		t.Fatalf("retag: exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "retagged SCRATCH_TEST in GCP Secret Manager project ") || !strings.Contains(stdout, "(owner=ada@example.com, tier=human)") {
		t.Fatalf("retag stdout: %q", stdout)
	}

	stdout, stderr, code = runSecretOn(t, stores, "delete", "SCRATCH_TEST")
	if code != 0 {
		t.Fatalf("delete: exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "deleted SCRATCH_TEST in GCP Secret Manager project ") {
		t.Fatalf("delete stdout: %q", stdout)
	}

	stdout, stderr, code = runSecretOn(t, stores, "show", "SCRATCH_TEST")
	if code != 0 {
		t.Fatalf("show after delete: exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "deleted:") {
		t.Fatalf("show after delete did not print deleted: %q", stdout)
	}
	if strings.Contains(stdout, "earliest_purge") {
		t.Fatalf("GCP show printed an AWS-only earliest_purge line: %q", stdout)
	}

	_, stderr, code = runSecretOn(t, stores, "restore", "SCRATCH_TEST")
	if code != 0 {
		t.Fatalf("restore: exit %d, stderr %q", code, stderr)
	}

	stdout, stderr, code = runSecretOn(t, stores, "show", "SCRATCH_TEST")
	if code != 0 {
		t.Fatalf("show after restore: exit %d, stderr %q", code, stderr)
	}
	if strings.Contains(stdout, "deleted:") {
		t.Fatalf("show after restore still shows deleted: %q", stdout)
	}
}

// Not parallel: the test sets process environment and provides stdin to the command.
func TestGCPSecretSetRequiresSignedVersionConfirmation(t *testing.T) {
	const id = testGCPPrefix + "app-key"
	for _, row := range []struct {
		name, confirmedVersion, diagnostic      string
		supportsVersion                         bool
		wantWrites, wantExit                    int
		targetChange, storeChange, brokerChange string
		dropType, unsigned, jsonReceipt         bool
		hideBrokerWords                         bool
	}{
		{name: "match", confirmedVersion: id + "/versions/2", supportsVersion: true, wantWrites: 1},
		{name: "JSON receipt", confirmedVersion: id + "/versions/2", supportsVersion: true, wantWrites: 1, targetChange: "match", jsonReceipt: true},
		{name: "JSON receipt withheld on a failed confirmation", confirmedVersion: id + "/versions/3", diagnostic: "broker confirmed", supportsVersion: true, wantWrites: 1, wantExit: 1, jsonReceipt: true},
		{name: "broker version beside a credentialed address", confirmedVersion: id + "/versions/2", supportsVersion: true, wantWrites: 1, hideBrokerWords: true},
		{name: "another version", confirmedVersion: id + "/versions/3", diagnostic: "broker confirmed", supportsVersion: true, wantWrites: 1, wantExit: 1},
		{name: "lost type after another version", confirmedVersion: id + "/versions/3", diagnostic: "type tag there is none", supportsVersion: true, wantWrites: 1, wantExit: 1, dropType: true},
		{name: "lost type after broker failure", diagnostic: "type tag there is none", supportsVersion: true, wantWrites: 1, wantExit: 1, brokerChange: "internal", dropType: true},
		{name: "reason preserved", diagnostic: "reason=value-malformed", supportsVersion: true, wantWrites: 1, wantExit: 1, brokerChange: "reason"},
		{name: "expired proof after write", diagnostic: "signed reread failed", supportsVersion: true, wantWrites: 1, wantExit: 1, brokerChange: "unauthorized", unsigned: true},
		{name: "helper cannot sign", diagnostic: "nothing was written", supportsVersion: true, wantExit: 1, brokerChange: "dead-helper"},
		{name: "no broker identity", diagnostic: "nothing was written", supportsVersion: true, wantExit: 1, brokerChange: "no-signer"},
		{name: "no version", diagnostic: "no confirmed version", supportsVersion: true, wantWrites: 1, wantExit: 1},
		{name: "broker returns another name", confirmedVersion: id + "/versions/2", diagnostic: "no confirmed version", supportsVersion: true, wantWrites: 1, wantExit: 1, brokerChange: "name"},
		{name: "broker returns another type", confirmedVersion: id + "/versions/2", diagnostic: "serves APP_KEY as google-login", supportsVersion: true, wantWrites: 1, wantExit: 1, brokerChange: "type"},
		{name: "type tag changes during confirmation", confirmedVersion: id + "/versions/2", diagnostic: "type tag", supportsVersion: true, wantWrites: 1, wantExit: 1, brokerChange: "retag"},
		{name: "untyped secret", diagnostic: "requires a typed secret", supportsVersion: true, wantExit: 1, storeChange: "untyped"},
		{name: "old broker", diagnostic: "broker does not support", wantExit: 1},
		{name: "target-bound match", confirmedVersion: id + "/versions/2", supportsVersion: true, wantWrites: 1, targetChange: "match"},
		{name: "first write", confirmedVersion: id + "/versions/1", supportsVersion: true, wantWrites: 1, targetChange: "empty"},
		{name: "different target owner", diagnostic: "recorded owner", supportsVersion: true, wantExit: 1, targetChange: "owner"},
		{name: "different Google sign-in", diagnostic: "recorded owner", supportsVersion: true, wantExit: 1, targetChange: "sign-in"},
		{name: "different App", diagnostic: "App ID changed", supportsVersion: true, wantExit: 1, targetChange: "app"},
		{name: "different person", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "person"},
		{name: "different resource", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "resource"},
		{name: "different versions", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "versions"},
		{name: "unknown versions", diagnostic: "version history is unknown", supportsVersion: true, wantExit: 1, targetChange: "unknown"},
		{name: "unknown creation time", diagnostic: "creation time is unknown", supportsVersion: true, wantExit: 1, targetChange: "no-creation"},
		{name: "no replacement decision", diagnostic: "owner must authorize replacement", supportsVersion: true, wantExit: 1, targetChange: "no-replace"},
		{name: "empty target path", diagnostic: "requires --confirm-version and a target file", supportsVersion: true, wantExit: 2, targetChange: "empty-path"},
		{name: "missing target value state", diagnostic: "version history is unknown", supportsVersion: true, wantExit: 1, targetChange: "no-value-state"},
		{name: "different latest version", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "latest"},
		{name: "duplicate target member", diagnostic: "cannot decode the expected App key target", supportsVersion: true, wantExit: 1, targetChange: "duplicate"},
		{name: "unknown target member", diagnostic: "cannot decode the expected App key target", supportsVersion: true, wantExit: 1, targetChange: "extra-member"},
		{name: "missing target format", diagnostic: "cannot decode the expected App key target", supportsVersion: true, wantExit: 1, targetChange: "no-format"},
		{name: "different recorded owner", diagnostic: "recorded owner", supportsVersion: true, wantExit: 1, targetChange: "match", storeChange: "owner"},
		{name: "store GitHub accounts changed", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "match", storeChange: "accounts"},
		{name: "store GitHub accounts missing", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "no-accounts", storeChange: "no-accounts"},
		{name: "store type changed", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "match", storeChange: "type"},
		{name: "store returned another resource", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "other-store-resource", storeChange: "resource"},
		{name: "store creation time changed", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "match", storeChange: "creation"},
		{name: "store creation time missing", diagnostic: "creation time is unknown", supportsVersion: true, wantExit: 1, targetChange: "match", storeChange: "no-creation"},
		{name: "store versions changed", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "match", storeChange: "versions"},
		{name: "store history unreadable", diagnostic: "confirm the App key target metadata", supportsVersion: true, wantExit: 1, targetChange: "match", storeChange: "history"},
		{name: "store current value changed", diagnostic: "target metadata changed", supportsVersion: true, wantExit: 1, targetChange: "match", storeChange: "value"},
	} {
		t.Run(row.name, func(t *testing.T) {
			isolateChain(t)
			value := policytest.TypeValue(policy.TypeGitHubApp)
			created := time.Now().UTC()
			fixture := gcptest.Stored{
				Annotations: map[string]string{
					policy.TagOwner: "ada@example.com", policy.TagTier: policy.TierAgent,
					policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: policytest.FixtureGitHubOwners,
				},
				ReplicationKey: testKMSKeyName, VersionKey: testKMSKeyName,
				State: secretmanagerpb.SecretVersion_ENABLED, Value: []byte(value),
				Created:   created,
				NoVersion: row.targetChange == "empty",
			}
			if row.storeChange == "untyped" {
				delete(fixture.Annotations, policy.TagType)
			}
			fake := gcptest.NewFake(map[string]gcptest.Stored{id: fixture})
			stores := newTestStores(t)
			gcptest.UseFake(t, &stores.gcp, fake)
			login := "ada@example.com"
			if row.targetChange == "sign-in" {
				login = "grace@example.com"
			}
			gcptest.UseIdentity(t, &stores.gcp, "authorized_user", login)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{
					"store": gcp.Name, "secrets_prefix": testGCPPrefix, "secret_type_tag": true,
					"gcp_project": testGCPProject, "kms_key_name": testKMSKeyName, "secret_version_readback": row.supportsVersion,
				})
			})
			mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, r *http.Request) {
				if proofEID(r) != testEnrollmentID {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				writeJSON(w, map[string]any{"enrollment_id": testEnrollmentID})
			})
			unsigned := make(chan struct{}, 1)
			mux.HandleFunc("POST /v1/secrets/APP_KEY/reread", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Proof") == "" && row.unsigned {
					unsigned <- struct{}{}
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"accepted":true}`))
					return
				}
				if proofEID(r) != testEnrollmentID {
					t.Error("version confirmation request carried no enrollment proof")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.URL.Query().Get("confirm_version") != "true" {
					t.Error("the signed reread did not request version confirmation")
				}
				if row.dropType {
					fake.Mu.Lock()
					delete(fake.Secrets[id].Secret.Annotations, policy.TagType)
					fake.Mu.Unlock()
				}
				name, kind := "APP_KEY", policy.TypeGitHubApp
				switch row.brokerChange {
				case "internal":
					w.WriteHeader(http.StatusInternalServerError)
					return
				case "unauthorized":
					w.WriteHeader(http.StatusUnauthorized)
					return
				case "reason":
					writeJSON(w, map[string]any{"name": name, "served": false, "reason": policy.ReasonValueMalformed})
					return
				case "name":
					name = "APP_OTHER"
				case "type":
					kind = policy.TypeGoogleLogin
				case "retag":
					fake.Mu.Lock()
					fake.Secrets[id].Secret.Annotations[policy.TagType] = policy.TypeGoogleLogin
					fake.Mu.Unlock()
				}
				writeJSON(w, map[string]any{"name": name, "served": true, "type": kind, "version": row.confirmedVersion})
			})
			broker := httptest.NewServer(mux)
			t.Cleanup(broker.Close)
			brokerURL := broker.URL
			if row.hideBrokerWords {
				brokerURL = strings.Replace(brokerURL, "http://", "http://demouser7q:demopass9z-not-a-secret@", 1)
			}
			t.Setenv("AGENT_SECRETS_URL", brokerURL)
			t.Setenv("AGENT_SECRETS_KEY_DIR", newKeyDir(t))
			switch row.brokerChange {
			case "dead-helper":
				sock, _ := fakeHelper(t, helper.Response{Code: helper.CodeNotEnrolled, Error: "the session is still enrolling"})
				t.Setenv("AGENT_SECRETS_KEY_DIR", t.TempDir())
				t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
			case "no-signer":
				withNoBrokerIdentity(t)
			case "", "internal", "unauthorized", "reason", "name", "type", "retag":
			default:
				t.Fatalf("unrecognized broker fixture: %q", row.brokerChange)
			}
			args := []string{"set", "APP_KEY", "--confirm-version"}
			if row.jsonReceipt {
				args = append(args, "--json")
			}
			if row.targetChange == "empty-path" {
				args = append(args, "--expect-app-key-target=")
			} else if row.targetChange != "" {
				show, stderr, code := runSecretOn(t, stores, "show", "APP_KEY", "--json", "--expect-writer", login)
				if code != 0 {
					t.Fatalf("show exited %d: %s", code, stderr)
				}
				var view map[string]any
				if err := json.Unmarshal([]byte(show), &view); err != nil {
					t.Fatal(err)
				}
				target := map[string]any{"format": "app-key-target-v1"}
				for _, field := range []string{"name", "secret_name", "owner", "type", "github_owners", "created", "versions", "has_value", "current_version"} {
					target[field] = view[field]
				}
				target["app_id"] = "123456"
				target["replace"] = row.targetChange != "empty"
				switch row.targetChange {
				case "empty":
					if versions, ok := target["versions"].(map[string]any); !ok || len(versions) != 0 {
						t.Errorf("show returned %q; want an explicit empty versions object", show)
					}
				case "owner":
					target["owner"] = "grace@example.com"
				case "app":
					target["app_id"] = "654321"
				case "person":
					target["name"] = "APP_OTHER"
				case "resource":
					target["secret_name"] = testGCPPrefix + "app-other"
				case "versions":
					target["versions"] = map[string][]string{"1": {"DISABLED"}}
				case "latest":
					target["current_version"] = "2"
				case "unknown":
					delete(target, "versions")
				case "no-creation":
					delete(target, "created")
				case "no-value-state":
					delete(target, "has_value")
				case "no-accounts":
					delete(target, "github_owners")
				case "other-store-resource":
					target["secret_name"] = testGCPPrefix + "app-other"
				case "no-replace":
					target["replace"] = false
				case "extra-member":
					target["extra_member"] = "unexpected"
				case "no-format":
					delete(target, "format")
				case "match", "sign-in", "duplicate":
				default:
					t.Fatalf("unrecognized target fixture: %q", row.targetChange)
				}
				path := filepath.Join(t.TempDir(), "target.json")
				body, err := json.Marshal(target)
				if err != nil {
					t.Fatal(err)
				}
				if row.targetChange == "duplicate" {
					body = append([]byte(`{"owner":"grace@example.com",`), body[1:]...)
				}
				if err := os.WriteFile(path, body, 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--expect-app-key-target", path)
			}
			switch row.storeChange {
			case "", "untyped", "owner", "accounts", "no-accounts", "type", "resource", "creation", "no-creation", "versions", "history", "value":
			default:
				t.Fatalf("unrecognized store fixture: %q", row.storeChange)
			}
			if row.storeChange == "untyped" {
				refuseValueReads(t)
			} else {
				useStdinThen(t, value, func() {
					fake.Mu.Lock()
					defer fake.Mu.Unlock()
					stored := fake.Secrets[id]
					switch row.storeChange {
					case "owner":
						stored.Secret.Annotations[policy.TagOwner] = "grace@example.com"
					case "accounts":
						stored.Secret.Annotations[policy.TagGitHubOwners] = "another-org"
					case "no-accounts":
						delete(stored.Secret.Annotations, policy.TagGitHubOwners)
					case "type":
						stored.Secret.Annotations[policy.TagType] = policy.TypeGoogleLogin
					case "resource":
						stored.Secret.Name = testGCPPrefix + "app-other"
						fake.Secrets[stored.Secret.Name] = stored
					case "creation":
						changed := fixture
						changed.Created = created.Add(time.Hour)
						fake.Secrets[id] = changed.Secret(id)
					case "no-creation":
						stored.Secret.CreateTime = nil
					case "versions":
						changed := fixture
						changed.Number = "2"
						second := changed.Secret(id)
						stored.Versions = append(stored.Versions, second.Versions[0])
						stored.Payloads = append(stored.Payloads, second.Payloads[0])
					case "history":
						fake.RefuseMethods = map[string]codes.Code{"ListSecretVersions": codes.PermissionDenied}
					case "value":
						disabled := fixture
						disabled.State = secretmanagerpb.SecretVersion_DISABLED
						fake.Secrets[id] = disabled.Secret(id)
						fake.BeforeCall = func(method string) {
							if method == "ListSecretVersions" {
								fake.Mu.Lock()
								fake.Secrets[id] = stored
								fake.Mu.Unlock()
							}
						}
					}
				})
			}

			stdout, stderr, code := runSecretOn(t, stores, args...)
			if code != row.wantExit || !strings.Contains(stderr, row.diagnostic) {
				t.Errorf("set exit %d, stderr %q; want exit %d with %q", code, stderr, row.wantExit, row.diagnostic)
			}
			fake.Mu.Lock()
			writes := fake.Calls["AddSecretVersion"]
			fake.Mu.Unlock()
			if writes != row.wantWrites {
				t.Errorf("AddSecretVersion called %d times; want %d", writes, row.wantWrites)
			}
			if row.unsigned != (len(unsigned) == 1) {
				t.Errorf("received %d unsigned rereads; want unsigned reread = %t", len(unsigned), row.unsigned)
			}
			if row.wantWrites > 0 && row.wantExit != 0 && !strings.Contains(stderr, "stands") {
				t.Errorf("stderr = %q; want to say that the write stands", stderr)
			}
			if row.brokerChange == "type" && strings.Contains(stderr, "no confirmed version") {
				t.Errorf("a wrong broker type got two diagnostics: %q", stderr)
			}
			if row.jsonReceipt && row.wantExit != 0 && stdout != "" {
				t.Errorf("a failed confirmation printed a receipt: %q", stdout)
			}
			if row.wantExit == 0 {
				if row.jsonReceipt {
					var receipt map[string]string
					if err := json.Unmarshal([]byte(stdout), &receipt); err != nil || len(receipt) != 2 ||
						receipt["version"] != row.confirmedVersion || receipt["broker_version"] != row.confirmedVersion {
						t.Errorf("set stdout = %q (%v); want both versions in one JSON object", stdout, err)
					}
				} else {
					wantVersion := row.confirmedVersion
					if row.hideBrokerWords {
						wantVersion = cipheraddr.WordsNotPrinted
					}
					if !slices.Contains(strings.Split(stdout, "\n"), "broker version: "+wantVersion) {
						t.Errorf("set stdout = %q; want a broker version line with %q", stdout, wantVersion)
					}
				}
			}
		})
	}
}

func TestSettingsRoundTripsNullJudgeKeys(t *testing.T) {
	t.Parallel()
	var settings Settings
	if err := json.Unmarshal([]byte(`{"store":"gcp-secret-manager","secrets_prefix":"projects/1/secrets/a-","judge_keys":null,"gcp_project":"1"}`), &settings); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip Settings
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatalf("decode marshaled settings %s: %v", raw, err)
	}
	if roundTrip.JudgeKeys != nil || roundTrip.Fields["gcp_project"] != "1" {
		t.Fatalf("round-trip settings = %+v; want no judge keys and the store's project field", roundTrip)
	}
}

func fakeOwnerOf(f *gcptest.FakeSecretManager, slug string) string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	entry, ok := f.Secrets[testGCPPrefix+slug]
	if !ok {
		return ""
	}
	return entry.Secret.GetAnnotations()[policy.TagOwner]
}

func requireNothingWritten(t *testing.T, fake *gcptest.FakeSecretManager, broker *secretBroker) {
	t.Helper()
	if n := fake.Written(); n != 0 {
		t.Fatalf("Secret Manager holds %d secrets after a refused write", n)
	}
	if rereads, _ := broker.recorded(); len(rereads) != 0 {
		t.Fatalf("rereads = %v after a refused write, want none", rereads)
	}
}

// TestGCPSecretWriteUnderAMachineIdentityRunsUnderIt: under a machine's own credentials file - a
// service account key GOOGLE_APPLICATION_CREDENTIALS names, beside a login gcloud also holds -
// create, set, retag, delete and restore each exit 0, and the broker is asked to reread each.
// Where the store's IAM then refuses the identity (PermissionDenied), a retag exits 1, its refusal
// naming the source and the principal the store refused.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseGcloud, t.Setenv at use.go:308); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretWriteUnderAMachineIdentityRunsUnderIt(t *testing.T) {
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseGcloud(t, &stores.gcp, "ada@example.com")
	gcptest.UseIdentity(t, &stores.gcp, "service_account", machineEmail)
	broker := startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	for _, step := range []struct {
		stdin string
		args  []string
	}{
		{"first", []string{"create", "SCRATCH_TEST", "--owner", "ada@example.com", "--tier", "agent"}},
		{"second", []string{"set", "SCRATCH_TEST"}},
		{"", []string{"retag", "SCRATCH_TEST", "--tier", "human"}},
		{"", []string{"delete", "SCRATCH_TEST"}},
		{"", []string{"restore", "SCRATCH_TEST"}},
	} {
		useStdin(t, step.stdin)
		if _, stderr, code := runSecretOn(t, stores, step.args...); code != 0 {
			t.Fatalf("%v: exit %d, stderr %q; want 0", step.args, code, stderr)
		}
	}
	if rereads, _ := broker.recorded(); len(rereads) != 5 {
		t.Fatalf("rereads = %v, want one after each of the five writes", rereads)
	}

	fake.Mu.Lock()
	fake.Refuse = "Bearer fake"
	fake.Mu.Unlock()
	_, stderr, code := runSecretOn(t, stores, "retag", "SCRATCH_TEST", "--tier", "agent")
	if want := "the store refused the credentials file GOOGLE_APPLICATION_CREDENTIALS names: " + machineEmail; code != 1 || !strings.Contains(stderr, want) {
		t.Fatalf("a refused retag: exit %d, stderr %q; want 1 saying %q", code, stderr, want)
	}
}

// TestGCPSecretWritesUnderALentTokenWithoutAnEmailScope: an access token lent in
// CLOUDSDK_AUTH_ACCESS_TOKEN and minted for the cloud-platform scope alone, whose account Google's
// userinfo endpoint refuses to name, writes an existing secret all the same: set, retag, and
// delete then restore each exit 0, and the broker is asked to reread each.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseCloudPlatformToken, t.Setenv at use.go:207); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretWritesUnderALentTokenWithoutAnEmailScope(t *testing.T) {
	for _, row := range []struct {
		name  string
		stdin string
		forms [][]string
	}{
		{"set", "second", [][]string{{"set", "SCRATCH_TEST"}}},
		{"retag", "", [][]string{{"retag", "SCRATCH_TEST", "--tier", "human"}}},
		{"delete and restore", "", [][]string{{"delete", "SCRATCH_TEST"}, {"restore", "SCRATCH_TEST"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.UseCloudPlatformToken(t, &stores.gcp)
			gcptest.HoldScratchTest(fake)
			broker := startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
			useStdin(t, row.stdin)
			for _, args := range row.forms {
				if _, stderr, code := runSecretOn(t, stores, args...); code != 0 {
					t.Fatalf("%v: exit %d, stderr %q; want 0", args, code, stderr)
				}
			}
			if rereads, _ := broker.recorded(); len(rereads) != len(row.forms) {
				t.Fatalf("rereads = %v, want one after each write", rereads)
			}
		})
	}
}

// TestGCPSecretOwnerMeUnderALentTokenWithoutAnEmailScopeIsRefused: --owner me is the email of the
// person the sign-in is, which Google's userinfo endpoint does not answer for a token without an
// email scope, so create and retag refuse it (exit 2), naming --owner <email>, before the value is
// read and with nothing written or reread.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseCloudPlatformToken's t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.refuseValueReads, which sets secretStdin).
func TestGCPSecretOwnerMeUnderALentTokenWithoutAnEmailScopeIsRefused(t *testing.T) {
	for _, args := range [][]string{{"create", "NEW_TEST", "--owner", "me", "--tier", "agent"}, {"retag", "SCRATCH_TEST", "--owner", "me"}} {
		t.Run(args[0], func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.UseCloudPlatformToken(t, &stores.gcp)
			gcptest.HoldScratchTest(fake)
			broker := startSecretBrokerWith(t, gcpTestSettings(), alwaysServed)
			refuseValueReads(t)

			_, stderr, code := runSecretOn(t, stores, args...)
			if code != exitUsageError || !strings.Contains(stderr, "--owner <email>") {
				t.Fatalf("exit %d, stderr %q; want %d naming --owner <email>", code, stderr, exitUsageError)
			}
			if n := fake.Written(); n != 1 {
				t.Fatalf("Secret Manager holds %d secrets after a refused write, want SCRATCH_TEST alone", n)
			}
			if owner := fakeOwnerOf(fake, "scratch-test"); owner != "ada@example.com" {
				t.Fatalf("SCRATCH_TEST's owner = %q after a refused retag", owner)
			}
			if rereads, _ := broker.recorded(); len(rereads) != 0 {
				t.Fatalf("rereads = %v, want none", rereads)
			}
		})
	}
}

// TestGCPSecretOwnerNamedByEmail: --owner names the owning person by email outright, lowercased,
// on create and on retag, so a sign-in whose person Google cannot name - here a lent token without
// an email scope - creates a secret for its person and gives one to another, and the broker is
// asked to reread each.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseCloudPlatformToken, t.Setenv at use.go:207); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretOwnerNamedByEmail(t *testing.T) {
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseCloudPlatformToken(t, &stores.gcp)
	broker := startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	useStdin(t, "shh")

	stdout, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "Someone@Example.com", "--tier", "human")
	if code != 0 {
		t.Fatalf("create: exit %d, stderr %q", code, stderr)
	}
	if owner := fakeOwnerOf(fake, "scratch-test"); owner != "someone@example.com" || !strings.Contains(stdout, "owner=someone@example.com") {
		t.Fatalf("owner annotation %q, stdout %q; want someone@example.com", owner, stdout)
	}
	if _, stderr, code := runSecretOn(t, stores, "retag", "SCRATCH_TEST", "--owner", "grace@example.com"); code != 0 {
		t.Fatalf("retag: exit %d, stderr %q", code, stderr)
	}
	if owner := fakeOwnerOf(fake, "scratch-test"); owner != "grace@example.com" {
		t.Fatalf("owner annotation %q after the retag, want grace@example.com", owner)
	}
	if rereads, _ := broker.recorded(); !slices.Equal(rereads, []string{"SCRATCH_TEST", "SCRATCH_TEST"}) {
		t.Fatalf("rereads = %v, want one after each write", rereads)
	}
}

// If this test fails because it is brittle, delete it.
func TestGCPSecretUsingLineNamesTheAccountGcloudImpersonates(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.useStdin, which sets secretStdin).
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseNoADC(t, &stores.gcp)
	gcptest.UseGcloud(t, &stores.gcp, "ada@example.com")
	t.Setenv("CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT", "robot@example.iam.gserviceaccount.com")
	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	useStdin(t, "shh")

	_, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "shared", "--tier", "agent")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stderr, "agent-secrets secret create: using the active gcloud account (gcloud configuration default): ada@example.com impersonating robot@example.iam.gserviceaccount.com\n") {
		t.Fatalf("stderr %q does not name the login and the account it impersonates", stderr)
	}
}

func TestGCPSecretPipeCommandKeepsTheGcloudAccountChoice(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, (*promptTerminal).raise, a signal to this process (unix.Kill in (*promptTerminal).raise)); it sets a package variable the package's other tests read (readHidden).
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseNoADC(t, &stores.gcp)
	gcptest.UseGcloud(t, &stores.gcp, machineEmail, "ada@example.com", "grace@example.com")
	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "grace@example.com")
	broker := startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	useTerminal(t)
	readHidden = func(int, time.Time, func(), func(error)) ([]byte, error) { return nil, errMoreThanOneLine }

	_, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "me", "--tier", "agent")
	const want = "CLOUDSDK_CORE_ACCOUNT=grace@example.com agent-secrets secret create SCRATCH_TEST --owner me --tier agent < FILE"
	if code != exitUsageError || !strings.Contains(stderr, want) {
		t.Fatalf("exit %d, stderr %q; want %d naming %q", code, stderr, exitUsageError, want)
	}
	requireNothingLeft(t, fake, broker, "SCRATCH_TEST")
}

// TestGCPSecretGcloudSettingsReadIsBestEffort: the gcloud source reads gcloud's auth settings only
// to name whom its token acts as (R2), so a `gcloud config list` that does not answer within
// gcp.DefaultGcloudSettingsDeadline, the deadline of a form's writer, never stops the form: it
// exits 0, and its using line names the login with the principal unknown. The read's bound runs
// on a fake clock (gcp.Options.Clock): while the stub's `gcloud config list` hangs, the one bound
// armed is at exactly gcp.DefaultGcloudSettingsDeadline and the form has not returned; the row
// moves the clock to that bound only then, and the form returns with nothing left armed. The
// bound, not the stub's own end 30 s on, ends the read: the form's runner sees `gcloud config
// list` killed by a signal.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseGcloudThatAnswers' t.Setenv); it signals the test process or changes its signal handling (main.runSecretIn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.runSecretIn, (*testStores).env, main.runChild, which sets runningChildren).
func TestGCPSecretGcloudSettingsReadIsBestEffort(t *testing.T) {
	start := time.Date(2026, time.November, 30, 9, 0, 0, 0, time.UTC)
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	clk := clocktest.New(start)
	stores.gcp.Clock = clk
	gcloud := gcptest.UseGcloudThatAnswers(t, &stores.gcp, "ada@example.com", "", "hang")
	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	var ended *os.ProcessState
	opts := stores.env()
	opts.Run = func(cmd *exec.Cmd) error {
		args := strings.Join(cmd.Args[1:], " ")
		err := runChild(cmd)
		if args == "config list --format=json" {
			ended = cmd.ProcessState
		}
		return err
	}
	var stdout, stderr string
	var code int
	done := make(chan struct{})
	go func() {
		stdout, stderr, code = runSecretIn(opts, "list")
		close(done)
	}()
	t.Cleanup(func() {
		clk.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return armed[len(armed)-1], true
		})
		testwait.Receive(t, "the form to return once its clock passed every bound armed on it", done)
	})
	testwait.Until(t, "the stub's `gcloud config list` to run", func() ([]string, bool) {
		commands := gcloud.Commands(t)
		return commands, slices.Contains(commands, "config list --format=json")
	})
	if armed, want := clk.Armed(), start.Add(gcp.DefaultGcloudSettingsDeadline); len(armed) != 1 || !armed[0].Equal(want) {
		t.Fatalf("while `gcloud config list` hangs the settings read has armed %v on its clock, want only %s (%s after %s)", armed, want, gcp.DefaultGcloudSettingsDeadline, start)
	}
	select {
	case <-done:
		t.Fatalf("the form returned (exit %d, stderr %q) while `gcloud config list` hung, before its clock reached the read's bound", code, stderr)
	default:
	}
	clk.Advance(gcp.DefaultGcloudSettingsDeadline)
	testwait.Receive(t, "the form whose gcloud settings read hangs to return", done)
	if ended == nil {
		t.Fatal("the form returned, and `gcloud config list` never ran to its end through the form's runner")
	}
	if status, ok := ended.Sys().(syscall.WaitStatus); !ok || !status.Signaled() {
		t.Fatalf("`gcloud config list` ended with %s, want killed by a signal: the read's bound, not the stub's own end, must end the read", ended)
	}
	if armed := clk.Armed(); len(armed) != 0 {
		t.Fatalf("the settings read left %v armed on its clock after the form returned, want none", armed)
	}
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	if want := "agent-secrets secret list: using the active gcloud account (gcloud configuration default): ada@example.com (principal unknown: gcloud's auth settings could not be read)\n"; !strings.Contains(stderr, want) {
		t.Fatalf("stderr %q does not say %q", stderr, want)
	}
}

// TestGCPSecretWithNoApplicationDefaultCredentialsUsesTheGcloudLogin: where there are no
// Application Default Credentials and GOOGLE_APPLICATION_CREDENTIALS is unset, a list lists what
// Secret Manager holds, and a create's --owner me is the email of the gcloud login.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseGcloud, t.Setenv at use.go:308); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretWithNoApplicationDefaultCredentialsUsesTheGcloudLogin(t *testing.T) {
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseNoADC(t, &stores.gcp)
	gcptest.UseGcloud(t, &stores.gcp, "ada@example.com", machineEmail)
	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	held, err := fake.CreateSecret(context.Background(), &secretmanagerpb.CreateSecretRequest{
		Parent: "projects/" + testGCPProject, SecretId: "agent-secrets-demo-deploy-token",
		Secret: &secretmanagerpb.Secret{Annotations: map[string]string{policy.TagOwner: "grace@example.com", policy.TagTier: "agent"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fake.AddSecretVersion(context.Background(), &secretmanagerpb.AddSecretVersionRequest{Parent: held.GetName()}); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runSecretOn(t, stores, "list")
	if code != 0 {
		t.Fatalf("list: exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "DEMO_DEPLOY_TOKEN") {
		t.Fatalf("list stdout: %q", stdout)
	}

	useStdin(t, "shh")
	if _, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "me", "--tier", "agent"); code != 0 {
		t.Fatalf("create: exit %d, stderr %q", code, stderr)
	}
	if owner := fakeOwnerOf(fake, "scratch-test"); owner != "ada@example.com" {
		t.Fatalf("owner annotation %q, want ada@example.com", owner)
	}
}

// TestGCPSecretCreateWithLentPersonsAccessToken: without ADC or a gcloud login, a person's lent
// token whose account Google's userinfo endpoint names creates the secret and supplies its
// --owner me email.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseLentAccessToken, t.Setenv at use.go:193); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretCreateWithLentPersonsAccessToken(t *testing.T) {
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseNoADC(t, &stores.gcp)
	gcptest.UseNoGcloud(t, &stores.gcp)
	gcptest.UseLentAccessToken(t, &stores.gcp, "lent-ada-token", "ada@example.com")
	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	useStdin(t, "shh")

	if _, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "me", "--tier", "agent"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if owner := fakeOwnerOf(fake, "scratch-test"); owner != "ada@example.com" {
		t.Fatalf("owner annotation %q, want ada@example.com", owner)
	}
}

// TestGCPSecretListSucceedsWithoutUserinfoScope: a list asks Google's userinfo endpoint nothing,
// so it succeeds even under a sign-in whose token lacks the scope that call needs: here a gcloud
// login beside the machine's own identity, with a userinfo read that fails and counts each call.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseGcloud, t.Setenv at use.go:308); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
func TestGCPSecretListSucceedsWithoutUserinfoScope(t *testing.T) {
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseGcloud(t, &stores.gcp, "ada@example.com")
	gcptest.UseIdentity(t, &stores.gcp, "", machineEmail)
	var userinfoCalls int
	stores.gcp.Userinfo = func(context.Context, *google.Credentials) (string, error) {
		userinfoCalls++
		return "", errors.New("insufficient authentication scopes")
	}
	startSecretBrokerWith(t, gcpTestSettings(), alwaysServed)

	_, stderr, code := runSecretOn(t, stores, "list")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if userinfoCalls != 0 {
		t.Fatalf("a read made %d userinfo calls, want none", userinfoCalls)
	}
}

// TestGCPSecretRetagKeepsUnrelatedAnnotations: retag changes only owner and tier, never an
// annotation it does not know about (an UpdateSecret whose mask names "annotations" replaces the
// whole map unless retag reads and merges the current one first).
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseIdentity, t.Setenv at use.go:116); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretRetagKeepsUnrelatedAnnotations(t *testing.T) {
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
	startSecretBrokerWith(t, gcpTestSettings(), alwaysServed)
	useStdin(t, "shh")
	if _, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "me", "--tier", "agent"); code != 0 {
		t.Fatalf("create: exit %d, stderr %q", code, stderr)
	}

	id := testGCPPrefix + "scratch-test"
	fake.Mu.Lock()
	fake.Secrets[id].Secret.Annotations["unrelated-note"] = "do-not-delete"
	fake.Mu.Unlock()

	if _, stderr, code := runSecretOn(t, stores, "retag", "SCRATCH_TEST", "--tier", "human"); code != 0 {
		t.Fatalf("retag: exit %d, stderr %q", code, stderr)
	}

	fake.Mu.Lock()
	got := fake.Secrets[id].Secret.Annotations["unrelated-note"]
	fake.Mu.Unlock()
	if got != "do-not-delete" {
		t.Fatalf("retag dropped an unrelated annotation: got %q", got)
	}
}

// TestGCPSecretRetagOnlyNamedFieldReplacesHeldOne: retag with only --tier keeps the held owner,
// sending both as one UpdateSecret call (the annotations map is written whole).
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseIdentity, t.Setenv at use.go:116); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretRetagOnlyNamedFieldReplacesHeldOne(t *testing.T) {
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, gcptest.NewFakeSecretManager())
	gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
	startSecretBrokerWith(t, gcpTestSettings(), alwaysServed)
	useStdin(t, "shh")

	if _, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "shared", "--tier", "agent"); code != 0 {
		t.Fatalf("create: exit %d, stderr %q", code, stderr)
	}
	stdout, stderr, code := runSecretOn(t, stores, "retag", "SCRATCH_TEST", "--tier", "human")
	if code != 0 {
		t.Fatalf("retag: exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "owner=shared, tier=human") {
		t.Fatalf("stdout: %q", stdout)
	}
}

// TestGCPSecretRetagOfASharedSecretSaysAnAdministratorChangesIt: IAM (PermissionDenied) refuses a
// person's change to a shared secret's annotations; the retag exits 1 and says whose change it is.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseIdentity, t.Setenv at use.go:116); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretRetagOfASharedSecretSaysAnAdministratorChangesIt(t *testing.T) {
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
	startSecretBrokerWith(t, gcpTestSettings(), alwaysServed)
	useStdin(t, "shh")

	if _, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "shared", "--tier", "agent"); code != 0 {
		t.Fatalf("create: exit %d, stderr %q", code, stderr)
	}
	fake.Mu.Lock()
	fake.RefuseAnnotationUpdates = true
	fake.Mu.Unlock()

	_, stderr, code := runSecretOn(t, stores, "retag", "SCRATCH_TEST", "--tier", "human")
	if code != 1 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stderr, "a shared secret's owner and tier are an administrator's to change") {
		t.Fatalf("stderr does not say whose change it is: %q", stderr)
	}
}

// TestGCPSecretListShowsOwnerTierAndValue: list shows every secret under the prefix, its owner,
// tier and whether it has a value, never the value.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.UseIdentity, t.Setenv at use.go:116); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretListShowsOwnerTierAndValue(t *testing.T) {
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, gcptest.NewFakeSecretManager())
	gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
	startSecretBrokerWith(t, gcpTestSettings(), alwaysServed)
	useStdin(t, "shh")

	if _, stderr, code := runSecretOn(t, stores, "create", "SCRATCH_TEST", "--owner", "me", "--tier", "agent"); code != 0 {
		t.Fatalf("create: exit %d, stderr %q", code, stderr)
	}
	stdout, stderr, code := runSecretOn(t, stores, "list")
	if code != 0 {
		t.Fatalf("list: exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "SCRATCH_TEST") || !strings.Contains(stdout, "ada@example.com") || !strings.Contains(stdout, "agent") || !strings.Contains(stdout, "yes") {
		t.Fatalf("list stdout: %q", stdout)
	}
	if strings.Contains(stdout, "shh") {
		t.Fatalf("list printed the value: %q", stdout)
	}
}

// TestGCPSecretRefusalNamesTheSourceAndTheChoice: a create the store refuses (PermissionDenied)
// exits 1, and its refusal names the sign-in the store refused - its source and whom it acts as -
// and how to choose another, in the writer's words (Identity, ChooseAnother), with no userinfo call
// to learn either. The sign-in is the active gcloud configuration's login, on a Google VM whose
// metadata server and a person's gcloud configuration are there too.
//
//nolint:paralleltest // it sets environment variables of the whole process (gcptest.StartMetadataServer, its t.Setenv of GCE_METADATA_HOST); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.useStdin, secretStdin set at secret_test.go:388).
func TestGCPSecretRefusalNamesTheSourceAndTheChoice(t *testing.T) {
	const (
		refused = "the active gcloud account (gcloud configuration box): box@example.iam.gserviceaccount.com"
		choice  = "choose another with a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME, an account in CLOUDSDK_CORE_ACCOUNT, or a credentials file in GOOGLE_APPLICATION_CREDENTIALS (gcloud configurations here: box, person)"
	)
	fake := gcptest.NewFakeSecretManager()
	fake.RefuseMethods = map[string]codes.Code{"CreateSecret": codes.PermissionDenied}
	stores := newTestStores(t)
	gcptest.UseMetadataServer(&stores.gcp)
	gcptest.UseCredentialsFileLoading(&stores.gcp)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
	gcptest.UseGcloudConfigurations(t, &stores.gcp, "box", gcptest.VMConfigurations)
	var userinfoCalls int
	stores.gcp.Userinfo = func(context.Context, *google.Credentials) (string, error) {
		userinfoCalls++
		return "", errors.New("the test answers no userinfo")
	}
	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	useStdin(t, "")

	_, stderr, code := runSecretOn(t, stores, "create", "NEW_TEST", "--owner", "shared", "--tier", "agent")
	if want := "the store refused " + refused + "; " + choice; code != 1 || !strings.Contains(stderr, want) {
		t.Fatalf("exit %d, stderr %q; want 1 saying %q", code, stderr, want)
	}
	if userinfoCalls != 0 {
		t.Fatalf("the create and its refusal made %d userinfo calls, want none", userinfoCalls)
	}
}
