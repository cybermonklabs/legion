package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

var firstConflictRead = time.Date(2026, 11, 19, 1, 0, 0, 0, time.UTC)

const (
	conflictHead = headOne
	forwardHead  = headTwo
)

func readsAfter(d time.Duration) *Engine { return mergingEngineAt(firstConflictRead.Add(d)) }

func seedConflictIssue(t *testing.T, at phase.Phase, status string, pr record.PullRequest) *pgxpool.Pool {
	t.Helper()
	return seedConflictIssueOn(t, at, status, pr, nil)
}

func seedConflictIssueOn(t *testing.T, at phase.Phase, status string, pr record.PullRequest, ownPlan func(pool *pgxpool.Pool)) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	pr.State, pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.HeadSHA =
		record.PullRequestOpen, "LEGION-208", "sjawhar/legion", 42, "legion/LEGION-208", "main", conflictHead
	if pr.Failing == nil {
		pr.Failing = []string{}
	}
	if ownPlan == nil {
		seedIssue(t, pool, standingRoot(at, status))
		seedPR(t, pool, pr)
		standsIn(t, pool, at, status)
	} else {
		standsInOn(t, pool, at, status, func() {
			seedPR(t, pool, pr)
			ownPlan(pool)
		})
	}
	if at == phase.Admitted || at == phase.Done {
		return pool
	}
	raised := firstConflictRead.Add(-time.Hour)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer})
	seedStandingEntry(t, pool, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 1}, raised)
	if worker := recordtest.LineRole(at); worker != "" && worker != claim.RoleImplementer && worker != claim.RoleArchitect {
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: worker})
		seedStandingEntry(t, pool, "LEGION-208", worker, record.RunEntry{Entry: 1}, raised)
	}
	return pool
}

func settledGreen(names ...string) record.PullRequest {
	runs := make([]record.AttemptRun, len(names))
	for i, name := range names {
		runs[i] = record.AttemptRun{Name: name, ID: int64(i + 1), Head: conflictHead, Conclusion: record.RunSucceeded}
	}
	return record.PullRequest{CheckedHead: conflictHead, CheckRuns: runs, Failing: []string{}, Cancelled: []string{}}
}

func conflictingRead() intake.PullRequestMergeability {
	return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: conflictHead,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty}
}

func confirmsConflict(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyRefusingNothing(t, pool, readsAfter(0), conflictingRead())
	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead())
}

func approvesAsTheReviewer(t *testing.T, pool *pgxpool.Pool, engine *Engine, id int64, head string, submitted time.Time) {
	t.Helper()
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, State: "approved",
		CommitID: head, HeadSHA: head, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(head), SubmittedAt: submitted})
}

func seededClaim(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	return wakeTokenOf(t, "LEGION-208", role)
}

func todaysPlaces() map[claim.Role]int {
	places := map[claim.Role]int{}
	for _, step := range record.TodaysSteps {
		places[claim.Role(step.Role)] = step.Position
	}
	return places
}

type phasesReads struct {
	record.Store
	reads int
}

func (s *phasesReads) Phases(ctx context.Context, tx pgx.Tx, issue string) ([]record.PhaseRow, error) {
	s.reads++
	return s.Store.Phases(ctx, tx, issue)
}

func (s *phasesReads) ArchitectEntries(ctx context.Context, tx pgx.Tx, issues []string) (map[string]record.PhaseEntry, error) {
	s.reads++
	return s.Store.ArchitectEntries(ctx, tx, issues)
}

// A ready reads the phase rows once, whether it sends a conflict notice or resumes a review.
func TestAWorkersReadyReadsTheIssuesPhasesRowsOnce(t *testing.T) {
	t.Parallel()
	ready := func(t *testing.T, pool *pgxpool.Pool, role claim.Role) int {
		t.Helper()
		engine := readsAfter(2 * time.Minute)
		bootBefore(t, pool, engine)
		issue := storedIssue(t, pool, "LEGION-208")
		var token claim.Token
		seedRecord(t, pool, func(tx pgx.Tx) error {
			runs, err := engine.store.OpenRuns(t.Context(), tx, []string{issue.Key})
			if err != nil {
				return err
			}
			worker, err := RoleWorker("legion", issue.Key, role, runs)
			if err != nil {
				return err
			}
			token, err = record.SuperviseClaimNamed("legion", issue.Key, role, worker)
			return err
		})
		counted := &phasesReads{Store: engine.store}
		engine.store = counted
		result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "ready", intake.ClaimReady{Issue: "LEGION-208", Role: role, Claim: token, Launch: 2}, engine, admissionStub{})
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply the %s's ready: %+v, %v", role, result.Refusal, err)
		}
		return counted.reads
	}
	t.Run("the tester's ready resends an undelivered conflict notice", func(t *testing.T) {
		const key = "LEGION-208"
		pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
		confirmsConflict(t, pool)
		deleted, err := pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2 and payload->'conflict' is not null`,
			key, string(record.OutboxKindRoleMessage))
		if err != nil || deleted.RowsAffected() != 1 {
			t.Fatalf("delete the tester's first notice: %d rows, %v", deleted.RowsAffected(), err)
		}
		if reads := ready(t, pool, claim.RoleTester); reads != 1 {
			t.Fatalf("the tester's ready read the phases rows %d times, want once", reads)
		}
		pr := recordedPR(t, pool, key)
		assertRoleMessages(t, pool, key, []record.RoleMessage{{
			Role: treeRoleToken(t, key, claim.RoleTester), Body: record.ConflictNotice(&pr),
		}})
	})
	t.Run("a reviewer given its phase's resume task", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Reviewing)
		seedAt(t, pool, root, phase.Reviewing)
		seedPhaseWorker(t, pool, "LEGION-208", claim.RoleReviewer, "")
		if reads := ready(t, pool, claim.RoleReviewer); reads != 1 {
			t.Fatalf("the reviewer's ready read the phases rows %d times, want once", reads)
		}
		if starts := superviseRowsOf(t, pool, "LEGION-208", "start"); len(starts) != 1 || starts[0].Role != claim.RoleReviewer || !starts[0].ResumeTask {
			t.Fatalf("the reviewer's ready queued the starts %+v, want its phase's resume task", starts)
		}
	})
	t.Run("a reviewer behind its entry with no stored task", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Reviewing)
		seedAt(t, pool, root, phase.Reviewing)
		seedPhaseWorker(t, pool, "LEGION-208", claim.RoleReviewer, "")
		reviewer := seededClaim(t, claim.RoleReviewer)
		seedRunAt(t, pool, "LEGION-208", 1, record.StepPlace{Task: defaultTask, Kind: record.PlaceStep, Place: 4},
			reviewer, record.RunEntry{Entry: 2}, stepClock, true)
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewer, ReviewedHead: "reviewed",
			Reviews: map[claim.Token]record.ReviewRead{reviewer: {Head: "reviewed", Entry: 2}}})
		if reads := ready(t, pool, claim.RoleReviewer); reads != 1 {
			t.Fatalf("the reviewer's ready read the phases rows %d times, want once", reads)
		}
		const want = "Working copy: branch legion/LEGION-208.\n" +
			"Continue root. Issue: LEGION-208. Phase: reviewing. Pull request: sjawhar/legion#42. Resume the existing phase work." +
			reviewCleanupTask + " Last reviewed commit: reviewed."
		starts := superviseRowsOf(t, pool, "LEGION-208", "start")
		if len(starts) != 1 || starts[0].Role != claim.RoleReviewer || starts[0].Entry != 2 || !starts[0].RoundNamed ||
			starts[0].Task != want {
			t.Fatalf("the reviewer's ready queued the starts %+v, want its phase's resume task at entry 2, naming the round from its row: %q", starts, want)
		}
	})
	for _, tc := range []struct {
		name         string
		entry, given int64
	}{
		{name: "level with its entry", entry: 1, given: 1},
		{name: "behind its entry with no stored task", entry: 2},
	} {
		t.Run("a reviewer on a stored plan's step after a report, "+tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Reviewing)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"),
					record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
			})
			standAsRows(t, pool, root.Key)
			reviewer := seededClaim(t, claim.RoleReviewer)
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, HandoffRecord: "implement-1", HandoffVersion: 1})
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer, ReviewedHead: "reviewed",
				Reviews: map[claim.Token]record.ReviewRead{reviewer: {Head: "reviewed", Entry: tc.entry}}})
			seedStandingEntry(t, pool, root.Key, claim.RoleReviewer, record.RunEntry{Entry: tc.entry}, stepClock)
			token := seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
			if _, err := pool.Exec(t.Context(), "update claims set given_entry = $1 where token = $2", tc.given, string(token)); err != nil {
				t.Fatalf("give the reviewer's claim its entry: %v", err)
			}
			reads := ready(t, pool, claim.RoleReviewer)
			starts := superviseRowsOf(t, pool, root.Key, "start")
			if len(starts) != 1 || starts[0].Role != claim.RoleReviewer || starts[0].Entry != tc.entry || !starts[0].RoundNamed ||
				!namesInOrder(starts[0].Task, " Task: a.", " Step 2 of 2: reviewer.",
					" Steps: 1 implementer, 2 reviewer then Legion's retro and merge.",
					" Step 1 (implementer) reported: implement version 1.", handoffPartOf(t, root.Key, "implement", 1),
					" Pull request: sjawhar/legion#42.", " Resume the existing phase work.") ||
				strings.Count(starts[0].Task, " Pull request:") != 1 ||
				!strings.HasSuffix(starts[0].Task, reviewedPartOf("reviewed")) {
				t.Fatalf("the reviewer's ready queued the starts %+v, want one of the reviewer at entry %d naming Task a, Step 2 of 2 reviewer, Steps,"+
					" then step 1's implement version 1 report, exactly one pull-request line naming sjawhar/legion#42, the resume and its round", starts, tc.entry)
			}
			if reads != 1 {
				t.Fatalf("the reviewer's ready read the phases rows %d times, want once", reads)
			}
		})
	}
}

func conflictConfirms(t *testing.T, pool *pgxpool.Pool) []time.Time {
	t.Helper()
	due := []time.Time{}
	for _, row := range issueOutboxOf(t, pool, "LEGION-208", string(record.OutboxKindConflictConfirm)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindConflictConfirm, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the second read %d: %v", row.id, err)
		}
		if read := payload.(record.ConflictConfirm); read.Number != 42 || read.Head != conflictHead || !row.nextAt.Equal(read.FirstReadAt.Add(conflictConfirmWait)) {
			t.Fatalf("a second read due at %s reads %+v, want #42 at %s, due a minute after the first read it carries", row.nextAt, read, conflictHead)
		}
		due = append(due, row.nextAt)
	}
	return due
}

func assertNothingActed(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
	t.Helper()
	if notices := noticeKinds(t, pool, "LEGION-208"); len(notices) != 0 {
		t.Fatalf("notices %v, want none", notices)
	}
	assertOutboxCount(t, pool, "supervise", 0)
	assertOutboxCount(t, pool, "dispatch_status", 0)
	if got := issuePhase(t, pool); got != at {
		t.Fatalf("the issue is in %s, want it still in %s", got, at)
	}
}

// GitHub computes mergeability in a background job and can answer CONFLICTING about a base it has
// not caught up with, so one read acts on nothing. The first read
// records itself and queues the second read a minute after it; a MERGEABLE read releases it and
// logs both reads; a CONFLICTING read sooner than the minute changes nothing, and the one a minute
// after the first confirms the conflict and acts; the second read's row ending on GitHub's UNKNOWN
// releases the first read, and the next CONFLICTING read is a first read again; a read against
// another base branch is a first read of its own; and a read a minute later of another head than
// the record stands at confirms nothing.
func TestAConflictIsActedOnOnlyAfterASecondRead(t *testing.T) {
	t.Parallel()
	firstRead := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		applyRefusingNothing(t, pool, readsAfter(0), conflictingRead())
		if due := conflictConfirms(t, pool); len(due) != 1 || !due[0].Equal(firstConflictRead.Add(time.Minute)) {
			t.Fatalf("second reads due at %v, want exactly one, a minute after the first read at %s", due, firstConflictRead)
		}
		if first := recordedPR(t, pool, "LEGION-208").ConflictRead; first == nil ||
			first.Head != conflictHead || first.Base != "main" || !first.At.Equal(firstConflictRead) {
			t.Fatalf("the first read = %+v, want head on main read at %s", first, firstConflictRead)
		}
		if held := recordedPR(t, pool, "LEGION-208").ConflictingHead; held != "" {
			t.Fatalf("the record holds %q conflicting after one read, want none", held)
		}
		assertNothingActed(t, pool, phase.Implementing)
		assertRoleMessages(t, pool, "LEGION-208", nil)
	}

	t.Run("a mergeable read a minute later releases the first read", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		firstRead(t, pool)
		var logged bytes.Buffer
		engine := readsAfter(time.Minute)
		engine.log = slog.New(slog.NewJSONHandler(&logged, nil))
		applyRefusingNothing(t, pool, engine, intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
			Base: "main", HeadSHA: conflictHead, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
		if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictRead != nil || pr.ConflictingHead != "" {
			t.Fatalf("after the mergeable read the record holds first read %+v and %q conflicting, want neither", pr.ConflictRead, pr.ConflictingHead)
		}
		assertNothingActed(t, pool, phase.Implementing)
		var released []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "workflow: a second read did not confirm the conflict" {
				released = append(released, entry)
			}
		}
		loggedAt := func(field string, want time.Time) bool {
			text, _ := released[0][field].(string)
			at, err := time.Parse(time.RFC3339Nano, text)
			return err == nil && at.Equal(want)
		}
		if len(released) != 1 || released[0]["head"] != conflictHead || released[0]["base"] != "main" ||
			released[0]["mergeable"] != string(record.MergeabilityMergeable) || released[0]["mergeState"] != string(record.MergeStateClean) ||
			!loggedAt("firstReadAt", firstConflictRead) || !loggedAt("readAt", firstConflictRead.Add(time.Minute)) {
			t.Fatalf("the engine logged the release as %v, want one line naming %s on main, read first at %s and again at %s, GitHub's MERGEABLE and clean",
				released, conflictHead, firstConflictRead, firstConflictRead.Add(time.Minute))
		}
	})

	t.Run("a conflicting read sooner than a minute waits, and the one a minute after the first acts", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		firstRead(t, pool)
		applyRefusingNothing(t, pool, readsAfter(30*time.Second), conflictingRead())
		if first := recordedPR(t, pool, "LEGION-208").ConflictRead; first == nil || !first.At.Equal(firstConflictRead) {
			t.Fatalf("after a read 30 seconds on the first read = %+v, want the one read at %s", first, firstConflictRead)
		}
		if due := conflictConfirms(t, pool); len(due) != 1 {
			t.Fatalf("second reads due at %v, want still the one", due)
		}
		assertNothingActed(t, pool, phase.Implementing)
		assertRoleMessages(t, pool, "LEGION-208", nil)

		applyRefusingNothing(t, pool, readsAfter(time.Minute), conflictingRead())
		if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictRead != nil || pr.ConflictingHead != conflictHead {
			t.Fatalf("after the confirming read the record holds first read %+v and %q conflicting, want the conflict held for head alone", pr.ConflictRead, pr.ConflictingHead)
		}
		assertNothingActed(t, pool, phase.Implementing)
		pr := recordedPR(t, pool, "LEGION-208")
		assertRoleMessages(t, pool, pr.Issue, []record.RoleMessage{{
			Role: treeRoleToken(t, pr.Issue, claim.RoleImplementer), Body: record.ConflictNotice(&pr),
		}})
	})

	t.Run("the second read's row ending on unknown releases the first read", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		firstRead(t, pool)
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.ConflictConfirmDone{Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Head: conflictHead, FirstReadAt: firstConflictRead})
		if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictRead != nil || pr.ConflictingHead != "" {
			t.Fatalf("after the second read ended the record holds first read %+v and %q conflicting, want neither", pr.ConflictRead, pr.ConflictingHead)
		}
		assertNothingActed(t, pool, phase.Implementing)

		applyRefusingNothing(t, pool, readsAfter(4*time.Minute), conflictingRead())
		if due := conflictConfirms(t, pool); len(due) != 2 || !due[1].Equal(firstConflictRead.Add(5*time.Minute)) {
			t.Fatalf("second reads due at %v, want a second one a minute after the read that followed the release", due)
		}
		assertNothingActed(t, pool, phase.Implementing)
	})

	t.Run("a read against another base branch is a first read of its own", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		firstRead(t, pool)
		retargeted := conflictingRead()
		retargeted.Base = "release"
		applyRefusingNothing(t, pool, readsAfter(time.Minute), retargeted)
		if first := recordedPR(t, pool, "LEGION-208").ConflictRead; first == nil ||
			first.Head != conflictHead || first.Base != "release" || !first.At.Equal(firstConflictRead.Add(time.Minute)) {
			t.Fatalf("after a read against release the first read = %+v, want that read's own", first)
		}
		assertNothingActed(t, pool, phase.Implementing)
	})

	t.Run("a read a minute later of another head confirms nothing", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		firstRead(t, pool)
		other := conflictingRead()
		other.HeadSHA = headThree
		applyRefusingNothing(t, pool, readsAfter(time.Minute), other)
		pr := recordedPR(t, pool, "LEGION-208")
		if first := pr.ConflictRead; first == nil || first.Head != conflictHead || first.Base != "main" || !first.At.Equal(firstConflictRead) {
			t.Fatalf("after a read of another head the first read = %+v, want the first read of %s on main at %s as it was", first, conflictHead, firstConflictRead)
		}
		if pr.ConflictingHead != "" {
			t.Fatalf("after a read of another head the record holds %q conflicting, want nothing confirmed", pr.ConflictingHead)
		}
		assertNothingActed(t, pool, phase.Implementing)
	})
}

func TestAConflictConfirmedWhileHeldKeepsTheHold(t *testing.T) {
	t.Parallel()
	for _, from := range []phase.Phase{phase.Merging, phase.Testing} {
		t.Run(string(from), func(t *testing.T) {
			pool := seedConflictIssue(t, from, PhaseStatus(from), settledGreen("lint"))
			holdFrom(t, pool, "LEGION-208", from)
			confirmsConflict(t, pool)
			assertNothingActed(t, pool, phase.Held)
			if issue := storedIssue(t, pool, "LEGION-208"); issue.Hold == nil || issue.Hold.From != from {
				t.Fatalf("after confirming the conflict, hold = %+v; want held from %s", issue.Hold, from)
			}
			if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != conflictHead {
				t.Fatalf("after confirming the conflict, conflicting head = %q; want %s", pr.ConflictingHead, conflictHead)
			}
		})
	}
}

func TestAConflictAfterTheReviewLandsThroughTheMerger(t *testing.T) {
	t.Parallel()
	pr := settledGreen("ci", "pr-title")
	pr.MergeState = record.MergeStateUnknown
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", pr)
	apply := func(after time.Duration, fact intake.Fact) {
		t.Helper()
		applyRefusingNothing(t, pool, readsAfter(after), fact)
	}
	staysIn := func(at phase.Phase) {
		t.Helper()
		if got := issuePhase(t, pool); got != at {
			t.Fatalf("the issue is in %s, want %s", got, at)
		}
	}

	github := newGitHubFake(t, pool, readsAfter(-time.Minute), record.MergeStateDirty)
	github.mergeable, github.at = record.MergeabilityConflicting, firstConflictRead.Add(-conflictConfirmWait)
	github.retainApproval("approved", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42,
		ID: 1, State: "approved", CommitID: conflictHead, HeadSHA: conflictHead, Author: testReviewApp,
		Body: "ship it", Submitted: reviewerSubmitted(conflictHead), SubmittedAt: firstConflictRead.Add(-time.Minute)})
	staysIn(phase.Reviewing)
	github.read()
	staysIn(phase.Reviewing)
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictRead == nil || pr.ConflictingHead != "" {
		t.Fatalf("the first read did not preserve a pending conflict: %+v", pr)
	}
	github.read()
	staysIn(phase.Accepting)
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != conflictHead || pr.ConflictRead != nil {
		t.Fatalf("the second read did not confirm this round's conflict: %+v", pr)
	}
	apply(3*time.Minute, rootsSignOff(t, pool, readsAfter(3*time.Minute), "LEGION-208"))
	staysIn(phase.Retro)
	apply(4*time.Minute, conflictingRead())
	staysIn(phase.Retro)
	apply(5*time.Minute, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer),
		Summary: "retro done", Commit: conflictHead})
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("after retro's completion the issue is in %s, want merging", got)
	}
	if task := startTask(t, pool, claim.RoleMerger); task == "" {
		t.Fatal("the move into merging started no merger")
	}
	if slices.ContainsFunc(superviseRowsOf(t, pool, "LEGION-208", "start"), func(row record.SuperviseRequest) bool {
		return row.Role == claim.RoleImplementer && row.Phase != phase.Retro
	}) {
		t.Fatal("the confirmed conflict started the implementer outside retro")
	}
	apply(5*time.Minute+time.Second, intake.PullRequestSynchronized{
		Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead,
	})
	staysIn(phase.Merging)

	apply(6*time.Minute, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, HeadSHA: forwardHead, MergeSHA: "merge"})
	if got := issuePhase(t, pool); got != phase.Verifying {
		t.Fatalf("after GitHub merged the pull request the issue is in %s, want verifying: its close waits for its checks", got)
	}
	if statuses := queuedStatuses(t, pool); len(statuses) != 0 {
		t.Fatalf("the run wrote the statuses %q, want none: the daemon writes no display stage, and no phase went back to the implementer", statuses)
	}
	if pass := implementerPass(t, pool); pass != 0 {
		t.Fatalf("the implementer counts %d moves back, want none", pass)
	}
}

func queuedStatuses(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'status' from outbox where kind = 'dispatch_status' and issue = 'LEGION-208' order by id`)
	if err != nil {
		t.Fatalf("read the status writes: %v", err)
	}
	defer rows.Close()
	statuses := []string{}
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			t.Fatalf("read a status write: %v", err)
		}
		statuses = append(statuses, status)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the status writes: %v", err)
	}
	return statuses
}

func TestAConflictInImplementingKeepsTheCurrentAssignment(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("ci"))
	entry, run := entryRow(t, pool, claim.RoleImplementer), entryRunOf(t, pool, claim.RoleImplementer)
	confirmsConflict(t, pool)
	assertNothingActed(t, pool, phase.Implementing)
	if after := entryRow(t, pool, claim.RoleImplementer); !reflect.DeepEqual(after, entry) {
		t.Fatalf("the implementer's phase row went from %+v to %+v on confirmation", entry, after)
	}
	entryStands(t, pool, claim.RoleImplementer, run, "the conflict confirmation")

	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), conflictingRead())
	assertNothingActed(t, pool, phase.Implementing)
	pr := recordedPR(t, pool, key)
	assertRoleMessages(t, pool, key, []record.RoleMessage{{
		Role: treeRoleToken(t, key, claim.RoleImplementer), Body: record.ConflictNotice(&pr),
	}})
}

func syncConflictHead(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.PullRequestSynchronized{
		Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead,
	})
}

func readingEngine(asked *[]string) *Engine {
	engine := mergingEngineAt(firstConflictRead)
	engine.cfg.ReadMergeState = func(pr PullRequestKey) { *asked = append(*asked, prName(pr.Repo, pr.Number)) }
	engine.cfg.ReadBaseMergeStates = func(_, _ string, reads []BaseRead) {
		for _, read := range reads {
			named := prName(read.Repo, read.Number)
			if read.Once {
				named += " once"
			}
			*asked = append(*asked, named)
		}
	}
	return engine
}

var basePushOntoMain = intake.BasePush{Repo: "sjawhar/legion", Branch: "main", After: "base-2"}

// A late review report stays on the reviewer's row after the phase and head change.
func TestAConflictKeepsPhaseAndRecordsALateCompletionOfALeftPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at     phase.Phase
		status string
		pr     record.PullRequest
	}{
		{phase.Merging, "retro", settledGreen("lint")},
		{phase.Accepting, "needs_review", settledGreen("lint")},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			pool := seedConflictIssue(t, tc.at, tc.status, tc.pr)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer})
			seedEntry(t, pool, "LEGION-208", claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review this change"}, firstConflictRead.Add(-time.Hour))
			seedClaimSession(t, pool, seededClaim(t, claim.RoleReviewer), "ses-reviewer")
			confirmsConflict(t, pool)
			syncConflictHead(t, pool)
			if pr := recordedPR(t, pool, "LEGION-208"); pr.HeadSHA != forwardHead {
				t.Fatalf("the recorded head = %s, want %s", pr.HeadSHA, forwardHead)
			}

			result := complete(t, pool, readsAfter(4*time.Minute), "the reviewer's late completion", intake.HandoffComplete{Generation: 1,
				Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Summary: "reviewed", Commit: conflictHead,
				HandoffRecord: "review-1", HandoffVersion: 1})
			if result.Refusal != nil {
				t.Fatalf("the reviewer's late completion of reviewing at %s was refused %+v", conflictHead, result.Refusal)
			}
			if row := entryRow(t, pool, claim.RoleReviewer); !row.Completed() || row.HandoffCommit != conflictHead || row.HandoffRecord != "review-1" {
				t.Fatalf("the reviewer's row = %+v, want its completion at %s naming review-1 recorded", row, conflictHead)
			}
			if got := issuePhase(t, pool); got != tc.at {
				t.Fatalf("after the reviewer's late completion the issue is in %s, want %s", got, tc.at)
			}
		})
	}
}

// Updating the head after review does not start another review or hold the merger.
func TestNoGateAfterTheSignOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at     phase.Phase
		status string
	}{
		{phase.Accepting, "needs_review"},
		{phase.Retro, "retro"},
		{phase.Merging, "retro"},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			pool := seedConflictIssue(t, tc.at, tc.status, settledGreen("lint"))
			confirmsConflict(t, pool)
			syncConflictHead(t, pool)
			if pr := recordedPR(t, pool, "LEGION-208"); pr.HeadSHA != forwardHead {
				t.Fatalf("the recorded head = %s, want %s", pr.HeadSHA, forwardHead)
			}
			if slices.ContainsFunc(superviseRowsOf(t, pool, "LEGION-208", "start"), func(row record.SuperviseRequest) bool {
				return row.Role == claim.RoleReviewer
			}) {
				t.Fatal("updating the head started another review")
			}
			if got := issuePhase(t, pool); got != tc.at {
				t.Fatalf("after the head update the issue is in %s, want %s", got, tc.at)
			}
		})
	}

	t.Run("a merger entering merging at the updated head", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Retro, "retro", settledGreen("lint"))
		confirmsConflict(t, pool)
		syncConflictHead(t, pool)
		applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
			Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer), Summary: "retro done", Commit: forwardHead})
		if got := issuePhase(t, pool); got != phase.Merging {
			t.Fatalf("after retro's completion the issue is in %s, want merging", got)
		}
		if task := startTask(t, pool, claim.RoleMerger); !strings.Contains(task, "sjawhar/legion#42") {
			t.Fatalf("the merger's task reads %q, want the pull request with the updated head", task)
		}
		if issue := storedIssue(t, pool, "LEGION-208"); issue.Hold != nil || issue.ChildrenWait != nil || issue.Awaiting != nil {
			t.Fatalf("the merger is blocked by hold %+v, children %+v or person %+v, want it working without another gate", issue.Hold, issue.ChildrenWait, issue.Awaiting)
		}
		if slices.ContainsFunc(superviseRowsOf(t, pool, "LEGION-208", "start"), func(row record.SuperviseRequest) bool {
			return row.Role == claim.RoleReviewer
		}) {
			t.Fatal("entering merging started another review, want the merger to proceed without another gate")
		}
	})
}

// A push onto the base can make a head conflict with it, and GitHub sends no event of the pull
// request while it computes that. So a base push reads the merge
// state of each open pull request on that base whose issue is still in the workflow.
// In merging the read is one read rather than a ladder (classify.MergeStateReadOnce).
// The control is an issue out of the workflow, parked at backlog in done: the push records the base
// it moved to and reads nothing for it, so the gate, not the walk of the base, decides.
func TestAConflictKeepsPhaseWhenABasePushReadsAnActiveIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at     phase.Phase
		status string
		want   []string
	}{
		{phase.Testing, "testing", []string{"sjawhar/legion#42"}},
		{phase.Reviewing, "needs_review", []string{"sjawhar/legion#42"}},
		{phase.Accepting, "needs_review", []string{"sjawhar/legion#42"}},
		{phase.Merging, "retro", []string{"sjawhar/legion#42 once"}},
		{phase.Implementing, "in_progress", []string{"sjawhar/legion#42"}},
		{phase.Done, "backlog", []string{}},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			pool := seedConflictIssue(t, tc.at, tc.status, settledGreen("ci"))
			asked := []string{}
			applyRefusingNothing(t, pool, readingEngine(&asked), basePushOntoMain)
			if !reflect.DeepEqual(asked, tc.want) {
				t.Fatalf("the base push asked reads of %v in %s, want %v", asked, tc.at, tc.want)
			}
			if moved := recordedPR(t, pool, "LEGION-208").BaseMoved; moved != "base-2" {
				t.Fatalf("the record holds the base moved to %q, want base-2", moved)
			}
		})
	}
}

// GitHub runs no checks on a head that conflicts with its base, so a head pushed in implementing
// is read for a conflict at once: without the read, a conflicting push
// stands with no CI and nobody is told. The synchronize that carries the pushed head is the fact
// that asks: the push of the same commits, delivered before it, moves no head of the record and
// asks nothing, so one push to the branch asks for one ladder.
// The control is an issue out of the workflow, parked at backlog in done: neither fact reads it.
func TestAConflictKeepsPhaseWhenAHeadPushInImplementingAsksARead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at     phase.Phase
		status string
		want   []string
	}{
		{phase.Implementing, "in_progress", []string{"sjawhar/legion#42"}},
		{phase.Planning, "in_progress", []string{"sjawhar/legion#42"}},
		{phase.Done, "backlog", []string{}},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			pool := seedConflictIssue(t, tc.at, tc.status, settledGreen("ci"))
			asked := []string{}
			engine := readingEngine(&asked)
			applyRefusingNothing(t, pool, engine, intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208",
				Before: conflictHead, After: headTwo, Pusher: "legion-implementer[bot]"})
			if len(asked) != 0 {
				t.Fatalf("the push to the branch asked reads of %v in %s, want none: its synchronize is what moves the head", asked, tc.at)
			}
			applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: headTwo, Before: conflictHead, Sender: "legion-implementer[bot]"})
			if !reflect.DeepEqual(asked, tc.want) {
				t.Fatalf("the head push asked reads of %v in %s, want %v", asked, tc.at, tc.want)
			}
		})
	}
}

// A base push can leave the record reading a merge state GitHub no longer answers: GitHub
// recomputes whether the head still merges into the moved base and sends no event of the pull
// request while it does. So a base push reads the merge state of an issue in reviewing though
// no round waits on it — no review has approved the head — and the record then holds what
// GitHub answered for the head.
func TestTheMergeStateFollowsGitHubWhenABasePushReadsAnIssueInReview(t *testing.T) {
	t.Parallel()
	blocked := settledGreen("ci")
	blocked.Mergeability, blocked.MergeState = record.MergeabilityMergeable, record.MergeStateBlocked

	t.Run("reviewing with no approval", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Reviewing, "needs_review", blocked)
		asked := []string{}
		applyRefusingNothing(t, pool, readingEngine(&asked), basePushOntoMain)
		if !reflect.DeepEqual(asked, []string{"sjawhar/legion#42"}) {
			t.Fatalf("the base push asked reads of %v, want one of sjawhar/legion#42", asked)
		}

		applyRefusingNothing(t, pool, readsAfter(0), conflictingRead())
		pr := recordedPR(t, pool, "LEGION-208")
		if pr.Mergeability != record.MergeabilityConflicting || pr.MergeState != record.MergeStateDirty || pr.BaseMoved != "" {
			t.Fatalf("after the read the record holds %s and %s with the base moved to %q, want GitHub's CONFLICTING and dirty, the push answered",
				pr.Mergeability, pr.MergeState, pr.BaseMoved)
		}
		if pr.ConflictRead == nil || pr.ConflictRead.Head != conflictHead {
			t.Fatalf("the first conflicting read = %+v, want one of head", pr.ConflictRead)
		}
		assertNothingActed(t, pool, phase.Reviewing)
	})
}

// A read GitHub answered before the first CONFLICTING read of a head is no second read of it
// (the second read is made at least a minute after the first), however late it is applied.
// The per-issue read dates its answer before it follows the head, which waits
// on the fact lock (daemon's readIssuePullRequest), so a MERGEABLE answer it had before a push to
// the base can be applied after the ladder's CONFLICTING answer made since. That older answer
// must leave the first read standing: released, the second read's row finds no first read and
// finishes without a read (daemon's conflictReadLeft), and the conflict GitHub still answers is
// read again only at the issue's next fact. The second read a minute after the first acts.
func TestAConflictSecondReadIsNeverOneMadeBeforeTheFirst(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	first := conflictingRead()
	first.ReadAt = firstConflictRead
	applyRefusingNothing(t, pool, readsAfter(0), first)
	older := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: conflictHead,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: firstConflictRead.Add(-5 * time.Second)}
	applyRefusingNothing(t, pool, readsAfter(2*time.Second), older)
	if got := recordedPR(t, pool, "LEGION-208").ConflictRead; got == nil || got.Head != conflictHead || !got.At.Equal(firstConflictRead) {
		t.Fatalf("after a MERGEABLE read made 5s before the first CONFLICTING read and applied after it, the first read = %+v, want the first read of %s at %s still held: a read older than the first is no second read",
			got, conflictHead, firstConflictRead)
	}
	second := conflictingRead()
	second.ReadAt = firstConflictRead.Add(time.Minute)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), second)
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != conflictHead || pr.ConflictRead != nil {
		t.Fatalf("after the confirming read, conflict = %q, first read = %+v; want %s confirmed", pr.ConflictingHead, pr.ConflictRead, conflictHead)
	}
}

func TestTheMergerCanMoveBackAtAConflictingHead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, target := range []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro} {
		t.Run(string(target), func(t *testing.T) {
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
			confirmsConflict(t, pool)
			pr := recordedPR(t, pool, key)
			assertRoleMessages(t, pool, key, []record.RoleMessage{{
				Role: treeRoleToken(t, key, claim.RoleMerger), Body: record.ConflictNotice(&pr),
			}})

			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.BackwardMove{Issue: key, Requester: claim.RoleMerger,
				To: target, Reason: "the phase's work needs another read before this head can merge"})
			assertPhase(t, pool, target)
			if pr := recordedPR(t, pool, key); pr.ConflictingHead != conflictHead {
				t.Fatalf("after moving back to %s, conflict = %q, want %s", target, pr.ConflictingHead, conflictHead)
			}
		})
	}
}

// A move from merging to retro leaves the updated head in place for the next merger task.
func TestTheUpdatedHeadSurvivesABackwardMoveFromMerging(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	confirmsConflict(t, pool)
	syncConflictHead(t, pool)
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.BackwardMove{Issue: key, Requester: claim.RoleMerger,
		To: phase.Retro, Reason: "retro needs to read the merged code"})
	assertPhase(t, pool, phase.Retro)
	if pr := recordedPR(t, pool, key); pr.HeadSHA != forwardHead {
		t.Fatalf("after moving back, head = %s, want %s", pr.HeadSHA, forwardHead)
	}
	applyRefusingNothing(t, pool, readsAfter(6*time.Minute), intake.HandoffComplete{Generation: 1, Issue: key,
		Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer), Summary: "retro read the merge", Commit: forwardHead})
	assertPhase(t, pool, phase.Merging)
	if task := startTask(t, pool, claim.RoleMerger); !strings.Contains(task, "sjawhar/legion#42") {
		t.Fatalf("the merger's new task reads %q, want the pull request with the updated head", task)
	}
}

func entryStands(t *testing.T, pool *pgxpool.Pool, role claim.Role, before record.Run, what string) {
	t.Helper()
	if after := entryRunOf(t, pool, role); after.Ref != before.Ref || after.Entry != before.Entry || !after.StartedAt.Equal(before.StartedAt) {
		t.Fatalf("%s took the %s's entry from the run %+v at %+v raised at %s to the run %+v at %+v raised at %s, want it as it stood",
			what, role, before.Ref, before.Entry, before.StartedAt, after.Ref, after.Entry, after.StartedAt)
	}
}

// A merged pull request merges nothing more, so the record of its merge (merged) keeps no conflict
// of its head with its base: neither a confirmed conflict (record.PullRequest.ConflictingHead) nor
// a first conflicting read still waiting for its second (ConflictRead). That holds for a merge
// GitHub made while the issue is held from merging, at the conflicting head or at a later one, and
// for the merge of a row its issue left on another repository, which is written on that row alone.
// Each case first holds the conflict on the record: the control that the merge is what clears it.
func TestAMergedPullRequestKeepsNoConflict(t *testing.T) {
	t.Parallel()
	const mergeSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, tc := range []struct {
		name      string
		confirmed bool
		head      string
	}{
		{"confirmed at the merged head", true, conflictHead},
		{"first read of the merged head", false, conflictHead},
		{"confirmed at the head the merge replaced", true, forwardHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("ci"))
			if tc.confirmed {
				confirmsConflict(t, pool)
			} else {
				applyRefusingNothing(t, pool, readsAfter(0), conflictingRead())
			}
			holdFrom(t, pool, "LEGION-208", phase.Merging)
			if issue := storedIssue(t, pool, "LEGION-208"); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Merging {
				t.Fatalf("UNKNOWN: the issue stands in %s with hold %+v, want held from merging: the case's premise", issue.Phase, issue.Hold)
			}
			held := recordedPR(t, pool, "LEGION-208")
			first := held.ConflictRead != nil && held.ConflictRead.Head == conflictHead
			if tc.confirmed && (held.ConflictingHead != conflictHead || held.ConflictRead != nil) ||
				!tc.confirmed && (held.ConflictingHead != "" || !first) {
				t.Fatalf("UNKNOWN: held from merging, the record holds conflicting head %q and first read %+v, want the conflict of %s confirmed %t: the case's premise",
					held.ConflictingHead, held.ConflictRead, conflictHead, tc.confirmed)
			}
			engine := readsAfter(2 * time.Minute)
			engine.cfg.ProductionCheckRole = ""
			applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42,
				HeadSHA: tc.head, MergeSHA: mergeSHA, MergedAt: engine.now()})
			pr := recordedPR(t, pool, "LEGION-208")
			if pr.State != record.PullRequestMerged || pr.HeadSHA != tc.head || pr.MergeSHA != mergeSHA {
				t.Fatalf("UNKNOWN: the record after the merge is %s at %s (%s), want merged at %s (%s): the case's premise",
					pr.State, pr.HeadSHA, pr.MergeSHA, tc.head, mergeSHA)
			}
			if pr.ConflictingHead != "" || pr.ConflictRead != nil {
				t.Errorf("the merged record keeps conflicting head %q and first conflicting read %+v, want neither", pr.ConflictingHead, pr.ConflictRead)
			}
		})
	}

	t.Run("a row its issue left on another repository", func(t *testing.T) {
		t.Parallel()
		const leftRepo = "acme/widgets"
		pool := migratedPool(t)
		root := record.Issue{Key: "LEGION-208", Repo: leftRepo, DefaultBranch: "main", GitHubRepo: leftRepo, Tree: "LEGION-208",
			Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
		seedAt(t, pool, root, phase.Merging)
		seedTreeLifecycle(t, pool, root.Key)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: leftRepo, Number: 4251,
			Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Failing: []string{}, ConflictingHead: conflictHead,
			ConflictRead: &record.ConflictRead{Head: forwardHead, Base: "main", At: firstConflictRead}})
		var corrected bool
		seedRecord(t, pool, func(tx pgx.Tx) (err error) {
			corrected, err = record.NewStore().CorrectIssueRepository(t.Context(), tx, root.Key, "sjawhar/legion", "main", "sjawhar/legion", linkedAt)
			return err
		})
		if !corrected {
			t.Fatalf("UNKNOWN: the record of %s was already on sjawhar/legion: the case's premise", root.Key)
		}
		if left := storedPullRequest(t, pool, leftRepo, 4251); left == nil || left.State != record.PullRequestOpen ||
			left.ConflictingHead != conflictHead || left.ConflictRead == nil {
			t.Fatalf("UNKNOWN: before the merge the left row is %+v, want it open with both conflicts: the case's premise", left)
		}
		engine := readsAfter(2 * time.Minute)
		applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: leftRepo, Number: 4251,
			HeadSHA: forwardHead, MergeSHA: mergeSHA, MergedAt: engine.now()})
		left := storedPullRequest(t, pool, leftRepo, 4251)
		if left == nil || left.State != record.PullRequestMerged || left.MergeSHA != mergeSHA {
			t.Fatalf("UNKNOWN: the left row after the merge is %+v, want it merged (%s): the case's premise", left, mergeSHA)
		}
		if left.ConflictingHead != "" || left.ConflictRead != nil {
			t.Errorf("the merged left row keeps conflicting head %q and first conflicting read %+v, want neither", left.ConflictingHead, left.ConflictRead)
		}
	})
}
