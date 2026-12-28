package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A reviewer imported from the legacy workflow serves a side review in session S1 at process
// generation G1, the generation its imported launch carries as its number. S1 stages the report.
// Then the claim abandons S1 and runs again as S2 at G2, and S2 sends the same completion again:
// api's stageLegacyCompletion replays it through StageResumedLegacyTaskWorkflowReport.
const (
	resumedReplayIssue    = "LEGION-209"
	resumedReplayImport   = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
	resumedReplayPlan     = "6d0b2f5e-0e5c-4c55-9f58-5d5c2cf1d6a1"
	resumedReplayAttempt  = "1816ef6e-6fec-404e-a875-0676e003dfb2"
	resumedReplayBinding  = "651c1741-84e5-4161-bdd2-e1b40c4835ef"
	resumedReplayToken    = claim.Token("legion-legion-legion-209-reviewer")
	resumedReplayOriginal = "session-original-reviewer"
	resumedReplayResumed  = "session-resumed-reviewer"
	resumedReplayPrior    = uint64(3) // G1: the abandoned session's process, and its imported launch number
	resumedReplayNext     = uint64(4) // G2: the resumed session's process
	resumedReplayRun      = int64(2)  // the issue generation the reviewer serves
	resumedReplayEntry    = int64(5)
	resumedReplayRepo     = "acme/widgets"
	resumedReplayOwnPull  = 42
	resumedReplaySidePull = 77
	resumedReplayOwnHead  = "1111111111111111111111111111111111111111"
	resumedReplaySideHead = "2222222222222222222222222222222222222222"
	// The daemon's importedTaskKey of a plan task with no block id.
	resumedReplayTask = "default/review"
)

var resumedReplayStarted = time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

func resumedReplayFacts() report.Facts {
	return report.Facts{Summary: "Reviewed the assigned pull.", Verdict: "pass", Commit: resumedReplaySideHead,
		Body: `{"head":"` + resumedReplaySideHead + `","review":"Reviewed #77."}`}
}

type resumedReplayFixture struct {
	t      *testing.T
	ctx    context.Context
	st     *Store
	team   string
	worker supervise.Claim
}

// newResumedReplayFixture builds the state up to S1's staged report with the writers production
// runs: the claim through PutClaim, the import through ReserveImportedTaskTeam,
// KeepTaskWorkflowImport and CompleteTaskWorkflowImport, the assigned review through record's
// writers, and the report through StageLegacyTaskWorkflowReport. Two rows have no writer in this
// release: the issue row, and the import's legacy source, which only the upgrade's
// capture_task_workflow_imports() writes.
func newResumedReplayFixture(t *testing.T) *resumedReplayFixture {
	t.Helper()
	f := &resumedReplayFixture{t: t, ctx: t.Context(), st: migratedStore(t)}
	pool := f.st.Pool()
	if _, err := pool.Exec(f.ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'An imported side review', 'reviewing', $2, 'in_progress', 'A', 1)`,
		resumedReplayIssue, resumedReplayRun); err != nil {
		t.Fatal(err)
	}
	f.worker = supervise.Claim{
		Token: resumedReplayToken, Project: "legion", Tree: resumedReplayIssue, Issue: resumedReplayIssue,
		Role: claim.RoleReviewer, Generation: resumedReplayPrior,
		Session: resumedReplayOriginal, SessionFile: "/state/sessions/reviewer-original.jsonl",
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: resumedReplayToken, Incarnation: "31001:900001",
			Tmux: &runtime.TmuxLocator{Window: "@3", Pane: "%41"}},
		State:             supervise.StateWorking,
		ServingGeneration: uint64(resumedReplayRun),
		ServedEntry:       resumedReplayEntry,
	}
	f.putClaim("the original reviewer")

	legacy := fmt.Sprintf(`{
		"claims":[{"token":%q,"role":"reviewer","session":%q,"generation":%d,"state":"working",
			"serving_generation":%d,"served_entry":%d}],
		"tasks":[{"task":"default","generation":%d,"state":"running","position":4}],
		"runs":[{"task":"default","kind":"step","place":4,"starts":1,"generation":%d,"entry":%d,"claim":%q,
			"role":"reviewer","run":"open","started_at":%q,"pr_repo":%q,"pr_number":%d,"record":{"id":%q}}]
	}`, resumedReplayToken, resumedReplayOriginal, resumedReplayPrior, resumedReplayRun, resumedReplayEntry,
		resumedReplayRun, resumedReplayRun, resumedReplayEntry, resumedReplayToken,
		resumedReplayStarted.Format(time.RFC3339), resumedReplayRepo, resumedReplayOwnPull, resumedReplayAttempt)
	tasks := fmt.Sprintf(`[{"id":"review","role":"reviewer","type":"review","generation":%d,"legacy_task":"default","legacy_place":4}]`,
		resumedReplayRun)
	if _, err := pool.Exec(f.ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', $2::uuid, $3, $4::jsonb, $5::jsonb)`,
		resumedReplayIssue, resumedReplayImport, resumedReplayRun, tasks, legacy); err != nil {
		t.Fatal(err)
	}

	var err error
	if f.team, err = ReserveImportedTaskTeam(f.ctx, pool, resumedReplayIssue); err != nil {
		t.Fatal(err)
	}
	stage, err := ReadTaskWorkflowImport(f.ctx, pool, resumedReplayIssue)
	if err != nil || stage.ID != resumedReplayImport {
		t.Fatalf("read the staged import: %+v, %v", stage, err)
	}
	input := dispatch.TaskWorkflowImport{ID: resumedReplayImport,
		Plan: &dispatch.TaskImportPlan{
			WorkflowPlan: dispatch.WorkflowPlan{ID: resumedReplayPlan, Generation: resumedReplayRun, Source: "default"},
			Tasks:        []dispatch.TaskImportPlanTask{{WorkflowTask: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review"}}},
		},
		Attempts: []dispatch.TaskImportAttempt{{ID: resumedReplayAttempt, Task: "review", TeamRun: f.team, Current: true,
			Role: "reviewer", LegacyTask: "default", LegacyPlace: 4,
			Launches: []dispatch.TaskImportLaunch{{BindingID: resumedReplayBinding, WorkflowLaunch: dispatch.WorkflowLaunch{
				Number: resumedReplayPrior, Session: resumedReplayOriginal, Agent: string(resumedReplayToken),
				Placement: &report.Placement{Workspace: "issue", PlaceKey: resumedReplayTask, Repository: resumedReplayRepo,
					PullRequest: resumedReplayOwnPull, Revision: resumedReplayOwnHead},
			}}},
		}},
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if stage.Payload, err = KeepTaskWorkflowImport(f.ctx, pool, resumedReplayIssue, stage, body); err != nil {
		t.Fatalf("keep the import payload: %v", err)
	}
	receipt, err := json.Marshal(dispatch.TaskWorkflowImportReceipt{ID: resumedReplayImport, Plan: resumedReplayPlan})
	if err != nil {
		t.Fatal(err)
	}
	// As the daemon's legacyTaskWorkflow.processes gives the one live legacy process of the attempt.
	if err := CompleteTaskWorkflowImport(f.ctx, pool, resumedReplayIssue, stage.ID, receipt, []ImportedTaskProcess{{
		TaskLaunch:      claim.TaskLaunch{Issue: resumedReplayIssue, Task: resumedReplayTask, Attempt: resumedReplayAttempt, Launch: resumedReplayPrior},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: f.team, BindingID: resumedReplayBinding},
		Claim:           string(resumedReplayToken), Session: resumedReplayOriginal, Generation: resumedReplayPrior,
	}}); err != nil {
		t.Fatalf("complete the import: %v", err)
	}

	review := record.SubmittedReview{Request: strings.Repeat("a", 64), Issue: resumedReplayIssue, Repo: resumedReplayRepo,
		Number: resumedReplaySidePull, Head: resumedReplaySideHead, Event: record.ReviewApprove, Claim: resumedReplayToken,
		Session: resumedReplayOriginal, Entry: resumedReplayEntry, RecordedAt: resumedReplayStarted.Add(time.Hour)}
	if err := Transact(f.ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.StartSubmittedReview(ctx, tx, review); err != nil {
			return err
		}
		review.ReviewID, review.SubmittedAt, review.Assigned = 9001, resumedReplayStarted.Add(time.Hour), true
		return records.PutSubmittedReview(ctx, tx, review)
	}); err != nil {
		t.Fatalf("record the assigned review of #%d: %v", resumedReplaySidePull, err)
	}

	if scoped, err := StageLegacyTaskWorkflowReport(f.ctx, pool, resumedReplayIssue, resumedReplayToken,
		resumedReplayOriginal, resumedReplayPrior, resumedReplayFacts()); err != nil || !scoped {
		t.Fatalf("the original session staged its side review: scoped=%t, error=%v", scoped, err)
	}
	f.wantOneStagedReport("after the original session's report")
	return f
}

func (f *resumedReplayFixture) putClaim(what string) {
	f.t.Helper()
	if _, err := f.st.PutClaim(f.ctx, f.worker); err != nil {
		f.t.Fatalf("put the claim of %s: %v", what, err)
	}
}

// endOriginalProcess records the end of S1's process on the claim, as the machine does when it
// sees the process end.
func (f *resumedReplayFixture) endOriginalProcess() {
	f.t.Helper()
	ended := resumedReplayStarted.Add(2 * time.Hour)
	f.worker.ProcessEnded = supervise.EndedProcess{At: ended, ObservedAt: ended, Generation: f.worker.Generation,
		Incarnation: f.worker.Locator.Incarnation}
	f.putClaim("the ended original process")
}

// recordLaunchEnd is the slot pass over the attempt once the claim shows the end
// (daemon task_launch.go: LatestTaskLaunch, then RecordTaskProcessExit).
func (f *resumedReplayFixture) recordLaunchEnd() {
	f.t.Helper()
	launch, found, err := f.st.LatestTaskLaunch(f.ctx, resumedReplayIssue, resumedReplayTask, resumedReplayAttempt)
	if err != nil || !found || launch.Launch != resumedReplayPrior {
		f.t.Fatalf("the slot pass read the imported launch: %+v, %t, %v", launch, found, err)
	}
	if err := f.st.RecordTaskProcessExit(f.ctx, launch); err != nil {
		f.t.Fatalf("record the end of the imported launch: %v", err)
	}
}

// resume abandons S1 and runs the claim as S2 at G2. With relaunch, the slot pass first reserves
// the attempt's next launch and binds it to the new process, as task_launch.go does.
func (f *resumedReplayFixture) resume(relaunch bool) {
	f.t.Helper()
	var next SavedTaskLaunch
	if relaunch {
		var err error
		next, err = f.st.ReserveTaskLaunch(f.ctx, claim.TaskLaunch{Issue: resumedReplayIssue, Task: resumedReplayTask,
			Attempt: resumedReplayAttempt, Launch: resumedReplayPrior + 1}, f.team, resumedReplayToken)
		if err != nil {
			f.t.Fatalf("reserve the next launch of the attempt: %v", err)
		}
	}
	f.worker.Abandoned = supervise.AbandonedSession{Session: f.worker.Session, SessionFile: f.worker.SessionFile,
		Why: "its launches ended before it finished a turn", At: resumedReplayStarted.Add(3 * time.Hour)}
	f.worker.ProcessEnded.ObservedAt = time.Time{}
	f.worker.Generation, f.worker.Session = resumedReplayNext, resumedReplayResumed
	f.worker.SessionFile = "/state/sessions/reviewer-resumed.jsonl"
	f.worker.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: resumedReplayToken, Incarnation: "31002:900002",
		Tmux: &runtime.TmuxLocator{Window: "@3", Pane: "%42"}}
	f.putClaim("the resumed reviewer")
	if relaunch {
		if err := f.st.BindTaskProcess(f.ctx, next, f.worker.Generation); err != nil {
			f.t.Fatalf("bind the next launch to the resumed process: %v", err)
		}
		if err := f.st.RecordTaskSession(f.ctx, next, f.worker.Session); err != nil {
			f.t.Fatalf("record the resumed session on the next launch: %v", err)
		}
	}
}

// replay calls the store as api's stageLegacyCompletion does for a reviewer with an abandoned session.
func (f *resumedReplayFixture) replay() (bool, error) {
	f.t.Helper()
	worker := f.worker
	prior := LegacyReviewReplay{Session: worker.Abandoned.Session,
		Generation: worker.ServingRun(), Entry: worker.ServingEntry(claim.RoleReviewer)}
	return StageResumedLegacyTaskWorkflowReport(f.ctx, f.st.Pool(), resumedReplayIssue, worker.Token, worker.Session,
		worker.Generation, prior, resumedReplayFacts())
}

// priorLaunch reads the imported launch of S1 and logs every launch of the attempt.
func (f *resumedReplayFixture) priorLaunch() SavedTaskLaunch {
	f.t.Helper()
	launches, err := f.st.TaskLaunches(f.ctx, resumedReplayIssue, resumedReplayTask)
	if err != nil {
		f.t.Fatal(err)
	}
	var prior SavedTaskLaunch
	for _, l := range launches {
		ended := "open"
		if l.EndedAt != nil {
			ended = "ended " + l.EndedAt.UTC().Format(time.RFC3339)
		}
		f.t.Logf("task_agent_launches: attempt %s launch %d session %q process_generation %d %s",
			l.Attempt, l.Launch, l.Session, l.ProcessGeneration, ended)
		if l.Attempt == resumedReplayAttempt && l.Launch == resumedReplayPrior {
			prior = l
		}
	}
	if prior.BindingID != resumedReplayBinding || prior.Session != resumedReplayOriginal || prior.ProcessGeneration != resumedReplayPrior {
		f.t.Fatalf("the imported launch of the original session = %+v, want binding %s, session %s, process generation %d",
			prior, resumedReplayBinding, resumedReplayOriginal, resumedReplayPrior)
	}
	return prior
}

func (f *resumedReplayFixture) wantOneStagedReport(when string) {
	f.t.Helper()
	staged, err := ReadTaskWorkflowReports(f.ctx, f.st.Pool(), resumedReplayIssue)
	if err != nil {
		f.t.Fatal(err)
	}
	want := resumedReplayFacts()
	want.PullRequest = &report.ResultPullRequest{Repository: resumedReplayRepo, Number: resumedReplaySidePull}
	if len(staged) != 1 || staged[0].Attempt != resumedReplayAttempt || staged[0].Launch != resumedReplayPrior ||
		staged[0].Session != resumedReplayOriginal || !staged[0].Facts.SameAs(want) {
		f.t.Fatalf("%s, staged reports = %+v, want one report of launch %d in %s naming %s#%d",
			when, staged, resumedReplayPrior, resumedReplayOriginal, resumedReplayRepo, resumedReplaySidePull)
	}
}

// The slot pass ends the imported launch when it sees S1's process end, and keeps its process
// generation G1. The replay reads launches at G1, so it must not take that end as a newer launch
// replacing the report.
func TestAResumedReviewerReplaysItsStagedSideReviewAfterThePriorLaunchEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		relaunch bool
	}{
		{"the claim resumes alone", false},
		{"the slot pass relaunches the attempt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newResumedReplayFixture(t)
			f.endOriginalProcess()
			f.recordLaunchEnd()
			f.resume(tc.relaunch)
			if prior := f.priorLaunch(); prior.EndedAt == nil {
				t.Fatalf("the slot pass left the imported launch open: %+v", prior)
			}
			scoped, err := f.replay()
			if err != nil || !scoped {
				t.Fatalf("the resumed reviewer's replay: scoped=%t, error=%v (ErrLegacyTaskReportNotCurrent: %t); want the staged report answered",
					scoped, err, errors.Is(err, ErrLegacyTaskReportNotCurrent))
			}
			f.wantOneStagedReport("after the replay")
		})
	}
}

// Before the slot pass records the end, the imported launch is still open: the same replay is
// answered. This separates the ended launch from every other refusal of the replay.
func TestAResumedReviewerReplaysItsStagedSideReviewBeforeThePriorLaunchEnds(t *testing.T) {
	t.Parallel()
	f := newResumedReplayFixture(t)
	f.endOriginalProcess()
	f.resume(false)
	if prior := f.priorLaunch(); prior.EndedAt != nil {
		t.Fatalf("the imported launch ended before the slot pass ran: %+v", prior)
	}
	scoped, err := f.replay()
	if err != nil || !scoped {
		t.Fatalf("the resumed reviewer's replay: scoped=%t, error=%v (ErrLegacyTaskReportNotCurrent: %t); want the staged report answered",
			scoped, err, errors.Is(err, ErrLegacyTaskReportNotCurrent))
	}
	f.wantOneStagedReport("after the replay")
}

// The ended launch still refuses a report that is not a replay. The original session sends its
// report again while the claim still names its process but has lost the process's address; the
// slot pass probes the launch's process gone and ends the launch (daemon task_launch.go,
// RecordObservedTaskExit). The same retry is answered before that end and refused after it.
func TestTheOriginalSessionsRetryIsRefusedOnceTheSlotPassEndsItsLaunch(t *testing.T) {
	t.Parallel()
	f := newResumedReplayFixture(t)
	f.worker.Locator, f.worker.State = nil, supervise.StateQueued
	f.putClaim("the original reviewer without its process address")
	retry := func() (bool, error) {
		return StageLegacyTaskWorkflowReport(f.ctx, f.st.Pool(), resumedReplayIssue, resumedReplayToken,
			resumedReplayOriginal, resumedReplayPrior, resumedReplayFacts())
	}
	if scoped, err := retry(); err != nil || !scoped {
		t.Fatalf("the original session's retry while its launch is open: scoped=%t, error=%v; want it answered", scoped, err)
	}
	prior := f.priorLaunch()
	if prior.EndedAt != nil || prior.ProcessLocator == nil {
		t.Fatalf("the imported launch before the probe = %+v, want it open with its process address", prior)
	}
	if err := f.st.RecordObservedTaskExit(f.ctx, prior, runtime.Observation{Locator: *prior.ProcessLocator, Kind: runtime.Gone,
		At: resumedReplayStarted.Add(2 * time.Hour)}); err != nil {
		t.Fatalf("record the probed end of the imported launch: %v", err)
	}
	if prior := f.priorLaunch(); prior.EndedAt == nil {
		t.Fatalf("the probe left the imported launch open: %+v", prior)
	}
	if scoped, err := retry(); !errors.Is(err, ErrLegacyTaskReportNotCurrent) {
		t.Fatalf("the original session's retry after its launch ended: scoped=%t, error=%v; want ErrLegacyTaskReportNotCurrent", scoped, err)
	}
	f.wantOneStagedReport("after the refused retry")
}
