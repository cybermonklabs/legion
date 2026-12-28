package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// productionRefusal is the guard's own words (refuseAirlockTestSettingsInProduction). A production row
// below must fail with them: a store no broker registers is refused before the guard is asked.
const productionRefusal = "is for the broker's local stack alone and is set on a production start"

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
	const local = "http://127.0.0.1:8888"
	for _, tc := range []struct {
		store, url, want string
	}{
		{secretstore.DefaultName, local, productionRefusal},
		{"memory", "https://github.example.com", "must name a loopback HTTP(S) URL"},
		{"memory", "http://user@localhost", "must name a loopback HTTP(S) URL"},
	} {
		if _, err := gateTestGitHubBase(tc.store, func(string) string { return tc.url }); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("gate test override %s for %s: %v, want a refusal that says %q", tc.url, tc.store, err, tc.want)
		}
	}
	if base, err := gateTestGitHubBase("memory", func(string) string { return local }); err != nil || base != local {
		t.Errorf("gate test override %s for a development store = %q, %v; want it accepted", local, base, err)
	}
}

// The host override takes the same refusal as the base one, on the host alone and with no base
// set: the broker's own start refuses the setting outside a development store, and the gate
// subcommand does not take that path, so it applies the guard itself. Three mechanisms refuse
// the four rows, and they are not the same one: the production store by the guard proper
// (refuseAirlockTestSettingsInProduction), the port by rulehost.Refusal, and the upper-case host
// and the wildcard by parseAirlockTestHost's own clauses — rulehost admits a leading wildcard
// label, so a wildcard would pass if that clause were removed. A development store with a host
// the proxy could bind is the near miss that must be accepted, or the refusals would pass for a
// guard that refuses everything.
func TestPolicyGateRejectsTheGitHubTestHostOutsideADevelopmentStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		store, host string
		accepted    bool
	}{
		{secretstore.DefaultName, "api.github.test", false},
		{"memory", "API.GitHub.Test", false},
		{"memory", "*.github.test", false},
		{"memory", "api.github.test:443", false},
		{"memory", "api.github.test", true},
	} {
		host, err := gateTestGitHubHost(tc.store, func(string) string { return tc.host })
		switch {
		case tc.accepted && (err != nil || host != tc.host):
			t.Errorf("gate test host %s for %s = %q, %v; want it accepted", tc.host, tc.store, host, err)
		case !tc.accepted && err == nil:
			t.Errorf("gate test host %s accepted for %s", tc.host, tc.store)
		case tc.store == secretstore.DefaultName && !strings.Contains(err.Error(), productionRefusal):
			t.Errorf("gate test host %s for %s: %v, want the production refusal", tc.host, tc.store, err)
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

// TestPolicyGateListsTheAppsOfAListing: --apps prints the policy_store field, every GitHub App
// credential of the listing by name, sorted, in the form a profiles file takes, so an operator
// copies it. It counts as an App what the load does: both App types, and not a stored secret
// (the listing's empty type). A row whose type is missing could be an App whose tags were not
// read, so it refuses that by name rather than leave the App out; that refusal is this test's
// control, since a build that skipped untyped rows would print a list one App short.
func TestPolicyGateListsTheAppsOfAListing(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, listing string) (int, string, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "listing.json")
		if err := os.WriteFile(path, []byte(listing), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		code := runPolicyGate(t.Context(), []string{"gate", "github-apps", "--owners-only", "--listing", path, "--apps"}, &out, &stderr,
			func(key string) string { t.Errorf("--apps read %s", key); return "" }, gateDependencies{})
		return code, out.String(), stderr.String()
	}
	const apps = `{"name":"WIDGET_APP","type":"github-app"},{"name":"GADGET_APP","type":"github-app-kms"},{"name":"NOTES","type":""}`
	code, out, stderr := run(t, "["+apps+"]")
	if want := `"policy_store": {"github_apps":["GADGET_APP","WIDGET_APP"]}` + "\n"; code != 0 || out != want || stderr != "" {
		t.Fatalf("--apps = exit %d, stdout %q, stderr %q; want exit 0 and %q", code, out, stderr, want)
	}
	code, out, stderr = run(t, "["+apps+`,{"name":"UNTYPED"}]`)
	if code != 3 || out != "" || !strings.Contains(stderr, "UNTYPED (no type)") {
		t.Fatalf("a row with no type = exit %d, stdout %q, stderr %q; want exit 3, no field, and the row named", code, out, stderr)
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
			if receipt, err := os.ReadFile(termination); err != nil || string(receipt) != gateReceipt(t, out.Bytes()) {
				t.Fatalf("termination receipt = %q (%v), want the receipt of %q", receipt, err, out.Bytes())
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
			if got, err := os.ReadFile(termination); err != nil || string(got) != gateReceipt(t, summary) {
				t.Errorf("termination log = %q (%v), want the receipt of %s", got, err, summary)
			}
		})
	}
}

// gateReceipt is the receipt a run must leave beside this summary line, worked out from that line
// alone.
func gateReceipt(t *testing.T, summary []byte) string {
	t.Helper()
	var s struct {
		ExitCode    int               `json:"exit_code"`
		Differences int               `json:"differences"`
		Unknown     []string          `json:"unknown"`
		Controls    int               `json:"controls"`
		Caught      int               `json:"controls_caught"`
		Nothing     string            `json:"compared_nothing"`
		Tokens      policygate.Tokens `json:"tokens"`
	}
	if err := json.Unmarshal(summary, &s); err != nil {
		t.Fatalf("summary %q: %v", summary, err)
	}
	nothing := 0
	if s.Nothing != "" {
		nothing = 1
	}
	return fmt.Sprintf(`{"compared_nothing":%d,"controls":%d,"controls_caught":%d,"differences":%d,"exit_code":%d,"failed_revocations":%d,"minted":%d,"revoked":%d,"unknowns":%d}`+"\n",
		nothing, s.Controls, s.Caught, s.Differences, s.ExitCode, len(s.Tokens.Failures), s.Tokens.Minted, s.Tokens.Revoked, len(s.Unknown))
}

// Kubernetes truncates a pod's termination message after 4096 bytes, so the receipt must be whole
// however long the summary is. The summary on standard output stays whole as well.
func TestPolicyGateReceiptIsWholeHoweverLongTheSummary(t *testing.T) {
	t.Parallel()
	const podMessage = 4096
	cases := map[string]policygate.Count{}
	var unknown, failures []string
	for i := range 500 {
		cases[fmt.Sprintf("requests/PROFILE_%03d", i)] = 14
		unknown = append(unknown, fmt.Sprintf("group:team-%03d@example.com", i))
		failures = append(failures, fmt.Sprintf("WIDGETS_APP: installation %d (acme): status 500", i))
	}
	for _, tc := range []struct {
		name   string
		code   int
		long   bool
		report policygate.Report
	}{
		{"every token revoked", 0, false, policygate.Report{Tokens: policygate.Tokens{Minted: 5, Revoked: 5}}},
		{"one revocation failed", 1, false, policygate.Report{Tokens: policygate.Tokens{Minted: 5, Revoked: 4, Failures: failures[:1]}}},
		{"a summary longer than the message", 1, true, policygate.Report{
			ProfileCases: cases, ExpectedCases: cases, Unknown: unknown, Differences: make([]policygate.Difference, 300),
			Controls: []policygate.ControlResult{{Name: "caught", Caught: true}, {Name: "missed"}},
			Tokens:   policygate.Tokens{Minted: 600, Revoked: 100, Failures: failures},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			termination := filepath.Join(dir, "termination")
			var out bytes.Buffer
			if err := writePolicyGateReport(&out, filepath.Join(dir, "report.json"), termination, true, tc.report); err != nil {
				t.Fatal(err)
			}
			summary, err := tc.report.Summary()
			if err != nil || out.String() != string(summary)+"\n" {
				t.Fatalf("standard output does not hold the whole summary (%v)", err)
			}
			if (out.Len() > podMessage) != tc.long {
				t.Fatalf("the summary is %d bytes, so this case does not test what it names", out.Len())
			}
			receipt, err := os.ReadFile(termination)
			if err != nil || len(receipt) > podMessage || string(receipt) != gateReceipt(t, out.Bytes()) {
				t.Fatalf("the receipt is %d bytes (%v) and is not the whole receipt of this run", len(receipt), err)
			}
			if !strings.Contains(string(receipt), fmt.Sprintf(`"exit_code":%d,`, tc.code)) {
				t.Errorf("receipt %s, want exit code %d", receipt, tc.code)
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
