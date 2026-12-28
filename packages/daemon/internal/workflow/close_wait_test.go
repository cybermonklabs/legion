package workflow

import (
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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
	if got := r.statusWrites(issue, "testing"); got != 0 {
		r.t.Fatalf("%s's testing status writes = %d, want none: the daemon writes no display stage", issue, got)
	}
	r.entryStands(issue, number, merge, head)
}

func (r *waitRig) dispatchCloses(key string) {
	r.t.Helper()
	dispatchClosed(r.t, r.pool, func(_ string, fact intake.Fact) intake.Result { return r.fact(fact) }, key)
}

func dispatchClosed(t *testing.T, pool *pgxpool.Pool, apply func(id string, fact intake.Fact) intake.Result, key string) {
	t.Helper()
	issue := issueRecord(t, pool, key)
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	seq := issue.LastDispatchSeq + 1
	apply(fmt.Sprintf("dispatch-closed-%s-%d", key, seq), intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.closed", Status: record.DoneStatus,
		Title: issue.Title, Parent: parent, Rank: issue.Rank, ResolvedRepo: issue.Repo, HandedOver: issue.HandedOver, DaemonActor: true})
}

func closeAskedThenClosed(t *testing.T, pool *pgxpool.Pool, apply func(id string, fact intake.Fact) intake.Result, key string) {
	t.Helper()
	var closes []record.StatusWrite
	for _, write := range statusWrites(t, pool, key) {
		if write.Status == record.DoneStatus {
			closes = append(closes, write)
		}
	}
	if len(closes) != 1 || closes[0].Kind != record.CloseStatusRow {
		t.Fatalf("%s's status rows of done = %+v, want the one close request", key, closes)
	}
	if got := issueRecord(t, pool, key); got.Status == record.DoneStatus {
		t.Fatalf("%s holds status done before Dispatch closed it, want the status it had", key)
	}
	dispatchClosed(t, pool, apply, key)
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
	asked := rig.issue(issue)
	if asked.Phase != phase.Done || asked.Status == record.DoneStatus {
		t.Fatalf("%s stands at %s with status %s once its checks passed, want done with the status Dispatch has not yet closed", issue, asked.Phase, asked.Status)
	}
	var closes []record.StatusWrite
	for _, write := range statusWrites(t, rig.pool, issue) {
		if write.Status == record.DoneStatus {
			closes = append(closes, write)
		}
	}
	if len(closes) != 1 || closes[0] != record.CloseRequest(asked.DispatchStatus, closes[0].Reason, asked.Generation) {
		t.Fatalf("%s's status rows of done = %+v, want the one close request", issue, closes)
	}
	if asked.ClosedOnChecksAt == nil {
		t.Fatalf("%s is not marked closed on its checks", issue)
	}
	if stored := rig.stored(issue); stored.Closed == nil || !stored.Closed.Equal(*asked.ClosedOnChecksAt) {
		t.Fatalf("%s's stored wait = %+v, want it closed at %s", issue, stored, asked.ClosedOnChecksAt)
	}
	publish, done := lastID(t, rig, issue, "close_wait_publish"), rig.firstID(issue, "dispatch_status", "status", "done")
	if publish == 0 || done == 0 || publish > done {
		t.Fatalf("close-wait.md's last row %d and the close request %d, want the document's row first", publish, done)
	}
	rig.dispatchCloses(issue)
	rig.stands(issue, phase.Done, "done")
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
	closedOnChecks(t, rig, waitRoot)
}

func TestAFreshUnsequencedChildReopenHoldsTheParentsClose(t *testing.T) {
	t.Parallel()
	for _, child := range []struct {
		name        string
		nextChanges int
	}{
		{name: "a child done in its record"},
		{name: "a delivered child, its merge acted on by StartNextChange", nextChanges: 1},
	} {
		for _, status := range []string{"todo", "testing", "future_status"} {
			t.Run(child.name+", Dispatch at "+status, func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, "")
				rig.seedRoot(phase.Merging, "retro")
				rig.seedChild(waitChild, phase.Done, "done")
				if child.nextChanges > 0 {
					delivered := rig.issue(waitChild)
					delivered.NextChanges = child.nextChanges
					seedAt(t, rig.pool, delivered, phase.Done)
				}
				rig.mergeRoot()
				rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: status}}, passing("c-after", waitRootMerge)))
				rig.stands(waitRoot, phase.Verifying, "testing")
				stored := rig.stored(waitRoot)
				if len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != waitChild || rig.statusWrites(waitRoot, "done") != 0 {
					t.Fatalf("after a fresh %s child read: wait %+v, done writes %d; want the close held on %s: the parent's close waits for "+
						"the verified close of every open child, a delivered child's next change included (R41; the owner's ruling of "+
						"2026-12-27 19:58:01Z)", status, stored, rig.statusWrites(waitRoot, "done"), waitChild)
				}
				rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "done"}}, passing("c-after", waitRootMerge)))
				closedOnChecks(t, rig, waitRoot)
			})
		}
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
		{name: "its own tree merged, waiting for its checks", status: "testing", stands: phase.Verifying},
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

	t.Run("the child moves to icebox", func(t *testing.T) {
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.seedChild(waitChild, phase.Implementing, "in_progress")
		rig.mergeRoot()
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "in_progress"}}, passing("c-after", waitRootMerge)))
		rig.ranOut(waitRoot, "close_read")

		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: "icebox", Title: waitChild, Parent: waitRoot, Rank: "V"})
		if got := rig.rows(waitRoot, "close_read"); got != 1 {
			t.Fatalf("the root's close_read rows = %d, want one", got)
		}
		rig.stands(waitRoot, phase.Verifying, "testing")
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "icebox"}}, passing("c-after", waitRootMerge)))
		closedOnChecks(t, rig, waitRoot)
	})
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

func TestTheFirstBootFindsDeliveredTasksInARetainedWorkPhase(t *testing.T) {
	t.Parallel()
	rig := newWaitRigOn(t, attestationPool(t), "")
	const follow = "follow"
	mergePlace, followPlace := record.TaskPlace{Kind: record.PlaceMerge}, stepPlace(1)
	first := record.Merge{Repo: waitRepo, Number: waitRootNumber, Head: headOne, SHA: waitRootMerge, Base: "main", MergedAt: waitMergedAt}
	last := record.Merge{Repo: waitRepo, Number: waitChildNumber, Head: headTwo, SHA: waitLaterMerge, Base: "main", MergedAt: waitMergedAt.Add(time.Second)}
	// The preceding daemon finished the last task while a close hold still kept the issue at its work phase.
	root := record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Testing, Generation: waitGeneration, Status: "testing", DispatchStatus: "testing", Rank: "U",
		LastDispatchSeq: 1}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.PutStanding(ctx, tx, root, record.PhaseCopy{Phase: phase.Testing}); err != nil {
			return err
		}
		_, err := records.PutMergeSnapshot(ctx, tx, waitRoot, last)
		return err
	})
	seedTreeLifecycle(t, rig.pool, waitRoot)
	tasks := []record.PlanTask{
		{Issue: waitRoot, Generation: waitGeneration, PlanVersion: 1, Task: "left", BlockText: "Deliver left.",
			Merges: true, State: record.TaskDone, Place: mergePlace},
		{Issue: waitRoot, Generation: waitGeneration, PlanVersion: 1, Task: "right", BlockText: "Deliver right.",
			Merges: true, State: record.TaskDone, Place: mergePlace},
		{Issue: waitRoot, Generation: waitGeneration, PlanVersion: 1, Task: follow, BlockText: "Read the delivered change.",
			DoesNotMerge: true, Needs: []string{"left"}, State: record.TaskDone, Place: followPlace},
	}
	steps := []record.PlanStep{
		{Issue: waitRoot, Generation: waitGeneration, Task: "left", Position: 1, Role: "implementer", Agent: "implementer", Type: plan.TypeImplementation},
		{Issue: waitRoot, Generation: waitGeneration, Task: "right", Position: 1, Role: "implementer", Agent: "implementer-2", Type: plan.TypeImplementation},
		{Issue: waitRoot, Generation: waitGeneration, Task: follow, Position: 1, Role: "tester", Agent: "tester", Type: plan.TypeTesting},
	}
	merger := wakeTokenOf(t, waitRoot, claim.RoleMerger)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		version := record.PlanVersion{Issue: waitRoot, Generation: waitGeneration, Version: 1, ArtifactID: "retained-work",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, waitRoot, claim.RoleArchitect)), GivenAt: waitMergedAt.Add(-time.Hour)}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, waitRoot, waitGeneration, 1, planRolesOf(waitRoot, waitGeneration, 1, steps, nil)); err != nil {
			return err
		}
		if err := record.MarkMergerCompletion(ctx, records, tx, waitRoot, merger, first.Head, waitGeneration, 1); err != nil {
			return err
		}
		if err := record.MarkMergerCompletion(ctx, records, tx, waitRoot, merger, last.Head, waitGeneration, 2); err != nil {
			return err
		}
		return records.MarkRunStarted(ctx, tx, waitRoot, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), true)
	})
	branches := []string{claim.IssueBranch(waitRoot), claim.TaskBranchOfGive(waitRoot, "right", 1)}
	for i, merge := range []record.Merge{first, last} {
		task := tasks[i].Task
		seedTaskBranch(t, rig.pool, waitRoot, task, branches[i])
		seedPR(t, rig.pool, record.PullRequest{Issue: waitRoot, Task: task, Generation: waitGeneration, Repo: merge.Repo, Number: merge.Number,
			Branch: branches[i], Base: merge.Base, HeadSHA: merge.Head, State: record.PullRequestMerged, MergeSHA: merge.SHA,
			MergedAt: merge.MergedAt, MergedAsOwn: true, Failing: []string{}})
		seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, StepTask: task, Role: claim.RoleMerger, Claim: merger,
			HandoffCommit: merge.Head, CompletedAt: merge.MergedAt.Add(time.Second)})
		seedRunAt(t, rig.pool, waitRoot, waitGeneration, mergePlace.StepPlace(task), merger,
			record.RunEntry{Entry: int64(i + 1), Task: "Merge " + task + "."}, merge.MergedAt.Add(-time.Second), false)
	}
	tester := wakeTokenOf(t, waitRoot, claim.RoleTester)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, StepTask: follow, StepPlace: 1, Role: claim.RoleTester, Claim: tester,
		HandoffCommit: first.SHA, Verdict: "pass", CompletedAt: last.MergedAt.Add(2 * time.Second)})
	seedRunAt(t, rig.pool, waitRoot, waitGeneration, followPlace.StepPlace(follow), tester,
		record.RunEntry{Entry: 1, Task: "Read the delivered change."}, first.MergedAt.Add(time.Second), false)
	rig.stands(waitRoot, phase.Testing, "testing")
	if got := rig.issue(waitRoot).Merge; got.Number != last.Number || got.SHA != last.SHA {
		t.Fatalf("fixture: merge snapshot before boot = %+v, want #%d at %s", got, last.Number, last.SHA)
	}
	if got := rig.rows(waitRoot, string(record.OutboxKindCloseRead)); got != 0 {
		t.Fatalf("fixture: close reads before boot = %d, want none", got)
	}

	const bootID = "boot:LEGION:1"
	rig.engine.AwaitBoot("daemon", bootID)
	// The live boot sends no link facts when its link read has no new answer for the issue.
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "daemon", bootID,
		intake.DaemonBooted{Boot: 1}, rig.engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply %s: %v", bootID, err)
	}
	mustTake(t, "the boot", result)
	if !processedEvent(t, rig.pool, bootID) {
		t.Fatalf("the accepted boot has no receipt under %s", bootID)
	}
	closedDone(t, rig.pool, waitRoot, "boot with both deliveries and the last worker already done")
	if wait := rig.stored(waitRoot); wait.Entered.IsZero() || wait.EnteredGeneration != waitGeneration {
		t.Fatalf("boot kept verification entry %+v, want this generation's entry", wait)
	}
	rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseRead))
	if len(rows) != 1 {
		t.Fatalf("boot queued %d close reads, want one", len(rows))
	}
	payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: rows[0].id, Kind: record.OutboxKindCloseRead, Issue: waitRoot, Payload: rows[0].payload})
	if err != nil {
		t.Fatalf("decode the close read queued by boot: %v", err)
	}
	if read := payload.(record.CloseRead); read.Generation != waitGeneration {
		t.Fatalf("boot queued close read of generation %d, want %d", read.Generation, waitGeneration)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", first.SHA)))
	holdsItsWait(t, rig, waitRoot)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", last.SHA)))
	closedOnChecks(t, rig, waitRoot)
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
