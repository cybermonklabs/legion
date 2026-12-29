package main

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"golang.org/x/oauth2"
)

const gateFixtureAccount = "google:dispatch@fixture-project.iam.gserviceaccount.com"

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

// collected is the report before it is printed, with its real totals and principals.
func (f gateFixture) collected(t *testing.T, controls bool) policygate.Report {
	t.Helper()
	getenv := func(k string) string { return f.env[k] }
	cfg, err := config.LoadGateInputs(getenv)
	if err != nil {
		t.Fatal(err)
	}
	report, err := collectPolicyGate(t.Context(), cfg, controls, "", "", getenv, f.deps)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// evidence is what the gate reads of the database.
func (f gateFixture) evidence(t *testing.T) gateEvidence {
	t.Helper()
	cfg, err := config.LoadGateInputs(func(k string) string { return f.env[k] })
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := readGateEvidence(t.Context(), f.db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return evidence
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
	if err != nil || string(termination) != gateReceipt(t, []byte(line)) {
		t.Fatalf("termination log = %q, %v; want the receipt of %q", termination, err, line)
	}
	full, err := os.ReadFile(report)
	var receipt policygate.Report
	if err != nil || json.Unmarshal(full, &receipt) != nil || len(receipt.Controls) != 13 {
		t.Fatalf("report = %s, %v; want all thirteen controls", full, err)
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
	}
	for _, c := range f.collected(t, true).Controls {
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
	if !strings.Contains(summary.Unknown[0], "group:<lowercase email>") || strings.Contains(out, "Group:ENG@example.com") {
		t.Fatalf("the refusal does not give its reason, or prints the invalid owner: %v", summary.Unknown)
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
	f.directory(t, answerMembers) // the group that owns the refused App is an input of its own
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
				if in.AppIDs["WIDGETS_APP"] != "" || in.Unserved["WIDGETS_APP"] != tc.reason {
					t.Error("conversion did not receive the refusal in place of the App ID")
				}
				change, err := cedarconvert.Convert(in)
				if err == nil && (len(change.Put.Credentials) != 1 || change.Put.Credentials[0].Attributes.AppID != "" || len(change.Put.Profiles) != 0) {
					t.Errorf("incomplete value was not kept as a credential with no App ID or use profile: %+v", change.Put)
				}
				return change, err
			}
			for _, recorded := range []bool{false, true} {
				if recorded {
					f.record(t)
				}
				out := f.run(t, 3)
				if strings.Contains(out, malformed) {
					t.Fatal("gate exposed the malformed value")
				}
				report := fullReport(t, out)
				if want := "GitHub App WIDGETS_APP: " + tc.reason; !slices.Contains(report.Unknown, want) ||
					len(report.Unserved) != 0 || len(report.NotCompared) != 0 {
					t.Fatalf("recorded history %t: want %q only as unknown: %s", recorded, want, out)
				}
			}
		})
	}
}

// A database with no stored decision and no live grant is no unknown input, so a run that read
// everything passes on one. An input the comparison needs and could not read is unknown whatever the
// database holds, and the run names it and exits 3.
func TestPolicyGateTellsNoHistoryFromAnUnreadInput(t *testing.T) {
	t.Parallel()
	refuse := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *gateFixture)
		unread  string // what the report must name, "" where every input is read
	}{
		{"secret listing", func(*testing.T, *gateFixture) {}, ""},
		{"secret listing empty", func(t *testing.T, f *gateFixture) {
			f.secrets(t)
			f.owners(t, `{}`)
			// A binding of an App that is not listed would be a fault of its own.
			delete(f.env, "BROKER_GITHUB_APP_OPERATIONS")
			delete(f.env, "BROKER_GITHUB_APP_REPOSITORIES")
		}, "secret listing returned no credentials"},
		{"persons group", func(t *testing.T, f *gateFixture) { f.directory(t, answerMembers) }, ""},
		{"persons group refused", func(t *testing.T, f *gateFixture) { f.directory(t, refuse) }, "persons group people@example.com: no members read"},
		{"project facts", func(t *testing.T, f *gateFixture) { f.projectAccess(t) }, ""},
		{"project facts refused", func(t *testing.T, f *gateFixture) { f.projectAccess(t).SetDown(true) }, "project facts: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := policyGateFixture(t)
			tc.prepare(t, &f)
			want := 0
			if tc.unread != "" {
				want = 3
			}
			for _, recorded := range []bool{false, true} {
				if recorded {
					f.record(t)
				}
				report := fullReport(t, f.run(t, want))
				if history := f.evidence(t).decisions; (history != 0) != recorded {
					t.Fatalf("the run read stored decisions: %t; recorded history: %t", history != 0, recorded)
				}
				named := slices.ContainsFunc(report.Unknown, func(u string) bool { return tc.unread != "" && strings.HasPrefix(u, tc.unread) })
				if named != (tc.unread != "") || tc.unread == "" && len(report.Unknown) != 0 {
					t.Fatalf("recorded history %t: unknown %q, want one that begins %q, or none where that is empty", recorded, report.Unknown, tc.unread)
				}
			}
		})
	}
}

// The answers to the github_app field are written out here by hand, and each is held to a broker's own
// request route. They come from neither side of the comparison: a condition that the comparison and the
// conversion both missed would leave the two in agreement. The command must then agree on the real
// conversion, and must name the case once the conversion is changed for it alone, on a database with no
// history and on one with a recorded request.
func TestPolicyGateHoldsTheAppFieldToItsSpecifiedAnswers(t *testing.T) {
	t.Parallel()
	const ada = "ada@example.com"
	const github = `"github":{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"metadata":"read","pull_requests":"read"}}`
	const own, second = `{"name":"WIDGETS_APP",` + github, `{"name":"OTHER_APP",` + github + `}`
	const unservable = "WIDGETS_APP is no github-app profile the field may narrow"
	plain := []string{own + `}`, second}
	for _, tc := range []struct {
		name     string
		app      string // asked for; WIDGETS_APP, the one App the setting lists, if empty
		person   string // who asks; ada if empty
		owner    string // of WIDGETS_APP; ada if empty
		tags     map[string]string
		profiles []string
		refusal  string // what the broker's refusal says, "" where the field is served
		exit     int    // the command's, on the real conversion
	}{
		{name: "its owner", profiles: plain},
		{name: "not its owner", person: "eve@example.com", profiles: plain, refusal: "it does not own WIDGETS_APP"},
		{name: "a member of the group that owns it", owner: "group:reviewers@example.com", profiles: plain, refusal: "it does not own WIDGETS_APP"},
		{name: "the owner of an App not listed", app: "OTHER_APP", profiles: plain, refusal: "BROKER_GITHUB_APP_FIELD_SECRETS does not name OTHER_APP"},
		{name: "proxy tag alone", tags: map[string]string{policy.TagProxy: "github"}, profiles: plain},
		{name: "proxy-narrowed", tags: map[string]string{policy.TagProxyNarrowed: policy.ProxyNarrowedTrue},
			profiles: []string{own + `,"proxy":"github","allow":[{"method":"GET","pathPrefix":"/repos/acme/widgets"}]}`, second}, refusal: unservable},
		{name: "project-channels", tags: map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack}, profiles: plain, refusal: unservable},
		// The conversion gives such an App no permit for use by its name, so that access is a real difference.
		{name: "served by its own name", profiles: []string{`{"name":"WIDGETS_LOGIN","source":"WIDGETS_APP","loginAlias":true}`, second}, refusal: unservable, exit: 1},
		{name: "superseded", tags: map[string]string{policy.TagSupersededBy: "OTHER_APP"},
			profiles: []string{`{"name":"WIDGETS_READ","source":"WIDGETS_APP",` + github + `}`, `{"name":"WIDGETS_APP","source":"OTHER_APP",` + github + `}`}, refusal: "WIDGETS_APP is a profile of OTHER_APP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, person, owner := cmp.Or(tc.app, "WIDGETS_APP"), cmp.Or(tc.person, ada), cmp.Or(tc.owner, ada)
			widgets := policytest.TypeSecret("WIDGETS_APP", owner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
			maps.Copy(widgets.Tags, tc.tags)
			stored := []memory.Secret{widgets, policytest.TypeSecret("OTHER_APP", ada, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))}
			file := `{"generation":1,` + strings.TrimPrefix(policytest.KindsFile(tc.profiles...), "{")
			f := policyGateFixture(t)
			f.directory(t, answerMembers)
			f.secrets(t, stored...)
			f.owners(t, fmt.Sprintf(`{"WIDGETS_APP":%q,"OTHER_APP":%q}`, owner, ada))
			if err := os.WriteFile(f.env["BROKER_PROFILES_FILE"], []byte(file), 0o600); err != nil {
				t.Fatal(err)
			}
			delete(f.env, "BROKER_GITHUB_APP_OPERATIONS")
			delete(f.env, "BROKER_GITHUB_APP_REPOSITORIES")
			f.env["BROKER_GITHUB_APP_FIELD_SECRETS"] = "WIDGETS_APP"

			settings := map[string]string{
				"BROKER_DATABASE_URL": "postgres://unused", "BROKER_PUBLIC_URL": "http://127.0.0.1:0", "BROKER_SIGNIN": "off",
				"BROKER_SECRETS_STORE": memory.Name, "BROKER_SECRETS_PREFIX": policytest.Prefix, "BROKER_MEMORY_SECRETS_FILE": f.env["BROKER_MEMORY_SECRETS_FILE"],
				"BROKER_GITHUB_APP_FIELD_SECRETS": f.env["BROKER_GITHUB_APP_FIELD_SECRETS"],
			}
			cfg, err := config.Load(func(name string) string { return settings[name] })
			if err != nil {
				t.Fatal(err)
			}
			broker, _ := bootPolicy(t, cfg, memory.New(stored...), policytest.Profiles(t, file))
			reply, err := askGitHubAppField(t, broker, app, person, requests.GitHubAppNarrowing{Owner: "acme", Repositories: []string{"widgets"}})
			served := err == nil && reply.State == "granted"
			refused := tc.refusal != "" && errors.Is(err, requests.ErrGitHubAppFieldRefused) && strings.Contains(err.Error(), tc.refusal)
			if served != (tc.refusal == "") || served == refused {
				t.Fatalf("the broker answered with state %q and error %v; want the refusal %q, or the field served where that is empty", reply.State, err, tc.refusal)
			}

			before, after := policy.Automatic, policy.Deny
			change := func(rows []policyrev.PolicyRow) []policyrev.PolicyRow {
				return slices.DeleteFunc(rows, func(row policyrev.PolicyRow) bool { return strings.Contains(row.ID, "/app-field/") })
			}
			if tc.refusal != "" {
				before, after = policy.Deny, policy.Automatic
				change = func(rows []policyrev.PolicyRow) []policyrev.PolicyRow {
					return append(rows, policyrev.PolicyRow{ID: "changed/app-field", Effect: "permit", Credentials: []string{app},
						Text: `permit (principal in Person::"` + person + `", action == Action::"app-field", resource == Credential::"` + app + `") when { context.decision == "automatic" };`})
				}
			}
			changed := func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
				converted, err := cedarconvert.Convert(in)
				converted.Put.Policies = change(converted.Put.Policies)
				return converted, err
			}
			for _, recorded := range []bool{false, true} {
				if recorded {
					f.record(t)
				}
				f.deps.convert = nil
				report := fullReport(t, f.run(t, tc.exit))
				if len(report.Unknown) != 0 || slices.ContainsFunc(report.Differences, func(d policygate.Difference) bool {
					return d.Case.Credential != "WIDGETS_APP" || d.Case.Operation != string(policy.ActionUse)
				}) {
					t.Fatalf("recorded history %t: the real conversion gave unknown %q and differences %+v", recorded, report.Unknown, report.Differences)
				}
				f.deps.convert = changed
				report = fullReport(t, f.run(t, 1))
				if !slices.ContainsFunc(report.Differences, func(d policygate.Difference) bool {
					return d.Case.Operation == string(policy.ActionAppField) && d.Case.Credential == app && d.Case.Principal == "" && d.Before == before && d.After == after
				}) {
					t.Fatalf("recorded history %t: the changed conversion of %s for %s is not named: %+v", recorded, app, person, report.Differences)
				}
				// The report does not say who asked. It is the person as such, and not only a session of theirs.
				if found := f.collected(t, false).Differences; !slices.ContainsFunc(found, func(d policygate.Difference) bool {
					return d.Case.Operation == string(policy.ActionAppField) && d.Case.Credential == app && d.Case.Principal == "person:"+person && d.Before == before && d.After == after
				}) {
					t.Fatalf("recorded history %t: the changed conversion of %s does not differ for the person %s: %+v", recorded, app, person, found)
				}
			}
		})
	}
}

// A container log can lose, repeat or reorder lines, and neither the summary nor the exit code says so.
// A report printed as numbered lines is read back from the log whole or not at all, with no setting of
// the broker.
func TestPolicyGateNumberedReportIsReadBackFromItsLog(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	log := filepath.Join(t.TempDir(), "log")
	for _, args := range [][]string{
		{"--numbered", "--report", log}, {"--numbered", "--owners-only"},
		{"--read-log", log, "--controls"}, {"--read-log", ""},
	} {
		if out := f.run(t, 2, args...); out != "" {
			t.Errorf("%v printed %q", args, out)
		}
	}
	printed := f.run(t, 0, "--numbered")
	read := func(contents string, want int) string {
		t.Helper()
		if err := os.WriteFile(log, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		code := runPolicyGate(t.Context(), []string{"gate", "github-apps", "--read-log", log}, &out, &errs, func(k string) string {
			t.Errorf("reading a log read the setting %s", k)
			return ""
		}, gateDependencies{})
		if code != want {
			t.Fatalf("exit %d, want %d; stdout %s; stderr %s", code, want, &out, &errs)
		}
		return out.String()
	}
	summary, numbered, _ := strings.Cut(printed, "\n")
	var whole policygate.Report
	if err := json.Unmarshal([]byte(read("another line\n"+printed, 0)), &whole); err != nil {
		t.Fatal(err)
	}
	var line struct {
		Sources map[string]policygate.Count `json:"sources"`
	}
	if err := json.Unmarshal([]byte(summary), &line); err != nil {
		t.Fatal(err)
	}
	if len(whole.Sources) == 0 || !maps.Equal(whole.Sources, line.Sources) || whole.ExitCode() != 0 {
		t.Errorf("the report read back counts %v and exits %d; the summary is %s", whole.Sources, whole.ExitCode(), summary)
	}
	for name, lost := range map[string]string{"every line": summary + "\n", "the end of a line": summary + "\n" + numbered[:len(numbered)/2] + "\n"} {
		if out := read(lost, 3); out != "" {
			t.Errorf("a log that lost %s printed %q", name, out)
		}
	}
}

// fullReport is the report that follows the summary line on stdout.
func fullReport(t *testing.T, out string) policygate.Report {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(new(json.RawMessage)); err != nil {
		t.Fatal(err)
	}
	var report policygate.Report
	if err := dec.Decode(&report); err != nil {
		t.Fatal(err)
	}
	return report
}

// answerMembers is a directory in which every group holds one person.
func answerMembers(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, `{"members":[{"email":"ada@example.com","type":"USER","status":"ACTIVE","role":"MEMBER"}]}`)
}

// projectAccess gives the App a private project and the gate a stand-in for Dispatch to ask about it.
func (f gateFixture) projectAccess(t *testing.T) *projectaccesstest.Server {
	t.Helper()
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
	return dispatch
}

func TestGateNotComparedKeepsAppID(t *testing.T) {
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
		if len(in.Unserved) != 0 || in.AppIDs["WIDGETS_APP"] != "123456" || in.AppIDs["ANOTHER_APP"] != "123456" {
			t.Error("conversion must receive both validated App IDs and no unserved App")
		}
		// ANOTHER_APP has no binding in any case. Dropping its ID must fail conversion.
		withoutID := in
		withoutID.AppIDs = maps.Clone(in.AppIDs)
		delete(withoutID.AppIDs, "ANOTHER_APP")
		if _, err := cedarconvert.Convert(withoutID); err == nil || !strings.Contains(err.Error(), "ANOTHER_APP: missing validated GitHub App ID") {
			t.Errorf("conversion without the binding-refused App ID: %v", err)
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
			// A credential no gate could compare is unavailable evidence, not an expected refusal.
			out := f.run(t, 3)
			dec := json.NewDecoder(strings.NewReader(out))
			var summary struct {
				NotCompared int `json:"not_compared"`
			}
			var report struct {
				Sources     map[string]int `json:"sources"`
				NotCompared []refusal      `json:"not_compared"`
				Unknown     []string       `json:"unknown"`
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
			for _, refused := range want {
				if !slices.ContainsFunc(report.Unknown, func(u string) bool {
					return strings.Contains(u, refused.Credential) && strings.Contains(u, refused.Reason)
				}) {
					t.Errorf("Unknown names neither %s nor %q: %v", refused.Credential, refused.Reason, report.Unknown)
				}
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

// The judge is asked about whether the deployment has it on or not, so a changed cap shows before the day
// that somebody turns it on.
func TestPolicyGateComparesTheJudgeCapWithTheJudgeOnAndOff(t *testing.T) {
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
	for _, tc := range []struct {
		url, variant string
		enabled      int
	}{{"", "with a judge", 0}, {"https://model.example", "", 1}} {
		f.env["BROKER_JUDGE_MODEL_URL"] = tc.url
		var report policygate.Report
		if err := checkJudgeSummary(f.run(t, 1), tc.enabled).Decode(&report); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(report.Differences, func(d policygate.Difference) bool {
			return d.Case.Profile == "WIDGETS_APP" && d.Case.Variant == tc.variant &&
				d.Before == "lifetime bound 600s" && d.After == "judge by ada@example.com"
		}) {
			t.Fatalf("judge enabled %d: the changed cap produced no mismatch %q: %+v", tc.enabled, tc.variant, report.Differences)
		}
		// The report does not give the lifetime. It is the first one over the cap.
		asked := strings.TrimSpace(tc.variant + " 601s")
		if found := f.collected(t, false).Differences; !slices.ContainsFunc(found, func(d policygate.Difference) bool {
			return d.Case.Profile == "WIDGETS_APP" && d.Case.Variant == asked &&
				d.Before == "lifetime bound 600s" && d.After == "judge by ada@example.com for 601s"
		}) {
			t.Fatalf("judge enabled %d: the changed cap does not differ at %q: %+v", tc.enabled, asked, found)
		}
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

// TestPolicyGateReportsADifferenceBesideAnUnknownInput: a difference decides the exit code, also when an input
// is unknown, and each output of the command still says both.
func TestPolicyGateReportsADifferenceBesideAnUnknownInput(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	f.deps.convert = func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
		in.Legacy.Repositories = map[string][]string{gateFixtureAccount: {"acme/*"}}
		return cedarconvert.Convert(in)
	}
	f.directory(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"members":[]}`) })
	const unread = "persons group people@example.com: no members read"
	for _, mode := range []string{"--report", "standard output", "--numbered"} {
		// Each run has a directory of its own, so that a file which it does not write is missing.
		dir := t.TempDir()
		f.deps.termination = filepath.Join(dir, "termination")
		file := filepath.Join(dir, "report.json")
		var args []string
		switch mode {
		case "--report":
			args = []string{mode, file}
		case "--numbered":
			args = []string{mode}
		}
		summary, full, _ := strings.Cut(f.run(t, 1, args...), "\n")
		var line struct {
			Differences int      `json:"differences"`
			Unknown     []string `json:"unknown"`
			ExitCode    int      `json:"exit_code"`
		}
		if err := json.Unmarshal([]byte(summary), &line); err != nil || line.Differences != 1 || !slices.Contains(line.Unknown, unread) || line.ExitCode != 1 {
			t.Errorf("%s: the summary does not say both and exit 1: %v, %s", mode, err, summary)
		}
		text, err := []byte(full), error(nil)
		switch mode {
		case "--report":
			text, err = os.ReadFile(file)
		case "--numbered":
			text, err = policygate.ReadReportLines(strings.NewReader(full))
		}
		var report policygate.Report
		if err = errors.Join(err, json.Unmarshal(text, &report)); err != nil || len(report.Differences) == 0 || !slices.Contains(report.Unknown, unread) || report.ExitCode() != 1 {
			t.Errorf("%s: the full report does not say both and exit 1: %v, %s", mode, err, text)
		}
		// The receipt has every number of the summary, which says both.
		if termination, err := os.ReadFile(f.deps.termination); err != nil || string(termination) != gateReceipt(t, []byte(summary)) {
			t.Errorf("%s: the termination log is %q, %v; want the receipt of %s", mode, termination, err, summary)
		}
	}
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
	if people.Load() == 0 || reviewers.Load() == 0 || f.collected(t, false).Sources["persons"] != 1 || !strings.Contains(line, `"groups":2`) {
		t.Fatalf("read persons group %d times and converted group %d times: %s", people.Load(), reviewers.Load(), line)
	}
}

// TestPolicyGateGroupRequesterWithoutADirectory: a deployment with no directory cannot say whom a
// requesters group holds. Both sides refuse for that, which is an unknown and never a difference.
func TestPolicyGateGroupRequesterWithoutADirectory(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	secret := policytest.TypeSecret("WIDGETS_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	secret.Tags[policy.TagRequesters] = "group:reviewers@example.com"
	secret.Tags[policy.TagMaxGrant] = "1h"
	f.secrets(t, secret)
	f.record(t)
	if line := f.run(t, 3); !strings.Contains(line, `"differences":0`) || !strings.Contains(line, `"group:reviewers@example.com"`) {
		t.Fatalf("want the unread group named and no difference: %s", line)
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
	f.run(t, 0)
	if got := f.collected(t, false).Sources; got["persons"] != 1 || got["named_services"] != 1 {
		t.Fatalf("recorded person or service not counted: %v", got)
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
	f.run(t, 0)
	if services := f.collected(t, false).Sources["named_services"]; services != 2 {
		t.Fatalf("the census holds %d services, want the recorded one and the one of the settings", services)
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
	dispatch := f.projectAccess(t)
	f.run(t, 0)
	if outsiders := f.collected(t, false).Sources["outsiders"]; outsiders < 10 || dispatch.Calls() == 0 {
		t.Fatalf("project variants or live Dispatch reads absent: %d outsiders, calls %d", outsiders, dispatch.Calls())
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

// TestPolicyGateComparesTheOwnerOfAPrivateProjectWithoutARecord: no recorded session names the App's private
// project, and its owner is still compared as one who is in it. So nothing printed changes once one session of the
// owner that names it is recorded, or three sessions of three persons, with the conversion as it is and with the
// owner's automatic permit lost.
// Dispatch is asked about persons by their login, and never by the holder of a session that the gate makes up.
func TestPolicyGateComparesTheOwnerOfAPrivateProjectWithoutARecord(t *testing.T) {
	t.Parallel()
	const owner = "ada@example.com"
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("the automatic permit lost: %t", lost), func(t *testing.T) {
			t.Parallel()
			f := policyGateFixture(t)
			dispatch := f.projectAccess(t)
			dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: owner})
			secret := policytest.TypeSecret("WIDGETS_APP", owner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
			secret.Tags[policy.TagProject], secret.Tags[policy.TagRequesters] = "PRIV", owner
			f.secrets(t, secret)
			target, err := url.Parse(dispatch.URL)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var asked []string
			forward := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.URL.Path+" "+strings.Join(r.URL.Query()["person"], " "))
				mu.Unlock()
				forward.ServeHTTP(w, r)
			}))
			t.Cleanup(front.Close)
			f.env["BROKER_PROJECT_ACCESS_URL"] = front.URL
			exit := 0
			if lost {
				exit = 1
				f.deps.convert = func(in cedarconvert.Inputs) (policyrev.PolicyChange, error) {
					change, err := cedarconvert.Convert(in)
					if err != nil {
						return change, err
					}
					before := len(change.Put.Policies)
					change.Put.Policies = slices.DeleteFunc(change.Put.Policies, func(p policyrev.PolicyRow) bool { return p.ID == "converted/WIDGETS_APP/use/WIDGETS_APP/1" })
					if len(change.Put.Policies) != before-1 {
						return change, errors.New("the conversion wrote no automatic permit of the App")
					}
					return change, nil
				}
			}
			printed := func(sessions policygate.Count) (report policygate.Report, text string) {
				t.Helper()
				file := filepath.Join(t.TempDir(), "report.json")
				f.run(t, exit, "--controls", "--report", file)
				data, err := os.ReadFile(file)
				if err = errors.Join(err, json.Unmarshal(data, &report)); err != nil {
					t.Fatal(err)
				}
				report.Duration = 0
				if data, err = json.Marshal(report); err != nil {
					t.Fatal(err)
				}
				if n := f.collected(t, false).Sources["recorded callers"]; n < sessions || sessions == 0 && n != 0 {
					t.Fatalf("%d recorded callers were compared for %d recorded sessions", n, sessions)
				}
				return report, string(data)
			}

			report, without := printed(0)
			automatic := slices.ContainsFunc(report.Differences, func(d policygate.Difference) bool {
				return d.Gate == "decisions" && strings.HasPrefix(d.Before, policy.Automatic)
			})
			if len(report.Unknown) != 0 || report.ProfileCases["requests/WIDGETS_APP"] == 0 || automatic != lost {
				t.Fatalf("the owner is not compared in the App's project: %s", without)
			}
			own := slices.ContainsFunc(report.Controls, func(c policygate.ControlResult) bool { return c.Name == "change-requester" && c.Caught && !c.Fixture })
			if !lost && !own {
				t.Errorf("the App's own owner did not show the changed requester: %+v", report.Controls)
			}

			f.recordEnrollment(t)
			if _, err := f.db.Pool.Exec(t.Context(), `update enrollments set operator = $1, projects = '{PRIV}'`, owner); err != nil {
				t.Fatal(err)
			}
			if _, one := printed(1); one != without {
				t.Errorf("a recorded session of the owner changes what is printed:\n%s\nwithout it:\n%s", one, without)
			}
			if _, err := f.db.Pool.Exec(t.Context(), `with more as (
					insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at, projects)
					select gen_random_uuid(), e.kind, person, person, person, e.launcher_credential_id, e.lease_expires_at, e.projects
					from enrollments e, unnest($1::text[]) person returning id
				), asked as (
					insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds)
					select gen_random_uuid(), id, 'fixture', 'granted', 'fixture', 60 from more returning id
				) insert into request_secrets (request_id, name, decision, source) select id, 'WIDGETS_APP', 'automatic', 'fixture' from asked`,
				[]string{"bruno@example.com", "cleo@example.com"}); err != nil {
				t.Fatal(err)
			}
			if _, three := printed(3); three != without {
				t.Errorf("three recorded sessions change what is printed:\n%s\nwithout them:\n%s", three, without)
			}

			mu.Lock()
			defer mu.Unlock()
			if !slices.ContainsFunc(asked, func(q string) bool { return strings.HasSuffix(q, " "+owner) }) ||
				slices.ContainsFunc(asked, func(q string) bool { return strings.Contains(q, "policy-gate:session") }) {
				t.Errorf("Dispatch was asked %q; want the owner's login, and no made-up holder", asked)
			}
		})
	}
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
		AppIDs: map[string]string{name: "123456"}, Owners: map[string]string{name: "ada@example.com"},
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
