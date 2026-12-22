package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"golang.org/x/oauth2"
)

const gateFixtureAccount = "google:dispatch@fixture-project.iam.gserviceaccount.com"

func TestPolicyGateUsage(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, args := range [][]string{{"policy"}, {"policy", "gate", "other"}, {"policy", "gate", "github-apps", "--bad"}, {"policy", "gate", "github-apps", "--persons", "records"}, {"policy", "gate", "github-apps", "extra"}} {
		if code, out, errs := runBinary(t, binary, nil, args...); code != 2 || !strings.Contains(errs, "policy gate github-apps") || out != "" {
			t.Errorf("%v = %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
	if code, out, errs := runBinary(t, binary, nil, "policy", "gate", "github-apps", "--help"); code != 0 || !strings.Contains(errs, "--controls") {
		t.Errorf("gate help = %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestPolicyGateRejectsNonlocalGitHubTestBases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		store, url string
	}{
		{"aws", "http://127.0.0.1:8888"},
		{"memory", "https://github.example.com"},
		{"memory", "http://user@localhost"},
	} {
		if _, err := gateTestGitHubBase(tc.store, func(string) string { return tc.url }); err == nil {
			t.Errorf("gate test override %s accepted for %s", tc.url, tc.store)
		}
	}
}

func TestPolicyGateOwnersOnly(t *testing.T) {
	t.Parallel()
	const listing = `[{"name":"TAG_APP","type":"github-app","owner":" Group:Eng@Example.com ","has_value":true},
		{"name":"TABLE_APP","type":"github-app-kms","owner":"shared"},
		{"name":"OTHER","type":"plain","owner":""},
		{"name":"DELETED_APP","type":"github-app","owner":"","deleted":"2026-01-01T00:00:00Z"}]`
	const noApps = "policy gate: UNKNOWN: the listing names no GitHub App credential\n"
	for _, tc := range []struct {
		name, listing, table string
		code                 int
		problems             []string
	}{
		{"resolved", listing, `{"TAG_APP":"group:eng@example.com","TABLE_APP":"Ada@Example.com"}`, 0, nil},
		{"single-app", `[{"name":"TAG_APP","type":"github-app","owner":"group:eng@example.com"}]`, `{"TAG_APP":"group:eng@example.com"}`, 0, nil},
		{"empty-listing", `[]`, `{}`, 3, []string{noApps}},
		{"only-plain", `[{"name":"OTHER","type":"plain"}]`, `{}`, 3, []string{noApps}},
		{"only-deleted-app", `[{"name":"DELETED_APP","type":"github-app-kms","deleted":"2026-01-01T00:00:00Z"}]`, `{}`, 3, []string{noApps}},
		{"unresolved", listing, `{"TAG_APP":"eng@example.com","OTHER":"ada@example.com","TYPO":"ada@example.com","DELETED_APP":"ada@example.com"}`, 3,
			[]string{"TAG_APP (owner-table-differs", "TABLE_APP (missing from the owner table)", "OTHER (owner table key", "TYPO (owner table key", "DELETED_APP (owner table key"}},
		{"refused-owner", listing, `{"TAG_APP":"group:eng@example.com","TABLE_APP":"shared"}`, 3, []string{"TABLE_APP (shared is not an owner", `"shared"`}},
		{"noncanonical-group", listing, `{"TAG_APP":"Group:ENG@example.com","TABLE_APP":"ada@example.com"}`, 3, []string{"TAG_APP", "Group:ENG@example.com"}},
		{"duplicate-listing-name", `[{"name":"TAG_APP","type":"github-app"},{"name":"TAG_APP","type":"github-app"}]`, `{}`, 3, []string{"TAG_APP"}},
		{"missing-listing", "missing", `{}`, 3, []string{"listing"}},
		{"missing-owner-table", listing, "", 3, []string{"BROKER_POLICY_GATE_OWNERS"}},
		{"duplicate-table-key", listing, `{"TAG_APP":"group:eng@example.com","TAG_APP":"ada@example.com"}`, 2, []string{"BROKER_POLICY_GATE_OWNERS"}},
		{"malformed-table", listing, `{"TAG_APP":null}`, 2, []string{"BROKER_POLICY_GATE_OWNERS"}},
		{"not-a-listing", `null`, `{}`, 2, []string{"listing"}},
		{"malformed-row", `[{"name":"OTHER"}]`, `{}`, 2, []string{"listing rows require name and type"}},
		{"syntax-only", "", `{"TAG_APP":"group:eng@example.com"}`, 0, nil},
		{"syntax-only-invalid-values", "", `{"BAD_GROUP":"Group:ENG@example.com","EMPTY":"","ME":"me","SERVICE":"legion-daemon","SHARED":"shared"}`, 2,
			[]string{"BAD_GROUP", "EMPTY", "ME", "SERVICE", "SHARED"}},
		{"syntax-only-missing", "", "", 2, []string{"BROKER_POLICY_GATE_OWNERS"}},
		{"syntax-only-duplicate", "", `{"TAG_APP":"group:eng@example.com","TAG_APP":"ada@example.com"}`, 2, []string{"BROKER_POLICY_GATE_OWNERS"}},
		{"syntax-only-malformed", "", `{"TAG_APP":null}`, 2, []string{"BROKER_POLICY_GATE_OWNERS"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			listingPath, ownerPath := filepath.Join(dir, "listing.json"), filepath.Join(dir, "owners.json")
			if tc.listing != "missing" {
				if err := os.WriteFile(listingPath, []byte(tc.listing), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.table == "" {
				ownerPath = ""
			} else if err := os.WriteFile(ownerPath, []byte(tc.table), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			args := []string{"gate", "github-apps", "--owners-only"}
			if tc.listing != "" {
				args = append(args, "--listing", listingPath)
			}
			code := runPolicyGate(t.Context(), args, &out, &stderr, func(key string) string {
				if key != "BROKER_POLICY_GATE_OWNERS" {
					t.Errorf("offline gate read %s", key)
					return ""
				}
				return ownerPath
			}, gateDependencies{})
			if code != tc.code {
				t.Fatalf("exit %d, want %d; stdout %q, stderr %q", code, tc.code, out.String(), stderr.String())
			}
			for _, want := range tc.problems {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr %q did not name %q", stderr.String(), want)
				}
			}
			if tc.name == "resolved" || tc.name == "syntax-only" {
				binaryCode, binaryOut, binaryErr := runBinary(t, buildBroker(t), []string{"BROKER_POLICY_GATE_OWNERS=" + ownerPath}, append([]string{"policy"}, args...)...)
				if binaryCode != code || binaryOut != out.String() || binaryErr != stderr.String() {
					t.Errorf("offline binary: exit %d, stdout %q, stderr %q", binaryCode, binaryOut, binaryErr)
				}
			}
			if code != 0 || tc.listing == "" {
				if out.Len() != 0 {
					t.Errorf("unexpected owner report: %s", out.String())
				}
				return
			}
			var got map[string]struct{ Owner, Source string }
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]struct{ Owner, Source string }{
				"TAG_APP": {"group:eng@example.com", "tag"},
			}
			if tc.name == "resolved" {
				want["TABLE_APP"] = struct{ Owner, Source string }{"ada@example.com", "table"}
			}
			if !maps.Equal(got, want) || stderr.Len() != 0 {
				t.Errorf("owners = %v, stderr %q; want %v", got, stderr.String(), want)
			}
		})
	}
}

func TestPolicyGateRequiresAnExplicitPersonsSetting(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "owners.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", "directory"} {
		var out, stderr bytes.Buffer
		env := map[string]string{
			"BROKER_DATABASE_URL": "postgres://example", "BROKER_SECRETS_PREFIX": "example/",
			"BROKER_SECRETS_STORE": "memory", "BROKER_POLICY_GATE_PERSONS": mode,
			"BROKER_MEMORY_SECRETS_FILE": "/not-mounted/fixture.json",
			"BROKER_POLICY_GATE_OWNERS":  path,
		}
		code := runPolicyGate(t.Context(), []string{"gate", "github-apps"}, &out, &stderr, func(key string) string { return env[key] }, gateDependencies{})
		if code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "BROKER_POLICY_GATE_PERSONS") {
			t.Errorf("persons %q: exit %d, stdout %q, stderr %q; want settings refusal", mode, code, out.String(), stderr.String())
		}
	}
}

func TestPolicyGateRequiresAnOwnerTable(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"BROKER_DATABASE_URL": "postgres://example", "BROKER_SECRETS_PREFIX": "example/",
		"BROKER_SECRETS_STORE": "memory", "BROKER_POLICY_GATE_PERSONS": "records",
		"BROKER_MEMORY_SECRETS_FILE": "/not-mounted/fixture.json",
	}
	for _, tc := range []struct {
		name, contents string
	}{
		{"unset", ""},
		{"unreadable", ""},
		{"directory", ""},
		{"malformed", `{"APP":[]}`},
		{"duplicate", `{"APP":"ada@example.com","APP":"ada@example.com"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			termination := filepath.Join(dir, "termination")
			report := filepath.Join(dir, "report.json")
			switch tc.name {
			case "directory":
				env["BROKER_POLICY_GATE_OWNERS"] = dir
			case "unset":
			default:
				env["BROKER_POLICY_GATE_OWNERS"] = filepath.Join(dir, "owners.json")
				if tc.contents != "" {
					if err := os.WriteFile(env["BROKER_POLICY_GATE_OWNERS"], []byte(tc.contents), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			var out, stderr bytes.Buffer
			code := runPolicyGate(t.Context(), []string{"gate", "github-apps", "--report", report}, &out, &stderr, func(key string) string { return env[key] }, gateDependencies{termination: termination})
			if code != 3 {
				t.Fatalf("exit %d, want 3; stdout %q, stderr %q", code, out.String(), stderr.String())
			}
			var summary struct {
				ExitCode int      `json:"exit_code"`
				Unknown  []string `json:"unknown"`
			}
			if err := json.Unmarshal(out.Bytes(), &summary); err != nil || summary.ExitCode != 3 || len(summary.Unknown) != 1 ||
				!strings.Contains(summary.Unknown[0], "BROKER_POLICY_GATE_OWNERS") {
				t.Fatalf("summary = %s (%v); want one unknown owner table", &out, err)
			}
			if receipt, err := os.ReadFile(termination); err != nil || !bytes.Equal(receipt, out.Bytes()) {
				t.Fatalf("termination receipt = %q (%v), want %q", receipt, err, out.Bytes())
			}
			if full, err := os.ReadFile(report); err != nil || !bytes.Contains(full, []byte("BROKER_POLICY_GATE_OWNERS")) {
				t.Fatalf("full report did not name owner table: %s (%v)", full, err)
			}
		})
	}
}

func TestPolicyGateRequiresWritableTerminationLogInPod(t *testing.T) {
	t.Parallel()
	for _, openError := range []error{os.ErrNotExist, os.ErrPermission} {
		if err := gateTerminationOpenError(openError, false); err != nil {
			t.Errorf("optional local termination log: %v", err)
		}
		if err := gateTerminationOpenError(openError, true); !errors.Is(err, openError) {
			t.Errorf("pod termination log open failure %v: got %v", openError, err)
		}
	}
}

func TestPolicyGateUnwritableReportDoesNotPublishReceipt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	termination := filepath.Join(dir, "termination")
	var out bytes.Buffer
	err := writePolicyGateReport(&out, dir, termination, true, policygate.Report{})
	if err == nil || !strings.Contains(err.Error(), "write the full report") {
		t.Fatalf("report error = %v, want full report write failure", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want no success summary", &out)
	}
	if _, err := os.Stat(termination); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("termination log stat = %v, want no receipt", err)
	}
	f := policyGateFixture(t)
	f.deps.termination = termination
	if summary := f.run(t, 3, "--report", dir); summary != "" {
		t.Errorf("command emitted a summary for an unwritable report: %s", summary)
	}
	if _, err := os.Stat(termination); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("command termination log stat = %v, want no receipt", err)
	}
}

func TestPolicyGateReportRejectsTerminationLogAliases(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"same-path", "symlink", "hardlink"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			termination := filepath.Join(dir, "termination")
			const original = "original termination log\n"
			if err := os.WriteFile(termination, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			report := filepath.Join(dir, "report.json")
			switch name {
			case "same-path":
				report = termination
			case "symlink":
				if err := os.Symlink(termination, report); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(termination, report); err != nil {
					t.Fatal(err)
				}
			}
			var out, stderr bytes.Buffer
			env := map[string]string{
				"BROKER_DATABASE_URL": "postgres://example", "BROKER_SECRETS_PREFIX": "example/",
				"BROKER_SECRETS_STORE": "memory", "BROKER_POLICY_GATE_PERSONS": "records",
				"BROKER_MEMORY_SECRETS_FILE": "/not-mounted/fixture.json",
				"KUBERNETES_SERVICE_HOST":    "fixture",
			}
			code := runPolicyGate(t.Context(), []string{"gate", "github-apps", "--report", report}, &out, &stderr,
				func(key string) string { return env[key] }, gateDependencies{termination: termination})
			if code != 2 || !strings.Contains(stderr.String(), "termination log") {
				t.Errorf("exit %d, stderr %q; want usage error for termination log alias", code, &stderr)
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want no success summary", &out)
			}
			if got, err := os.ReadFile(termination); err != nil || string(got) != original {
				t.Errorf("termination log = %q (%v), want unchanged %q", got, err, original)
			}
		})
	}
}

func TestPolicyGateStdoutReportPrecedesTerminationReceipt(t *testing.T) {
	t.Parallel()
	for _, failFullReport := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail-full-report=%t", failFullReport), func(t *testing.T) {
			termination := filepath.Join(t.TempDir(), "termination")
			out := gateStdout{failFullReport: failFullReport}
			err := writePolicyGateReport(&out, "", termination, true, policygate.Report{})
			if failFullReport {
				if !errors.Is(err, os.ErrPermission) {
					t.Errorf("stdout error = %v, want full report write failure", err)
				}
				if _, err := os.Stat(termination); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("termination log stat = %v, want no receipt", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			summary, full, ok := bytes.Cut(out.Bytes(), []byte("\n"))
			if !ok || !bytes.Contains(summary, []byte(`"exit_code":0`)) ||
				!json.Valid(full) || !bytes.Contains(full, []byte(`"duration_ns":0`)) {
				t.Fatalf("stdout = %s, want a summary followed by the full report", &out.Buffer)
			}
			if got, err := os.ReadFile(termination); err != nil || !bytes.Equal(got, append(summary, '\n')) {
				t.Errorf("termination log = %q (%v), want summary %s", got, err, summary)
			}
		})
	}
}

type gateStdout struct {
	bytes.Buffer
	failFullReport bool
}

func (w *gateStdout) Write(p []byte) (int, error) {
	if w.failFullReport && w.Len() != 0 {
		return 0, os.ErrPermission
	}
	return w.Buffer.Write(p)
}

func TestPolicyGateReaderMintsOnlyTheGroupMembershipScope(t *testing.T) {
	t.Parallel()
	const account = "reader@fixture-project.iam.gserviceaccount.com"
	const want = "https://www.googleapis.com/auth/admin.directory.group.member.readonly"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Scope []string }
		err := json.NewDecoder(r.Body).Decode(&body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/projects/-/serviceAccounts/"+account+":generateAccessToken" ||
			r.Header.Get("Authorization") != "Bearer fixture-own" || !slices.Equal(body.Scope, []string{want}) {
			t.Errorf("mint request = (%s %s, scopes %v, error %v), want a group-membership-only read token", r.Method, r.URL.Path, body.Scope, err)
			http.Error(w, "unexpected token request", http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"accessToken":"fixture-groups","expireTime":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	defer server.Close()
	reader := newGateGroups(config.GateInputs{DirectoryAccount: account}, server.URL, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fixture-own"}))
	token, err := reader.Source.Token()
	if err != nil || token.AccessToken != "fixture-groups" {
		t.Fatalf("group reader token response: %v, want the minted fixture token", err)
	}
}

type gateFixture struct {
	env  map[string]string
	deps gateDependencies
	db   *store.Store
}

func policyGateFixture(t *testing.T) gateFixture {
	t.Helper()
	dbURL, db := seedHead(t, 1)
	dir := t.TempDir()
	secret := policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	f := gateFixture{
		db: db,
		env: map[string]string{
			"BROKER_DATABASE_URL": dbURL, "BROKER_SECRETS_STORE": "memory", "BROKER_SECRETS_PREFIX": policytest.Prefix,
			"BROKER_MEMORY_SECRETS_FILE": filepath.Join(dir, "secrets.json"),
			"BROKER_PROFILES_FILE":       filepath.Join(dir, "profiles.json"), "BROKER_POLICY_GATE_PERSONS": "records",
			"BROKER_POLICY_GATE_OWNERS":      filepath.Join(dir, "owners.json"),
			"BROKER_GITHUB_APP_OPERATIONS":   "dispatch=WIDGETS_APP:123456",
			"BROKER_API_ACCOUNTS":            "dispatch=" + gateFixtureAccount,
			"BROKER_GITHUB_APP_REPOSITORIES": gateFixtureAccount + "=acme/widgets",
		},
		deps: gateDependencies{termination: filepath.Join(dir, "termination")},
	}
	f.secrets(t, secret)
	f.owners(t, `{"WIDGETS_APP":"ada@example.com"}`)
	f.profiles(t, 1)
	return f
}

func (f gateFixture) secrets(t *testing.T, entries ...memory.Secret) {
	t.Helper()
	data, err := json.Marshal(struct {
		Secrets []memory.Secret `json:"secrets"`
	}{entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.env["BROKER_MEMORY_SECRETS_FILE"], data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f gateFixture) owners(t *testing.T, data string) {
	t.Helper()
	if err := os.WriteFile(f.env["BROKER_POLICY_GATE_OWNERS"], []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f gateFixture) profiles(t *testing.T, generation int64) policy.Profiles {
	t.Helper()
	text := fmt.Sprintf(`{"generation":%d,"profiles":[{"name":"WIDGETS_APP","github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read","pull_requests":"read"}}}]}`, generation)
	if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return policytest.Profiles(t, text)
}

func (f gateFixture) run(t *testing.T, want int, args ...string) string {
	t.Helper()
	var out, errs bytes.Buffer
	code := runPolicyGate(t.Context(), append([]string{"gate", "github-apps"}, args...), &out, &errs, func(k string) string { return f.env[k] }, f.deps)
	if code != want {
		t.Fatalf("policy gate github-apps %v: exit %d, want %d; stdout %s; stderr %s", args, code, want, &out, &errs)
	}
	return out.String()
}

func TestPolicyGateEquivalentControlsAndCanonicalReport(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	report := filepath.Join(t.TempDir(), "report.json")
	line := f.run(t, 0, "--controls", "--report", report)
	canonical, err := policy.CanonicalJSON(json.RawMessage(line))
	if err != nil || line != string(canonical)+"\n" {
		t.Fatalf("stdout is not one canonical JSON line: %q (%v)", line, err)
	}
	termination, err := os.ReadFile(f.deps.termination)
	if err != nil || string(termination) != line {
		t.Fatalf("termination log = %q, %v; want %q", termination, err, line)
	}
	full, err := os.ReadFile(report)
	var receipt policygate.Report
	if err != nil || json.Unmarshal(full, &receipt) != nil || len(receipt.Controls) != 11 {
		t.Fatalf("report = %s, %v; want all eleven controls", full, err)
	}
	if !strings.Contains(line, `"not_compared":0`) {
		t.Fatalf("summary did not count zero skipped comparisons: %s", line)
	}
	for _, want := range []string{"WIDGETS_APP: missing from the owner table", "WIDGETS_APP: shared is not an owner"} {
		if !strings.Contains(line, want) {
			t.Errorf("owner control did not name %q in the summary: %s", want, line)
		}
	}
	for i, c := range receipt.Controls {
		if !c.Caught {
			t.Errorf("control %d was not caught", i)
		}
		if c.Name == "widen-repository" && (c.Fixture || !slices.ContainsFunc(c.Differences, func(d policygate.Difference) bool {
			return d.Case.Operation != "" && d.Case.Credential == "WIDGETS_APP"
		})) {
			t.Errorf("fault did not widen the live App-operation binding: %+v", c)
		}
	}
}

func TestPolicyGateBinaryEvaluatesFixture(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	env := make([]string, 0, len(f.env))
	for key, value := range f.env {
		env = append(env, key+"="+value)
	}
	slices.Sort(env)
	code, out, errs := runBinary(t, buildBroker(t), env, "policy", "gate", "github-apps", "--report", filepath.Join(t.TempDir(), "report.json"))
	var summary struct {
		Sources     map[string]int `json:"sources"`
		Differences int            `json:"differences"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &summary) != nil || summary.Differences != 0 {
		t.Fatalf("binary did not report equivalence: exit %d, stdout %s, stderr %s", code, out, errs)
	}
	for _, source := range []string{"requests", "app-operations", "decisions", "by-name cases", "authority cases"} {
		if summary.Sources[source] == 0 {
			t.Errorf("binary compared no %s: %s", source, out)
		}
	}
}

func TestPolicyGateRejectsMissingAndInvalidOwnersBeforeReadingValues(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.env["BROKER_SERVICES"] = "legion-daemon=system:serviceaccount:fixture:daemon"
	f.deps.convert = func(cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		t.Error("conversion ran despite refused owners")
		return policyrev.PolicyChange{}, nil
	}
	app := func(name string) memory.Secret {
		return policytest.TypeSecret(name, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, "not an App value")
	}
	refused := app("REFUSED_APP")
	delete(refused.Tags, policy.TagOwner)
	changed := app("CHANGED_APP")
	changed.Tags[policy.TagOwner] = "group:reviewers@example.com"
	badGroup := app("BAD_GROUP_APP")
	badGroup.Tags[policy.TagOwner] = " Group:Eng@Example.com "
	f.secrets(t, app("WIDGETS_APP"), app("MISSING_APP"), refused, app("SHARED_APP"),
		app("SERVICE_APP"), app("EMPTY_APP"), app("ME_APP"), changed, badGroup)
	f.owners(t, `{
		"BAD_GROUP_APP":"Group:ENG@example.com",
		"WIDGETS_APP":"ada@example.com",
		"SHARED_APP":"shared",
		"SERVICE_APP":"legion-daemon",
		"EMPTY_APP":"",
		"ME_APP":"me",
		"CHANGED_APP":"ada@example.com"
	}`)
	out := f.run(t, 3)
	var summary struct {
		Unknown []string `json:"unknown"`
	}
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&summary); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, problem := range summary.Unknown {
		name, _, _ := strings.Cut(problem, ":")
		names = append(names, name)
	}
	if !slices.Equal(names, []string{"BAD_GROUP_APP", "CHANGED_APP", "EMPTY_APP", "ME_APP", "MISSING_APP", "REFUSED_APP", "SERVICE_APP", "SHARED_APP"}) {
		t.Fatalf("reported owner problems = %v", summary.Unknown)
	}
	if !strings.Contains(summary.Unknown[0], "Group:ENG@example.com") {
		t.Fatalf("refusal omitted the invalid owner: %v", summary.Unknown)
	}
	if !slices.ContainsFunc(summary.Unknown, func(problem string) bool {
		return strings.HasPrefix(problem, "CHANGED_APP: owner-table-differs")
	}) {
		t.Fatalf("changing the legacy group owner to a person did not report owner-table-differs: %v", summary.Unknown)
	}
}

func TestPolicyGateKeepsLegacyUnservedAppRefused(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	widgets := policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	refused := policytest.TypeSecret("REFUSED_APP", "", policy.TierAgent, policy.TypeGitHubApp, "not an App value")
	delete(refused.Tags, policy.TagOwner)
	noProfile := policytest.TypeSecret("NO_PROFILE_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, "not an App value")
	f.secrets(t, widgets, refused, noProfile)
	f.owners(t, `{"WIDGETS_APP":" Ada@Example.com ","REFUSED_APP":"group:reviewers@example.com","NO_PROFILE_APP":"ada@example.com"}`)
	full := filepath.Join(t.TempDir(), "report.json")
	f.run(t, 0, "--report", full)
	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	type refusal struct {
		Credential string `json:"credential"`
		Before     string `json:"before"`
		After      string `json:"after"`
	}
	type owner struct {
		Owner  string `json:"owner"`
		Source string `json:"source"`
	}
	var report struct {
		Owners   map[string]owner `json:"owners"`
		Sources  map[string]int   `json:"sources"`
		Unserved []refusal        `json:"unserved"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	wantOwners := map[string]owner{
		"WIDGETS_APP":    {Owner: "ada@example.com", Source: "tag"},
		"REFUSED_APP":    {Owner: "group:reviewers@example.com", Source: "table"},
		"NO_PROFILE_APP": {Owner: "ada@example.com", Source: "tag"},
	}
	if !maps.Equal(report.Owners, wantOwners) {
		t.Fatalf("owner report = %+v, want %+v", report.Owners, wantOwners)
	}
	want := []refusal{
		{Credential: "NO_PROFILE_APP", Before: policy.ReasonGitHubAppByName, After: policy.ReasonGitHubAppByName},
		{Credential: "REFUSED_APP", Before: "owner-tag-missing", After: "owner-tag-missing"},
	}
	if !slices.Equal(report.Unserved, want) {
		t.Fatalf("unserved report = %+v, want %+v", report.Unserved, want)
	}
	if got := report.Sources["credentials"]; got != 3 {
		t.Errorf("converted %d credentials, want the served App and both refused Apps", got)
	}
}

func TestPolicyGateReportsIncompleteAppValuesAsUnknown(t *testing.T) {
	t.Parallel()
	const malformed = "fixture-not-an-app-value"
	for _, tc := range []struct {
		reason, value string
	}{
		{"pending-value", ""},
		{"value-malformed", malformed},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			f := policyGateFixture(t)
			app := policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, tc.value)
			if tc.value == "" {
				created := time.Now()
				app.CreatedAt = &created
				app.Tags[secretstore.CreateLabel] = "0123456789abcdef0123456789abcdef"
			}
			f.secrets(t, app)
			f.deps.convert = func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
				if in.Values["WIDGETS_APP"] != "" || in.Unserved["WIDGETS_APP"] != tc.reason {
					t.Error("conversion did not receive the refusal in place of the value")
				}
				change, err := cedarconvert.Convert(in)
				if err == nil && (len(change.Put.Credentials) != 1 || change.Put.Credentials[0].Attributes.AppID != "" || len(change.Put.Profiles) != 0) {
					t.Errorf("incomplete value was not kept as a credential with no App ID or use profile: %+v", change.Put)
				}
				return change, err
			}
			for _, code := range []int{0, 3} {
				if code == 3 {
					f.record(t)
				}
				out := f.run(t, code)
				if strings.Contains(out, malformed) {
					t.Fatal("gate exposed the malformed value")
				}
				dec := json.NewDecoder(strings.NewReader(out))
				if err := dec.Decode(new(json.RawMessage)); err != nil {
					t.Fatal(err)
				}
				var report policygate.Report
				if err := dec.Decode(&report); err != nil {
					t.Fatal(err)
				}
				if want := "GitHub App WIDGETS_APP: " + tc.reason; !slices.Contains(report.Unknown, want) ||
					len(report.Unserved) != 0 || len(report.NotCompared) != 0 || report.AllowUnknown != (code == 0) {
					t.Fatalf("want %q only as unknown with allow_unknown=%t: %s", want, code == 0, out)
				}
			}
		})
	}
}

func TestPolicyGateReportsKMSAppsNotComparedWithoutChangingConversion(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	value := policytest.TypeValue(policy.TypeGitHubAppKMS)
	f.secrets(t,
		policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubAppKMS, value),
		policytest.TypeSecret("ANOTHER_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubAppKMS, value))
	f.owners(t, `{"WIDGETS_APP":"ada@example.com","ANOTHER_APP":"ada@example.com"}`)
	profiles := `{"generation":1,"profiles":[
		{"name":"WIDGETS_APP","github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read","pull_requests":"read"}}},
		{"name":"ANOTHER_APP","github":{"accounts":["acme"],"repositories":["acme/tools"],"permissions":{"metadata":"read"}}}]}`
	if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(profiles), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	kms := kmssigntest.Start(t)
	kms.AddVersion(policytest.FixtureKMSKeyVersion, key)
	f.deps.newKMS = func() *secrets.KMS { return &secrets.KMS{Signers: kms.Client()} }
	f.deps.convert = func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		if len(in.Unserved) != 0 || in.Values["WIDGETS_APP"] != value || in.Values["ANOTHER_APP"] != value {
			t.Error("conversion must receive both decoded values and no unserved App")
		}
		return cedarconvert.Convert(in)
	}
	type refusal struct {
		Credential string `json:"credential"`
		Reason     string `json:"reason"`
	}
	for _, tc := range []struct {
		name, binding, answered, reason string
	}{
		{name: "no binding", answered: "123456", reason: "value-not-bound"},
		{name: "matching binding", binding: "WIDGETS_APP=" + policytest.FixtureKMSKeyVersion, answered: "123456"},
		{name: "binding for another App", binding: "WIDGETS_APP=" + policytest.FixtureKMSKeyVersion, answered: "654321", reason: "stored-value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := &bootGitHub{appID: tc.answered, calls: map[string]int{}}
			f.env["BROKER_AIRLOCK_TEST_GITHUB_API_BASE"] = github.serve(t).URL
			f.env["BROKER_KMS_APP_SECRETS"] = tc.binding
			want := []refusal{{"ANOTHER_APP", "value-not-bound"}}
			if tc.reason != "" {
				want = append(want, refusal{"WIDGETS_APP", tc.reason})
			}
			out := f.run(t, 0)
			dec := json.NewDecoder(strings.NewReader(out))
			var summary struct {
				NotCompared int `json:"not_compared"`
			}
			var report struct {
				Sources     map[string]int `json:"sources"`
				NotCompared []refusal      `json:"not_compared"`
				Differences []json.RawMessage
				Unserved    []json.RawMessage
			}
			if err := dec.Decode(&summary); err != nil {
				t.Fatalf("decode summary: %v", err)
			}
			if err := dec.Decode(&report); err != nil {
				t.Fatalf("decode report: %v", err)
			}
			if summary.NotCompared != len(want) || !slices.Equal(report.NotCompared, want) {
				t.Fatalf("summary count %d, not_compared %+v; want %d and %+v", summary.NotCompared, report.NotCompared, len(want), want)
			}
			if len(report.Differences) != 0 || len(report.Unserved) != 0 || report.Sources["credentials"] != 2 || report.Sources["profiles"] < 2 {
				t.Fatalf("gate did not keep both Apps in the conversion without changing the verdict: %s", out)
			}
			if compared := report.Sources["requests"] > 0; compared != (tc.reason == "") {
				t.Errorf("requests compared = %t, want %t", compared, tc.reason == "")
			}
		})
	}
}

func TestPolicyGateComparesJudgeCapOnlyWhenServingJudgeIsEnabled(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	app := policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	app.Tags[policy.TagJudge] = "600"
	app.Tags[policy.TagMaxGrant] = "1800s"
	f.secrets(t, app)
	f.deps.convert = func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(in)
		if err != nil {
			return change, err
		}
		for i, row := range change.Put.Policies {
			if strings.Contains(row.ID, "/use/") && strings.Contains(row.Text, `@judgeSeconds("600")`) {
				change.Put.Policies[i].Text = strings.ReplaceAll(row.Text, `"600`, `"900`)
				return change, nil
			}
		}
		t.Fatal("missing by-name judge permit in fixture")
		return change, nil
	}
	checkJudgeSummary := func(out string, want int) *json.Decoder {
		t.Helper()
		dec := json.NewDecoder(strings.NewReader(out))
		var summary struct {
			Sources map[string]int `json:"sources"`
		}
		if err := dec.Decode(&summary); err != nil {
			t.Fatal(err)
		}
		if got, found := summary.Sources["judge_enabled"]; !found || got != want {
			t.Fatalf("judge_enabled = %d (present %t), want %d", got, found, want)
		}
		return dec
	}
	// The short cap leaves no unsigned grant when the judge is off.
	if out := f.run(t, 3); !strings.Contains(out, "admitted principals for GitHub profile WIDGETS_APP") {
		t.Fatalf("empty unsigned-grant population was not named: %s", out)
	}
	app.Tags[policy.TagMaxGrant] = "12h"
	f.secrets(t, app)
	checkJudgeSummary(f.run(t, 0), 0)
	f.env["BROKER_JUDGE_MODEL_URL"] = "https://model.example"
	summaryAndReport := checkJudgeSummary(f.run(t, 1), 1)
	var report policygate.Report
	if err := summaryAndReport.Decode(&report); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(report.Differences, func(d policygate.Difference) bool {
		return d.Case.Profile == "WIDGETS_APP" && d.Case.Variant == "601s" &&
			d.Before == "lifetime bound 600s" && d.After == "judge by ada@example.com for 601s"
	}) {
		t.Fatalf("judge cap change produced no 601s mismatch: %+v", report.Differences)
	}
}

func TestPolicyGateWidenedConverterFails(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.deps.convert = func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		in.Legacy.Repositories = map[string][]string{gateFixtureAccount: {"acme/*"}}
		return cedarconvert.Convert(in)
	}
	f.run(t, 1)
}

func (f *gateFixture) directory(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	f.env["BROKER_DIRECTORY_ACCOUNT"] = "directory@fixture-project.iam.gserviceaccount.com"
	f.env["BROKER_DIRECTORY_URL"] = srv.URL
	f.env["BROKER_POLICY_GATE_PERSONS"] = "group:people@example.com"
	f.deps.newGroups = func(in config.GateInputs) *groups.Reader {
		groupToken := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "fixture-groups"})
		return &groups.Reader{BaseURL: in.DirectoryURL, Source: groupToken, HTTP: srv.Client()}
	}
}

func TestPolicyGateEmptyPersonsGroupWithRecord(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.record(t)
	f.directory(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/groups/people@example.com/members") || r.Header.Get("Authorization") != "Bearer fixture-groups" {
			t.Errorf("directory request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"members":[]}`)
	})
	if out := f.run(t, 3); !strings.Contains(out, "persons group people@example.com: no members read") {
		t.Fatalf("empty persons group is not named: %s", out)
	}
}

func TestPolicyGateGroupPersonsAndConvertedGroup(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	var people, reviewers atomic.Int32
	f.deps.convert = func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		change, err := cedarconvert.Convert(in)
		if err != nil {
			return change, err
		}
		change.Put.Policies = append(change.Put.Policies, policyrev.PolicyRow{
			ID: "fixture/converted-group", Effect: "permit", Credentials: []string{"WIDGETS_APP"},
			Text: `permit (principal in Group::"reviewers@example.com", action == Action::"administer", resource == Credential::"WIDGETS_APP") when { context.decision == "automatic" && false };`,
		})
		return change, nil
	}
	f.directory(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/groups/people@example.com/members"):
			people.Add(1)
		case strings.HasSuffix(r.URL.Path, "/groups/reviewers@example.com/members"):
			reviewers.Add(1)
		default:
			t.Errorf("unexpected group request: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"members":[{"email":"ada@example.com","type":"USER","status":"ACTIVE","role":"MEMBER"}]}`)
	})
	line := f.run(t, 0)
	if people.Load() == 0 || reviewers.Load() == 0 || !strings.Contains(line, `"persons":1`) || !strings.Contains(line, `"groups":2`) {
		t.Fatalf("read persons group %d times and converted group %d times: %s", people.Load(), reviewers.Load(), line)
	}
}

func (f gateFixture) record(t *testing.T) {
	t.Helper()
	f.recordEnrollment(t)
	if _, err := f.db.Pool.Exec(t.Context(), `insert into audit (kind, enrollment_id, request_id, actor, detail) values ('request.created', '00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000003', 'session:fixture', '{"person":"recorded@example.com","service":"fixture-worker"}')`); err != nil {
		t.Fatal(err)
	}
}

func (f gateFixture) recordEnrollment(t *testing.T) {
	t.Helper()
	for _, stmt := range []string{
		`insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at) values ('00000000-0000-0000-0000-000000000001', 'recorded@example.com', 'fixture', 'fixture', '{}', now() + interval '1 day')`,
		`insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at) values ('00000000-0000-0000-0000-000000000002', 'session', 'fixture', 'recorded@example.com', 'fixture', '00000000-0000-0000-0000-000000000001', now() + interval '1 hour')`,
		`insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds) values ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000002', 'fixture', 'granted', 'fixture', 60)`,
		`insert into request_secrets (request_id, name, decision, source) values ('00000000-0000-0000-0000-000000000003', 'WIDGETS_APP', 'automatic', 'fixture')`,
	} {
		if _, err := f.db.Pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPolicyGatePersonsRecords(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.record(t)
	for _, stmt := range []string{
		`alter table request_secrets rename to seeded_request_secrets`,
		`create view request_secrets as select * from seeded_request_secrets where current_setting('transaction_read_only') = 'on'`,
	} {
		if _, err := f.db.Pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	var hidden, seeded int
	if err := f.db.Pool.QueryRow(t.Context(), `select (select count(*) from request_secrets), (select count(*) from seeded_request_secrets)`).Scan(&hidden, &seeded); err != nil || hidden != 0 || seeded != 1 {
		t.Fatalf("read-write control printed %d visible of %d seeded, %v; want zero of one", hidden, seeded, err)
	}
	if out := f.run(t, 0); !strings.Contains(out, `"persons":1`) || !strings.Contains(out, `"named_services":1`) {
		t.Fatalf("recorded person or service not counted: %s", out)
	}
	f.env["BROKER_DIRECTORY_ACCOUNT"] = "directory@fixture-project.iam.gserviceaccount.com"
	f.run(t, 2)
}

func TestPolicyGateReplaysRecordedVMServiceAndEnumeratesRegisteredServices(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.recordEnrollment(t)
	const account = "runner@fixture-project.iam.gserviceaccount.com"
	const subject = account + "@fixture-project/zone/1234#fixture-key"
	const holder = "machine:vm-runner/" + subject
	f.env["BROKER_VM_SERVICES"] = "vm-runner=" + account
	f.env["BROKER_SERVICES"] = "pod-runner=system:serviceaccount:fixture:runner"
	for _, stmt := range []string{
		`update launcher_credentials set operator=null, subject='` + subject + `', service='vm-runner'`,
		`update enrollments set operator=null, subject='` + subject + `', owner='` + holder + `', projects=array['PRIV']`,
		`insert into withheld_secrets (enrollment_id, name) select id, 'WIDGETS_APP' from enrollments`,
	} {
		if _, err := f.db.Pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	read := func(wantService string) {
		t.Helper()
		cfg, err := config.LoadGateInputs(func(key string) string { return f.env[key] })
		if err != nil {
			t.Fatal(err)
		}
		evidence, err := readGateEvidence(t.Context(), f.db, cfg)
		if err != nil || len(evidence.principals) != 1 {
			t.Fatalf("recorded evidence = %+v (%v); want one recorded enrollment", evidence, err)
		}
		p := evidence.principals[0]
		if p.Holder != holder || p.Service != wantService || p.Person ||
			!slices.Equal(p.Named, []string{"PRIV"}) || !slices.Equal(p.Withheld, []string{"WIDGETS_APP"}) {
			t.Fatalf("recorded principal = %+v; want holder %s, service %q, named and withheld facts", p, holder, wantService)
		}
	}
	read("vm-runner")
	if out := f.run(t, 0); !strings.Contains(out, `"named_services":2`) {
		t.Fatalf("registered settings services missing from census: %s", out)
	}
	for _, subject := range []string{
		"removed@fixture-project.iam.gserviceaccount.com#fixture-key",
		"signin:ada@example.com|" + account + "#fixture-key",
	} {
		if _, err := f.db.Pool.Exec(t.Context(), `update enrollments set subject=$1`, subject); err != nil {
			t.Fatal(err)
		}
		read("")
	}
	if _, err := f.db.Pool.Exec(t.Context(), `update enrollments set subject=$1`, subject); err != nil {
		t.Fatal(err)
	}
	f.env["BROKER_VM_SERVICES"] = "other-vm=" + account
	read("")
}

func TestPolicyGateRecordsOutsidersCoverProjects(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.record(t)
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Owner: "recorded@example.com"},
	}, nil)
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(dispatch.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["BROKER_PROJECT_ACCESS_URL"], f.env["BROKER_PROJECT_ACCESS_TOKEN_FILE"] = dispatch.URL, tokenPath
	secret := policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	secret.Tags[policy.TagProject] = "PRIV"
	f.secrets(t, secret)
	report := filepath.Join(t.TempDir(), "gate.json")
	line := f.run(t, 0, "--report", report)
	var summary struct{ Sources map[string]int }
	if err := json.Unmarshal([]byte(line), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Sources["outsiders"] < 10 || dispatch.Calls() == 0 {
		t.Fatalf("project variants or live Dispatch reads absent: %s, calls %d", line, dispatch.Calls())
	}
}

func (f gateFixture) seedConfiguration(t *testing.T, version int) {
	t.Helper()
	f.env["BROKER_VM_SERVICES"] = fixtureVMServices
	inputs, err := config.LoadPolicyInputs(func(k string) string { return f.env[k] })
	if err != nil {
		t.Fatal(err)
	}
	data, digest, err := inputs.Configuration.DescriptorOf(version)
	if err != nil {
		t.Fatal(err)
	}
	profiles := f.profiles(t, 2)
	candidate := fixtureRevision(2, "shared", time.Now())
	candidate.DescriptorVersion = version
	candidate.ProfileFileDigest = profiles.FileDigest()
	candidate.ConfigurationDigest = digest
	candidate.Snapshot = json.RawMessage(`{"descriptor":` + string(data) + `}`)
	commitRevisions(t, f.db, candidate)
}

func TestPolicyGateRefusesAnotherConfiguration(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.seedConfiguration(t, 1)
	delete(f.env, "BROKER_VM_SERVICES")
	if out := f.run(t, 3); !strings.Contains(out, "registered_services") {
		t.Fatalf("difference not named: %s", out)
	}
	f.env["BROKER_VM_SERVICES"] = fixtureVMServices
	f.run(t, 0)
}

func TestPolicyGateDecidesAtRaisedGeneration(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.seedConfiguration(t, 2)
	delete(f.env, "BROKER_VM_SERVICES")
	f.profiles(t, 3)
	if out := f.run(t, 0); !strings.Contains(out, "registered_services") {
		t.Fatalf("difference not named: %s", out)
	}
}

func TestPolicyGateRefusesLowerGeneration(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.seedConfiguration(t, 2)
	f.profiles(t, 1)
	if out := f.run(t, 3); !strings.Contains(out, "generation 1") || !strings.Contains(out, "generation 2") {
		t.Fatalf("generations not named: %s", out)
	}
}

func TestPolicyGateStartsWithoutNATSFiles(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.env["BROKER_NATS_URLS"] = "nats://127.0.0.1:4222"
	for _, key := range []string{"BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE", "BROKER_SIGNIN_CLIENT_SECRET_FILE"} {
		f.env[key] = filepath.Join(t.TempDir(), "absent")
	}
	f.env["BROKER_NATS_SERVICES"] = "fixture=system:serviceaccount:example:fixture"
	if _, err := config.Load(func(k string) string { return f.env[k] }); err == nil {
		t.Fatal("full broker settings accepted a gate-only environment")
	}
	f.run(t, 0)
}

func TestPolicyGateRefusalNamesShortenedID(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("A", 200)
	caller := strings.Repeat("caller", 12)
	source := policy.Secret{Name: name, Source: policy.TypeSource(policy.TypeGitHubApp, "fixture"), Owner: "ada@example.com", Tier: policy.TierAgent, GitHubOwners: "acme"}
	entry := source
	entry.Profile = &policy.Profile{Name: name, Source: name, GitHub: &policy.GitHubBlock{Accounts: []string{"acme"}, Permissions: map[string]string{"pull_requests": "read"}}}
	change, err := cedarconvert.Convert(cedarconvert.Inputs{
		Set: policy.NewSet(map[string]policy.Secret{name: entry}), Sources: map[string]policy.Secret{name: source},
		Values: map[string]string{name: policytest.TypeValue(policy.TypeGitHubApp)}, Owners: map[string]string{name: "ada@example.com"},
		Legacy:      config.LegacyGitHubInputs{AppOperations: map[string]config.AppOperationBinding{caller: {Source: name, AppID: "123456"}}},
		APIAccounts: map[string][]string{caller: {gateFixtureAccount}},
	})
	if err != nil {
		t.Fatal(err)
	}
	fullID := "converted/" + name + "/app-operation/" + caller + "/1"
	shortID := fmt.Sprintf("%s:%x", fullID[:190], sha256.Sum256([]byte(fullID)))
	i := slices.IndexFunc(change.Put.Policies, func(row policyrev.PolicyRow) bool { return row.ID == shortID })
	if i < 0 {
		t.Fatalf("converted binding permit did not get its shortened id %s", shortID)
	}
	row := &change.Put.Policies[i]
	row.Effect = "forbid"
	row.Text = "forbid" + strings.TrimPrefix(row.Text, "permit")
	snapshot, err := cedarpolicy.NewSnapshot(1, change.Put)
	if err != nil {
		t.Fatal(err)
	}
	ans := ghrequest.DecideAppOperation(snapshot, policy.Requester{Holder: gateFixtureAccount}, nil, name+".app-operations."+caller, "getRepositoryInstallation", "acme/widgets")
	if ans.Refusal == nil || ans.Refusal.Reason != "forbid" {
		t.Fatalf("binding decision = %+v; want refusal for its deciding forbid", ans)
	}
	res := httptest.NewRecorder()
	ans.Refusal.WriteHTTP(res, "APP_REPOSITORY_NOT_PERMITTED")
	var body struct{ Policies []string }
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != http.StatusForbidden || !slices.Equal(body.Policies, []string{shortID}) {
		t.Fatalf("refusal = %d %s, %v; want %s", res.Code, res.Body, err, shortID)
	}
}

func TestPolicyGateRepositorySamplingUsesMetadataAndRevokes(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusNoContent, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			testPolicyGateRepositoryRevocation(t, status)
		})
		t.Run("command/"+http.StatusText(status), func(t *testing.T) {
			f := policyGateFixture(t)
			profiles := `{"generation":1,"profiles":[{"name":"WIDGETS_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}]}`
			if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(profiles), 0o600); err != nil {
				t.Fatal(err)
			}
			app, _, _ := policyGateGitHubStand(t, status)
			f.env["BROKER_AIRLOCK_TEST_GITHUB_API_BASE"] = app.Base
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("broker tried to reach %s outside the GitHub stand", r.Host)
				w.WriteHeader(http.StatusBadGateway)
			}))
			defer proxy.Close()
			f.env["HTTPS_PROXY"] = proxy.URL
			f.record(t)
			wantCode, wantRevoked := 0, 1
			if status == http.StatusInternalServerError {
				wantCode, wantRevoked = 1, 0
			}
			reportFile := filepath.Join(t.TempDir(), "report.json")
			env := make([]string, 0, len(f.env))
			for key, value := range f.env {
				env = append(env, key+"="+value)
			}
			code, summary, stderr := runBinary(t, buildBroker(t), env, "policy", "gate", "github-apps", "--report", reportFile)
			if code != wantCode {
				t.Fatalf("exit %d, want %d; stdout %s; stderr %s", code, wantCode, summary, stderr)
			}
			var report policygate.Report
			raw, err := os.ReadFile(reportFile)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if report.Tokens.Minted != 1 || report.Tokens.Revoked != wantRevoked || !strings.Contains(summary, fmt.Sprintf(`"minted":1,"revoked":%d`, wantRevoked)) {
				t.Fatalf("report tokens %+v, summary %s", report.Tokens, summary)
			}
			if wantCode == 1 && (len(report.Tokens.Failures) != 1 || !strings.Contains(report.Tokens.Failures[0], "installation 42")) {
				t.Errorf("report did not name the failed installation: %+v", report.Tokens)
			}
		})
	}
}

func TestPolicyGateRepositorySamplingHandlesSmallInstallationsAndFailures(t *testing.T) {
	t.Parallel()
	for _, failMint := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail-mint=%t", failMint), func(t *testing.T) {
			f := policyGateFixture(t)
			profiles := `{"generation":1,"profiles":[{"name":"WIDGETS_APP","github":{"accounts":["acme"],"permissions":{"metadata":"read","pull_requests":"read"}}}]}`
			if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(profiles), 0o600); err != nil {
				t.Fatal(err)
			}
			app, listed, revoked := policyGateGitHubSamplingStand(t, http.StatusNoContent, true, failMint)
			f.env["BROKER_AIRLOCK_TEST_GITHUB_API_BASE"] = app.Base
			f.record(t)
			if failMint {
				line := f.run(t, 3)
				if !strings.Contains(line, "GitHub installation repositories for WIDGETS_APP on acme:") || !strings.Contains(line, "500") || listed.Load() != 0 {
					t.Fatalf("mint failure did not name its cause without sampling: %s", line)
				}
				return
			}
			line := f.run(t, 0)
			if !strings.Contains(line, `"GitHub installation repositories":1`) || listed.Load() != 1 || revoked.Load() != 1 {
				t.Fatalf("one-repository installation was not sampled and revoked once: %s", line)
			}
		})
	}
}

func policyGateGitHubStand(t *testing.T, revokeStatus int) (secrets.GitHubApp, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	return policyGateGitHubSamplingStand(t, revokeStatus, false, false)
}

func policyGateGitHubSamplingStand(t *testing.T, revokeStatus int, singleRepo, failMint bool) (secrets.GitHubApp, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var listed, revoked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /app/installations":
			fmt.Fprint(w, `[{"id":42,"account":{"login":"Acme"},"permissions":{"metadata":"read","contents":"write"}}]`)
		case "POST /app/installations/42/access_tokens":
			if failMint {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var scope struct{ Permissions map[string]string }
			if err := json.NewDecoder(r.Body).Decode(&scope); err != nil || len(scope.Permissions) != 1 || scope.Permissions["metadata"] != "read" {
				t.Errorf("installation credential scope = %v (%v)", scope.Permissions, err)
				http.Error(w, "unexpected token scope", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"fixture-installation","permissions":{"metadata":"read"},"expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "GET /installation/repositories":
			if r.Header.Get("Authorization") != "Bearer fixture-installation" || r.URL.Query().Get("per_page") != "2" {
				t.Errorf("repository sample request = %s", r.URL)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listed.Add(1)
			if singleRepo {
				fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"Acme/Widgets"}]}`)
			} else {
				fmt.Fprint(w, `{"total_count":2,"repositories":[{"full_name":"Acme/Widgets"},{"full_name":"Acme/Tools"}]}`)
			}
		case "DELETE /installation/token":
			if r.Header.Get("Authorization") == "Bearer fixture-installation" {
				revoked.Add(1)
			}
			w.WriteHeader(revokeStatus)
		default:
			t.Errorf("unexpected GitHub route: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	return secrets.GitHubApp{Base: srv.URL, HTTP: srv.Client()}, &listed, &revoked
}

func testPolicyGateRepositoryRevocation(t *testing.T, revokeStatus int) {
	t.Helper()
	app, listed, revoked := policyGateGitHubStand(t, revokeStatus)
	source := policy.Secret{Name: "WIDGETS_APP", Source: policy.TypeSource(policy.TypeGitHubApp, "fixture")}
	var tokens policygate.Tokens
	read := gateRepositoryReader(app, map[string]policy.Secret{source.Name: source},
		map[string]string{source.Name: policytest.TypeValue(policy.TypeGitHubApp)}, &tokens)
	for range 2 {
		got, err := read(t.Context(), source.Name, "acme")
		if err != nil || got.Total != 2 || !slices.Equal(got.Names, []string{"acme/widgets", "acme/tools"}) {
			t.Fatalf("repository sample = %v, %v", got, err)
		}
	}
	if listed.Load() != 1 || revoked.Load() != 1 {
		t.Fatalf("listing count %d, revocation count %d; want one of each", listed.Load(), revoked.Load())
	}
	report := policygate.Report{Tokens: tokens}
	wantRevoked, wantCode := 1, 0
	if revokeStatus != http.StatusNoContent {
		wantRevoked, wantCode = 0, 1
		if len(tokens.Failures) != 1 || !strings.Contains(tokens.Failures[0], "42") || !strings.Contains(tokens.Failures[0], "WIDGETS_APP") {
			t.Errorf("failed installation not identified: %v", tokens.Failures)
		}
	}
	if tokens.Minted != 1 || tokens.Revoked != wantRevoked || report.ExitCode() != wantCode {
		t.Errorf("tokens %+v, exit %d; want 1 minted, %d revoked and exit %d", tokens, report.ExitCode(), wantRevoked, wantCode)
	}
	line, err := report.Summary()
	if err != nil || !bytes.Contains(line, []byte(fmt.Sprintf(`"minted":1,"revoked":%d`, wantRevoked))) {
		t.Errorf("summary %s, %v; want both token counts", line, err)
	}
}
