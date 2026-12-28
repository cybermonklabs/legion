package policywrite

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// bobsPermit lets Bob use Ada's credential at the automatic kind: a permit for a principal no
// record of the fixture has seen, on a credential Bob does not own.
const bobsPermit = `permit (principal == Person::"` + bob + `", action == Action::"use", resource == Credential::"` + app + `") when { context.decision == "automatic" };`

// bobAdministers is the permit that lets Bob author a change of a credential he does not own.
// The authority is an AND: administer says who may author a change, and ownership says whose word
// it needs before it applies, so a non-owner reaches the waiting state only by holding this.
func bobAdministers(credential string) policyrev.PolicyRow {
	return permitRow("team/"+credential+"/bob-administers", []string{credential},
		`permit (principal == Person::"`+bob+`", action == Action::"administer", resource in Credential::"`+credential+`");`)
}

// TestNonOwnerChangeWaitsForTheOwner requires a non-owner's browser-confirmed permit to wait for
// the credential's owner, and to apply once that owner has approved it. Each step reads the exact
// item set, the revision, the audit rows and what the policy then decides together, and the
// authorized path is shown before and after the refusal. The control is in the same test: a build
// that applies such a change before its owner approves applies it at the first confirmation, and
// the test fails on it.
func TestNonOwnerChangeWaitsForTheOwner(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows(bobAdministers(app)))
	if before := r.decides(app, bob); before != "deny: no-policy-permits" {
		t.Fatalf("before the change the fixture decides %s for %s; want a denial", before, bob)
	}
	r.signIn(bob)
	change := r.propose(bob, "command", policyFile(policyfile.Policy{ID: "team/bob-use", Text: bobsPermit}))
	if !slices.Equal(change.OwnersWaiting, []string{ada}) {
		t.Fatalf("the change waits for %v; want the credential's owner %s", change.OwnersWaiting, ada)
	}

	_, err := r.service.Confirm(t.Context(), change.ID, bob, change.ReportHash)
	if refusal := refusalOf(t, "a non-owner's confirm", err); refusal.Code != "POLICY_OWNERS_WAITING" {
		t.Fatalf("a non-owner's confirm was refused %s; want POLICY_OWNERS_WAITING", refusal.Code)
	}
	r.wroteNothing("a non-owner's confirm before the owner approved")
	if during := r.decides(app, bob); during != "deny: no-policy-permits" {
		t.Fatalf("after the refusal the policy decides %s for %s; want the denial to stand", during, bob)
	}

	owner := r.signIn(ada)
	if err := r.service.Approve(t.Context(), change.ID, ada, change.ReportHash); err != nil {
		t.Fatalf("the owner's approval: %v", err)
	}
	if got := r.approvers(change.ID); got[ada] != owner.Login {
		t.Fatalf("the approvals are %v; want %s recorded as the approver of %s's own owner slot", got, owner.Login, ada)
	}
	r.wroteNothing("an approval")

	r.signIn(bob)
	head := r.confirm(change)
	if head.Revision != 2 {
		t.Fatalf("the approved change committed revision %d; want 2", head.Revision)
	}
	if items := r.appliedItems(change.ID); !slices.Equal(items, []string{"put policy team/bob-use"}) {
		t.Fatalf("the change applied the items %v; want its one policy alone", items)
	}
	r.wrote("the approved change", 2, 1)
	if after := r.decides(app, bob); after != "automatic: team/bob-use" {
		t.Fatalf("after the change the policy decides %s for %s; want the permit to decide it", after, bob)
	}
}

// TestControlAppliesANonOwnersChangeEarly is the control of the test above, run against the same
// rule: with the approvals dropped, the non-owner's first confirmation applies the change. If this
// build ever behaved so, the test above would pass while the protection was gone.
func TestControlAppliesANonOwnersChangeEarly(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows(bobAdministers(app)))
	r.service.hooks.ApplyWithoutApprovals = true
	r.signIn(bob)
	change := r.propose(bob, "command", policyFile(policyfile.Policy{ID: "team/bob-use", Text: bobsPermit}))
	if _, err := r.service.Confirm(t.Context(), change.ID, bob, change.ReportHash); err != nil {
		t.Fatalf("the control refused the change too, so the test above proves nothing: %v", err)
	}
	r.wrote("the control's early apply", 2, 1)
	if after := r.decides(app, bob); after != "automatic: team/bob-use" {
		t.Fatalf("the control applied nothing effective: %s", after)
	}
}

// TestSignOutBeforeTransactionAppliesNothing ends the browser session after the page has
// authenticated the request and before the write transaction opens. The confirm and the approve
// each fail, nothing is written, the change stays pending, and the same calls with no session at
// all are refused. The authorized path is shown after each refusal: a fresh sign-in applies it.
func TestSignOutBeforeTransactionAppliesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows(bobAdministers(app)))
	r.signIn(bob)
	change := r.propose(bob, "command", policyFile(policyfile.Policy{ID: "team/bob-use", Text: bobsPermit}))

	r.signIn(ada)
	r.service.hooks.BeforeTransaction = func(context.Context) { r.signOut() }
	if err := r.service.Approve(t.Context(), change.ID, ada, change.ReportHash); refusalOf(t, "an approve after a sign-out", err).Code != "POLICY_BROWSER_SESSION_REQUIRED" {
		t.Fatalf("an approve after a sign-out answered %v; want the ended session to refuse it", err)
	}
	if got := r.approvers(change.ID); len(got) != 0 {
		t.Fatalf("an approve after a sign-out recorded %v", got)
	}
	r.wroteNothing("an approve after a sign-out")

	r.service.hooks.BeforeTransaction = nil
	r.signIn(ada)
	if err := r.service.Approve(t.Context(), change.ID, ada, change.ReportHash); err != nil {
		t.Fatalf("the owner's approval after signing in again: %v", err)
	}

	r.signIn(bob)
	r.service.hooks.BeforeTransaction = func(context.Context) { r.signOut() }
	_, err := r.service.Confirm(t.Context(), change.ID, bob, change.ReportHash)
	if err == nil {
		t.Fatal("a confirm after a sign-out applied the change")
	}
	r.wroteNothing("a confirm after a sign-out")
	if state := r.stateOf(change.ID); state != "pending" {
		t.Fatalf("after the sign-out the change is %s; want it still pending", state)
	}

	r.service.hooks.BeforeTransaction = nil
	r.signIn(bob)
	head := r.confirm(change)
	if head.Revision != 2 {
		t.Fatalf("the change committed revision %d after a fresh sign-in; want 2", head.Revision)
	}
	r.wrote("the change confirmed under a live session", 2, 1)
}

// TestViewConcealsChangesOfOthers requires a viewer who is neither the author nor an owner to get
// exactly the answer an unknown id gets, and a group owner's member who left the group to get the
// same, while the author and a current member still read it.
func TestViewConcealsChangesOfOthers(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows(bobAdministers(team)))
	r.signIn(bob)
	permit := `permit (principal == Person::"` + bob + `", action == Action::"use", resource == Credential::"` + team + `") when { context.decision == "automatic" };`
	change := r.propose(bob, "command", policyFile(policyfile.Policy{ID: "team/bob-team", Text: permit}))
	if !slices.Equal(change.OwnersWaiting, []string{eng}) {
		t.Fatalf("the change waits for %v; want the owning group %s", change.OwnersWaiting, eng)
	}
	for _, viewer := range []string{bob, carol} {
		if _, err := r.service.View(t.Context(), change.ID, viewer); err != nil {
			t.Fatalf("%s cannot read the change they are party to: %v", viewer, err)
		}
	}
	if _, err := r.service.View(t.Context(), change.ID, ada); !errors.Is(err, policyfile.ErrChangeNotFound) {
		t.Fatalf("a viewer who is neither the author nor an owner got %v; want %v", err, policyfile.ErrChangeNotFound)
	}
	unknown, err := r.service.View(t.Context(), uuid.New(), ada)
	if !errors.Is(err, policyfile.ErrChangeNotFound) || unknown.ID != uuid.Nil {
		t.Fatalf("an unknown id answered %+v, %v; want the same %v", unknown, err, policyfile.ErrChangeNotFound)
	}
	r.groups.members[engAddr] = nil
	if _, err := r.service.View(t.Context(), change.ID, carol); !errors.Is(err, policyfile.ErrChangeNotFound) {
		t.Fatalf("a member removed from the owning group got %v; want %v", err, policyfile.ErrChangeNotFound)
	}
}

// TestCreateRowOnlyForTheSecretsOwnOwner is the creation rule on each of its three cases, with the
// control that drops the stored owner tag check in the same test.
func TestCreateRowOnlyForTheSecretsOwnOwner(t *testing.T) {
	t.Parallel()
	const widgets = "WIDGETS_APP"
	newRow := func(owner string) policyfile.File {
		return policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{{
			Name: widgets, StoreID: "secrets/" + widgets, Attributes: policyrev.CredentialAttributes{
				Kind: "github-app", Owner: owner, Tier: "agent", AppID: fixtureAppID, Accounts: []string{"acme"},
				Legacy: map[string]string{"type": "github-app"}}}}}
	}
	t.Run("its own owner gets the row", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, appRows())
		r.owners[widgets] = ada
		r.signIn(ada)
		change := r.propose(ada, "api", newRow(ada))
		if len(change.OwnersWaiting) != 0 {
			t.Fatalf("the owner's own row waits for %v", change.OwnersWaiting)
		}
		if head := r.confirm(change); head.Revision != 2 {
			t.Fatalf("the row committed revision %d; want 2", head.Revision)
		}
		if items := r.appliedItems(change.ID); !slices.Equal(items, []string{"put credential " + widgets}) {
			t.Fatalf("the change applied %v; want its one credential row", items)
		}
		r.wrote("the owner's own row", 2, 1)
	})
	t.Run("another person's secret is refused", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, appRows())
		r.owners[widgets] = bob
		r.signIn(ada)
		_, err := r.service.Propose(t.Context(), ada, "api", newRow(ada))
		refusal := refusalOf(t, "a row of another person's secret", err)
		if refusal.Code != "POLICY_NOT_ADMINISTERED" || !slices.Contains(refusal.Items, "credential "+widgets) ||
			!strings.Contains(refusal.Detail, ReasonCreateNotOwner) {
			t.Fatalf("a row of %s's secret was refused %s %q %v; want POLICY_NOT_ADMINISTERED naming the credential and the reason %s",
				bob, refusal.Code, refusal.Detail, refusal.Items, ReasonCreateNotOwner)
		}
		r.wroteNothing("a row of another person's secret")

		// The same secret's own owner is refused a row whose owner is someone else.
		r.signIn(bob)
		_, err = r.service.Propose(t.Context(), bob, "api", newRow(ada))
		if refusal := refusalOf(t, "a row whose owner differs from the tag", err); refusal.Code != "POLICY_NOT_ADMINISTERED" {
			t.Fatalf("a row whose owner differs from the tag was refused %s", refusal.Code)
		}
		r.wroteNothing("a row whose owner differs from the tag")

		// The control: with the tag check dropped, Ada gets the row of Bob's secret.
		r.service.hooks.SkipStoredOwnerCheck = true
		r.signIn(ada)
		change := r.propose(ada, "api", newRow(ada))
		if head := r.confirm(change); head.Revision != 2 {
			t.Fatalf("the control committed revision %d; want it to save the row the rule refuses", head.Revision)
		}
		r.wrote("the control's row of another person's secret", 2, 1)
	})
	t.Run("a group's secret is its members'", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, appRows())
		r.owners[widgets] = eng
		// The non-member is refused the row while no row exists: once one does, a change of it is
		// an edit, which waits for its owner rather than being refused (the creation rule governs the
		// creation alone).
		r.signIn(ada)
		_, err := r.service.Propose(t.Context(), ada, "api", newRow(eng))
		if refusal := refusalOf(t, "a non-member's row of the group's secret", err); refusal.Code != "POLICY_NOT_ADMINISTERED" {
			t.Fatalf("a non-member's row was refused %s; want POLICY_NOT_ADMINISTERED", refusal.Code)
		}
		r.wroteNothing("a non-member's row of the group's secret")

		r.signIn(carol)
		change := r.propose(carol, "api", newRow(eng))
		if head := r.confirm(change); head.Revision != 2 {
			t.Fatalf("a member's row committed revision %d; want 2", head.Revision)
		}
		if items := r.appliedItems(change.ID); !slices.Equal(items, []string{"put credential " + widgets}) {
			t.Fatalf("the member's row applied %v; want its one credential row", items)
		}
		r.wrote("a member's row of the group's secret", 2, 1)
	})
}

// decides is what the live revision answers for login asking for name, read the way a grant's own
// decision reads it.
func (r *rig) decides(name, login string) string {
	r.t.Helper()
	head, err := r.st.PolicyHead(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	rows, err := store.ReadPolicyRows(r.t.Context(), r.st.Pool, head.Revision)
	if err != nil {
		r.t.Fatal(err)
	}
	snapshot, err := cedarpolicy.NewSnapshot(head.Revision, rows)
	if err != nil {
		r.t.Fatal(err)
	}
	decision, err := snapshot.Decide(policy.ActionUse, name, policy.Requester{Person: true, Operator: login},
		policy.Lifetime{Seconds: 60}, policy.Target{}, false, r.groups)
	if err != nil {
		return "error: " + err.Error()
	}
	if decision.Kind == "" {
		return "deny: " + decision.Reason
	}
	return decision.Kind + ": " + strings.Join(decision.Policies, " ")
}

// appliedItems is the audit rows the applied change wrote, as "<op> <item> <key>", sorted.
func (r *rig) appliedItems(id uuid.UUID) []string {
	r.t.Helper()
	rows, err := r.st.Pool.Query(r.t.Context(), `select detail->>'op', detail->>'item', detail->>'key'
		from audit where kind='policy.item.changed' and detail->>'change_id'=$1`, id.String())
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var items []string
	for rows.Next() {
		var op, item, key string
		if err := rows.Scan(&op, &item, &key); err != nil {
			r.t.Fatal(err)
		}
		items = append(items, op+" "+item+" "+key)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(items)
	return items
}

// stateOf is the state the store holds a change in.
func (r *rig) stateOf(id uuid.UUID) string {
	r.t.Helper()
	rec, err := r.st.PolicyChange(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return rec.State
}

// TestNamingYourselfOwnerAdministersNothing requires the authority to be read from the revision
// the change was made on: a person who writes themselves in as the owner of an existing
// credential administers nothing by saying so, and is refused at the gate rather than held
// pending in front of its real owner.
func TestNamingYourselfOwnerAdministersNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	r.signIn(bob)
	grab := newCredential(app, bob)
	grab.Credentials[0].StoreID = "secrets/github-app"
	_, err := r.service.Propose(t.Context(), bob, "api", grab)
	refusal := refusalOf(t, "a non-owner writing themselves in as owner", err)
	if refusal.Code != "POLICY_NOT_ADMINISTERED" || !slices.Contains(refusal.Items, "credential "+app) {
		t.Fatalf("a non-owner writing themselves in as owner was refused %s %q %v; want POLICY_NOT_ADMINISTERED naming the credential", refusal.Code, refusal.Detail, refusal.Items)
	}
	r.wroteNothing("a non-owner writing themselves in as owner")
	if changes := r.changeRows(); changes != 1 {
		t.Fatalf("the refused change left %d change rows; want the fixture's 1, with nothing pending in front of %s", changes, ada)
	}
	if owner := r.ownerOf(app); owner != ada {
		t.Fatalf("%s is owned by %s; want %s", app, owner, ada)
	}
}

// TestConfirmTakesThePersonLockBeforeTheHead holds a person's session and then the policy head's
// share lock in one transaction — the order a page decision takes today (requests' decision, then
// its fence) — and requires a real Confirm beside it to finish. A write path that took the head
// first would hold it while waiting for the person's lock, and the two would deadlock.
//
// It writes that order in SQL and runs no page decision, so it cannot see the page's own order
// change: it pins Confirm's side of the pair. The pair with the real decision is
// TestConfirmBesidePageDecisionNoDeadlock, which needs a requests.Machine.
//
// The two really overlap: the Confirm is released only once Postgres reports it blocked on this
// transaction's lock, so a build that ran them one after the other cannot pass this.
func TestConfirmTakesThePersonLockBeforeTheHead(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	session := r.signIn(ada)
	change := r.propose(ada, "api", policyFile(policyfile.Policy{ID: "team/lifetime", Text: validLifetime}))

	page, err := r.st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = page.Rollback(context.Background()) }()
	if err := store.HoldBrowserSessionTx(t.Context(), page, session, time.Now()); err != nil {
		t.Fatalf("the page decision's hold of the person's session: %v", err)
	}

	confirmed := make(chan error, 1)
	go func() {
		_, err := r.service.Confirm(context.Background(), change.ID, ada, change.ReportHash)
		confirmed <- err
	}()
	storetest.AwaitLockWaiters(t, r.st.Pool, page, 1)

	if err := page.QueryRow(t.Context(), `select 1 from policy_head where singleton for share`).Scan(new(int)); err != nil {
		t.Fatalf("the page decision's share of the policy head beside a confirm: %v", err)
	}
	if err := page.Commit(t.Context()); err != nil {
		t.Fatalf("the page decision could not commit beside a confirm: %v", err)
	}
	if err := <-confirmed; err != nil {
		t.Fatalf("the confirm beside a page decision: %v", err)
	}
	r.wrote("the confirm that ran beside the person's lock", 2, 1)
}
