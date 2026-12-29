package approval_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// If this test fails because it is brittle, delete it.
func TestTheApprovalPagePrintsTheProfilesScope(t *testing.T) {
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(policytest.TypeSecret("ADA_APP", ada, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.KindsFile(
		`{"name": "GITHUB_WRITE", "source": "ADA_APP", "github": {"accounts": ["acme", "ada"], "repositories": ["acme/site", "ada/lean", "ada/proofs"], "permissions": {"pull_requests": "write", "contents": "write", "metadata": "read"}}, "proxy": "github"}`,
	))
	enrollmentID, key := r.benSession(t, "ben-box")
	compact, err := record.Sign(key, r.url, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: "GITHUB_WRITE", Actions: []string{"inject"}, Locations: []string{"https://github.com/ada/proofs"}},
	}, "push the proof", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	status, out := r.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact})
	created := decode[struct {
		State    string  `json:"state"`
		RecordID *string `json:"record_id"`
	}](t, out)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("POST /v1/requests for GITHUB_WRITE --target ada/proofs = %d %s, want it pending with a record", status, out)
	}

	b := r.browser(t)
	b.SignIn(t, *created.RecordID, person(ada))
	block := pageText(t, recordBlock(t, b.Page(t, *created.RecordID).Body, *created.RecordID))
	for _, row := range []struct{ field, want string }{
		{"source", "Source ADA_APP"},
		{"permissions", "Permissions contents: write, metadata: read, pull_requests: write"},
		{"accounts", "GitHub accounts acme, ada"},
		{"repositories", "Repositories acme/site, ada/lean, ada/proofs"},
		{"target", "Target ada/proofs"},
		{"proxy hosts", "Proxy hosts api.github.com, github.com, uploads.github.com"},
	} {
		t.Run(row.field, func(t *testing.T) {
			if !strings.Contains(block, row.want) {
				t.Fatalf("the record's block does not print the profile's %s, %q:\n%s", row.field, row.want, block)
			}
		})
	}
}

func TestTheApprovalPagePrintsWhatAnAppProfileGrants(t *testing.T) {
	const grants = "Grants the App's own JSON Web Token: GET and HEAD under /app on the GitHub API host, for every installation of the App"
	scoped := []string{"GitHub accounts acme", "Repositories every repository the App's installations on these accounts reach", "Permissions metadata: read", "Target none: the whole profile above"}
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(policytest.TypeSecret("ADA_APP", ada, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	for _, c := range []struct {
		name, value  string
		want, absent []string
	}{
		{"app", "app", []string{grants}, scoped},
		{"the control: token", "token", scoped, []string{grants}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.KindsFile(
				`{"name": "GITHUB_VALUE", "source": "ADA_APP", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "`+c.value+`"}, "proxy": "github"}`,
			))
			enrollmentID, key := r.benSession(t, "ben-box-"+c.value)
			p := r.request(t, enrollmentID, key, "read the App", nil, "", "GITHUB_VALUE")
			b := r.browser(t)
			b.SignIn(t, p.recordID, person(ada))
			block := pageText(t, recordBlock(t, b.Page(t, p.recordID).Body, p.recordID))
			for _, want := range c.want {
				if !strings.Contains(block, want) {
					t.Errorf("the record's block of a %s profile does not print %q:\n%s", c.value, want, block)
				}
			}
			for _, absent := range c.absent {
				if strings.Contains(block, absent) {
					t.Errorf("the record's block of a %s profile prints %q:\n%s", c.value, absent, block)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheApprovalPagePrintsAGoogleProfilesScopes(t *testing.T) {
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	source := policytest.TypeSecret("GCP_FLEET", ben, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	source.Tags[policy.TagScopes] = "bigquery cloud-platform devstorage.read_only"
	local.Put(source)
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.ProfilesFile(
		`{"name": "GCP_FLEET_READ", "source": "GCP_FLEET", "google": {"scopes": ["devstorage.read_only", "bigquery"]}}`,
	))
	enrollmentID, key := r.benSession(t, "ben-box")
	hour := 3600
	compact, err := record.Sign(key, r.url, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: "GCP_FLEET_READ", Actions: []string{"inject"}},
	}, "read the fleet's tables", "", &hour, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	status, out := r.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact})
	created := decode[struct {
		State    string  `json:"state"`
		RecordID *string `json:"record_id"`
	}](t, out)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("POST /v1/requests for GCP_FLEET_READ = %d %s, want it pending with a record", status, out)
	}

	b := r.browser(t)
	b.SignIn(t, *created.RecordID, person(ben))
	block := pageText(t, recordBlock(t, b.Page(t, *created.RecordID).Body, *created.RecordID))
	for _, row := range []struct{ field, want string }{
		{"source", "Source GCP_FLEET"},
		{"google scopes", "Google scopes bigquery, devstorage.read_only"},
	} {
		t.Run(row.field, func(t *testing.T) {
			if !strings.Contains(block, row.want) {
				t.Fatalf("the record's block does not print the profile's %s, %q:\n%s", row.field, row.want, block)
			}
		})
	}
	if strings.Contains(block, "Proxy hosts") {
		t.Errorf("the block of a profile behind no kind prints proxy hosts:\n%s", block)
	}
}

func TestTheApprovalPagePrintsTheHostsANarrowedProfileReaches(t *testing.T) {
	const rows = `{"method": "GET", "pathPrefix": "/enterprises/acme/audit-log/stream-key", "host": "api.github.com"}, ` +
		`{"method": "PUT", "pathPrefix": "/enterprises/acme/actions/cache/storage-limit", "host": "api.github.com"}`
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(policytest.Narrowed(policytest.Proxied(policytest.Secret("ENTERPRISE_ADMIN", ada, policy.TierHuman, "enterprise-v1"), "github")))
	for i, c := range []struct {
		name, allow, want string
	}{
		{"every row on api.github.com", rows, "Proxy hosts api.github.com"},
		{"the control: one row on no host", rows + `, {"method": "GET", "pathPrefix": "/enterprises/acme/settings"}`, "Proxy hosts api.github.com, github.com, uploads.github.com"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, policytest.KindsFile(`{"name": "ENTERPRISE_ADMIN", "allow": [`+c.allow+`]}`))
			enrollmentID, key := r.benSession(t, "ben-box-"+strconv.Itoa(i))
			p := r.request(t, enrollmentID, key, "raise the cache limit", nil, "", "ENTERPRISE_ADMIN")
			b := r.browser(t)
			b.SignIn(t, p.recordID, person(ada))
			block := pageText(t, recordBlock(t, b.Page(t, p.recordID).Body, p.recordID))
			if !strings.Contains(block, c.want) {
				t.Fatalf("the record's block does not print %q:\n%s", c.want, block)
			}
			if c.want == "Proxy hosts api.github.com" && (strings.Contains(block, "uploads.github.com") || strings.Contains(block, "api.github.com, ")) {
				t.Errorf("the block of a profile narrowed to api.github.com prints another host of its kind:\n%s", block)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnApprovalIsBoundToTheProfileItsPagePrinted(t *testing.T) {
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(policytest.TypeSecret("ADA_APP", ada, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	read := policytest.ProfilesFile(`{"name": "GITHUB_WRITE", "source": "ADA_APP", "github": {"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read"}}}`)
	write := policytest.ProfilesFile(`{"name": "GITHUB_WRITE", "source": "ADA_APP", "github": {"accounts": ["ada"], "permissions": {"contents": "write", "metadata": "read"}}}`)
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, read)
	enrollmentID, key := r.benSession(t, "ben-box")
	p := r.request(t, enrollmentID, key, "read the proofs", nil, "", "GITHUB_WRITE")

	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatalf("the page for %s offers no decision", p.recordID)
	}
	printed := p.recordID + "=" + shownScope(t, r.machine, p.recordID)
	if got := form["scope_digest"]; len(got) != 1 || got[0] != printed {
		t.Fatalf("the decision form carries scope digests %q; want [%q]", got, printed)
	}

	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, write)
	if res := b.FromPage(t, "/approve", decision(form, "approve")); res.Status != http.StatusSeeOther || !strings.Contains(res.Header.Get("Location"), p.recordID+":SCOPE_CHANGED") {
		t.Fatalf("an approval before the profile changed = %d to %q; want 303 SCOPE_CHANGED", res.Status, res.Header.Get("Location"))
	}
	r.requirePending(t, p.recordID)

	b.Decide(t, p.recordID, true)
	if grants := r.grants(t, p.recordID); grants != 1 {
		t.Fatalf("the approval from the page opened again made %d grants; want one", grants)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnApprovalWhoseTargetARollTookOutIsARefusal(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	r := newRig(t)
	local := r.machine.Secrets.(*memory.Store)
	local.Put(policytest.TypeSecret("ADA_APP", ada, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	const block = `"permissions": {"contents": "read", "metadata": "read"}`
	before := policytest.ProfilesFile(`{"name": "GITHUB_READ", "source": "ADA_APP", "github": {"accounts": ["ada"], "repositories": ["ada/lean", "ada/proofs"], ` + block + `}}`)
	after := policytest.ProfilesFile(`{"name": "GITHUB_READ", "source": "ADA_APP", "github": {"accounts": ["ada"], "repositories": ["ada/lean"], ` + block + `}}`)
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, before)
	enrollmentID, key := r.benSession(t, "ben-box")
	compact, err := record.Sign(key, r.url, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: "GITHUB_READ", Actions: []string{"inject"}, Locations: []string{"https://github.com/ada/proofs"}},
	}, "read the proofs", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	status, out := r.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact})
	created := decode[struct {
		State    string  `json:"state"`
		RecordID *string `json:"record_id"`
	}](t, out)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("POST /v1/requests for GITHUB_READ --target ada/proofs = %d %s, want it pending with a record", status, out)
	}
	recordID := *created.RecordID

	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, after)
	b := r.browser(t)
	b.SignIn(t, recordID, person(ada))
	form := decisionForm(t, b.Page(t, recordID).Body, recordID)
	if form == nil {
		t.Fatalf("the page for %s offers no decision", recordID)
	}
	res := b.FromPage(t, "/approve", decision(form, "approve"))
	if res.Status != http.StatusSeeOther {
		t.Fatalf("the approval of a target the rolled profile does not hold = %d, want 303 back to the record:\n%s", res.Status, res.Body)
	}
	r.requirePending(t, recordID)
	to := res.Header.Get("Location")
	if want := "&refused=" + recordID + ":policy"; !strings.Contains(to, want) {
		t.Errorf("the refused approval redirects to %q; want it to carry %q", to, want)
	}
	if landed := pageText(t, b.Get(t, to).Body); !strings.Contains(landed, "GITHUB_READ: still pending; it was not decided: the current policy no longer lets you approve it.") {
		t.Errorf("the page the refused approval lands on does not name the policy:\n%s", landed)
	}

	requireNoErrorLine(t, "the refused approval", capture.Records())
	var outcomes []any
	for _, logged := range capture.Records() {
		if fields := logFields(logged); logged.Message == "approval page decision" && fields["record"] == recordID {
			outcomes = append(outcomes, fields["outcome"])
		}
	}
	if len(outcomes) != 1 {
		t.Fatalf("the approval logged the outcomes %v; want one", outcomes)
	}
	outcome, _ := outcomes[0].(string)
	if !strings.HasPrefix(outcome, "refused: ") || !strings.Contains(outcome, "ada/proofs") {
		t.Fatalf("the approval's outcome = %q; want it refused, naming the target ada/proofs", outcome)
	}
}

// If this test fails because it is brittle, delete it.
func TestARestrictedMembersApprovalOfAProfileIsRefusedBeforeAnyProfileCheck(t *testing.T) {
	access := &projectaccesstest.Swappable{}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{}, nil)
	access.Serve(dispatch)
	r := newRig(t, func(s *rigSetup) { s.projects = access })
	local := r.machine.Secrets.(*memory.Store)
	local.Put(policytest.TypeSecret("ADA_APP", ada, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	read := policytest.ProfilesFile(`{"name": "GITHUB_READ", "source": "ADA_APP", "github": {"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read"}}}`)
	write := policytest.ProfilesFile(`{"name": "GITHUB_READ", "source": "ADA_APP", "github": {"accounts": ["ada"], "permissions": {"contents": "write", "metadata": "read"}}}`)
	r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, read)
	enrollmentID, key := r.benSession(t, "ben-box")
	p := r.request(t, enrollmentID, key, "read the proofs", nil, "", "GITHUB_READ")

	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	form := decisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatalf("%s's page for %s offers no decision while Dispatch holds no row for her", ada, p.recordID)
	}
	dispatch.SetMemberKind(ada, projectaccess.MemberRestricted)
	access.Serve(dispatch)

	for _, profile := range []struct{ name, file string }{
		{"as the page printed it", read},
		{"after a roll changed it", write},
	} {
		r.machine.Policy = policytest.Roll(t, r.machine.Policy, local, r.st, profile.file)
		res := b.FromPage(t, "/approve", decision(form, "approve"))
		to := res.Header.Get("Location")
		if want := "&refused=" + p.recordID + ":restricted"; res.Status != http.StatusSeeOther || !strings.Contains(to, want) {
			t.Fatalf("%s's approval as a restricted member, the profile %s = %d to %q; want 303 carrying %q:\n%s", ada, profile.name, res.Status, to, want, pageText(t, res.Body))
		}
		r.requirePending(t, p.recordID)
		landed := b.Get(t, to)
		if text := pageText(t, landed.Body); landed.Status != http.StatusForbidden || !strings.Contains(text, restrictedNote) || strings.Contains(text, "GITHUB_READ") {
			t.Fatalf("the page her approval lands on, the profile %s = %d; want 403 saying %q, and nothing of the request:\n%s", profile.name, landed.Status, restrictedNote, text)
		}
	}

	dispatch.SetMemberKind(ada, projectaccess.MemberNone)
	access.Serve(dispatch)
	if res := b.FromPage(t, "/approve", decision(form, "approve")); res.Status != http.StatusSeeOther || !strings.Contains(res.Header.Get("Location"), p.recordID+":SCOPE_CHANGED") {
		t.Fatalf("her approval before the roll = %d to %q; want 303 SCOPE_CHANGED", res.Status, res.Header.Get("Location"))
	}
	r.requirePending(t, p.recordID)
	b.Decide(t, p.recordID, true)
	if grants := r.grants(t, p.recordID); grants != 1 {
		t.Fatalf("her approval from the page opened again made %d grants; want one", grants)
	}
}
