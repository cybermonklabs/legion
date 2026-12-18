package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// mergeRead is a read of #42's merge state at the recorded head, made after the first read.
func mergeRead(after time.Duration, mergeable record.Mergeability, state record.MergeState, reviews *int, checks record.HeadChecks) intake.PullRequestMergeability {
	return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: conflictHead,
		Mergeable: mergeable, MergeState: state, ReviewsRequested: reviews, HeadChecks: checks, ReadAt: firstConflictRead.Add(after)}
}

// none is a count of no open review requests.
var none = new(int)

// nullRead is a read that answers `mergeable` null and `blocked`, with nothing else read.
func nullRead(after time.Duration) intake.PullRequestMergeability {
	return mergeRead(after, record.MergeabilityUnknown, record.MergeStateBlocked, nil, record.HeadChecksUnread)
}

// stallCauses is the cause of each stall notice LEGION-208's record owes.
func stallCauses(t *testing.T, notices []record.StallNoticeState) []record.StallCause {
	t.Helper()
	var causes []record.StallCause
	for _, n := range notices {
		causes = append(causes, n.Cause)
	}
	return causes
}

// mergeBounds is every merge-bound read the outbox holds for LEGION-208, with when it is due.
func mergeBounds(t *testing.T, reads []queuedStallRead) []queuedStallRead {
	t.Helper()
	var bounds []queuedStallRead
	for _, r := range reads {
		if r.read.What == record.StallReadMergeBound {
			bounds = append(bounds, r)
		}
	}
	return bounds
}

// A null `mergeable` that outlives GitHub's computation is told to the phase owner in every phase,
// not only an approved review round: two null reads 90 s apart tell, 89 s apart do not. A computed
// answer resolves it, and alternating `blocked` and `unknown` while null tells it once.
func TestAPersistentNullIsToldToThePhaseOwnerInEveryPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		phase phase.Phase
		role  claim.Role
		held  bool
	}{
		{phase.Implementing, claim.RoleImplementer, false},
		{phase.Testing, claim.RoleTester, false},
		{phase.Testing, claim.RoleTester, true},
		{phase.Merging, claim.RoleMerger, false},
	} {
		name := string(tc.phase)
		if tc.held {
			name = "held from " + name
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, tc.phase, PhaseStatus(tc.phase), record.PullRequest{})
			if tc.held {
				holdFrom(t, pool, "LEGION-208", tc.phase)
			}
			applyRefusingNothing(t, pool, readsAfter(0), nullRead(0))
			applyRefusingNothing(t, pool, readsAfter(89*time.Second), nullRead(89*time.Second))
			if rows := stallRows(t, pool); len(rows) != 0 {
				t.Fatalf("stall notices after two null reads 89 s apart = %+v, want none", rows)
			}
			unknown := mergeRead(90*time.Second, record.MergeabilityUnknown, record.MergeStateUnknown, nil, record.HeadChecksUnread)
			applyRefusingNothing(t, pool, readsAfter(90*time.Second), unknown)
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), nullRead(3*time.Minute))
			row := onlyStallRow(t, pool)
			if row.Stall.Cause != record.StallMergeableNull || row.Role != treeRoleToken(t, "LEGION-208", tc.role) {
				t.Fatalf("stall notice = %+v, want mergeable-null told to the %s", row, tc.role)
			}
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute), mergeRead(4*time.Minute, record.MergeabilityMergeable, record.MergeStateClean, none, record.HeadChecksConcluded))
			if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
				t.Fatalf("stalls after a computed answer = %+v, want none", notices)
			}
		})
	}
}

// One null read with no read after it is told at the bound thirty minutes on, by the bound's own
// row, though no other fact comes: the bound is queued with the null, and a bound applied a moment
// early tells nothing.
func TestALoneNullIsToldAtItsBoundWithNoOtherFact(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	applyRefusingNothing(t, pool, readsAfter(0), nullRead(0))
	bounds := mergeBounds(t, stallReads(t, pool))
	if len(bounds) != 1 || !bounds[0].due.Equal(firstConflictRead.Add(30*time.Minute)) || bounds[0].read.Head != conflictHead {
		t.Fatalf("merge bounds after one null read = %+v, want one due thirty minutes after it", bounds)
	}
	bound := intake.MergeStateBound{Issue: "LEGION-208", Number: 42, Head: conflictHead}
	applyRefusingNothing(t, pool, readsAfter(30*time.Minute-time.Millisecond), bound)
	if rows := stallRows(t, pool); len(rows) != 0 {
		t.Fatalf("stall notices a moment before the bound = %+v, want none", rows)
	}
	applyRefusingNothing(t, pool, readsAfter(30*time.Minute), bound)
	if row := onlyStallRow(t, pool); row.Stall.Cause != record.StallMergeableNull {
		t.Fatalf("stall notice at the bound = %+v, want mergeable-null", row)
	}
}

// A merge-state read that fails with no null and no conflict recorded opens an unread interval:
// later failures keep its start, the bound tells the phase owner the merge state could not be read
// (not that `mergeable` is null), and a read that answers resolves it.
func TestAWhollyUnreadHeadIsToldAtTheBound(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	unread := intake.PullRequestMergeStateUnread{Repo: "sjawhar/legion", Number: 42, HeadSHA: conflictHead, Error: "GitHub answered 403"}
	applyRefusingNothing(t, pool, readsAfter(0), unread)
	applyRefusingNothing(t, pool, readsAfter(10*time.Minute), unread)
	if got := recordedPR(t, pool, "LEGION-208").MergeStall; !got.UnreadSince.Equal(firstConflictRead) {
		t.Fatalf("merge stall after two failed reads = %+v, want unread since the first", got)
	}
	if bounds := mergeBounds(t, stallReads(t, pool)); len(bounds) != 1 || !bounds[0].due.Equal(firstConflictRead.Add(30*time.Minute)) {
		t.Fatalf("merge bounds = %+v, want one at the unread bound", bounds)
	}
	applyRefusingNothing(t, pool, readsAfter(30*time.Minute), intake.MergeStateBound{Issue: "LEGION-208", Number: 42, Head: conflictHead})
	row := onlyStallRow(t, pool)
	if row.Stall.Cause != record.StallMergeStateUnread || row.Role != treeRoleToken(t, "LEGION-208", claim.RoleImplementer) {
		t.Fatalf("stall notice = %+v, want merge-state-unread told to the implementer", row)
	}
	applyRefusingNothing(t, pool, readsAfter(31*time.Minute), mergeRead(31*time.Minute, record.MergeabilityMergeable, record.MergeStateClean, none, record.HeadChecksConcluded))
	pr := recordedPR(t, pool, "LEGION-208")
	if len(pr.StallNotices) != 0 || !pr.MergeStall.UnreadSince.IsZero() {
		t.Fatalf("after a read that answered, stalls %+v and merge stall %+v; want none", pr.StallNotices, pr.MergeStall)
	}
}

// A computed answer that stays incomplete - MERGEABLE and `blocked` with no count of review
// requests - is told at the bound as incomplete evidence, and a complete answer resolves it. A
// complete answer with a check running is no incomplete evidence.
func TestIncompleteEvidenceIsToldAtTheBound(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	incomplete := func(after time.Duration) intake.PullRequestMergeability {
		return mergeRead(after, record.MergeabilityMergeable, record.MergeStateBlocked, nil, record.HeadChecksConcluded)
	}
	applyRefusingNothing(t, pool, readsAfter(0), incomplete(0))
	applyRefusingNothing(t, pool, readsAfter(10*time.Minute), incomplete(10*time.Minute))
	applyRefusingNothing(t, pool, readsAfter(30*time.Minute), intake.MergeStateBound{Issue: "LEGION-208", Number: 42, Head: conflictHead})
	if row := onlyStallRow(t, pool); row.Stall.Cause != record.StallMergeEvidenceIncomplete {
		t.Fatalf("stall notice = %+v, want merge-evidence-incomplete", row)
	}
	applyRefusingNothing(t, pool, readsAfter(31*time.Minute), mergeRead(31*time.Minute, record.MergeabilityMergeable, record.MergeStateBlocked, none, record.HeadChecksRunning))
	pr := recordedPR(t, pool, "LEGION-208")
	if causes := stallCauses(t, pr.StallNotices); len(causes) != 0 || !pr.MergeStall.IncompleteSince.IsZero() {
		t.Fatalf("after a complete answer, stalls %v and merge stall %+v; want none", causes, pr.MergeStall)
	}
}

// two is a count of two open review requests.
var two = func() *int { n := 2; return &n }()

// An approval that stands on the current head and a fresh answer GitHub would not merge from for a
// concrete reason - `behind`, `draft`, or `blocked` with a review request open - is told to the
// owner of the phase the issue stands in, whatever phase that is: the merger in merging, the
// architect in accepting, the reviewer while held from reviewing. An approval of an older head is
// no approval of this one, and tells nothing. A null read between two `behind` answers tells
// `behind` once, and a computed answer that clears it resolves it.
func TestAnApprovedHeadsConcreteBlockerIsToldInEveryPhase(t *testing.T) {
	t.Parallel()
	behind := func(after time.Duration) intake.PullRequestMergeability {
		return mergeRead(after, record.MergeabilityMergeable, record.MergeStateBehind, none, record.HeadChecksConcluded)
	}
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		held     bool
		role     claim.Role
		approved string
		read     intake.PullRequestMergeability
		cause    record.StallCause
		detail   string
	}{
		{"behind in merging", phase.Merging, false, claim.RoleMerger, conflictHead, behind(0), record.StallMergeState, "behind"},
		{"draft in accepting", phase.Accepting, false, claim.RoleArchitect, conflictHead,
			mergeRead(0, record.MergeabilityMergeable, record.MergeStateDraft, none, record.HeadChecksConcluded), record.StallMergeState, "draft"},
		{"a review request held from reviewing", phase.Reviewing, true, claim.RoleReviewer, conflictHead,
			mergeRead(0, record.MergeabilityMergeable, record.MergeStateBlocked, two, record.HeadChecksConcluded), record.StallReviewRequested, ""},
		{"an approval of an older head", phase.Merging, false, claim.RoleMerger, forwardHead, behind(0), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, tc.at, PhaseStatus(tc.at), record.PullRequest{})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "reviewer-claim",
				Decision: &record.ReviewDecision{State: "approved", Head: tc.approved}})
			if tc.held {
				holdFrom(t, pool, "LEGION-208", tc.at)
			}
			applyRefusingNothing(t, pool, readsAfter(0), tc.read)
			rows := stallRows(t, pool)
			if tc.cause == "" {
				if len(rows) != 0 {
					t.Fatalf("stall notices = %+v, want none", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].Stall.Cause != tc.cause || rows[0].Stall.Detail != tc.detail || rows[0].Role != treeRoleToken(t, "LEGION-208", tc.role) {
				t.Fatalf("stall notices = %+v, want %s/%s told to the %s", rows, tc.cause, tc.detail, tc.role)
			}
		})
	}
	t.Run("behind, null, behind, clean", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Merging, "merging", record.PullRequest{})
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "reviewer-claim",
			Decision: &record.ReviewDecision{State: "approved", Head: conflictHead}})
		applyRefusingNothing(t, pool, readsAfter(0), behind(0))
		applyRefusingNothing(t, pool, readsAfter(time.Minute), nullRead(time.Minute))
		applyRefusingNothing(t, pool, readsAfter(2*time.Minute), behind(2*time.Minute))
		if rows := stallRows(t, pool); len(rows) != 1 {
			t.Fatalf("stall notices after behind, null, behind = %+v, want one", rows)
		}
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute), mergeRead(3*time.Minute, record.MergeabilityMergeable, record.MergeStateClean, none, record.HeadChecksConcluded))
		if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
			t.Fatalf("stalls after a clean answer = %+v, want none", notices)
		}
	})
}
