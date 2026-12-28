package policy_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	bobLogin = "bob@example.com"

	// extraPolicy is a policy a change adds beside rows it writes again as they were, since a change
	// that leaves every row the same is no change. It refuses nothing a test asks for.
	extraPolicy = "team/extra"
)

// waitingRig is redirectRig with every broker from here on at the present time. A broker sets the
// deadline of a request that waits by its own clock, and a decision reads that deadline by the
// database's. The rig's clock stands still in the past, so by it a request has expired before anybody
// can approve it.
func waitingRig(t *testing.T) (*revisionRig, heldGrant) {
	t.Helper()
	r, held := redirectRig(t)
	r.clock = clocktest.New(time.Now())
	return r, held
}

// asked is what m answers a new session of login for name.
func asked(t *testing.T, r *revisionRig, m *requests.Machine, login, name string) (requests.Request, heldGrant) {
	t.Helper()
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, login)
	request, err := m.Create(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, name), "")
	if err != nil {
		t.Fatalf("%s asks for %s: %v", login, name, err)
	}
	held := heldGrant{enrollment: enrollment}
	if request.GrantID != nil {
		held.id = *request.GrantID
	}
	return request, held
}

// rowsOf is the rows of the App name in rows: its credential, its profile of the same name and the
// policies on it alone.
func rowsOf(rows policyrev.Rows, name string) policyrev.Rows {
	var own policyrev.Rows
	for _, row := range rows.Credentials {
		if row.Name == name {
			own.Credentials = append(own.Credentials, row)
		}
	}
	for _, row := range rows.Profiles {
		if row.Name == name {
			own.Profiles = append(own.Profiles, row)
		}
	}
	for _, row := range rows.Policies {
		if slices.Equal(row.Credentials, []string{name}) {
			own.Policies = append(own.Policies, row)
		}
	}
	return own
}

// without is rows with none of keys, which it answers as removed.
func without(rows policyrev.Rows, own policyrev.Rows) (left policyrev.Rows, removed []policyrev.RowKey) {
	gone := func(item, key string) bool { return slices.Contains(removed, policyrev.RowKey{Item: item, Key: key}) }
	for _, row := range own.Credentials {
		removed = append(removed, policyrev.RowKey{Item: "credential", Key: row.Name})
	}
	for _, row := range own.Profiles {
		removed = append(removed, policyrev.RowKey{Item: "profile", Key: row.Name})
	}
	for _, row := range own.Policies {
		removed = append(removed, policyrev.RowKey{Item: "policy", Key: row.ID})
	}
	left.Credentials = slices.DeleteFunc(slices.Clone(rows.Credentials), func(row policyrev.CredentialRow) bool { return gone("credential", row.Name) })
	left.Profiles = slices.DeleteFunc(slices.Clone(rows.Profiles), func(row policyrev.ProfileRow) bool { return gone("profile", row.Name) })
	left.Policies = slices.DeleteFunc(slices.Clone(rows.Policies), func(row policyrev.PolicyRow) bool { return gone("policy", row.ID) })
	return left, removed
}

// requireGrantEnded requires that the store holds grant as ended by actor for reason at revision, in
// one audit row, as it holds a grant that a release ended.
func requireGrantEnded(t *testing.T, r *revisionRig, grant, actor, reason string, revision policyrev.Head) {
	t.Helper()
	var revokedBy, audited, why, at string
	var rows int
	if err := r.st.Pool.QueryRow(t.Context(), `select coalesce(g.revoked_by, ''), count(a.id),
			coalesce(min(a.actor), ''), coalesce(min(a.detail->>'reason'), ''), coalesce(min(a.detail->>'policy_revision'), '')
		from grants g left join audit a on a.grant_id = g.id and a.kind = 'grant.revoked' where g.id = $1 group by g.id`, grant).
		Scan(&revokedBy, &rows, &audited, &why, &at); err != nil {
		t.Fatal(err)
	}
	if revokedBy != actor || rows != 1 || audited != actor || why != reason || at != revision.RevisionString() {
		t.Errorf("the grant is ended by %q in %d audit rows, by %q for %q at revision %q; want one row by %q for %q at %s",
			revokedBy, rows, audited, why, at, actor, reason, revision.RevisionString())
	}
}

// TestARecreatedProfileInheritsNothing: a profile that leaves the policy and comes back as the same
// row, to the last byte, is a new profile. NOBODY USES A GRANT OR A REQUEST OF IT WHILE IT IS GONE,
// and no broker loads the policy between the two changes, so nothing but the change that took it away
// can end them. The grants of before, one made before the conversion and one after, are refused for
// good. The request that waited can no longer be approved, though the page it was shown on is still
// true of the row. A new request is decided by the policy, as the first ever was. Another App's
// grant goes on throughout.
//
// The last row is the control: a change that writes the same rows again, and takes none away, ends
// nothing, and there the same request is approved.
//
// The test fails under the source mutant policy-removal-ends-nothing.
func TestARecreatedProfileInheritsNothing(t *testing.T) {
	t.Parallel()
	const ada = "ada@example.com"
	type change = policyrev.PolicyChange
	for _, tc := range []struct {
		name string
		away func(original policyrev.Rows) (change, policyrev.Rows)
		how  string // how the name went, and "" where it did not
	}{
		{"its profile is removed", func(original policyrev.Rows) (change, policyrev.Rows) {
			left, removed := without(original, policyrev.Rows{Profiles: rowsOf(original, convertedApp).Profiles})
			return change{Removed: removed}, left
		}, "removed from the policy"},
		{"its credential is removed with all that is its own", func(original policyrev.Rows) (change, policyrev.Rows) {
			left, removed := without(original, rowsOf(original, convertedApp))
			return change{Removed: removed}, left
		}, "removed from the policy"},
		{"its profile moves to another credential", func(original policyrev.Rows) (change, policyrev.Rows) {
			own := rowsOf(original, convertedApp).Profiles
			moved := own[0]
			moved.Credential = secondApp
			left, _ := without(original, policyrev.Rows{Profiles: own})
			left.Profiles = append(left.Profiles, moved)
			return change{Put: policyrev.Rows{Profiles: []policyrev.ProfileRow{moved}}}, left
		}, "moved to another credential"},
		{"its rows are written again as they were", func(original policyrev.Rows) (change, policyrev.Rows) {
			put, left := rowsOf(original, convertedApp), original
			extra := policyrev.PolicyRow{ID: extraPolicy, Effect: "forbid", Credentials: []string{convertedApp},
				Text: `forbid (principal, action == Action::"use", resource == Profile::"` + convertedApp +
					`") when { context.target has repository && context.target.repository == GitHubRepository::"acme/other" };`}
			put.Policies = append(put.Policies, extra)
			left.Policies = append(slices.Clone(left.Policies), extra)
			return change{Put: put}, left
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, unconverted := waitingRig(t)
			m := r.machineOf(storeBroker(t, r, redirectProfiles(t)))
			_, converted := asked(t, r, m, ada, convertedApp)
			_, unrelated := asked(t, r, m, graceOwner, secondApp)
			waiting, _ := asked(t, r, m, bobLogin, convertedApp)
			if waiting.State != "pending" || waiting.RecordID == nil {
				t.Fatalf("%s's request for %s is answered %+v; want it to wait for %s", bobLogin, convertedApp, waiting, ada)
			}
			for what, grant := range map[string]heldGrant{"before the conversion": unconverted, "after it": converted, "of another App": unrelated} {
				if got := releaseOutcome(t, m, grant); got != "policy passed" {
					t.Fatalf("the grant made %s answers %q before any change", what, got)
				}
			}

			original := heldRows(t, r)
			taken, left := tc.away(original)
			away := applyPolicyChange(t, r, taken, left)
			again := change{Put: rowsOf(original, convertedApp)}
			if tc.how == "" {
				again.Removed = []policyrev.RowKey{{Item: "policy", Key: extraPolicy}}
			}
			applyPolicyChange(t, r, again, original)
			m = r.machineOf(storeBroker(t, r, redirectProfiles(t)))

			if got := releaseOutcome(t, m, unrelated); got != "policy passed" {
				t.Errorf("the grant of %s, which no change touched, answers %q", secondApp, got)
			}
			decision, err := r.approve(t.Context(), m, *waiting.RecordID, ada)
			if tc.how == "" {
				for what, grant := range map[string]heldGrant{"before the conversion": unconverted, "after it": converted} {
					if got := releaseOutcome(t, m, grant); got != "policy passed" {
						t.Errorf("the grant made %s answers %q, and its profile never left", what, got)
					}
				}
				if err != nil || decision.State != "granted" {
					t.Errorf("the request that waited is answered %+v, %v; want it granted, since its profile never left", decision, err)
				}
				return
			}
			actor, reason := "human:"+ada, convertedApp+" was "+tc.how
			for what, grant := range map[string]heldGrant{"before the conversion": unconverted, "after it": converted} {
				if got := releaseOutcome(t, m, grant); !strings.HasPrefix(got, "ended: ") {
					t.Errorf("the grant made %s answers %q once the profile is back; want it ended for good", what, got)
				}
				requireGrantEnded(t, r, grant.id, actor, reason, away)
			}
			if !errors.Is(err, requests.ErrTerminal) {
				t.Errorf("the request that waited is approved with %+v, %v once the profile is back; want %v", decision, err, requests.ErrTerminal)
			}
			var state, decidedBy, detail string
			var events, audits int
			if err := r.st.Pool.QueryRow(t.Context(), `select state, coalesce(decided_by, ''), coalesce(decision_detail, ''),
					(select count(*) from credential_request_events e where e.record_id = q.record_id and e.event = 'cancelled' and e.actor = $2),
					(select count(*) from audit a where a.request_id = q.id and a.kind = 'request.cancelled' and a.actor = $2 and a.detail->>'reason' = $3)
				from requests q where id = $1`, waiting.ID, actor, reason).Scan(&state, &decidedBy, &detail, &events, &audits); err != nil {
				t.Fatal(err)
			}
			if state != "cancelled" || decidedBy != actor || detail != reason || events != 1 || audits != 1 {
				t.Errorf("the request that waited is %s by %q for %q, with %d events and %d audit rows; want it cancelled by %q for %q with one of each",
					state, decidedBy, detail, events, audits, actor, reason)
			}
			if state := askState(t, r, m, ada, convertedApp); state != "granted" {
				t.Errorf("a new request of the owner answers %q; want granted", state)
			}
			if state := askState(t, r, m, bobLogin, convertedApp); state != "pending" {
				t.Errorf("a new request of %s answers %q; want pending, as the first was", bobLogin, state)
			}
		})
	}
}

// TestAnApprovalInFlightDoesNotOutliveARemoval: Ada's change takes Grace's profile away while Grace's
// approval of a request for it is being written. The approval holds the request and waits for the
// policy head, which the change holds, and the change wants the request. Both complete: the approval
// first, since the change gives the head up, and then the change, which ends the grant the approval
// made. The change is Ada's so that the two people's own locks do not order them.
//
// The test fails under the source mutant policy-removal-waits-for-a-decision, a build that waits for
// the request with the head held, where Postgres ends one of the two with a deadlock.
func TestAnApprovalInFlightDoesNotOutliveARemoval(t *testing.T) {
	t.Parallel()
	r, _ := waitingRig(t)
	m := r.machineOf(storeBroker(t, r, redirectProfiles(t)))
	waiting, session := asked(t, r, m, bobLogin, secondApp)
	if waiting.State != "pending" || waiting.RecordID == nil {
		t.Fatalf("%s's request for %s is answered %+v; want it to wait for %s", bobLogin, secondApp, waiting, graceOwner)
	}
	type answer struct {
		decision requests.Decision
		err      error
	}
	approved := make(chan answer, 1)
	attempts := 0
	r.st.PolicyChangeFault = func(string) error {
		if attempts++; attempts > 1 {
			return nil
		}
		go func() {
			decision, err := r.approve(t.Context(), m, *waiting.RecordID, graceOwner)
			approved <- answer{decision, err}
		}()
		testwait.Until(t, "the approval to wait for the policy head", func() (int, bool) {
			select {
			case early := <-approved:
				t.Fatalf("the approval answers %+v, %v before it takes the policy head", early.decision, early.err)
			default:
			}
			var held int
			if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database()
				and wait_event_type = 'Lock' and query like '%policy_head%for share%'`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return held, held == 1
		})
		return nil
	}
	original := heldRows(t, r)
	left, removed := without(original, policyrev.Rows{Profiles: rowsOf(original, secondApp).Profiles})
	away := applyPolicyChange(t, r, policyrev.PolicyChange{Removed: removed}, left)
	r.st.PolicyChangeFault = nil

	got := testwait.Receive(t, "the approval's answer", approved)
	if got.err != nil || got.decision.State != "granted" {
		t.Fatalf("the approval answers %+v, %v; want the grant it was making", got.decision, got.err)
	}
	if attempts != 2 {
		t.Errorf("the change was applied in %d attempts; want 2, the first given up for the approval", attempts)
	}
	requireGrantEnded(t, r, got.decision.GrantID, "human:ada@example.com", secondApp+" was removed from the policy", away)
	m = r.machineOf(storeBroker(t, r, redirectProfiles(t)))
	if outcome := releaseOutcome(t, m, heldGrant{id: got.decision.GrantID, enrollment: session.enrollment}); !strings.HasPrefix(outcome, "ended: ") {
		t.Errorf("the grant the approval made answers %q; want it ended with its profile", outcome)
	}
}
