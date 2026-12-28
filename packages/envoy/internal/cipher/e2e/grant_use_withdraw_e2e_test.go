package e2e

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/policywrite"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The ledger is a GitHub App credential whose requesters tag names its owner alone, so the
// conversion writes no permit that admits anyone else. The owner changes the access of ledgerRead.
// Two more profiles hold one limit each, since a request that both limits refuse shows only the
// first: a token of ledgerAnyRepository reaches every repository of the account, and one of
// ledgerOneRepository reaches acme/widgets alone.
const (
	policyAdministrator = "cleo@example.com"

	ledgerApp           = "LEDGER_APP"
	ledgerRead          = "LEDGER_READ"
	ledgerAnyRepository = "LEDGER_READ_ANY_REPOSITORY"
	ledgerOneRepository = "LEDGER_READ_ONE_REPOSITORY"

	idMemberReadsWidgets = "ledger/member-reads-widgets"

	targetIsWidgets = `context.target has repository && context.target.repository == GitHubRepository::"` + widgets + `"`
)

func ledgerEntry(name, repositories string) string {
	return `{"name": "` + name + `", "source": "` + ledgerApp + `", "github": {"value": "installations", "accounts": ["` + standAccount + `"], ` +
		repositories + `"permissions": {"contents": "read", "metadata": "read"}}}`
}

// permitUse admits person to a grant of profile, and to each GitHub request under it that target
// allows; an empty target allows them all.
func permitUse(id, person, profile, target string) policyfile.Policy {
	condition := `context.decision == "automatic"`
	if target != "" {
		condition += ` && (!(context.target has method) || (` + target + `))`
	}
	return policyfile.Policy{ID: id, Text: `permit (principal in Person::"` + person + `", action == Action::"use", resource == Profile::"` +
		profile + `") when { ` + condition + ` };`}
}

// changeReport is what this scenario reads of a change's dry-run report.
type changeReport struct {
	Items   []policyrev.RowKey `json:"items"`
	Entries []struct {
		Case      string `json:"case"`
		Principal string `json:"principal"`
		Name      string `json:"name"`
		Detail    string `json:"detail"`
		Before    string `json:"before"`
		After     string `json:"after"`
	} `json:"entries"`
	Scopes []struct {
		Profile    string         `json:"profile"`
		Credential string         `json:"credential"`
		Wider      []string       `json:"wider"`
		Before     *reportedScope `json:"before"`
		After      *reportedScope `json:"after"`
	} `json:"profile_scopes"`
}

// reportedScope is one side of a written profile, as its limits take effect. No repositories is every
// repository of the installation.
type reportedScope struct {
	Repositories []string `json:"repositories"`
}

// changePage is person's own browser, signed in at the page of the change id, and what it shows them.
func (r *policyRig) changePage(t *testing.T, person string, id uuid.UUID) (browser *ciphertest.Browser, path string, page ciphertest.Response) {
	t.Helper()
	browser = ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
	path = "/policy/changes/" + id.String()
	signInToPolicyPage(t, browser, path, person)
	return browser, path, browser.Get(t, path)
}

// pageForm is the form a policy page holds. Its token is made for one session, one action and, on a
// change's page, the hash of the report shown there.
func pageForm(t *testing.T, page ciphertest.Response) url.Values {
	t.Helper()
	return url.Values{"token": {policyFormValue(t, page.Body, "token")}, "expires": {policyFormValue(t, page.Body, "expires")}}
}

// heldGrant is a released grant of one profile, as a session's command holds it.
type heldGrant struct{ id, password, placeholder string }

// repositoryRead is one read through the proxy: its answer and what reached GitHub's hosts.
type repositoryRead struct {
	status  int
	body    []byte
	reached []proxyrulestest.GitHubCall
}

func (r *policyRig) hold(t *testing.T, s session, profile string) heldGrant {
	t.Helper()
	id, password, held, _ := r.under(t, s, profile)
	return heldGrant{id: id, password: password, placeholder: held}
}

func (r *policyRig) read(t *testing.T, g heldGrant, path string) repositoryRead {
	t.Helper()
	sent := len(r.Stand.Calls())
	status, body := r.through(t, g.password, g.placeholder, proxyCall{path: path})
	return repositoryRead{status: status, body: body, reached: r.requestsSince(t, sent)}
}

// tokenRequest is one request to GitHub for an installation token: the route, which names the
// installation, and the reach the body asks for. It holds no token.
type tokenRequest struct{ path, repositories, permissions string }

const everyRepository = "every repository"

// ledgerToken is the one request a token of a ledger profile is asked for by.
func ledgerToken(repositories string) tokenRequest {
	return tokenRequest{path: "/app/installations/7/access_tokens", repositories: repositories, permissions: "contents:read metadata:read"}
}

// requireTokenRequests requires that the requests for a token since the mark are exactly want, in
// order: one more than an operation needs fails, as does one of another installation or reach.
func (r *policyRig) requireTokenRequests(t *testing.T, what string, since standMark, want ...tokenRequest) {
	t.Helper()
	var made []tokenRequest
	for _, asked := range r.mint.Requests()[since.mint:] {
		if asked.Method != http.MethodPost || !strings.HasSuffix(asked.Path, "/access_tokens") {
			continue
		}
		scope := decode[struct {
			Repositories []string          `json:"repositories"`
			Permissions  map[string]string `json:"permissions"`
		}](t, []byte(asked.Body))
		request := tokenRequest{path: asked.Path, repositories: everyRepository}
		if len(scope.Repositories) != 0 {
			request.repositories = strings.Join(slices.Sorted(slices.Values(scope.Repositories)), " ")
		}
		var permissions []string
		for _, name := range slices.Sorted(maps.Keys(scope.Permissions)) {
			permissions = append(permissions, name+":"+scope.Permissions[name])
		}
		request.permissions = strings.Join(permissions, " ")
		made = append(made, request)
	}
	if !slices.Equal(made, want) {
		t.Fatalf("%s asked GitHub for the tokens %+v; want exactly %+v", what, made, want)
	}
}

// requireRead requires that GitHub answered the read, under a token the broker minted for the
// account's installation.
func (a repositoryRead) requireRead(t *testing.T, what, path string) {
	t.Helper()
	if a.status != http.StatusOK || len(a.reached) != 1 || a.reached[0].Path != path || !a.reached[0].Minted || a.reached[0].Installation != 7 {
		t.Fatalf("%s = %d %s and reached GitHub as %+v; want 200 from one call of %s under a token of installation 7", what, a.status, a.body, a.reached, path)
	}
}

// requireRefusedByPolicy requires that no permit of revision allowed the read and that nothing of it
// reached GitHub.
func (a repositoryRead) requireRefusedByPolicy(t *testing.T, what, repository string, revision int64) {
	t.Helper()
	refused := requireRefused(t, what, a.status, a.body, "none")
	if refused.Revision != revision || !slices.Equal(refused.Repositories, []string{repository}) || len(refused.Policies) != 0 {
		t.Fatalf("%s was refused as %+v; want no permit for %s at revision %d", what, refused, repository, revision)
	}
	if len(a.reached) != 0 {
		t.Fatalf("%s was refused and reached GitHub as %+v", what, a.reached)
	}
}

// appliedItem is the audit's row of one item a change wrote.
type appliedItem struct{ Actor, Revision, Item, Key, Op, Via string }

func (r *policyRig) appliedItems(t *testing.T, change uuid.UUID) []appliedItem {
	t.Helper()
	rows, err := r.Store.Pool.Query(testwait.Context(t), `select actor, detail->>'policy_revision', detail->>'item', detail->>'key', detail->>'op', detail->>'via'
		from audit where kind = 'policy.item.changed' and detail->>'change_id' = $1 order by id`, change.String())
	if err != nil {
		t.Fatalf("read the audit of %s: %v", change, err)
	}
	defer rows.Close()
	var items []appliedItem
	for rows.Next() {
		var item appliedItem
		if err := rows.Scan(&item.Actor, &item.Revision, &item.Item, &item.Key, &item.Op, &item.Via); err != nil {
			t.Fatalf("scan the audit of %s: %v", change, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the audit of %s: %v", change, err)
	}
	return items
}

// TestAnOwnerGrantsUsesAndWithdrawsAccess follows one owner's decision through one broker, from the
// proposal to the token GitHub is asked for and back. The owner proposes as `agent-secrets policy
// propose` does and confirms on Cipher's page, and a different person's session reads through the
// real proxy.
//
// Three source mutants name this test. Under e2e-refusal-names-no-code the refusal after the withdrawal
// carries no Cipher-Proxy-Code. Under e2e-withdrawal-not-rechecked neither the call's admission
// nor its request's decision reads the committed head, and the read after the withdrawal succeeds. Under
// e2e-stores-wider-than-report the stored change drops the repository limit its report showed, and
// the token minted for the read reaches every repository.
func TestAnOwnerGrantsUsesAndWithdrawsAccess(t *testing.T) {
	t.Parallel()
	ledger := policytest.Proxied(policytest.TypeSecret(ledgerApp, policyOwner, policy.TierAgent, policy.TypeGitHubApp,
		policytest.TypeValue(policy.TypeGitHubApp)), "github")
	ledger.Tags[policy.TagGitHubOwners], ledger.Tags[policy.TagRequesters] = standAccount, policyOwner
	r := newPolicyRig(t, policyRigOptions{
		convertLater: true, secrets: []memory.Secret{ledger}, owners: map[string]string{ledgerApp: policyOwner},
		profiles: []string{
			profilePEntry, profileP2Entry, profileP3Entry, profileQEntry,
			ledgerEntry(ledgerRead, ""), ledgerEntry(ledgerAnyRepository, ""),
			ledgerEntry(ledgerOneRepository, `"repositories": ["`+widgets+`"], `),
		},
	})

	// Before the conversion: a grant of a profile no change here touches, and what it is answered.
	const unrelated = profileP2
	kept := r.hold(t, r.enrol(t, policyOwner), unrelated)
	answers := map[string]string{}
	for _, path := range []string{readWidgets, readGadgets} {
		answer := r.read(t, kept, path)
		answer.requireRead(t, "a read under "+unrelated+" before the conversion", path)
		answers[path] = string(answer.body)
	}

	r.convert(t)
	member := r.enrol(t, policyMember)
	if asked := r.ask(t, member, ledgerRead); asked.State != "denied" || !strings.Contains(asked.Detail, policy.ReasonNoPolicyPermits) {
		t.Fatalf("%s, whom no permit of %s names, is answered %+v; want it denied with no policy permitting it", policyMember, ledgerRead, asked)
	}

	// The owner gives an administrator the right to propose, and the member the two profiles that
	// hold one limit each.
	r.addPolicies(t,
		policyfile.Policy{ID: "ledger/administrator", Text: `permit (principal in Person::"` + policyAdministrator +
			`", action == Action::"administer", resource == Credential::"` + ledgerApp + `") when { context.decision == "automatic" };`},
		permitUse("ledger/member-any-repository", policyMember, ledgerAnyRepository, targetIsWidgets),
		permitUse("ledger/member-one-repository", policyMember, ledgerOneRepository, ""))

	// The proposal, written as an owner writes one: the exported profile with one limit added, and
	// the permit.
	owner := r.machineOf(t, policyOwner)
	status, body := owner.call(t, http.MethodGet, "/v1/policy", nil)
	if status != http.StatusOK {
		t.Fatalf("the owner's export of the policy = %d %s", status, body)
	}
	exported, err := policyfile.Decode(strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("the owner's export is refused by the reader of a proposal: %v", err)
	}
	index := slices.IndexFunc(exported.Profiles, func(row policyrev.ProfileRow) bool { return row.Name == ledgerRead })
	if index < 0 {
		t.Fatalf("the export holds no profile %s", ledgerRead)
	}
	narrowed := exported.Profiles[index]
	scope := decode[policy.GitHubBlock](t, narrowed.GitHub)
	if len(scope.Repositories) != 0 {
		t.Fatalf("%s is already limited to %v, so the change below would narrow nothing", ledgerRead, scope.Repositories)
	}
	scope.Repositories = []string{widgets}
	if narrowed.GitHub, err = json.Marshal(scope); err != nil {
		t.Fatal(err)
	}
	allowWidgets := policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{narrowed},
		Policies: []policyfile.Policy{permitUse(idMemberReadsWidgets, policyMember, ledgerRead, targetIsWidgets)}}

	written := r.writes(t)
	proposed := owner.proposed(t, allowWidgets)
	written.changes++
	if now := r.writes(t); now != written {
		t.Fatalf("the proposal left %+v; want one pending change more and nothing written, %+v", now, written)
	}
	items := []policyrev.RowKey{{Item: "policy", Key: idMemberReadsWidgets}, {Item: "profile", Key: ledgerRead}}
	report := decode[changeReport](t, proposed.Report)
	if len(report.Items) != len(items) || !slices.Contains(report.Items, items[0]) || !slices.Contains(report.Items, items[1]) {
		t.Fatalf("the report names the items %+v; want %+v", report.Items, items)
	}
	if len(report.Scopes) != 1 || report.Scopes[0].Before == nil || report.Scopes[0].After == nil {
		t.Fatalf("the report shows the profile scopes %+v; want %s before and after the change: %s", report.Scopes, ledgerRead, proposed.Report)
	}
	if shown := report.Scopes[0]; shown.Profile != ledgerRead || shown.Credential != ledgerApp || len(shown.Wider) != 0 ||
		len(shown.Before.Repositories) != 0 || !slices.Equal(shown.After.Repositories, []string{widgets}) {
		t.Fatalf("the report shows %s of %s from %v to %v, wider in %v; want %s of %s narrowed from every repository to %s and wider in nothing",
			shown.Profile, shown.Credential, shown.Before.Repositories, shown.After.Repositories, shown.Wider, ledgerRead, ledgerApp, widgets)
	}

	// Nobody goes around the owner. The member administers nothing of the ledger, so may neither
	// propose the change nor see the owner's. The administrator may propose it, and it then waits
	// for the owner.
	status, body = r.machineOf(t, policyMember).propose(t, allowWidgets)
	if refusal := decode[wireError](t, body); status != http.StatusForbidden || refusal.Code != "POLICY_NOT_ADMINISTERED" {
		t.Fatalf("the same change proposed by %s = %d %s; want 403 POLICY_NOT_ADMINISTERED", policyMember, status, body)
	}
	browser, path, page := r.changePage(t, policyMember, proposed.ID)
	if page.Status != http.StatusNotFound {
		t.Fatalf("%s is shown the owner's change: %d %s", policyMember, page.Status, page.Body)
	}
	if res := browser.FromPage(t, path+"/confirm", pageForm(t, browser.Get(t, "/policy/new"))); res.Status != http.StatusNotFound {
		t.Fatalf("%s's confirmation of the owner's change = %d %s; want 404", policyMember, res.Status, res.Body)
	}
	if _, err := r.confirm(t, policyMember, proposed.ID, proposed.ReportHash); policyRefusal(err) != "POLICY_NOT_AUTHOR" {
		t.Fatalf("%s's confirmation of the owner's change behind the page is answered %v; want POLICY_NOT_AUTHOR", policyMember, err)
	}
	waiting := r.machineOf(t, policyAdministrator).proposed(t, allowWidgets)
	written.changes++
	if !slices.Equal(waiting.OwnersWaiting, []string{policyOwner}) {
		t.Fatalf("the administrator's change waits for %v; want %s", waiting.OwnersWaiting, policyOwner)
	}
	browser, path, page = r.changePage(t, policyAdministrator, waiting.ID)
	if page.Status != http.StatusOK || strings.Contains(page.Body, path+"/confirm") {
		t.Fatalf("the administrator's page of a change that waits for its owner = %d; want 200 with no confirmation form: %s", page.Status, page.Body)
	}
	if res := browser.FromPage(t, path+"/confirm", pageForm(t, browser.Get(t, "/policy/new"))); res.Status != http.StatusForbidden {
		t.Fatalf("the administrator's confirmation with another page's form = %d %s; want 403", res.Status, res.Body)
	}
	if _, err := r.confirm(t, policyAdministrator, waiting.ID, waiting.ReportHash); policyRefusal(err) != "POLICY_OWNERS_WAITING" {
		t.Fatalf("the administrator's confirmation behind the page is answered %v; want POLICY_OWNERS_WAITING", err)
	}
	if now := r.writes(t); now != written {
		t.Fatalf("the member and the administrator left %+v; want nothing written, %+v", now, written)
	}

	// The owner's confirmation fails once after its revision is written, and leaves nothing. The same
	// form then applies the change, so the fault alone stopped it.
	browser, path, page = r.changePage(t, policyOwner, proposed.ID)
	form := pageForm(t, page)
	changed := r.policyChangedTotal(t)
	var faults atomic.Int32
	r.Store.PolicyChangeFault = func(string) error {
		faults.Add(1)
		return errors.New("the test's fault after the revision is written")
	}
	res := browser.FromPage(t, path+"/confirm", form)
	r.Store.PolicyChangeFault = nil
	if res.Status != http.StatusServiceUnavailable || faults.Load() != 1 {
		t.Fatalf("a confirmation that fails after its revision = %d with %d faults; want 503 with one: %s", res.Status, faults.Load(), res.Body)
	}
	if now := r.writes(t); now != written {
		t.Fatalf("a confirmation that failed after its revision left %+v; want nothing written, %+v", now, written)
	}
	if now := r.policyChangedTotal(t); now != changed {
		t.Fatalf("a confirmation that failed after its revision left %d policy.changed rows; want the %d there were", now, changed)
	}
	if res := browser.FromPage(t, path+"/confirm", form); res.Status != http.StatusSeeOther {
		t.Fatalf("the owner's confirmation = %d %s; want 303", res.Status, res.Body)
	}
	allowed := r.head(t).Revision
	// The profile's old row is closed and its new one added, and the permit's row is added.
	written.revisions, written.audits, written.rows = written.revisions+1, written.audits+2, written.rows+3
	if now := r.writes(t); now != written {
		t.Fatalf("the owner's confirmation left %+v; want one revision and an audit row for each of the two items, %+v", now, written)
	}

	// The use. The release checks a profile cut to named repositories with GitHub, which takes a
	// token request, and hands that token to this pod's proxy (requests.AirlockPod), so the read
	// that spends it asks for none.
	since := r.mark()
	grant := r.hold(t, member, ledgerRead)
	r.requireTokenRequests(t, "the release of "+ledgerRead, since, ledgerToken("widgets"))
	since = r.mark()
	r.read(t, grant, readWidgets).requireRead(t, policyMember+"'s read of "+widgets, readWidgets)
	r.requireTokenRequests(t, "the read after its release", since)

	// The neighbour. The policy refuses it, and nothing is asked of GitHub for it.
	since = r.mark()
	r.read(t, grant, readGadgets).requireRefusedByPolicy(t, policyMember+"'s read of "+gadgets, gadgets, allowed)
	r.requireTokenRequests(t, "the refused read of "+gadgets, since)
	// The policy's limit by itself: this token reaches the neighbour. A profile of every repository
	// needs no check at its release, so its one token is asked for by the first read.
	since = r.mark()
	anyRepository := r.hold(t, member, ledgerAnyRepository)
	r.requireTokenRequests(t, "the release of "+ledgerAnyRepository, since)
	r.read(t, anyRepository, readWidgets).requireRead(t, "a read of "+widgets+" under "+ledgerAnyRepository, readWidgets)
	r.requireTokenRequests(t, "the first read under "+ledgerAnyRepository, since, ledgerToken(everyRepository))
	since = r.mark()
	r.read(t, anyRepository, readGadgets).requireRefusedByPolicy(t, "a read of "+gadgets+" under "+ledgerAnyRepository, gadgets, allowed)
	r.requireTokenRequests(t, "the refused read of "+gadgets+" under "+ledgerAnyRepository, since)
	// The token's limit by itself: this permit names no repository, so the read reaches GitHub.
	since = r.mark()
	read := r.read(t, r.hold(t, member, ledgerOneRepository), readGadgets)
	if read.status != http.StatusNotFound || len(read.reached) != 1 || !read.reached[0].Minted || read.reached[0].Status != http.StatusNotFound {
		t.Fatalf("a read of %s under %s = %d %s and reached GitHub as %+v; want GitHub's own 404 for a token that does not reach it",
			gadgets, ledgerOneRepository, read.status, read.body, read.reached)
	}
	r.requireTokenRequests(t, "the release and the read under "+ledgerOneRepository, since, ledgerToken("widgets"))

	// The withdrawal, by the same path. The records of the reads above are written first, since the
	// report names those the change alters.
	r.decisions(t)
	withdrawal := owner.proposed(t, policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Policies: []string{idMemberReadsWidgets}}})
	written.changes++
	browser, path, page = r.changePage(t, policyOwner, withdrawal.ID)
	if res := browser.FromPage(t, path+"/confirm", pageForm(t, page)); res.Status != http.StatusSeeOther {
		t.Fatalf("the owner's confirmation of the withdrawal = %d %s; want 303", res.Status, res.Body)
	}
	withdrawn := r.head(t).Revision
	written.revisions, written.audits, written.rows = written.revisions+1, written.audits+1, written.rows+1
	if now := r.writes(t); now != written || withdrawn == allowed {
		t.Fatalf("the withdrawal left %+v at revision %d; want one revision after %d and one audit row, %+v", now, withdrawn, allowed, written)
	}
	since = r.mark()
	sent := len(r.Stand.Calls())
	after := readHeld(testwait.Context(t), r.client(grant.password), grant.placeholder, readWidgets)
	if reached := r.requestsSince(t, sent); after.err != nil || after.status != http.StatusProxyAuthRequired || after.code != "GRANT_NOT_LIVE" || after.forwarded != "false" || len(reached) != 0 {
		t.Fatalf("the same grant's read after the withdrawal = %d %q, forwarded %q (%v), and reached GitHub as %+v; want 407 GRANT_NOT_LIVE, forwarded false and nothing sent",
			after.status, after.code, after.forwarded, after.err, reached)
	}
	r.requireEndedByPolicy(t, grant.id)
	if status, body := r.call(t, member, http.MethodPost, "/v1/grants/"+grant.id+"/values", nil); status == http.StatusOK || cipherCode(body) != "GRANT_NOT_LIVE" {
		t.Fatalf("the release of the withdrawn grant = %d, code %q; want GRANT_NOT_LIVE", status, cipherCode(body))
	}
	r.requireTokenRequests(t, "the withdrawn grant", since)

	// What an owner can read afterwards.
	for _, change := range []struct {
		id       uuid.UUID
		revision int64
		items    []appliedItem
	}{
		{proposed.ID, allowed, []appliedItem{{Item: "profile", Key: ledgerRead, Op: "put"}, {Item: "policy", Key: idMemberReadsWidgets, Op: "put"}}},
		{withdrawal.ID, withdrawn, []appliedItem{{Item: "policy", Key: idMemberReadsWidgets, Op: "remove"}}},
	} {
		for i := range change.items {
			change.items[i].Actor, change.items[i].Via = policyOwner, "command"
			change.items[i].Revision = policyrev.Head{Revision: change.revision}.RevisionString()
		}
		if audited := r.appliedItems(t, change.id); !slices.Equal(audited, change.items) {
			t.Errorf("the audit of %s holds %+v; want %+v", change.id, audited, change.items)
		}
		status, body := owner.call(t, http.MethodGet, "/v1/policy/changes/"+change.id.String(), nil)
		if status != http.StatusOK {
			t.Fatalf("the owner's read of %s = %d %s", change.id, status, body)
		}
		if held := decode[policyfile.Change](t, body); held.State != "applied" || held.Author != policyOwner || held.AppliedRevision != change.revision {
			t.Errorf("the change %s reads as %s by %s at revision %d; want applied by %s at %d", change.id, held.State, held.Author, held.AppliedRevision, policyOwner, change.revision)
		}
	}
	var alteredReads []string
	alteredGrants := 0
	for _, entry := range decode[changeReport](t, withdrawal.Report).Entries {
		if entry.Name != ledgerRead || !strings.HasSuffix(entry.Principal, policyMember) || !strings.Contains(entry.Before, idMemberReadsWidgets) ||
			strings.Contains(entry.After, idMemberReadsWidgets) {
			t.Errorf("the withdrawal's report lists %+v; want only what %s allowed %s", entry, idMemberReadsWidgets, policyMember)
		}
		if entry.Case == requests.RouteProxy {
			alteredReads = append(alteredReads, entry.Detail)
		} else {
			alteredGrants++
		}
	}
	if want := []string{"GET " + readWidgets + " on " + widgets}; !slices.Equal(alteredReads, want) || alteredGrants == 0 {
		t.Errorf("the withdrawal's report lists the requests %v and %d grants; want %v and the member's grant", alteredReads, alteredGrants, want)
	}

	for path, was := range answers {
		answer := r.read(t, kept, path)
		answer.requireRead(t, "a read under the grant of "+unrelated+" held since before the conversion", path)
		if string(answer.body) != was {
			t.Errorf("GET %s under that grant is answered %s; before the conversion it was %s", path, answer.body, was)
		}
	}
}

// policyRefusal is the code of a refusal the write path answered, and "" for any other error or none.
func policyRefusal(err error) string {
	var refusal *policywrite.Refusal
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}
