package api

// Review controls for cybermonklabs/legion#11501 at 97b90836 (deep review). Not for merge.

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const review11501PartBranch, review11501WholeBranch = "legion/GATE-1-p1", "legion/GATE-1"

// review11501PartRig is the part rig of TestTheGateAtAHeadPlacesBranchesOnlyOnClaimedPullRequests:
// #70 open on the part branch, #71 the whole issue, #72 a merged part with p1 passed, w1 passed at
// #71. With #70 read as GATE-1's part, w1 is not yet due and #71 is not ready.
func review11501PartRig(t *testing.T) gateRig {
	t.Helper()
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+review11501PartBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, review11501PartBranch, headCommit, nil)
	r.head(t, 71, review11501WholeBranch, newHeadCommit, nil)
	r.head(t, 72, review11501PartBranch, ciEachHeadH3, nil)
	r.pass(t, "p1", ciEachHeadH3)
	merged := time.Now()
	r.head(t, 72, review11501PartBranch, ciEachHeadH3, &merged)
	r.pass(t, "w1", newHeadCommit)
	if results, readiness := r.readinessAt(t, newHeadCommit, 71); readiness.Ready {
		t.Fatalf("control: with #70 read as GATE-1's part, w1 stood at #71: results=%+v readiness=%+v", results, readiness)
	}
	return r
}

func (r gateRig) review11501Exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.served.deps.Store.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// TestReview11501UnreadPartClaimKeepsTheWholeCheckOut is the 8bc61567 control, unchanged.
func TestReview11501UnreadPartClaimKeepsTheWholeCheckOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, unread string }{
		{"link read owed", `insert into pull_request_link_reads (repo, number, generation, due_at)
			values ('acme/widgets', 70, nextval('pull_request_link_read_generations'), clock_timestamp())`},
		{"attribution not stamped", `update pull_request_heads set checked_at = null where repo = 'acme/widgets' and number = 70`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := review11501PartRig(t)
			r.review11501Exec(t, row.unread)
			if results, readiness := r.readinessAt(t, newHeadCommit, 71); readiness.Ready {
				t.Fatalf("an unread claim of open part #70 let w1 stand at #71: results=%+v readiness=%+v", results, readiness)
			}
		})
	}
}

// TestReview11501StaleLineClaimKeepsTheWholeCheckOut: #70 claimed GATE-1 on a standalone line at
// an earlier head; its broad attribution names another issue, as a branch key does. After a push
// whose body the window has not read yet, its claim is unread, not "no issue", so w1 must stay out.
func TestReview11501StaleLineClaimKeepsTheWholeCheckOut(t *testing.T) {
	t.Parallel()
	r := review11501PartRig(t)
	other := issueInRepository(t, r.handler, "OTHER", r.repo, "The issue the branch names")
	r.review11501Exec(t, `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`)
	r.review11501Exec(t, `update pull_request_heads set issue_key = $1 where repo = 'acme/widgets' and number = 70`, other.Key)
	r.review11501Exec(t, `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key)
		select repo, number, head_sha, event_at, $1 from pull_request_heads where repo = 'acme/widgets' and number = 70`, r.issue)
	if results, readiness := r.readinessAt(t, newHeadCommit, 71); readiness.Ready {
		t.Fatalf("control: #70's current line claim of %s must keep w1 out: results=%+v readiness=%+v", r.issue, results, readiness)
	}
	// A push the window has not read: the head moves, the stamp clears, the claim row stays at the old head.
	r.review11501Exec(t, `update pull_request_heads set head_sha = $1, checked_at = null where repo = 'acme/widgets' and number = 70`,
		"7070707070707070707070707070707070707070")
	if results, readiness := r.readinessAt(t, newHeadCommit, 71); readiness.Ready {
		t.Fatalf("an unread (stale) line claim of open part #70 let w1 stand at #71: results=%+v readiness=%+v", results, readiness)
	}
}

// TestReview11501LineClaimDerivesTheClaimedIssuesCIAtItsHead is the 8bc61567 control with the
// claim stored where 97b90836 reads it (merge_bot_pull_request_claims).
func TestReview11501LineClaimDerivesTheClaimedIssuesCIAtItsHead(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, ciEachHeadVerification)
	ctx := t.Context()
	evidence := mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	if got, err := r.gate.ResultsAt(ctx, r.issue, headCommit, r.repo, r.base, 70, evidence); err != nil || len(got.Failing) != 0 {
		t.Fatalf("control: #70 attributed and linked to %s answers %+v (%v); want c1 passing", r.issue, got, err)
	}
	other := issueInRepository(t, r.handler, "OTHER", r.repo, "The issue the branch names")
	r.review11501Exec(t, `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`)
	r.review11501Exec(t, `update pull_request_heads set issue_key = $1, head_ref = 'legion/OTHER-1' where repo = 'acme/widgets' and number = 70`, other.Key)
	r.review11501Exec(t, `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key)
		select repo, number, head_sha, event_at, $1 from pull_request_heads where repo = 'acme/widgets' and number = 70`, r.issue)
	if got, err := r.gate.ResultsAt(ctx, r.issue, headCommit, r.repo, r.base, 70, evidence); err != nil || len(got.Failing) != 0 {
		t.Fatalf("the bot's claimed issue %s answers %+v (%v) at its claimed head #70; want c1 passing from the snapshot", r.issue, got, err)
	}
}
