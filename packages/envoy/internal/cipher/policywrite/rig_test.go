package policywrite

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const (
	ada     = "ada@example.com"
	bob     = "bob@example.com"
	carol   = "carol@example.com"
	engAddr = "eng@example.com"
	eng     = "group:" + engAddr
	// daemon is a service the fixture's BROKER_SERVICES registers, which is no owner.
	daemon = "legion-daemon"
	// app is the credential Ada owns and team the credential the eng group owns.
	app  = "GITHUB_APP"
	team = "TEAM_APP"
)

// fakeGroups is the live group read every approval and every authority check goes through. A
// group in stale answers its membership as a read that did not refresh, which is how a stale
// directory looks to the write path.
type fakeGroups struct {
	members map[string][]string
	stale   map[string]bool
}

func (g *fakeGroups) Membership(group, login string) (listed, fresh bool) {
	return slices.Contains(g.members[group], login), !g.stale[group]
}

// rig is one write path over a real policy store: the service, the sign-in it reads, the group
// read it asks and the stored owner tags the creation rule reads.
type rig struct {
	t       *testing.T
	st      *store.Store
	service *Service
	groups  *fakeGroups
	// machine says whom each recorded enrollment is decided as, by the function the boot gives the
	// service. It holds no client of Dispatch until a test sets one.
	machine *requests.Machine
	owners  map[string]string
	acting  store.BrowserSessionRef
	head    policyrev.Head
	// baseAudits is the audit rows the seeding conversion wrote, which every count is measured
	// against: a test asserts what its own change wrote, not what the fixture did.
	baseAudits int
}

// newRig seeds rows as the conversion commits them and answers the write path over them.
func newRig(t *testing.T, rows policyrev.Rows) *rig {
	t.Helper()
	st := storetest.Open(t)
	r := &rig{t: t, st: st, groups: &fakeGroups{members: map[string][]string{engAddr: {carol}}, stale: map[string]bool{}}, owners: map[string]string{}}
	r.service = &Service{
		Store:    st,
		Services: func() []string { return []string{daemon} },
		Groups:   func(context.Context) (record.Groups, error) { return r.groups, nil },
		// The double answers the owner the test set and the store facts of a name the fixture
		// knows: an address of its own, the GitHub App type and an App id. A test that writes
		// another value for one of them is refused, as a person's file is.
		StoredSecret: func(_ context.Context, name string) (StoredSecret, bool, error) {
			owner, ok := r.owners[name]
			if !ok {
				return StoredSecret{}, false, nil
			}
			return StoredSecret{Owner: owner, StoreID: "secrets/" + name, Type: "github-app",
				AppID: func(context.Context) (string, error) { return fixtureAppID, nil }}, true, nil
		},
		// Whether this broker has been converted is read from the fixture's own store, by the same
		// question the check under the head's lock asks: a recorded conversion, or any live row, as
		// Set.Unconverted answers it for the boot. Rows alone count, so a fixture of an unconverted
		// broker holds neither.
		Unconverted: func(ctx context.Context) (bool, error) {
			var converted bool
			err := st.Pool.QueryRow(ctx, convertedQuery).Scan(&converted)
			return !converted, err
		},
		BrowserSession: func(context.Context) (store.BrowserSessionRef, bool) { return r.acting, r.acting.Login != "" },
		ConfirmURL:     func(id uuid.UUID) string { return "https://cipher.example/policy/changes/" + id.String() },
	}
	r.machine = &requests.Machine{Store: st}
	r.service.RequesterOf = r.machine.RequesterOf
	// The double commits the head's own snapshot under the identity of the new rows. The tests of
	// this package read a change's rows and their audit; what a revision's snapshot records, and the
	// audit of each served policy, are the tests of policy and of e2e, which use the real one.
	r.service.Candidate = func(_ context.Context, head policyrev.Head, policies policy.CredentialPolicies) (policyrev.Candidate, error) {
		return policyrev.Candidate{Base: head.Revision, SnapshotDigest: policies.Digest(), ProfileGeneration: head.ProfileGeneration,
			ProfileFileDigest: head.ProfileFileDigest, ConfigurationDigest: head.ConfigurationDigest,
			DescriptorVersion: head.DescriptorVersion, Snapshot: head.Snapshot}, nil
	}
	candidate := policyrev.Candidate{
		Base: 0, SnapshotDigest: "seed", ProfileGeneration: 1, DescriptorVersion: 3, Full: true,
		Snapshot: json.RawMessage(`{"sources":{}}`), Started: time.Now(),
		Conversion: &policyrev.PolicyChange{Name: "github-apps", Author: "broker:conversion", Via: "conversion", Put: rows},
		Persisted:  func(int64, policyrev.Rows) error { return nil },
	}
	head, err := st.CommitPolicyRevision(t.Context(), candidate)
	if err != nil {
		t.Fatalf("seed the policy store: %v", err)
	}
	r.head = head
	_, r.baseAudits = r.counts()
	return r
}

// signIn signs login in to the page, as the sign-in callback does, and makes that session the one
// the service reads. The row is real: the store holds it inside every write transaction.
func (r *rig) signIn(login string) store.BrowserSessionRef {
	r.t.Helper()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		r.t.Fatal(err)
	}
	ref := store.BrowserSessionRef{Hash: sha256.Sum256(secret), Login: login}
	if err := r.st.CreateBrowserSession(r.t.Context(), store.BrowserSignIn{Hash: ref.Hash, Login: login,
		Account: store.IssuerSubject{Issuer: "https://issuer.example", Subject: "sub-" + login},
		Expires: time.Now().Add(time.Hour)}); err != nil {
		r.t.Fatalf("sign %s in to the page: %v", login, err)
	}
	r.acting = ref
	return ref
}

// signOut ends the acting session in the store and leaves the service still reading its ref,
// which is a sign-out between the page's authentication and the write transaction.
func (r *rig) signOut() {
	r.t.Helper()
	if err := r.st.DeleteBrowserSession(r.t.Context(), r.acting.Hash); err != nil {
		r.t.Fatal(err)
	}
}

// counts is the revisions the store holds and the audit rows of changed policy items.
func (r *rig) counts() (revisions, audits int) {
	r.t.Helper()
	if err := r.st.Pool.QueryRow(r.t.Context(), `select (select count(*) from policy_revisions),
		(select count(*) from audit where kind='policy.item.changed')`).Scan(&revisions, &audits); err != nil {
		r.t.Fatal(err)
	}
	return revisions, audits
}

// wroteNothing requires that no revision and no audit row has been written since the fixture.
func (r *rig) wroteNothing(what string) {
	r.t.Helper()
	revisions, audits := r.counts()
	if revisions != 1 || audits != r.baseAudits {
		r.t.Fatalf("%s left %d revisions and %d audit rows; want the fixture's 1 and %d", what, revisions, audits, r.baseAudits)
	}
}

// wrote requires that the change wrote one revision and rows audit rows of its own.
func (r *rig) wrote(what string, revision int64, rows int) {
	r.t.Helper()
	revisions, audits := r.counts()
	if int64(revisions) != revision || audits != r.baseAudits+rows {
		r.t.Fatalf("%s left %d revisions and %d audit rows; want %d revisions and %d audit rows",
			what, revisions, audits, revision, r.baseAudits+rows)
	}
}

func (r *rig) propose(author, via string, file policyfile.File) policyfile.Change {
	r.t.Helper()
	change, err := r.service.Propose(r.t.Context(), author, via, file)
	if err != nil {
		r.t.Fatalf("propose as %s: %v", author, err)
	}
	return change
}

func (r *rig) confirm(change policyfile.Change) policyrev.Head {
	r.t.Helper()
	head, err := r.service.Confirm(r.t.Context(), change.ID, r.acting.Login, change.ReportHash)
	if err != nil {
		r.t.Fatalf("confirm %s: %v", change.ID, err)
	}
	return head
}

// auditActors is the actor of every audit row of a changed policy item, each once.
func (r *rig) auditActors() []string {
	r.t.Helper()
	rows, err := r.st.Pool.Query(r.t.Context(), `select distinct actor from audit where kind='policy.item.changed' order by actor`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var actors []string
	for rows.Next() {
		var actor string
		if err := rows.Scan(&actor); err != nil {
			r.t.Fatal(err)
		}
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return actors
}

// approvers is each approval of a change: its owner and the approver the store recorded.
func (r *rig) approvers(id uuid.UUID) map[string]string {
	r.t.Helper()
	rows, err := r.st.Pool.Query(r.t.Context(), `select owner, approver from policy_change_approvals where change_id=$1`, id)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	approvals := map[string]string{}
	for rows.Next() {
		var owner, approver string
		if err := rows.Scan(&owner, &approver); err != nil {
			r.t.Fatal(err)
		}
		approvals[owner] = approver
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return approvals
}

// refusalOf is the write path's refusal in err, and fails the test when err is none.
func refusalOf(t *testing.T, what string, err error) *Refusal {
	t.Helper()
	var refusal *Refusal
	if err == nil {
		t.Fatalf("%s was accepted; want a refusal", what)
	}
	if !errors.As(err, &refusal) {
		t.Fatalf("%s failed with %v; want a policy refusal", what, err)
	}
	return refusal
}

// requireProblem requires that the refusal names item with reason.
func requireProblem(t *testing.T, what string, refusal *Refusal, item, reason string) {
	t.Helper()
	for _, problem := range refusal.Problems {
		if problem.Item == item && problem.Reason == reason {
			return
		}
	}
	t.Fatalf("%s was refused %s %q with problems %+v; want %s refused %s", what, refusal.Code, refusal.Detail, refusal.Problems, item, reason)
}

// fixtureAppID is the App id of every fixture credential, in its row and in the stored secret that
// the rig answers: a file that wrote another would change a fact of the store (storeFacts).
const fixtureAppID = "109"

// appRows is the fixture: a credential Ada owns, a credential the eng group owns, and the
// administer permit the conversion writes for each owner.
func appRows(extra ...policyrev.PolicyRow) policyrev.Rows {
	rows := policyrev.Rows{
		Credentials: []policyrev.CredentialRow{
			{Name: app, StoreID: "secrets/github-app", Attributes: policyrev.CredentialAttributes{
				Kind: "github-app", Owner: ada, Tier: "agent", AppID: fixtureAppID, Accounts: []string{"acme"},
				Legacy: map[string]string{"type": "github-app"}}},
			{Name: team, StoreID: "secrets/team-app", Attributes: policyrev.CredentialAttributes{
				Kind: "github-app", Owner: eng, Tier: "agent", AppID: fixtureAppID, Accounts: []string{"acme"},
				Legacy: map[string]string{"type": "github-app"}}},
		},
		Policies: []policyrev.PolicyRow{
			permitRow("converted/"+app+"/administer", []string{app},
				`permit (principal == Person::"`+ada+`", action == Action::"administer", resource in Credential::"`+app+`");`),
			permitRow("converted/"+team+"/administer", []string{team},
				`permit (principal in Group::"`+engAddr+`", action == Action::"administer", resource in Credential::"`+team+`");`),
		},
	}
	rows.Policies = append(rows.Policies, extra...)
	return rows
}

func permitRow(id string, credentials []string, text string) policyrev.PolicyRow {
	return policyrev.PolicyRow{ID: id, Effect: "permit", Credentials: credentials, Text: text}
}

// policyFile is a change that puts policies alone.
func policyFile(policies ...policyfile.Policy) policyfile.File {
	return policyfile.File{Format: policyfile.Format, Policies: policies}
}

// rowsAt is the policy store's rows at one revision.
func (r *rig) rowsAt(revision int64) policyrev.Rows {
	r.t.Helper()
	rows, err := store.ReadPolicyRows(r.t.Context(), r.st.Pool, revision)
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

// snapshotAt is those rows compiled, which is what a decision reads.
func (r *rig) snapshotAt(revision int64) *cedarpolicy.Snapshot {
	r.t.Helper()
	snapshot, err := cedarpolicy.NewSnapshot(revision, r.rowsAt(revision))
	if err != nil {
		r.t.Fatal(err)
	}
	return snapshot
}
