package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The four entries a change arrives by. They differ only in the via the writer records, so each
// scenario below drives every one of them rather than one standing for the others.
var policyEntries = []string{"page", "command", "api", "file"}

// A policy the fixture's owner may write, and one the schema validator refuses: an attribute no
// entity of Cipher's schema declares.
const (
	noteOnWidgets = `@note("the owner's own note")` + "\n" +
		`permit (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.decision == "person" };`
	// policyOffSchema reads an optional attribute of context.target with no has guard, which
	// strict validation refuses: the same shape policywrite's own
	// TestCedarValidationRefusesFaultyPoliciesOnSaves refuses as faultyOptional. A guarded read of
	// an attribute the schema does not declare is well typed and saves, so a fixture of that shape
	// would assert a rule this build does not have.
	policyOffSchema = `permit (principal, action == Action::"use", resource == Profile::"` + profileP + `") ` +
		`when { context.target.host == "` + gitHubAPIHost + `" };`
)

// auditRows is how many applied policy items the audit holds, which a change that wrote nothing
// must leave where it was.
func (r *policyRig) auditRows(t *testing.T) int {
	t.Helper()
	var rows int
	if err := r.Store.Pool.QueryRow(testwait.Context(t),
		`select count(*) from audit where kind = 'policy.item.changed'`).Scan(&rows); err != nil {
		t.Fatalf("count the applied policy items: %v", err)
	}
	return rows
}

// state is the revision and the audit rows together: a refusal must move neither, and an applied
// change must move both by exactly what it changed.
func (r *policyRig) state(t *testing.T) (revision int64, audit int) {
	t.Helper()
	return r.head(t).Revision, r.auditRows(t)
}

// requireNothingWritten requires that a refused change left the revision and the audit rows where
// they were.
func (r *policyRig) requireNothingWritten(t *testing.T, what string, revision int64, audit int) {
	t.Helper()
	nowRevision, nowAudit := r.state(t)
	if nowRevision != revision || nowAudit != audit {
		t.Fatalf("%s left revision %d and %d audit rows, want %d and %d: a refused change writes neither",
			what, nowRevision, nowAudit, revision, audit)
	}
}

// ownerChange is the owner field of a policy.changed row's changes.
type ownerChange struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// policyChangedTotal is how many policy.changed rows the audit holds, of every revision.
func (r *policyRig) policyChangedTotal(t *testing.T) int {
	t.Helper()
	var rows int
	if err := r.Store.Pool.QueryRow(testwait.Context(t),
		`select count(*) from audit where kind = 'policy.changed'`).Scan(&rows); err != nil {
		t.Fatalf("count the policy.changed rows: %v", err)
	}
	return rows
}

// policyChangedRows is the changes of every policy.changed row revision wrote, by the served name
// each records. A name recorded twice fails: a revision audits each name once.
func (r *policyRig) policyChangedRows(t *testing.T, revision int64) map[string]map[string]json.RawMessage {
	t.Helper()
	rows, err := r.Store.Pool.Query(testwait.Context(t),
		`select detail from audit where kind = 'policy.changed' and detail->>'policy_revision' = $1 order by id`,
		strconv.FormatInt(revision, 10))
	if err != nil {
		t.Fatalf("read the policy.changed rows of revision %d: %v", revision, err)
	}
	defer rows.Close()
	changed := map[string]map[string]json.RawMessage{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("read a policy.changed row of revision %d: %v", revision, err)
		}
		var detail struct {
			Name    string                     `json:"name"`
			Changes map[string]json.RawMessage `json:"changes"`
		}
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatalf("decode the policy.changed row %s: %v", raw, err)
		}
		if _, twice := changed[detail.Name]; twice {
			t.Fatalf("revision %d wrote two policy.changed rows for %s", revision, detail.Name)
		}
		changed[detail.Name] = detail.Changes
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the policy.changed rows of revision %d: %v", revision, err)
	}
	return changed
}

// propose is one proposal of the fixture's owner through one entry, with the session the page
// would have authenticated.
func (r *policyRig) propose(t *testing.T, author, via string, file policyfile.File) (policyfile.Change, error) {
	t.Helper()
	r.signInAs(t, author)
	return r.Writes.Propose(testwait.Context(t), author, via, file)
}

// confirm is the author's browser confirmation of a change.
func (r *policyRig) confirm(t *testing.T, author string, id uuid.UUID, reportHash string) (policyrev.Head, error) {
	t.Helper()
	r.signInAs(t, author)
	return r.Writes.Confirm(testwait.Context(t), id, author, reportHash)
}

// policyFile is one Cedar policy as a change's file.
func policyFile(id, text string) policyfile.File {
	return policyfile.File{Format: policyfile.Format, Policies: []policyfile.Policy{{ID: id, Text: text}}}
}

// TestPolicyChangeRefusedWritesNothing: a policy the validator refuses, a confirmation with no
// report hash, one with the hash of another report, and one after another change moved the
// revision. Each is refused with no revision and no audit row, and the authorized change applies
// before and after them, so a build that refuses everything cannot read as this protection.
func TestPolicyChangeRefusedWritesNothing(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})

	applied := r.putPolicy(t, policyOwner, policyFile("widgets/note-one", noteOnWidgets))
	if head := r.head(t).Revision; head != applied {
		t.Fatalf("the authorized change applied at %d but the head is %d", applied, head)
	}
	revision, audit := r.state(t)

	if _, err := r.propose(t, policyOwner, "command", policyFile("widgets/off-schema", policyOffSchema)); err == nil {
		t.Fatal("a policy the schema validator refuses was proposed; it must be refused before any row is written")
	}
	r.requireNothingWritten(t, "a policy the validator refuses", revision, audit)

	change, err := r.propose(t, policyOwner, "command", policyFile("widgets/note-two", noteOnWidgets))
	if err != nil {
		t.Fatalf("propose a valid change: %v", err)
	}
	if _, err := r.confirm(t, policyOwner, change.ID, ""); err == nil {
		t.Fatal("a change confirmed with no report hash applied; it must be refused")
	}
	r.requireNothingWritten(t, "a confirmation with no report hash", revision, audit)

	other, err := r.propose(t, policyOwner, "command", policyFile("widgets/note-three", noteOnWidgets))
	if err != nil {
		t.Fatalf("propose a second valid change: %v", err)
	}
	if other.ReportHash == change.ReportHash {
		t.Fatal("the two changes share a report hash; this scenario needs the hash of a report for different content")
	}
	if _, err := r.confirm(t, policyOwner, change.ID, other.ReportHash); err == nil {
		t.Fatal("a change confirmed with another report's hash applied; it must be refused")
	}
	r.requireNothingWritten(t, "a confirmation with another report's hash", revision, audit)

	moved := r.putPolicy(t, policyOwner, policyFile("widgets/note-four", noteOnWidgets))
	if moved == revision {
		t.Fatal("the change meant to move the revision moved nothing")
	}
	movedRevision, movedAudit := r.state(t)
	if _, err := r.confirm(t, policyOwner, change.ID, change.ReportHash); err == nil {
		t.Fatal("a change confirmed after the revision moved applied; it must be refused")
	}
	r.requireNothingWritten(t, "a confirmation after the revision moved", movedRevision, movedAudit)

	// The authorized path again, after every refusal.
	if applied := r.putPolicy(t, policyOwner, policyFile("widgets/note-five", noteOnWidgets)); applied <= movedRevision {
		t.Fatalf("the authorized change after the refusals applied at %d, want past %d", applied, movedRevision)
	}
}

// TestPolicyChangeFromEachEntryWritesOnce: a valid change confirmed with its own report from each
// of the four entries writes one revision and one audit row for each changed item, and a file of
// two items writes one revision and two rows.
func TestPolicyChangeFromEachEntryWritesOnce(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	for _, via := range policyEntries {
		revision, audit := r.state(t)
		change, err := r.propose(t, policyOwner, via, policyFile("widgets/note-"+via, noteOnWidgets))
		if err != nil {
			t.Fatalf("propose through %s: %v", via, err)
		}
		if change.Via != via {
			t.Fatalf("the change records via %q, want %q", change.Via, via)
		}
		r.requireNothingWritten(t, "a proposal through "+via+" before its confirmation", revision, audit)
		head, err := r.confirm(t, policyOwner, change.ID, change.ReportHash)
		if err != nil {
			t.Fatalf("confirm the change proposed through %s: %v", via, err)
		}
		nowRevision, nowAudit := r.state(t)
		if head.Revision != nowRevision || nowRevision <= revision || nowAudit != audit+1 {
			t.Fatalf("the change through %s left revision %d (was %d) and %d audit rows (was %d), want one revision and one row",
				via, nowRevision, revision, nowAudit, audit)
		}
	}

	revision, audit := r.state(t)
	two := policyfile.File{Format: policyfile.Format, Policies: []policyfile.Policy{
		{ID: "widgets/note-first-of-two", Text: noteOnWidgets},
		{ID: "widgets/note-second-of-two", Text: noteOnWidgets},
	}}
	change, err := r.propose(t, policyOwner, "file", two)
	if err != nil {
		t.Fatalf("propose a file of two items: %v", err)
	}
	if _, err := r.confirm(t, policyOwner, change.ID, change.ReportHash); err != nil {
		t.Fatalf("confirm the file of two items: %v", err)
	}
	nowRevision, nowAudit := r.state(t)
	if nowRevision <= revision || nowAudit != audit+2 {
		t.Fatalf("the file of two items left revision %d (was %d) and %d audit rows (was %d), want one revision and two rows",
			nowRevision, revision, nowAudit, audit)
	}
}

// newProfileEntry is a new profile of credential A, named for the entry that writes it, whose
// GitHub block is the one the fixture's served profiles carry.
func newProfileEntry(via string) policyfile.File {
	return policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{{
		Name: "WIDGETS_READ_" + strings.ToUpper(via), Credential: appA,
		GitHub: json.RawMessage(`{"value": "installations", "accounts": ["` + standAccount + `"], ` +
			`"permissions": {"contents": "read", "metadata": "read"}}`),
		ProxyKind: "github",
	}}}
}

// newProfileWithPermit is newProfileEntry beside the use permit that admits it: P's own converted
// permit with the new profile named in place of P. A profile row confers nothing by itself; only a
// permit admits a grant of a profile (cedarconvert keeps a profile row with no permit, and
// serveFromRows reads it as admitting nobody), so a new profile someone may be granted is written
// with its permit.
func newProfileWithPermit(t *testing.T, r *policyRig, via string) policyfile.File {
	t.Helper()
	file := newProfileEntry(via)
	name := file.Profiles[0].Name
	text := r.policyText(t, convertedUseOf(profileP))
	old := `Profile::"` + profileP + `"`
	if strings.Count(text, old) != 1 {
		t.Fatalf("%s's converted permit names %s %d times; want once, to name the new profile in its place: %s",
			profileP, old, strings.Count(text, old), text)
	}
	file.Policies = []policyfile.Policy{{
		ID:   "widgets/use-" + strings.ToLower(via),
		Text: strings.Replace(text, old, `Profile::"`+name+`"`, 1) + ";",
	}}
	return file
}

// TestNewProfileFromEachEntryThenAGrantAndARequest: a new profile of a GitHub App credential
// written through each of the four entries, with the permit that admits it, then a session's grant
// of one of them and a request under it that reaches the GitHub stand.
func TestNewProfileFromEachEntryThenAGrantAndARequest(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	for _, via := range policyEntries {
		revision, audit := r.state(t)
		change, err := r.propose(t, policyOwner, via, newProfileWithPermit(t, r, via))
		if err != nil {
			t.Fatalf("propose a new profile and its permit through %s: %v", via, err)
		}
		if _, err := r.confirm(t, policyOwner, change.ID, change.ReportHash); err != nil {
			t.Fatalf("confirm the new profile proposed through %s: %v", via, err)
		}
		nowRevision, nowAudit := r.state(t)
		if nowRevision <= revision || nowAudit != audit+2 {
			t.Fatalf("the new profile and its permit through %s left revision %d (was %d) and %d audit rows (was %d), want one revision and a row for each of the two items",
				via, nowRevision, revision, nowAudit, audit)
		}
	}

	name := "WIDGETS_READ_COMMAND"
	s := r.enrol(t, policyOwner)
	_, password, held, _ := r.under(t, s, name)
	status, body := r.through(t, password, held, proxyCall{path: readWidgets})
	if status != http.StatusOK {
		t.Fatalf("a read under the new profile %s = %d, want 200: %s", name, status, body)
	}
	call := r.awaitStandCall(t, http.MethodGet, readWidgets)
	if !call.Minted {
		t.Fatalf("the stand answered %+v; want the token the broker minted for the new profile's grant", call)
	}
	row := r.decisionOf(t, http.MethodGet, readWidgets)
	if row.Profile != name {
		t.Fatalf("the record names the profile %q, want the new one", row.Profile)
	}
}

// TestProfileWriteRunsTodaysChecks: a profile edit that fails the profile checks is refused with
// no revision and no audit row, and the same edit with a level those checks admit is saved through
// the same writer. That pair is the control: one writer, two profile bodies that differ in one
// level, so a writer that refused every profile edit fails the second half.
//
// The invalid edit is a level GitHub does not have on a permission it does: a well-formed
// permission name is not checked against a list (policywrite's profiles tests hold both halves of
// that), so an unknown name would be saved and would test nothing.
func TestProfileWriteRunsTodaysChecks(t *testing.T) {
	t.Parallel()
	invalid := policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{{
		Name: profileP, Credential: appA,
		GitHub: json.RawMessage(`{"value": "installations", "accounts": ["` + standAccount + `"], ` +
			`"permissions": {"contents": "sudo", "metadata": "read"}}`),
		ProxyKind: "github",
	}}}

	r := newPolicyRig(t, policyRigOptions{})
	// The authorized profile write first: the refusal below must be of this edit, not of profiles.
	if applied := r.putPolicy(t, policyOwner, newProfileEntry("checks")); applied == 0 {
		t.Fatal("the authorized profile write applied at no revision")
	}
	revision, audit := r.state(t)
	_, err := r.propose(t, policyOwner, "command", invalid)
	if err == nil {
		t.Fatal("a profile with a level GitHub does not have was proposed; today's profile checks must refuse it")
	}
	if !strings.Contains(err.Error(), "profile-invalid") || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("the refusal is %v; want profile-invalid naming sudo, the level today's profile checks refuse", err)
	}
	r.requireNothingWritten(t, "a profile with a level GitHub does not have", revision, audit)

	valid := invalid
	valid.Profiles = []policyrev.ProfileRow{{
		Name: profileP, Credential: appA,
		GitHub: json.RawMessage(`{"value": "installations", "accounts": ["` + standAccount + `"], ` +
			`"permissions": {"contents": "read", "metadata": "read"}}`),
		ProxyKind: "github",
	}}
	change, err := r.propose(t, policyOwner, "command", valid)
	if err != nil {
		t.Fatalf("the same edit with a level today's checks admit was refused (%v); the refusal above must be of that level and not of profile edits", err)
	}
	if _, err := r.confirm(t, policyOwner, change.ID, change.ReportHash); err != nil {
		t.Fatalf("confirm the profile edit today's checks admit: %v", err)
	}
}

// TestDryRunListsTheAlteredDecisionAlone: with two recorded request decisions, one on each
// repository, a change that adds a forbid for one of them lists that case and not the other.
//
// Its two controls cannot be driven through the writer, because which recorded decisions a report
// lists is no function of the change proposed: they are the source mutants
// e2e/testdata/mutants/e2e-dry-run-omits-request-decisions.patch and
// e2e-dry-run-lists-every-request-decision.patch, each naming this test in its `# must fail:` line.
func TestDryRunListsTheAlteredDecisionAlone(t *testing.T) {
	t.Parallel()
	dryRunListsTheAlteredDecisionAlone(t, policyRigOptions{})
}

// TestDryRunListsTheAlteredDecisionAloneInlineBlock is the same dry run from a file that declares
// no kinds, whose profiles each carry their own proxy block, which the conversion moves into the
// row (ProfileRow.PrivateKind).
func TestDryRunListsTheAlteredDecisionAloneInlineBlock(t *testing.T) {
	t.Parallel()
	dryRunListsTheAlteredDecisionAlone(t, policyRigOptions{inline: true})
}

func dryRunListsTheAlteredDecisionAlone(t *testing.T, o policyRigOptions) {
	forbid := policyFile(idForbidWidgets, forbidWidgets)
	report := func(t *testing.T) policyfile.Change {
		t.Helper()
		r := newPolicyRig(t, o)
		s := r.enrol(t, policyOwner)
		_, password, held, _ := r.under(t, s, profileP)
		for _, path := range []string{readWidgets, readGadgets} {
			if status, body := r.through(t, password, held, proxyCall{path: path}); status != http.StatusOK {
				t.Fatalf("GET %s = %d, want 200 before any forbid: %s", path, status, body)
			}
			r.decisionOf(t, http.MethodGet, path)
		}
		change, err := r.propose(t, policyOwner, "command", forbid)
		if err != nil {
			t.Fatalf("propose the forbid: %v", err)
		}
		return change
	}

	change := report(t)
	var read struct {
		Entries []struct {
			Case   string `json:"case"`
			Detail string `json:"detail"`
			Name   string `json:"name"`
		} `json:"entries"`
		Counts struct {
			RequestDecisions int `json:"request_decisions"`
			Changed          int `json:"changed"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(change.Report, &read); err != nil {
		t.Fatalf("the dry-run report is no JSON object: %v (%s)", err, change.Report)
	}
	if read.Counts.RequestDecisions != 2 {
		t.Fatalf("the report read %d request decisions, want the two this scenario recorded: %s", read.Counts.RequestDecisions, change.Report)
	}
	if read.Counts.Changed != 1 || len(read.Entries) != 1 {
		t.Fatalf("the report lists %d changed cases (%d entries), want the %s request alone: %s",
			read.Counts.Changed, len(read.Entries), widgets, change.Report)
	}
	entry := read.Entries[0].Case + " " + read.Entries[0].Detail + " " + read.Entries[0].Name
	if !strings.Contains(entry, "widgets") || strings.Contains(entry, "gadgets") {
		t.Fatalf("the one changed case is %q, want the request on %s: %s", entry, widgets, change.Report)
	}
}

// TestOwnerMustBePersonOrGroup: a credential row put with the owner shared is refused through each
// entry, with no revision and no audit row, while the same row put with another person's own
// address is accepted and applies once that person approves.
func TestOwnerMustBePersonOrGroup(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	var credential *policyrev.CredentialRow
	for i, row := range rows.Credentials {
		if row.Name == appA {
			credential = &rows.Credentials[i]
		}
	}
	if credential == nil {
		t.Fatalf("the head holds no credential row of %s; the conversion must have written one", appA)
	}

	for _, via := range []string{"page", "command"} {
		revision, audit := r.state(t)
		shared := *credential
		shared.Attributes.Owner = "shared"
		_, err := r.propose(t, policyOwner, via, policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{shared}})
		if err == nil {
			t.Fatalf("a credential row with the owner shared was proposed through %s; an owner is a person or a person group", via)
		}
		if !strings.Contains(err.Error(), "owner-not-person-or-group") {
			t.Fatalf("the refusal through %s is %v; want owner-not-person-or-group", via, err)
		}
		r.requireNothingWritten(t, "a row whose owner is shared, through "+via, revision, audit)
	}

	// The control is a real change: the same row handed to another person. A row put unchanged is
	// no change at all (POLICY_NO_CHANGE), which would say nothing about the owner check.
	revision, audit := r.state(t)
	person := *credential
	person.Attributes.Owner = policyMember
	applied := r.putPolicy(t, policyOwner, policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{person}})
	if nowRevision, nowAudit := r.state(t); applied <= revision || nowRevision != applied || nowAudit != audit+1 {
		t.Fatalf("the row handed to %s left revision %d (was %d) and %d audit rows (was %d); want it applied, one revision and one row",
			policyMember, nowRevision, revision, nowAudit, audit)
	}
}

// TestOwnerChangeWaitsForNewOwner: an owner's hand-over of a credential to a group is confirmed by
// its author and applies only once a member of that group approves.
func TestOwnerChangeWaitsForNewOwner(t *testing.T) {
	t.Parallel()
	const owners = "group:owners@example.com"
	r := newPolicyRig(t, policyRigOptions{groups: map[string][]string{
		strings.TrimPrefix(owners, "group:"): {policyMember},
	}})
	rows, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the head: %v", err)
	}
	var handed policyrev.CredentialRow
	for _, row := range rows.Credentials {
		if row.Name == appA {
			handed = row
		}
	}
	formerOwner := handed.Attributes.Owner
	handed.Attributes.Owner = owners

	revision, audit := r.state(t)
	changedBefore := r.policyChangedTotal(t)
	change, err := r.propose(t, policyOwner, "command", policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{handed}})
	if err != nil {
		t.Fatalf("propose the hand-over: %v", err)
	}
	if len(change.OwnersWaiting) == 0 {
		t.Fatalf("the hand-over waits for nobody; it must wait for the new owner %s", owners)
	}
	if _, err := r.confirm(t, policyOwner, change.ID, change.ReportHash); err == nil {
		t.Fatalf("the hand-over applied on its author's confirmation alone; it must wait for %s", owners)
	}
	r.requireNothingWritten(t, "the hand-over before the new owner approved", revision, audit)

	r.signInAs(t, policyMember)
	if err := r.Writes.Approve(testwait.Context(t), change.ID, policyMember, change.ReportHash); err != nil {
		t.Fatalf("approve the hand-over as a member of %s: %v", owners, err)
	}
	head, err := r.confirm(t, policyOwner, change.ID, change.ReportHash)
	if err != nil {
		t.Fatalf("confirm the hand-over once the new owner approved: %v", err)
	}
	nowRevision, nowAudit := r.state(t)
	if head.Revision != nowRevision || nowRevision <= revision || nowAudit != audit+1 {
		t.Fatalf("the hand-over left revision %d (was %d) and %d audit rows (was %d), want one of each",
			nowRevision, revision, nowAudit, audit)
	}
	after, err := r.Writes.Export(testwait.Context(t), nowRevision)
	if err != nil {
		t.Fatalf("export the head after the hand-over: %v", err)
	}
	held := slices.IndexFunc(after.Credentials, func(row policyrev.CredentialRow) bool { return row.Name == appA })
	if held < 0 {
		t.Fatalf("%s has no credential row after the hand-over; want it held by %s", appA, owners)
	}
	if owner := after.Credentials[held].Attributes.Owner; owner != owners {
		t.Fatalf("%s is owned by %q after the hand-over, want %s", appA, owner, owners)
	}
	// Every name served from appA's profile rows takes its owner from appA's row
	// (policy.secretOfRows), so the hand-over moves the effective owner of each. The revision that
	// commits it audits that as every committed revision does: one policy.changed row per served
	// name whose effective owner changed (the paragraph of cmd/cipherd/README.md that begins
	// "Before serving"), here the owner alone, from the owner appA had to the group. A binding row
	// of App operations serves no grant (policy.ReasonBindingProfile), so it has no row to audit.
	var served []string
	for _, row := range after.Profiles {
		if row.Credential == appA && row.BindingAppID == "" {
			served = append(served, row.Name)
		}
	}
	slices.Sort(served)
	if !slices.Contains(served, profileP) {
		t.Fatalf("the export at revision %d lists %v as the profiles served from %s; want the fixture's %s among them",
			nowRevision, served, appA, profileP)
	}
	changed := r.policyChangedRows(t, nowRevision)
	if audited := slices.Sorted(maps.Keys(changed)); !slices.Equal(audited, served) {
		t.Fatalf("revision %d, the hand-over's, wrote policy.changed rows for %v; want one for each profile the export serves from %s, %v, whose owner moved from %s to %s",
			nowRevision, audited, appA, served, formerOwner, owners)
	}
	if total := r.policyChangedTotal(t); total != changedBefore+len(served) {
		t.Fatalf("the hand-over took the policy.changed rows from %d to %d; want %d more, those of revision %d alone",
			changedBefore, total, len(served), nowRevision)
	}
	for name, fields := range changed {
		var owner ownerChange
		if len(fields) != 1 || fields["owner"] == nil || json.Unmarshal(fields["owner"], &owner) != nil ||
			owner != (ownerChange{Old: formerOwner, New: owners}) {
			t.Fatalf("revision %d's policy.changed row for %s records %s; want the owner alone, from %s to %s",
				nowRevision, name, fields, formerOwner, owners)
		}
	}
}

// TestAValidPageTokenDoesNotStandInForAnApproval: an owner hands a credential to a group, a member approves,
// and the owner's page offers the confirmation. The member then leaves the group, so the approval no longer
// counts, while the token of the owner's form still does. The confirmation with that form is refused for want
// of the approval, and writes nothing. The same form with one digit of its token changed is refused for its
// token, which shows that the first answer came from behind the token's check. Once the member is back, the
// first form applies the change.
//
// Its control is the source mutant e2e-owner-confirmation-is-enough.
func TestAValidPageTokenDoesNotStandInForAnApproval(t *testing.T) {
	t.Parallel()
	const group = "owners@example.com"
	r := newPolicyRig(t, policyRigOptions{groups: map[string][]string{group: {policyMember}}})
	change, err := r.propose(t, policyOwner, "page", policyfile.File{
		Format: policyfile.Format, Credentials: []policyrev.CredentialRow{r.handedTo(t, appA, "group:"+group)},
	})
	if err != nil || !slices.Equal(change.OwnersWaiting, []string{"group:" + group}) {
		t.Fatalf("the hand-over waits for %v, %v; want it to wait for the group", change.OwnersWaiting, err)
	}
	r.signInAs(t, policyMember)
	if err := r.Writes.Approve(testwait.Context(t), change.ID, policyMember, change.ReportHash); err != nil {
		t.Fatalf("approve the hand-over as a member of the group: %v", err)
	}
	browser, path, page := r.changePage(t, policyOwner, change.ID)
	if page.Status != http.StatusOK || !strings.Contains(page.Body, path+"/confirm") {
		t.Fatalf("the owner's page of the approved hand-over = %d, offering the confirmation: %t; want 200 with it", page.Status, strings.Contains(page.Body, path+"/confirm"))
	}
	form := pageForm(t, page)
	revision, audit := r.state(t)

	r.Groups.Set(group)
	if res := browser.FromPage(t, path+"/confirm", form); res.Status != http.StatusConflict || !strings.Contains(res.Body, "this change waits for group:"+group) {
		t.Fatalf("the confirmation after the approver left the group = %d %s; want 409, waiting for the group", res.Status, res.Body)
	}
	r.requireNothingWritten(t, "the confirmation without the approval", revision, audit)

	token, digit := form.Get("token"), "0"
	if strings.HasSuffix(token, digit) {
		digit = "1"
	}
	altered := url.Values{"token": {token[:len(token)-1] + digit}, "expires": form["expires"]}
	if res := browser.FromPage(t, path+"/confirm", altered); res.Status != http.StatusForbidden || !strings.Contains(res.Body, "This form does not match the report") {
		t.Fatalf("the confirmation with one digit of its token changed = %d %s; want 403, for the token", res.Status, res.Body)
	}
	r.requireNothingWritten(t, "the confirmation with another token", revision, audit)

	r.Groups.Set(group, policyMember)
	if res := browser.FromPage(t, path+"/confirm", form); res.Status != http.StatusSeeOther {
		t.Fatalf("the same confirmation once the approver is back in the group = %d %s; want 303", res.Status, res.Body)
	}
	if nowRevision, nowAudit := r.state(t); nowRevision != revision+1 || nowAudit != audit+1 {
		t.Fatalf("the confirmation left revision %d (was %d) and %d audit rows (was %d); want one more of each", nowRevision, revision, nowAudit, audit)
	}
}

// policyFormValue is one hidden field of the change page's own form, which the browser posts back.
func policyFormValue(t *testing.T, page, name string) string {
	t.Helper()
	matched := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`).FindStringSubmatch(page)
	if len(matched) != 2 {
		t.Fatalf("the change page carries no %s field: %s", name, page)
	}
	return matched[1]
}

// signInToPolicyPage signs person in to the page at path, as a person meets it: the page begins the
// sign-in itself, the dev issuer authorizes it, and the browser comes back holding the session.
func signInToPolicyPage(t *testing.T, b *ciphertest.Browser, path, person string) {
	t.Helper()
	authorized := b.Authorize(t, b.StartSignIn(t, path+"?sign-in=1"), ciphertest.Person(person))
	if res := b.Get(t, authorized); res.Status != http.StatusSeeOther && res.Status != http.StatusFound {
		t.Fatalf("the sign-in of %s at %s answered %d, want a redirect back to it", person, path, res.Status)
	}
}

// TestPolicyChangeConfirmedOnThePage is the confirmation of a change where a person gives it: in
// the browser, on the change's own page, by its author. A person who is not the author is refused
// there, and nothing is written for them.
func TestPolicyChangeConfirmedOnThePage(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})
	change, err := r.propose(t, policyOwner, "page", policyFile("widgets/note-on-the-page", noteOnWidgets))
	if err != nil {
		t.Fatalf("propose through the page's entry: %v", err)
	}
	path := "/policy/changes/" + change.ID.String()
	revision, audit := r.state(t)

	other := ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
	signInToPolicyPage(t, other, path, policyMember)
	if res := other.FromPage(t, path+"/confirm", url.Values{"token": {"x"}, "expires": {"1"}}); res.Status != http.StatusForbidden &&
		res.Status != http.StatusNotFound {
		t.Fatalf("a confirmation by %s, who is not the author, answered %d, want a refusal", policyMember, res.Status)
	}
	r.requireNothingWritten(t, "a confirmation by someone who is not the author", revision, audit)

	author := ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
	signInToPolicyPage(t, author, path, policyOwner)
	page := author.Get(t, path)
	if page.Status != http.StatusOK {
		t.Fatalf("the author's change page answered %d, want 200", page.Status)
	}
	if !strings.Contains(page.Body, path+"/confirm") {
		t.Fatalf("the author's change page offers no confirmation form: %s", page.Body)
	}
	res := author.FromPage(t, path+"/confirm", url.Values{
		"token":   {policyFormValue(t, page.Body, "token")},
		"expires": {policyFormValue(t, page.Body, "expires")},
	})
	if res.Status != http.StatusSeeOther {
		t.Fatalf("the author's confirmation on the page answered %d, want 303: %s", res.Status, res.Body)
	}
	nowRevision, nowAudit := r.state(t)
	if nowRevision <= revision || nowAudit != audit+1 {
		t.Fatalf("the page's confirmation left revision %d (was %d) and %d audit rows (was %d), want one of each",
			nowRevision, revision, nowAudit, audit)
	}
}

// pageAnswer is what one of the page's own form posts answered, read off the test goroutine.
type pageAnswer struct {
	status   int
	location string
	body     string
	err      error
}

// postFromPage posts form to the page at path as the browser holding cookie does, from the page's
// own origin, following no redirect, and answers on done. It runs off the test goroutine, so it
// fails nothing itself.
func postFromPage(ctx context.Context, broker, cookie, path string, form url.Values, done chan<- pageAnswer) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, broker+path, strings.NewReader(form.Encode()))
	if err != nil {
		done <- pageAnswer{err: err}
		return
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", broker)
	request.AddCookie(&http.Cookie{Name: pageSessionCookie, Value: cookie})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	answer, err := client.Do(request)
	if err != nil {
		done <- pageAnswer{err: err}
		return
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	done <- pageAnswer{status: answer.StatusCode, location: answer.Header.Get("Location"), body: string(body), err: err}
}

// pageSessionCookie is the cookie the broker's page keeps its sign-in session in, whose value is
// the session's secret, base64url without padding, and whose SHA-256 is the session's key.
const pageSessionCookie = "__Host-broker-session"

// TestConfirmBesidePageDecisionNoDeadlock runs a page decision of a credential request and the
// confirmation of a policy change, both by one person under one browser session, at the same time
// and through the page's own routes, which reach requests.Machine.ApplyPageDecision and
// policywrite.Service.Confirm. Each takes the person's lock and the policy head, and the two
// finish only if both take the person's lock first: one that took the head first would hold it
// while it waited for the person, and the other would hold the person while it waited for the head.
//
// The two truly overlap. A third transaction holds the person's session, both are started, and it
// lets go only once Postgres reports both blocked on it, so a build that ran them one after the
// other cannot pass. The confirmation is started and seen blocked first, so it is first in the
// person lock's queue: a page decision that took the head before the person would then hold the
// head's share while the confirmation, granted the person, waits for the head, and Postgres would
// end one of them with SQLSTATE 40P01. That build is the source mutant
// e2e-page-decision-takes-head-first.patch, which names this test in its `# must fail:` line.
func TestConfirmBesidePageDecisionNoDeadlock(t *testing.T) {
	t.Parallel()
	r := newPolicyRig(t, policyRigOptions{})

	// A request the person decides on the page: another person's grant of a credential she owns.
	ben := r.enrol(t, policyMember)
	compact := signAgentSecretRequest(t, ben.key, r.URL, "the end-to-end policy scenarios", profileP)
	status, body := r.call(t, ben, http.MethodPost, "/v1/requests", map[string]any{"request": compact, "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("%s's request for %s = %d %s; want it pending on %s's decision", policyMember, profileP, status, body, policyOwner)
	}
	recordID := *created.RecordID

	// A change she confirms: a forbid on a profile the request does not name.
	const forbidID = "widgets-second/no-gadgets"
	change, err := r.propose(t, policyOwner, "page", policyFile(forbidID, `forbid (principal, action == Action::"use", resource == Profile::"`+
		profileP2+`") when { context.target has repository && context.target.repository == GitHubRepository::"`+gadgets+`" };`))
	if err != nil {
		t.Fatalf("propose the change: %v", err)
	}
	changePath := "/policy/changes/" + change.ID.String()
	base := r.head(t).Revision

	// One browser session of hers, signed in at the broker's page, serves both forms.
	browser := ciphertest.NewBrowser(t, r.URL, http.DefaultTransport, r.issuer)
	signInToPolicyPage(t, browser, changePath, policyOwner)
	changePage := browser.Get(t, changePath)
	if changePage.Status != http.StatusOK {
		t.Fatalf("the change page answered %d, want 200", changePage.Status)
	}
	confirm := url.Values{"token": {policyFormValue(t, changePage.Body, "token")}, "expires": {policyFormValue(t, changePage.Body, "expires")}}
	decisionForm := ciphertest.DecisionForm(t, browser.Page(t, recordID).Body, recordID)
	if decisionForm == nil {
		t.Fatalf("the page for %s offers %s no decision", recordID, policyOwner)
	}
	approve := ciphertest.Decision(decisionForm, "approve")
	cookie := browser.Cookie(t, pageSessionCookie)
	secret, err := base64.RawURLEncoding.DecodeString(cookie)
	if err != nil || len(secret) == 0 {
		t.Fatalf("the browser holds no page session: %q, %v", cookie, err)
	}
	session := store.BrowserSessionRef{Hash: sha256.Sum256(secret), Login: policyOwner}

	holder, err := r.Store.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.HoldBrowserSessionTx(testwait.Context(t), holder, session, time.Now()); err != nil {
		t.Fatalf("hold %s's session: %v", policyOwner, err)
	}

	confirmed, decided := make(chan pageAnswer, 1), make(chan pageAnswer, 1)
	go postFromPage(testwait.Context(t), r.URL, cookie, changePath+"/confirm", confirm, confirmed)
	storetest.AwaitLockWaiters(t, r.Store.Pool, holder, 1)
	go postFromPage(testwait.Context(t), r.URL, cookie, "/approve", approve, decided)
	storetest.AwaitLockWaiters(t, r.Store.Pool, holder, 2)
	if err := holder.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("let %s's session go: %v", policyOwner, err)
	}

	for _, side := range []struct {
		what   string
		answer pageAnswer
		want   string
	}{
		{"the confirmation", testwait.Receive(t, "the confirmation's answer", confirmed), ""},
		{"the page decision", testwait.Receive(t, "the page decision's answer", decided), "/approve/" + recordID + "?decided=" + recordID},
	} {
		if side.answer.err != nil {
			t.Fatalf("%s beside the other: %v", side.what, side.answer.err)
		}
		if strings.Contains(side.answer.body, "40P01") || strings.Contains(side.answer.body, "deadlock") {
			t.Fatalf("%s answered a deadlock (%d): %s", side.what, side.answer.status, side.answer.body)
		}
		if side.answer.status != http.StatusSeeOther || side.want != "" && side.answer.location != side.want {
			t.Fatalf("%s answered %d to %q, want 303%s: %s", side.what, side.answer.status, side.answer.location,
				map[bool]string{true: "", false: " to " + side.want}[side.want == ""], side.answer.body)
		}
	}

	if head := r.head(t).Revision; head != base+1 {
		t.Fatalf("the head is revision %d, want %d: the change must have applied", head, base+1)
	}
	r.policyText(t, forbidID)
	status, body = r.call(t, ben, http.MethodGet, "/v1/requests/"+created.RequestID, nil)
	if got := decode[wireRequestStatus](t, body); status != http.StatusOK || got.State != "granted" || got.GrantID == nil {
		t.Fatalf("%s's request is %d %s; want it granted by the page decision", policyMember, status, body)
	}
}
