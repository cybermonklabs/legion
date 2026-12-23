package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A reader in a transaction judges whether an architect holds its role for the owner walk by the
// claim the store records (ArchitectRuns), since it has no machine to ask, by the walk's one rule
// (WalkHolds): a claim that failed, and an issue with no claim at all, hold no role; nor does a
// claim whose session ended, which leaves it queued over the session it kept, while no start that
// brings it work is queued, since nothing starts it before its next start; a claim that is coming
// up or at work holds it, and so does a queued claim whose session ended with a start of it
// queued, or that never launched and so records no session. A start queued for news alone brings
// no work, so it holds nothing. A claim the project release stopped holds it too, with no start
// queued, since the daemon's next boot starts the claim as the release left it. The read covers
// the issues of the tree it is given and no other, so the architect of an issue outside it holds
// no role for this walk, whatever its claim says.
func TestAnArchitectHoldsItsRoleInATransactionByTheClaimTheStoreRecords(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := "LEGION-1"
	cases := []struct {
		name    string
		issue   string
		state   supervise.ClaimState
		session string
		// start queues a start of the architect: one that brings it work, or one for news alone.
		start, news bool
		// released marks the claim stopped by the project release (claims.release_stopped).
		released bool
		holds    bool
	}{
		{name: "a failed claim", issue: "LEGION-2", state: supervise.StateFailed, session: "ses-2"},
		{name: "no claim", issue: "LEGION-4"},
		{name: "a claim whose session ended", issue: "LEGION-7", state: supervise.StateQueued, session: "ses-7"},
		{name: "a claim whose session ended, a start of it queued", issue: "LEGION-11", state: supervise.StateQueued, session: "ses-11", start: true, holds: true},
		{name: "a claim whose session ended, a start for news alone queued", issue: "LEGION-12", state: supervise.StateQueued, session: "ses-12", news: true},
		{name: "a queued claim that never launched", issue: "LEGION-13", state: supervise.StateQueued, holds: true},
		{name: "a claim the project release stopped", issue: "LEGION-14", state: supervise.StateQueued, session: "ses-14", released: true, holds: true},
		{name: "a working claim", issue: "LEGION-8", state: supervise.StateWorking, session: "ses-8", holds: true},
		{name: "a ready claim", issue: "LEGION-9", state: supervise.StateReady, session: "ses-9", holds: true},
		{name: "a launching claim", issue: "LEGION-10", state: supervise.StateLaunching, holds: true},
	}
	tree := map[string]Issue{root: {Key: root, Tree: root, Generation: 1}}
	for _, tc := range cases {
		tree[tc.issue] = Issue{Key: tc.issue, Tree: root, Parent: &root, Generation: 1}
		if tc.start || tc.news {
			start := SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: 1, Task: "plan it"}
			if tc.news {
				start.Task, start.News = "", true
			}
			row, err := NewOutboxRow(tc.issue, start, time.Now().UTC())
			must(t, err)
			inTx(t, st, func(tx pgx.Tx) { must(t, records.Enqueue(ctx, tx, row)) })
		}
		if tc.state == "" {
			continue
		}
		c := supervise.Claim{Token: architectToken(t, tc.issue), Project: "legion", Tree: root, Issue: tc.issue, Role: claim.RoleArchitect, Generation: 1,
			State: tc.state, Session: tc.session, ProjectReleaseStopped: tc.released}
		if tc.session != "" {
			c.SessionFile = "/sessions/" + tc.session + ".jsonl"
		}
		must(t, claimWritten(st.PutClaim(ctx, c)))
	}
	outside := "LEGION-50"
	must(t, claimWritten(st.PutClaim(ctx, supervise.Claim{Token: architectToken(t, outside), Project: "legion", Tree: outside,
		Issue: outside, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateWorking})))

	inTx(t, st, func(tx pgx.Tx) {
		runs, err := ArchitectRuns(ctx, records, tx, "legion", tree)
		if err != nil {
			t.Fatalf("read the architect claims of the tree: %v", err)
		}
		for _, tc := range cases {
			if got := runs(architectToken(t, tc.issue)); got != tc.holds {
				t.Errorf("%s (%s, session %q) holds its role = %t, want %t", tc.name, tc.state, tc.session, got, tc.holds)
			}
		}
		if runs(architectToken(t, outside)) {
			t.Errorf("the working architect of %s, an issue outside the tree read, holds its role for the walk, want it not read", outside)
		}
	})
}

// An issue whose key makes no claim token has no architect and owns nothing (TreeByKey), so the
// owner walk that starts at it ends at the tree root, from the issue or from its parent: not at
// its own key, which names no claim, and not at the architect above it, though that one holds its
// role.
func TestAWalkFromAnIssueWhoseKeyMakesNoClaimTokenEndsAtTheTreeRoot(t *testing.T) {
	root, parent, keyless := "LEGION-1", "LEGION-2", "legion-3"
	start := Issue{Key: keyless, Tree: root, Parent: &parent}
	tree := TreeByKey([]Issue{{Key: root, Tree: root}, {Key: parent, Tree: root, Parent: &root}, start})
	runs := func(token claim.Token) bool {
		return token == architectToken(t, root) || token == architectToken(t, parent)
	}
	for _, fromParent := range []bool{false, true} {
		got, err := OwningArchitect("legion", tree, start, fromParent, runs)
		if want := architectToken(t, root); err != nil || got != want {
			t.Errorf("the walk from %s (from its parent: %t) ends at %s, %v; want the tree root's %s", keyless, fromParent, got, err, want)
		}
	}
}

// architectToken is the claim token of issue's architect in project legion.
func architectToken(t *testing.T, issue string) claim.Token {
	t.Helper()
	token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token of %s's architect: %v", issue, err)
	}
	return token
}
