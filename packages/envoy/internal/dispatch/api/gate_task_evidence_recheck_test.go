package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// carriedEverywhere answers the decision's GitHub reads: each accepted commit carries to the head,
// and each joined head keeps its inputs. With it a test holds the reads still while the workflow
// changes between the decision and its write.
type carriedEverywhere struct{}

func (carriedEverywhere) Carries(context.Context, string, string) (bool, error) { return true, nil }

func (carriedEverywhere) JoinedContains(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (carriedEverywhere) JoinedTree(context.Context, string, string, []workflowstore.JoinedContentScope) (string, error) {
	return "", nil
}

// confirmAuthor confirms attempt's first launch as confirm does, and names worker as the launch's
// agent. A native launch always names its agent: the daemon's taskAgentKey falls back to a key of
// the task itself. IndependentOf credits a check of a producer's work only when the producer's
// launch names an agent other than the check's, so a producer confirmed without one can never get
// an independent pass.
func (rig taskWorkflowRig) confirmAuthor(t *testing.T, attempt, team string, worker tourCaller) string {
	t.Helper()
	binding := uuid.NewString()
	wantStatus(t, "confirm launch "+attempt+" as its author", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "agent_key": worker.Token, "binding_id": binding,
		"readiness_revision": rig.launchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}

// TestTaskCarryRefusesADecidingReportThatChangedAfterTheDecision decides a joined delivery whose
// review passed at the pull request's head, so the review's receipt decides the merge but is not
// carried. Between the decision and its write, the review's pass changes at the same head: a
// correction gives it a new receipt, or a cancellation retires its launch. The write under the
// issue lock must refuse with RUN_REPORT_CONFLICT and record no carried head. A fresh decision
// after the change is accepted again, and its write records the carry.
//
// Red control: lockMergeEvidence skips MergeEvidenceStands (rc11-carry-skips-locked-recheck.patch).
// The carried receipt is the joined task's, which still stands, so both refusals then record a
// carried head and both rows fail.
func TestTaskCarryRefusesADecidingReportThatChangedAfterTheDecision(t *testing.T) {
	for _, change := range []string{"same_head_correction", "same_head_cancellation"} {
		t.Run(change, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
			h := mergewindowtest.NewHarness(t, f.database)
			const repo, head = mergewindowtest.Repo, taskWorkflowHead
			base := h.Origin.SHA("main")
			joined := f.take(t, "join", f.team)
			joiner := f.worker(t, "session-joiner")
			joinReceipt := f.reportFor(t, joined, f.confirmAuthor(t, joined, f.team, joiner), joiner, report.Facts{
				Summary: "Joined work", Commit: lifecycleNextHead,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: settlementPull},
			})
			review := f.take(t, "review", f.team)
			reviewer := f.worker(t, "session-reviewer")
			binding := f.confirmAt(t, review, reviewer, head)
			passed := f.reportReview(t, review, binding, reviewer, "pass")
			if change == "same_head_cancellation" {
				wantStatus(t, "apply the review's pass", f.call(t, http.MethodPut,
					"/runs/"+review+"/report-applications/"+passed.ID, f.daemon, nil), http.StatusOK)
			}
			writeTaskCarryHead(t, f, repo, head, "")
			gate := NewGateReader(f.served.deps, nil)
			decide := func(when string, receipt string) taskGateResult {
				t.Helper()
				snapshot, err := gate.s.readIssueWorkflow(t.Context(), f.issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				w := snapshot.TaskWorkflow
				decided, err := w.MergeEvidence(t.Context(), carriedEverywhere{}, head, repo, base, settlementPull)
				if err != nil || !decided.Accepted || len(decided.Missing) != 0 || !slices.Equal(decided.Carried, []string{joinReceipt.ID}) {
					t.Fatalf("%s: the decision at %s = %+v, %v; want it accepted, with no missing evidence, carrying %s alone",
						when, head, decided, err, joinReceipt.ID)
				}
				if decided.Basis.Producer.Receipt != joinReceipt.ID || !slices.ContainsFunc(decided.Basis.Reports, func(r workflowstore.DecidingReport) bool {
					return r.Attempt == review && r.Receipt == receipt && r.Commit == head && r.Pass
				}) {
					t.Fatalf("%s: the decision's basis %+v does not name the review's pass %s at %s", when, decided.Basis, receipt, head)
				}
				return taskGateResultOf(w, decided)
			}
			carriedHeads := func() int64 {
				t.Helper()
				return countRows(t, f.database, `select count(*) from workflow_task_carried_heads where issue_key = $1`, f.issue.Key)
			}
			evidence := decide("before the change", passed.ID)
			current := passed.ID
			switch change {
			case "same_head_correction":
				wantStatus(t, "the daemon returns the review's pass", f.call(t, http.MethodPut,
					"/runs/"+review+"/report-returns/"+passed.ID, f.daemon, map[string]any{"reason": "The review body needs a correction"}), http.StatusOK)
				corrected := decodeBody[report.Receipt](t, wantStatus(t, "the reviewer corrects its pass at the same head",
					f.call(t, http.MethodPut, "/runs/"+review+"/report", reviewer, report.Submission{
						Launch: 1, BindingID: binding, AfterReceipt: passed.ID,
						Facts: report.Facts{Summary: "Review pass, corrected", Verdict: "pass", Commit: head, Body: "{}"},
					}), http.StatusOK))
				if corrected.ID == "" || corrected.ID == passed.ID || corrected.Commit != head {
					t.Fatalf("the correction answered %+v; want a new receipt at %s", corrected, head)
				}
				current = corrected.ID
			case "same_head_cancellation":
				wantStatus(t, "cancel the review's launch", f.call(t, http.MethodDelete,
					"/runs/"+review+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
			}
			err := gate.recordTaskCarry(t.Context(), f.issue.Key, repo, settlementPull, base, head, evidence, true)
			var refusal *apiError
			if !errors.Is(err, errReportStale) || !errors.As(err, &refusal) || refusal.code.Name() != "RUN_REPORT_CONFLICT" {
				t.Fatalf("the carry after the %s: err=%v, want 409 RUN_REPORT_CONFLICT", change, err)
			}
			if got := carriedHeads(); got != 0 {
				t.Fatalf("the refused carry after the %s left %d carried heads, want none", change, got)
			}
			fresh := decide("after the change", current)
			if err := gate.recordTaskCarry(t.Context(), f.issue.Key, repo, settlementPull, base, head, fresh, true); err != nil {
				t.Fatalf("the carry of a fresh decision after the %s: %v", change, err)
			}
			if got := countRows(t, f.database, `select count(*) from workflow_task_carried_heads
				where issue_key = $1 and receipt_id = $2::uuid and head_sha = $3`, f.issue.Key, joinReceipt.ID, head); got != 1 || carriedHeads() != 1 {
				t.Fatalf("the fresh carry after the %s recorded %d heads for %s at %s (%d in all), want that one", change, got, joinReceipt.ID, head, carriedHeads())
			}
		})
	}
}

// TestTheGateFailsOnMissingEvidenceItCannotTrust gives the gate's mapping a decision whose list
// holds an item of a kind that is not declared and a joined_input item without its task and
// input. Neither may reach IssueResults or Failing as it is. Each becomes an invalid_evidence
// item, and the gate fails although the decision says accepted.
//
// Red control: checkedEvidence returns each item as it is (rc12-no-evidence-validation.patch).
// The two items then reach the list unchanged, with the Failing words unsigned_review and
// joined_input:a.
func TestTheGateFailsOnMissingEvidenceItCannotTrust(t *testing.T) {
	const head = taskWorkflowHead
	producer := &workflowstore.TaskAttempt{ID: uuid.NewString(), Task: "join", TaskKey: "join-key", Report: &report.Receipt{ID: uuid.NewString()}}
	got := taskGateResultOf(&workflowstore.TaskWorkflow{}, workflowstore.MergeEvidence{Head: head, Producer: producer, Accepted: true,
		Missing: []workflowstore.MissingEvidence{
			{Kind: "unsigned_review", Task: "join-key"},
			{Kind: workflowstore.MissingJoinedInput, Slug: "a", Expected: lifecycleNextHead},
		}})
	want := []workflowstore.MissingEvidence{
		{Kind: workflowstore.MissingInvalidEvidence, Task: "join-key", Invalid: `the kind "unsigned_review" is not declared`},
		{Kind: workflowstore.MissingInvalidEvidence, Slug: "a", Expected: lifecycleNextHead, Invalid: "joined_input lacks Task, Input"},
	}
	if !slices.Equal(got.missing, want) {
		t.Fatalf("the gate's typed list is %+v; want %+v", got.missing, want)
	}
	if !slices.Equal(got.failing, []string{workflowstore.MissingInvalidEvidence, workflowstore.MissingInvalidEvidence}) {
		t.Fatalf("the gate's failing words are %v; want invalid_evidence twice", got.failing)
	}
	results := mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: got.accepted,
		Failing: got.failing, MissingEvidence: got.missing, EvidenceHead: got.evidenceHead}
	if r := botReadiness("GATE-1", head, settlementPull, results); r.Ready || r.Reason != mergebot.LeftOutIssueResultsNotPassed {
		t.Fatalf("the bot reads the untrusted evidence as %+v; want %s", r, mergebot.LeftOutIssueResultsNotPassed)
	}
}
