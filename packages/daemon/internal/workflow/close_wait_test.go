package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

const (
	waitRoot        = "LEGION-208"
	waitChild       = "LEGION-209"
	waitRepo        = "sjawhar/legion"
	waitDocument    = "verification-208"
	waitRootMerge   = "4444444444444444444444444444444444444444"
	waitChildMerge  = "5555555555555555555555555555555555555555"
	waitLaterMerge  = "6666666666666666666666666666666666666666"
	waitGeneration  = 3
	waitRootNumber  = 42
	waitChildNumber = 43
)

var waitMergedAt = time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)

type waitRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	now    time.Time
	engine *Engine
	apply  func(id string, fact intake.Fact) intake.Result
	facts  int
}

func newWaitRig(t *testing.T, role claim.Role) *waitRig {
	t.Helper()
	return newWaitRigOn(t, migratedPool(t), role)
}

func newWaitRigOn(t *testing.T, pool *pgxpool.Pool, role claim.Role) *waitRig {
	t.Helper()
	rig := &waitRig{t: t, pool: pool, now: waitMergedAt.Add(time.Minute)}
	rig.engine = New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckBound: 48 * time.Hour, ProductionCheckRole: role, Clock: func() time.Time { return rig.now }}, nil, testCore)
	rig.apply = applyFacts(t, rig.pool, rig.engine)
	return rig
}

func (r *waitRig) fact(fact intake.Fact) intake.Result {
	r.t.Helper()
	r.facts++
	r.now = r.now.Add(time.Second)
	return r.apply(fmt.Sprintf("wait-fact-%d", r.facts), fact)
}

func (r *waitRig) seedRoot(at phase.Phase, status string) {
	r.t.Helper()
	seedAt(r.t, r.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: at, Generation: waitGeneration, Status: status, DispatchStatus: status, Rank: "U", LastDispatchSeq: 1}, at)
	seedTreeLifecycle(r.t, r.pool, waitRoot)
	seedPhase(r.t, r.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: headOne})
	seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: waitRootNumber,
		Branch: "legion/" + waitRoot, Base: "main", HeadSHA: headOne, Failing: []string{}})
}

func (r *waitRig) seedChild(key string, at phase.Phase, status string) {
	r.t.Helper()
	parent := waitRoot
	seedAt(r.t, r.pool, record.Issue{Key: key, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: key, Parent: &parent, Phase: at, Generation: waitGeneration, Status: status, DispatchStatus: status, Rank: "V", LastDispatchSeq: 1}, at)
	if at == phase.Merging {
		seedPhase(r.t, r.pool, record.PhaseRow{Issue: key, Role: claim.RoleMerger, Claim: "child-merger", HandoffCommit: headTwo})
		seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: waitRepo, Number: waitChildNumber,
			Branch: "legion/" + key, Base: "main", HeadSHA: headTwo, Failing: []string{}})
	}
}

func (r *waitRig) mergeRoot() {
	r.t.Helper()
	r.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne, MergedAt: waitMergedAt})
}

func TestTheCloseJudgeWaitsForAnOpenChildAfterItsOwnStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		shows  string
		closes bool
	}{
		{name: "Dispatch shows it on the backlog", shows: "backlog"},
		{name: "Dispatch shows it in icebox", shows: "icebox"},
		{name: "control: Dispatch shows it done", shows: record.DoneStatus, closes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.seedChild(waitChild, phase.Implementing, "in_progress")
			rig.mergeRoot()
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: "backlog",
				Title: waitChild, Parent: waitRoot, Rank: "V", PersonActor: "smoke", StatusChanged: true})
			if got := rig.issue(waitChild); got.StoppedBy != waitChild || got.Phase != phase.Done {
				t.Fatalf("the person's backlog left %s at %s, stopped by %q; want done, stopped by itself", got.Key, got.Phase, got.StoppedBy)
			}
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: tc.shows}}, passing("c-after", waitRootMerge)))
			if tc.closes {
				closedOnChecks(t, rig, waitRoot)
				return
			}
			if got := rig.issue(waitRoot); got.Phase != phase.Verifying {
				t.Fatalf("passing checks closed %s at %s with stopped child %s shown %s; want verifying", waitRoot, got.Phase, waitChild, tc.shows)
			}
			if stored := rig.stored(waitRoot); len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != waitChild {
				t.Fatalf("the stored wait's open children = %+v, want %s", stored.OpenChildren, waitChild)
			}
		})
	}
}

func TestCloseRootWaitsForAStoppedChildWhileDispatchShowsItOpen(t *testing.T) {
	t.Parallel()
	const iceboxed = "LEGION-1330"
	for _, tc := range []struct {
		name    string
		working bool
		moves   []string
		icebox  bool
		refused bool
		code    string
		names   string
	}{
		{name: "a child its own backlog stopped", refused: true},
		{name: "a stopped child Dispatch shows in progress again", moves: []string{"in_progress"}, refused: true},
		{name: "a stopped child Dispatch shows in icebox", moves: []string{"icebox"}, refused: true},
		{name: "control: a stopped child Dispatch shows done", moves: []string{record.DoneStatus}},
		{name: "a working child of its own tree, before a child only Dispatch shows, in icebox", working: true, icebox: true, refused: true,
			code: signOffChildInWorkflow, names: waitChild},
		{name: "a child only Dispatch shows, in icebox, once the child of its own tree is done", moves: []string{record.DoneStatus}, icebox: true,
			refused: true, code: signOffChildOpen, names: iceboxed + " (icebox)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			seedIssue(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
				Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: waitGeneration, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1})
			seedTreeLifecycle(t, rig.pool, waitRoot)
			rig.seedChild(waitChild, phase.Implementing, "in_progress")
			mirrorChild(t, rig.pool, waitChild, waitRoot, "in_progress", 1)
			seq, shows := int64(2), ""
			move := func(status string) {
				t.Helper()
				kind := "issue.updated"
				if status == record.DoneStatus {
					kind = "issue.closed"
				}
				rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: kind, Status: status, Title: waitChild, Parent: waitRoot,
					Rank: "V", PersonActor: "smoke", StatusChanged: true})
				mirrorChild(t, rig.pool, waitChild, waitRoot, status, seq)
				seq, shows = seq+1, status
			}
			if !tc.working {
				move("backlog")
				if got := rig.issue(waitChild); got.StoppedBy != waitChild || got.Phase != phase.Done {
					t.Fatalf("the person's backlog left %s at %s, stopped by %q; want done, stopped by itself", waitChild, got.Phase, got.StoppedBy)
				}
			}
			for _, status := range tc.moves {
				move(status)
			}
			if tc.icebox {
				mirrorChild(t, rig.pool, iceboxed, waitRoot, "icebox", 1)
			}

			result := rig.fact(intake.CloseRoot{Issue: waitRoot, Reason: "moot"})

			root := rig.issue(waitRoot)
			if !tc.refused {
				if result.Refusal != nil || root.Phase != phase.Done {
					t.Fatalf("close_root over %s, stopped and shown %s, = %+v with %s at %s; want it closed: Dispatch shows the child closed",
						waitChild, shows, result.Refusal, waitRoot, root.Phase)
				}
				return
			}
			code, names := cmp.Or(tc.code, signOffChildOpen), cmp.Or(tc.names, waitChild+" ("+shows+")")
			refusedWith(t, result, code, names)
			if root.Phase != phase.Admitted || root.Status == record.DoneStatus || root.Lingers() {
				t.Fatalf("%s after the refused close stands at %s, status %s, linger %v; want it admitted as it stood", waitRoot, root.Phase, root.Status, root.LingerUntil)
			}
		})
	}
}

func (r *waitRig) mergeChild() {
	r.t.Helper()
	r.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headTwo, MergedAt: waitMergedAt})
}

func (r *waitRig) read(issue string, answer record.CheckReadAnswer) {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	r.fact(intake.CloseChecksRead{Issue: issue, Generation: waitGeneration, ReadAt: r.now, Answer: &answer})
}

func (r *waitRig) runQueuedRead(issue string, answer record.CheckReadAnswer) intake.Result {
	r.t.Helper()
	generation := r.issue(issue).Generation
	r.ranOut(issue, string(record.OutboxKindCloseRead))
	return r.fact(intake.CloseChecksRead{Issue: issue, Generation: generation, ReadAt: r.now, Answer: &answer})
}

func (r *waitRig) ranOut(issue, kind string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), "delete from outbox where issue = $1 and kind = $2", issue, kind); err != nil {
		r.t.Fatalf("finish %s's %s rows: %v", issue, kind, err)
	}
}

func (r *waitRig) issue(key string) record.Issue {
	r.t.Helper()
	var issue *record.Issue
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(r.t.Context(), tx, key)
		return err
	})
	if issue == nil {
		r.t.Fatalf("%s is not recorded", key)
	}
	return *issue
}

func (r *waitRig) stored(key string) record.StoredWait {
	r.t.Helper()
	stored, err := storedWaitOf(r.issue(key))
	if err != nil {
		r.t.Fatal(err)
	}
	return stored
}

func (r *waitRig) withdrew(key string, withdrawn record.WaitWithdrawal) {
	r.t.Helper()
	issue := r.issue(key)
	stored, err := storedWaitOf(issue)
	if err != nil {
		r.t.Fatal(err)
	}
	stored.Withdrawn = append(stored.Withdrawn, withdrawn)
	if err := putStoredWait(&issue, stored); err != nil {
		r.t.Fatal(err)
	}
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error { return recordtest.WriteIssue(r.t.Context(), tx, record.NewStore(), issue) })
}

func (r *waitRig) stands(key string, want phase.Phase, status string) {
	r.t.Helper()
	issue := r.issue(key)
	if issue.Phase != want || issue.Status != status {
		r.t.Fatalf("%s stands at %s with status %s, want %s with %s", key, issue.Phase, issue.Status, want, status)
	}
}

func (r *waitRig) rows(issue, kind string) int {
	r.t.Helper()
	return len(issueOutboxOf(r.t, r.pool, issue, kind))
}

func (r *waitRig) statusWrites(issue, status string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1 and payload->>'status' = $2`,
		issue, status).Scan(&count); err != nil {
		r.t.Fatalf("count %s's %s status writes: %v", issue, status, err)
	}
	return count
}

func (r *waitRig) firstID(issue, kind, field, value string) int64 {
	r.t.Helper()
	var id *int64
	if err := r.pool.QueryRow(r.t.Context(), `select min(id) from outbox where issue = $1 and kind = $2 and ($3 = '' or payload->>$3 = $4)`,
		issue, kind, field, value).Scan(&id); err != nil {
		r.t.Fatalf("read %s's first %s row: %v", issue, kind, err)
	}
	if id == nil {
		return 0
	}
	return *id
}

func (r *waitRig) seedCheck(issue string, generation uint64, merge string, outcome record.CheckOutcome) {
	r.t.Helper()
	opened := r.now.Truncate(time.Microsecond)
	number := waitRootNumber
	if issue == waitChild {
		number = waitChildNumber
	}
	check := record.ProductionCheck{Issue: issue, Project: "LEGION", Tree: waitRoot, Repo: waitRepo, Number: number, MergeSHA: merge,
		OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour), Role: claim.RoleTester, Looks: 1, Generation: generation, OpenedGeneration: generation}
	if outcome != "" {
		closed := opened
		check.ClosedAt, check.Outcome = &closed, outcome
	} else {
		check.LookOpen = true
	}
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error { return record.NewStore().PutProductionCheck(r.t.Context(), tx, check) })
}

func (r *waitRig) seedDefect(issue, text string) int64 {
	r.t.Helper()
	var id int64
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().PutDefect(r.t.Context(), tx, record.Defect{Issue: issue, Generation: waitGeneration, Kind: record.DefectKindDefect,
			Text: text, Role: claim.RoleImplementer, Head: headOne, ReportedAt: r.now})
		return err
	})
	return id
}

func check(id, merge, answer, reason string) dispatch.CheckBlock {
	block := dispatch.CheckBlock{BlockID: id, ArtifactID: waitDocument, When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: merge}},
		PassStands:   dispatch.PassStands{Answer: answer, Reason: reason}}
	if reason == dispatch.PassStandsReasonFail {
		block.PassStands.Results, block.PassStands.Commit = []string{"result-" + id}, merge
	}
	return block
}

func passing(id, merge string) dispatch.CheckBlock {
	return check(id, merge, dispatch.PassStandsYes, "")
}

func noResult(id, merge string) dispatch.CheckBlock {
	return check(id, merge, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
}

func answerOf(issue string, children []dispatch.IssueChild, checks ...dispatch.CheckBlock) record.CheckReadAnswer {
	return record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue, VerificationArtifactID: waitDocument, Checks: checks}, Children: children}
}

func (r *waitRig) enteredVerifying(issue string, number int, merge, head string) {
	r.t.Helper()
	if got := r.statusWrites(issue, "testing"); got != 1 {
		r.t.Fatalf("%s's testing status writes = %d, want one", issue, got)
	}
	r.entryStands(issue, number, merge, head)
}

func (r *waitRig) entryStands(issue string, number int, merge, head string) {
	r.t.Helper()
	r.stands(issue, phase.Verifying, "testing")
	if got := r.statusWrites(issue, "done"); got != 0 {
		r.t.Fatalf("%s's done status writes = %d, want none: the merge closes nothing", issue, got)
	}
	got := r.issue(issue)
	if want := (recordMerge{number, head, merge, "main", waitRepo}); recordMergeOf(got) != want || !got.Merge.MergedAt.Equal(waitMergedAt) {
		r.t.Fatalf("%s's merge snapshot = %+v, want %+v merged at %s", issue, got.Merge, want, waitMergedAt)
	}
	if got.CloseWaitSince == nil || !got.CloseWaitSince.Equal(waitMergedAt) {
		r.t.Fatalf("%s waits since %v, want GitHub's merged_at %s", issue, got.CloseWaitSince, waitMergedAt)
	}
	if stored := r.stored(issue); stored.Entered.IsZero() || stored.Closed != nil || stored.Unread == nil {
		r.t.Fatalf("%s's stored wait = %+v, want the entry's moment and the read it waits for", issue, stored)
	}
	for kind, want := range map[string]int{"close_wait_publish": 1, "close_read": 1, "dispatch_message": 0} {
		if got := r.rows(issue, kind); got != want {
			r.t.Fatalf("%s's %s rows = %d, want %d", issue, kind, got, want)
		}
	}
	if got := noticesOfKind(r.t, r.pool, issue, "close-waits"); len(got) != 0 {
		r.t.Fatalf("%s's close-waits notices = %+v, want none on entry", issue, got)
	}
}

type recordMerge struct {
	number                int
	head, sha, base, repo string
}

func recordMergeOf(issue record.Issue) recordMerge {
	return recordMerge{issue.Merge.Number, issue.Merge.Head, issue.Merge.SHA, issue.Merge.Base, issue.Merge.Repo}
}

func TestAMergeInMergingDoesNotCloseWhileACheckHasNoPass(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.enteredVerifying(waitRoot, waitRootNumber, waitRootMerge, headOne)
	if got := slottedIssues(t, rig.pool); len(got) != 0 {
		t.Fatalf("slots = %v, want none: verifying holds no slot", got)
	}
	if got := rig.statusWrites(waitRoot, "testing"); got != 1 || rig.firstID(waitRoot, "dispatch_status", "observedStatus", "retro") == 0 {
		t.Fatalf("the testing write is not one written over retro")
	}

	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckRecorded)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Fatalf("done status writes = %d, want none while a check has no pass", got)
	}
	if stored := rig.stored(waitRoot); len(stored.Checks) != 1 || stored.Checks[0].ID != "c-after" || stored.Checks[0].Reason != dispatch.PassStandsReasonNoResult {
		t.Fatalf("the stored wait's checks = %+v, want c-after with no result", stored.Checks)
	}
}

func TestAMergeInRetroWaitsWhenTheIssueReachesMerging(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Retro, "retro")
	seedGate(t, rig.pool, record.DesignGate{Issue: waitRoot, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4)})
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(t, waitRoot, claim.RoleImplementer)})
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Retro, "retro")
	if got := noticesOfKind(t, rig.pool, waitRoot, "pr-merged"); len(got) != 1 {
		t.Fatalf("pr-merged notices = %+v, want one", got)
	}

	if result := rig.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(t, waitRoot, claim.RoleImplementer), Generation: waitGeneration,
		Summary: "retro done", Commit: headOne}); result.Refusal != nil {
		t.Fatalf("the retro's completion = %+v, want it taken", result.Refusal)
	}
	rig.enteredVerifying(waitRoot, waitRootNumber, waitRootMerge, headOne)
	for _, start := range superviseRowsOf(t, rig.pool, waitRoot, "start") {
		if start.Role == claim.RoleMerger {
			t.Fatalf("start rows hold the merger's %+v, want none: the pull request merged already", start)
		}
	}
}

func TestAReadOfAllPassesClosesTheIssue(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckRecorded)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
	if got := rig.rows(waitRoot, "linger_close"); got != 1 {
		t.Fatalf("linger_close rows = %d, want the root's tree lingering", got)
	}
}

func closedOnChecks(t *testing.T, rig *waitRig, issue string) {
	t.Helper()
	rig.stands(issue, phase.Done, "done")
	if got := rig.statusWrites(issue, "done"); got != 1 {
		t.Fatalf("%s's done status writes = %d, want one", issue, got)
	}
	closed := rig.issue(issue)
	if closed.ClosedOnChecksAt == nil {
		t.Fatalf("%s is not marked closed on its checks", issue)
	}
	if stored := rig.stored(issue); stored.Closed == nil || !stored.Closed.Equal(*closed.ClosedOnChecksAt) {
		t.Fatalf("%s's stored wait = %+v, want it closed at %s", issue, stored, closed.ClosedOnChecksAt)
	}
	publish, done := lastID(t, rig, issue, "close_wait_publish"), rig.firstID(issue, "dispatch_status", "status", "done")
	if publish == 0 || done == 0 || publish > done {
		t.Fatalf("close-wait.md's last row %d and the done write %d, want the document's row first", publish, done)
	}
}

func lastID(t *testing.T, rig *waitRig, issue, kind string) int64 {
	t.Helper()
	rows := issueOutboxOf(t, rig.pool, issue, kind)
	if len(rows) == 0 {
		return 0
	}
	return rows[len(rows)-1].id
}

func TestAMergeWithNothingToWaitForClosesAtTheRead(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func TestAWithdrawalMadeBeforeAMergeIsSaidInTheVersionAfterIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		linger  bool
		merging func(rig *waitRig)
	}{
		{name: "a merge in merging", merging: func(rig *waitRig) { rig.seedRoot(phase.Merging, "retro") }},
		{name: "a lingering tree's merge", linger: true, merging: func(rig *waitRig) { rig.seedRoot(phase.Merging, "retro") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			tc.merging(rig)
			if tc.linger {
				until := rig.now.Add(time.Hour)
				issue := rig.issue(waitRoot)
				issue.LingerUntil = &until
				seedRecord(t, rig.pool, func(tx pgx.Tx) error { return recordtest.WriteIssue(t.Context(), tx, record.NewStore(), issue) })
			}
			withdrawn := record.WaitWithdrawal{ID: 7, Text: "the retry never stops", Reason: "the retro fixed it", At: rig.now}
			rig.withdrew(waitRoot, withdrawn)
			rig.mergeRoot()

			stored := rig.stored(waitRoot)
			if len(stored.Withdrawn) != 1 || stored.Withdrawn[0].ID != withdrawn.ID || stored.Withdrawn[0].Reason != withdrawn.Reason {
				t.Fatalf("the stored wait's withdrawals after the merge = %+v, want defect %d with its reason: no version has said it yet",
					stored.Withdrawn, withdrawn.ID)
			}
			document, err := record.CloseWaitDocument(rig.issue(waitRoot))
			if err != nil {
				t.Fatalf("render close-wait.md: %v", err)
			}
			if !strings.Contains(document, withdrawn.Reason) || !strings.Contains(document, withdrawn.Text) {
				t.Fatalf("close-wait.md = %q, want it to name the withdrawn defect %d and its reason", document, withdrawn.ID)
			}
		})
	}
}

func TestAMergeWithAnIssueBeneathWaitsInVerifying(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.seedChild(waitChild, phase.Implementing, "in_progress")
	rig.mergeRoot()
	rig.enteredVerifying(waitRoot, waitRootNumber, waitRootMerge, headOne)
	if stored := rig.stored(waitRoot); len(stored.Beneath) != 1 || stored.Beneath[0].Key != waitChild || stored.Beneath[0].Status != "in_progress" {
		t.Fatalf("the stored wait's issues beneath = %+v, want %s in progress", stored.Beneath, waitChild)
	}
	rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "in_progress"}}, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")

	rig.ranOut(waitRoot, "close_read")
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: "backlog", Title: waitChild, Parent: waitRoot, Rank: "V"})
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.rows(waitRoot, "close_read"); got != 1 {
		t.Fatalf("the root's close_read rows after its child left = %d, want one", got)
	}
	rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "backlog"}}, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	if stored := rig.stored(waitRoot); len(stored.Beneath) != 0 || len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != waitChild {
		t.Fatalf("the stored wait after the child left the workflow for the backlog = %+v beneath, %+v open; want %s open in Dispatch alone",
			stored.Beneath, stored.OpenChildren, waitChild)
	}
	rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: record.DoneStatus}}, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func TestTheCloseReadsTheChildrenFromDispatch(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	filed := []dispatch.IssueChild{{Key: "LEGION-300", Status: "backlog"}}
	rig.read(waitRoot, answerOf(waitRoot, filed, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	var view closeView
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		view, err = rig.engine.closeWait(t.Context(), tx, rig.issue(waitRoot))
		return err
	})
	if !slices.Equal(view.wait.OpenChildren, []string{"LEGION-300"}) {
		t.Fatalf("closeWait's open children = %v, want LEGION-300", view.wait.OpenChildren)
	}
	if stored := rig.stored(waitRoot); len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != "LEGION-300" {
		t.Fatalf("the stored wait's open children = %+v, want LEGION-300", stored.OpenChildren)
	}
	rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: "LEGION-300", Status: "icebox"}}, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	if stored := rig.stored(waitRoot); len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != "LEGION-300" || stored.OpenChildren[0].Status != "icebox" {
		t.Fatalf("the stored wait's open children after the move to icebox = %+v, want LEGION-300 in icebox: Dispatch counts it open", stored.OpenChildren)
	}
	rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: "LEGION-300", Status: record.DoneStatus}}, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func TestAFreshUnsequencedChildReopenHoldsTheParentsClose(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"todo", "testing", "future_status"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.seedChild(waitChild, phase.Done, "done")
			rig.mergeRoot()
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: status}}, passing("c-after", waitRootMerge)))
			rig.stands(waitRoot, phase.Verifying, "testing")
			stored := rig.stored(waitRoot)
			if len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != waitChild || rig.statusWrites(waitRoot, "done") != 0 {
				t.Fatalf("after a fresh %s child read: wait %+v, done writes %d; want the close held on %s",
					status, stored, rig.statusWrites(waitRoot, "done"), waitChild)
			}
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "done"}}, passing("c-after", waitRootMerge)))
			closedOnChecks(t, rig, waitRoot)
		})
	}
}

func TestAChildThatIsATreeOfItsOwnHoldsTheClose(t *testing.T) {
	t.Parallel()
	const own = "LEGION-301"
	for _, tc := range []struct {
		name, status string
		stands       phase.Phase
		holds        bool
	}{
		{name: "its own tree at work", status: "in_progress", stands: phase.Implementing, holds: true},
		{name: "its own tree merged, waiting for its checks", status: "testing", stands: phase.Verifying, holds: true},
		{name: "control: its own tree done", status: "done", stands: phase.Done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			seedAt(t, rig.pool, record.Issue{Key: own, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: own, Project: "LEGION",
				Title: own, Phase: tc.stands, Generation: 1, Status: tc.status, DispatchStatus: tc.status, Rank: "W", LastDispatchSeq: 1}, tc.stands)
			rig.mergeRoot()
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: own, Status: tc.status}}, passing("c-after", waitRootMerge)))
			if !tc.holds {
				closedOnChecks(t, rig, waitRoot)
				return
			}
			rig.stands(waitRoot, phase.Verifying, "testing")
			var view closeView
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				var err error
				view, err = rig.engine.closeWait(t.Context(), tx, rig.issue(waitRoot))
				return err
			})
			if !slices.Equal(view.wait.OpenChildren, []string{own}) || len(view.wait.Beneath) != 0 {
				t.Fatalf("closeWait's open children = %v and issues beneath = %+v, want %s among the open children alone: it is no member of the root's tree",
					view.wait.OpenChildren, view.wait.Beneath, own)
			}
		})
	}
}

func TestTheWaitIsOneDocumentReplacedAtEachChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	entered := rig.stored(waitRoot)
	if entered.Entered.IsZero() || entered.Unread == nil || !entered.Unread.Since.Equal(entered.Entered) {
		t.Fatalf("the stored wait at the entry = %+v, want the entry's moment and the unread read since then", entered)
	}
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 1 {
		t.Fatalf("close_wait_publish rows at the entry = %d, want one", got)
	}
	rig.ranOut(waitRoot, "close_wait_publish")

	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	first := rig.stored(waitRoot)
	if first.Unread != nil || len(first.Checks) != 1 || !first.Checks[0].Since.Equal(rig.now) {
		t.Fatalf("the stored wait after the first read = %+v, want c-after standing since the read", first)
	}
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 1 {
		t.Fatalf("close_wait_publish rows after a change = %d, want one", got)
	}
	rig.ranOut(waitRoot, "close_wait_publish")

	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Fatalf("close_wait_publish rows after a read that changed nothing = %d, want none", got)
	}
	if again := rig.stored(waitRoot); !again.Checks[0].Since.Equal(first.Checks[0].Since) {
		t.Fatalf("c-after stands since %s after a read that changed nothing, want %s", again.Checks[0].Since, first.Checks[0].Since)
	}

	rig.read(waitRoot, answerOf(waitRoot, nil, check("c-after", waitRootMerge, dispatch.PassStandsUnknown, dispatch.PassStandsReasonNotPlaced)))
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 1 {
		t.Fatalf("close_wait_publish rows after the check's state changed = %d, want one", got)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, check("c-after", waitRootMerge, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)))
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 1 {
		t.Fatalf("close_wait_publish rows while one stands = %d, want that one", got)
	}
	rig.ranOut(waitRoot, "close_wait_publish")

	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
	if got := rig.rows(waitRoot, "dispatch_message"); got != 0 {
		t.Fatalf("Dispatch messages from the entry to the close = %d, want none", got)
	}
}

func TestTheLastChildsLeaveQueuesARead(t *testing.T) {
	t.Parallel()
	t.Run("the child closes on its checks", func(t *testing.T) {
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.seedChild(waitChild, phase.Merging, "retro")
		rig.mergeRoot()
		rig.mergeChild()
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "testing"}}, passing("c-after", waitRootMerge)))
		if stored := rig.stored(waitRoot); len(stored.Beneath) != 1 || len(stored.Checks) != 0 || stored.Unread != nil {
			t.Fatalf("the root's stored wait = %+v, want its child alone", stored)
		}
		rig.ranOut(waitRoot, "close_read")

		rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
		closedOnChecks(t, rig, waitChild)
		if got := rig.rows(waitRoot, "close_read"); got != 1 {
			t.Fatalf("the root's close_read rows after its child's close = %d, want one", got)
		}
		rig.stands(waitRoot, phase.Verifying, "testing")
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "done"}}, passing("c-after", waitRootMerge)))
		closedOnChecks(t, rig, waitRoot)
	})

	for _, tc := range []struct {
		name, status string
		closes       bool
	}{
		{name: "the child is cancelled, done with its reason", status: record.DoneStatus, closes: true},
		{name: "the child moves to icebox", status: "icebox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.seedChild(waitChild, phase.Implementing, "in_progress")
			rig.mergeRoot()
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "in_progress"}}, passing("c-after", waitRootMerge)))
			rig.ranOut(waitRoot, "close_read")

			kind := "issue.updated"
			if tc.closes {
				kind = "issue.closed"
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V"})
			if got := rig.rows(waitRoot, "close_read"); got != 1 {
				t.Fatalf("the root's close_read rows = %d, want one", got)
			}
			rig.stands(waitRoot, phase.Verifying, "testing")
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: tc.status}}, passing("c-after", waitRootMerge)))
			if tc.closes {
				closedOnChecks(t, rig, waitRoot)
				return
			}
			rig.stands(waitRoot, phase.Verifying, "testing")
			if stored := rig.stored(waitRoot); len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != waitChild || rig.statusWrites(waitRoot, "done") != 0 {
				t.Fatalf("after the read of the child in icebox: wait %+v, done writes %d; want the close held on %s",
					stored, rig.statusWrites(waitRoot, "done"), waitChild)
			}
		})
	}
}

func TestAMemberOfALingeringTreeClosesOnItsChecks(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	until := rig.now.Add(time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := noticesOfKind(t, rig.pool, waitChild, "child-closed"); len(got) != 0 {
		t.Fatalf("child-closed notices at the merge = %+v, want none: the member waits", got)
	}
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	closedOnChecks(t, rig, waitChild)
	if got := noticesOfKind(t, rig.pool, waitChild, "child-closed"); len(got) != 1 {
		t.Fatalf("child-closed notices at the close = %+v, want one", got)
	}
}

func TestAChildThatClosesOnItsChecksIsSuspendedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		role claim.Role
	}{
		{name: "production check recorded", role: claim.RoleTester},
		{name: "production check off", role: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, tc.role)
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.stands(waitChild, phase.Verifying, "testing")
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
				t.Fatalf("suspensions at the merge = %+v, want none", got)
			}
			if tc.role != "" {
				rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
				rig.report(waitChild, 1, "pass", "the check passed in production", nil)
				if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
					t.Fatalf("suspensions at the check's close in verifying = %+v, want none", got)
				}
			}
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
			closedOnChecks(t, rig, waitChild)
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
				t.Fatalf("suspensions of the child = %+v, want one", got)
			}
			if closed := superviseRequests(t, rig.pool, "issue_close"); closed[waitChild+"/"+string(claim.RoleTester)] != 1 {
				t.Fatalf("issue_close rows = %v, want the tester's claim closed once", closed)
			}
		})
	}
}

func TestTheFirstBootMovesAMergedIssueInMergingIntoVerifying(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Merging, Generation: waitGeneration, Status: "retro", DispatchStatus: "retro", Rank: "U", LastDispatchSeq: 1}, phase.Merging)
	seedTreeLifecycle(t, rig.pool, waitRoot)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitRoot, Repo: waitRepo, Number: waitRootNumber, Branch: "legion/" + waitRoot,
		Base: "main", HeadSHA: headOne, MergeSHA: waitRootMerge, Failing: []string{}})
	rig.seedChild(waitChild, phase.Implementing, "in_progress")

	rig.fact(intake.DaemonBooted{Boot: 1})
	rig.stands(waitRoot, phase.Verifying, "testing")
	root := rig.issue(waitRoot)
	if root.Merge.Number != waitRootNumber || root.Merge.SHA != waitRootMerge || root.Merge.Head != headOne {
		t.Fatalf("the merge snapshot after the boot = %+v, want #42 at %s", root.Merge, waitRootMerge)
	}
	if stored := rig.stored(waitRoot); len(stored.Beneath) != 1 || stored.Beneath[0].Key != waitChild {
		t.Fatalf("the stored wait after the boot = %+v, want %s beneath", stored, waitChild)
	}
	if got := rig.rows(waitRoot, "close_read"); got != 1 {
		t.Fatalf("close_read rows after the boot = %d, want one", got)
	}
}

func TestNoRoleStatementClosesTheIssue(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	for _, fact := range []intake.Fact{
		intake.SignOff{Issue: waitRoot, Generation: waitGeneration},
		intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", Generation: waitGeneration, Summary: "merged, done", Commit: headOne},
		intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: rig.check(waitRoot).OpenedAt, Verdict: "pass", Summary: "all good in production"},
	} {
		rig.fact(fact)
		rig.stands(waitRoot, phase.Verifying, "testing")
	}
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Fatalf("done status writes = %d, want none: no role's word closes the issue", got)
	}
}

func (r *waitRig) laterMerge() {
	r.t.Helper()
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(r.t.Context(), tx, waitRoot, record.Merge{Number: 77, Head: headThree, SHA: waitLaterMerge, Base: "main",
			Repo: waitRepo, MergedAt: waitMergedAt.Add(time.Hour)})
		return err
	})
}

func TestAReadThatNamesAnEarlierMergeDecidesNothing(t *testing.T) {
	t.Parallel()
	t.Run("C23_recorded_merge_changes_during_collection", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		first := rig.issue(waitRoot).Merge
		inFlight := answerOf(waitRoot, nil, noResult("c-after", waitChildMerge))
		inFlight.MergeAncestry = []record.MergeAncestry{{Repo: waitRepo, Base: "main", RecordedMerge: waitRootMerge, BasisMerge: waitChildMerge}}
		readAt := rig.now.Add(time.Minute)
		rig.laterMerge()
		latest := rig.issue(waitRoot).Merge
		seedPR(t, rig.pool, mergedRowOf(waitRoot, latest))
		rig.now = readAt.Add(time.Second)
		rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: waitGeneration, ReadAt: readAt, Answer: &inFlight})
		if wait := rig.stored(waitRoot); wait.Unread == nil || productionCheck(t, rig.pool, waitRoot) != nil {
			t.Fatalf("an in-flight proof for %s authorized the new recorded merge %s: %+v", waitRootMerge, waitLaterMerge, wait)
		}
		inFlight.MergeAncestry[0].RecordedMerge = waitLaterMerge
		rig.read(waitRoot, inFlight)
		for _, check := range checkOfEachMerge(t, rig.pool, waitRoot, "the fresh proof for the new recorded merge", first, latest) {
			if !check.Open() {
				t.Fatalf("fresh proof for the new recorded merge opened %+v, want each merge's normal check open", check)
			}
		}
	})
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.laterMerge()
	rig.ranOut(waitRoot, "close_read")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	if stored := rig.stored(waitRoot); stored.Unread == nil || !strings.Contains(stored.Unread.Cause, waitLaterMerge) {
		t.Fatalf("the stored wait = %+v, want it unread for a read that names no basis of %s", stored, waitLaterMerge)
	}
	if rows := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(rows) != 1 || !rows[0].nextAt.After(rig.now) {
		t.Fatalf("close_read rows = %+v, want one read again later", rows)
	}
	rig.ranOut(waitRoot, "close_read")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitLaterMerge)))
	closedOnChecks(t, rig, waitRoot)
}

func TestACheckDispatchCouldNotPlaceIsReadAgainOnTheBackoff(t *testing.T) {
	t.Parallel()
	type outcome struct {
		closed bool
		due    []time.Duration
	}
	reads := func(t *testing.T, block dispatch.CheckBlock) outcome {
		t.Helper()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.mergeRoot()
		rig.ranOut(waitRoot, "close_read")
		answer := answerOf(waitRoot, nil, block)
		var got outcome
		for range 2 {
			rig.read(waitRoot, answer)
			rows := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
			if len(rows) > 1 {
				t.Fatalf("close_read rows after the answer = %+v, want at most one", rows)
			}
			for _, row := range rows {
				got.due = append(got.due, row.nextAt.Sub(rig.now))
			}
			if rig.issue(waitRoot).Phase == phase.Done {
				closedOnChecks(t, rig, waitRoot)
				got.closed = true
				return got
			}
			rig.stands(waitRoot, phase.Verifying, "testing")
			if checks := rig.stored(waitRoot).Checks; len(checks) != 1 || checks[0].ID != block.BlockID || checks[0].When != block.When ||
				checks[0].Answer != block.PassStands.Answer || checks[0].Reason != block.PassStands.Reason {
				t.Fatalf("the stored wait's checks = %+v, want %s (%s) %s for %q",
					checks, block.BlockID, block.When, block.PassStands.Answer, block.PassStands.Reason)
			}
			if len(rows) == 1 {
				rig.ranOut(waitRoot, "close_read")
				rig.now = rows[0].nextAt
			}
		}
		passed := block
		passed.PassStands.Answer, passed.PassStands.Reason = dispatch.PassStandsYes, ""
		rig.read(waitRoot, answerOf(waitRoot, nil, passed))
		closedOnChecks(t, rig, waitRoot)
		return got
	}
	afterMerge := func(reason string) dispatch.CheckBlock {
		return check("c-after", waitRootMerge, dispatch.PassStandsUnknown, reason)
	}
	atTheMergeHead := func(reason string) dispatch.CheckBlock {
		block := beforeMergeAnswered("c-before", headOne, dispatch.PassStandsYes, "")
		block.PassStands.Answer, block.PassStands.Reason = dispatch.PassStandsUnknown, reason
		return block
	}
	readFailedAfter := reads(t, afterMerge(dispatch.PassStandsReasonReadFailed))
	readFailedAtHead := reads(t, atTheMergeHead(dispatch.PassStandsReasonReadFailed))
	for _, got := range []outcome{readFailedAfter, readFailedAtHead} {
		if got.closed || len(got.due) != 2 || got.due[0] != time.Minute || got.due[1] <= time.Minute {
			t.Fatalf("two reads of a check unknown for %s = %+v, want it held, read again a minute after the first and more than a minute after the second",
				dispatch.PassStandsReasonReadFailed, got)
		}
	}
	noRead := reads(t, noResult("c-after", waitRootMerge))
	if noRead.closed || len(noRead.due) != 0 {
		t.Fatalf("two reads of a check with no result = %+v, want it held with no read again: it waits for evidence", noRead)
	}
	fromSubject := reads(t, beforeMergeAnswered("c-before", headOne, dispatch.PassStandsYes, ""))
	if !fromSubject.closed || len(fromSubject.due) != 0 {
		t.Fatalf("a read of a check with a pass at the merge head = %+v, want it closed with no read again", fromSubject)
	}
	for _, tc := range []struct {
		name  string
		check dispatch.CheckBlock
		want  outcome
	}{
		{name: "after_merge not_placed", check: afterMerge(dispatch.PassStandsReasonNotPlaced), want: readFailedAfter},
		{name: "after_merge no_deploy", check: afterMerge(dispatch.PassStandsReasonNoDeploy), want: noRead},
		{name: "after_merge pass_and_fail", check: afterMerge(dispatch.PassStandsReasonPassAndFail), want: noRead},
		{name: "after_merge fail", check: afterMerge(dispatch.PassStandsReasonFail), want: noRead},
		{name: "after_merge program_not_named", check: afterMerge(dispatch.PassStandsReasonProgramNotNamed), want: noRead},
		{name: "after_merge deploy_not_merged", check: afterMerge(dispatch.PassStandsReasonDeployNotMerged), want: noRead},
		{name: "after_merge no_result_from_deploy", check: afterMerge(dispatch.PassStandsReasonNoResultFromDeploy), want: noRead},
		{name: "after_merge no_pull_request_on_branches", check: afterMerge(dispatch.PassStandsReasonNoPullRequestOnBranches), want: noRead},
		{name: "before_merge not_recorded", check: atTheMergeHead("not_recorded"), want: readFailedAtHead},
		{name: "before_merge comparison_budget_spent", check: atTheMergeHead("comparison_budget_spent"), want: readFailedAtHead},
		{name: "before_merge evidence_window_rolled", check: atTheMergeHead("evidence_window_rolled"), want: readFailedAtHead},
		{name: "before_merge not_placed", check: atTheMergeHead(dispatch.PassStandsReasonNotPlaced), want: fromSubject},
		{name: "before_merge no_deploy", check: atTheMergeHead(dispatch.PassStandsReasonNoDeploy), want: fromSubject},
		{name: "before_merge pass_and_fail", check: atTheMergeHead(dispatch.PassStandsReasonPassAndFail), want: fromSubject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := reads(t, tc.check); got.closed != tc.want.closed || !slices.Equal(got.due, tc.want.due) {
				t.Fatalf("two reads of %s (%s) unknown for %q = %+v, want %+v",
					tc.check.BlockID, tc.check.When, tc.check.PassStands.Reason, got, tc.want)
			}
		})
	}
	for _, reason := range []string{dispatch.PassStandsReasonNotPlaced, dispatch.PassStandsReasonReadFailed} {
		t.Run("proved later basis "+reason, func(t *testing.T) {
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.mergeRoot()
			rig.ranOut(waitRoot, "close_read")
			unknown := answerOf(waitRoot, nil, check("c-after", waitLaterMerge, dispatch.PassStandsUnknown, reason))
			unknown.MergeAncestry = []record.MergeAncestry{{Repo: waitRepo, Base: "main", RecordedMerge: waitRootMerge, BasisMerge: waitLaterMerge}}
			counted := func(after string) {
				t.Helper()
				wait := rig.stored(waitRoot)
				if wait.Unread != nil || len(wait.Checks) != 1 || wait.Checks[0].ID != "c-after" || wait.Checks[0].When != dispatch.CheckAfterMerge ||
					wait.Checks[0].Answer != dispatch.PassStandsUnknown || wait.Checks[0].Reason != reason {
					t.Fatalf("the stored wait after %s: unread %+v, checks %+v; want the read counted at %s, which holds %s, and c-after unknown for %s",
						after, wait.Unread, wait.Checks, waitLaterMerge, waitRootMerge, reason)
				}
			}
			rig.read(waitRoot, unknown)
			counted("the proved unknown answer")
			rows := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
			if len(rows) != 1 || !rows[0].nextAt.Equal(rig.now.Add(time.Minute)) {
				t.Fatalf("close_read rows after the proved unknown answer = %+v, want one due a minute after %s", rows, rig.now)
			}
			rig.ranOut(waitRoot, "close_read")
			rig.now = rows[0].nextAt
			rig.read(waitRoot, unknown)
			counted("the same proved answer again")
			again := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
			if len(again) != 1 || again[0].nextAt.Sub(rig.now) <= time.Minute {
				t.Fatalf("close_read rows after the same proved answer again = %+v, want one due more than a minute after %s", again, rig.now)
			}
		})
	}
}

func TestAPassOfAnEarlierMergeDoesNotReplaceTheNewestCheck(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	owedMerger(t, rig)
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckRecorded)
	rig.seedDefect(waitRoot, "the retro found the cache key unchecked")
	rig.laterMerge()
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitLaterMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	if stored := rig.stored(waitRoot); stored.Production == nil || stored.Production.State != record.ProductionOpening ||
		stored.Production.MergeSHA != waitLaterMerge || len(stored.ProductionChecks) != 0 {
		t.Fatalf("stored production wait = %+v, want a check of the newest merge to open, without relisting the earlier pass", stored)
	}
}

func TestAClaimFailureInVerifyingHoldsNothing(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	for _, role := range []claim.Role{claim.RoleMerger, claim.RoleImplementer} {
		rig.fact(intake.ClaimFailed{Issue: waitRoot, Role: role, Reason: "the launch failed"})
		rig.stands(waitRoot, phase.Verifying, "testing")
	}
	if got := noticesOfKind(t, rig.pool, waitRoot, "held"); len(got) != 0 {
		t.Fatalf("held notices = %+v, want none", got)
	}
}
