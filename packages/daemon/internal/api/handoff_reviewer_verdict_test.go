package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// reviewerVerdictKey is the issue every case of a reviewer's verdict seeds; assertIssuePhase and
// recordedCompletions read it.
const reviewerVerdictKey = "LEGION-208"

// reviewingOn seeds reviewerVerdictKey at reviewing: its one task, default, passed its tester at
// headSHA (its passed and joined head), and its own pull request acme/widgets#42 stands at headSHA in
// state, merged into main (the task's own work is on main) or open. Every completion runs through
// the probe, which loads the state the workflow core judges it against. The reviewer's claim holds
// its task of reviewing at generation 1, entry 0, unread and unconfirmed, the task the completion
// route reads the run and the entry from (claimServes).
func reviewingOn(t *testing.T, state record.PullRequestState) (*harness, *noSourceRunProbe, liveClaim) {
	t.Helper()
	const key = reviewerVerdictKey
	probe := &noSourceRunProbe{}
	h, _ := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, func(o *Options) {
		engine := handoffEngine()
		probe.pool = o.Pool
		probe.core = workflowcore.New(o.Record, engine)
		probe.runner = coreRunner(o.Pool, o.Record, engine)
		o.Completions = probe
	})
	seedIssueAt(t, h, key, phase.Reviewing)
	records := record.NewStore()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), true); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, 1, plan.DefaultTask, headSHA); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, key, 1, plan.DefaultTask, headSHA, nil); err != nil {
			return err
		}
		pull := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(key), Base: "main",
			State: state, HeadSHA: headSHA, Failing: []string{}}
		if state == record.PullRequestMerged {
			pull.MergeSHA = headSHA
		}
		return records.PutPullRequest(ctx, tx, pull)
	}); err != nil {
		t.Fatal(err)
	}
	reviewer := untaskedClaim(t, h, key, claim.RoleReviewer)
	holdingTask(t, h, reviewer, supervise.RequestDeliver{ID: "outbox:914", Task: "Review the task.", Phase: phase.Reviewing,
		Generation: 1, Entry: 0, Role: claim.RoleReviewer, PlanTask: plan.DefaultTask})
	return h, probe, reviewer
}

// reviewerCompletion is the reviewer's completion of its review at headSHA with verdict, its
// report the review handoff of attempt 1.
func reviewerCompletion(t *testing.T, reviewer liveClaim, verdict string) HandoffCompleteRequest {
	t.Helper()
	return HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed the change", Verdict: verdict, Commit: headSHA,
		Report: reviewer.report("review", 1)}
}

// appliedThroughCore fails t unless the probe applied exactly one completion through the workflow
// core, whose load and run both succeeded.
func appliedThroughCore(t *testing.T, probe *noSourceRunProbe) {
	t.Helper()
	if probe.calls != 1 || probe.loadErr != nil || probe.runnerErr != nil {
		t.Fatalf("the route did not apply through an inspectable core: calls=%d load error=%v runner error=%v", probe.calls, probe.loadErr, probe.runnerErr)
	}
}

// coreEffects is each workflow effect of the completion the probe applied, in its order: the ends
// of steps and the tasks owed with their place, role and entry, the defects with their task and role,
// and every other effect by its kind.
func coreEffects(probe *noSourceRunProbe) []string {
	var effects []string
	for _, effect := range probe.result.Effects {
		if effect.Part != composed.PartWorkflow {
			continue
		}
		f := effect.Workflow
		switch f.Kind {
		case coreworkflow.EffectEndStep:
			effects = append(effects, fmt.Sprintf("%s(%s/%d/%s@%d %s)", f.Kind, f.Step.Task, f.Step.Place, f.Step.Role, f.Step.Entry, f.Step.Result))
		case coreworkflow.EffectOweTask:
			effects = append(effects, fmt.Sprintf("%s(%s/%d/%s@%d)", f.Kind, f.Owe.Task, f.Owe.Place, f.Owe.Role, f.Owe.Entry))
		case coreworkflow.EffectRecordDefect:
			effects = append(effects, fmt.Sprintf("%s(%s %s)", f.Kind, f.Defect.Task, f.Defect.Role))
		default:
			effects = append(effects, string(f.Kind))
		}
	}
	return effects
}

// issueDefect is one defect of an issue as its row holds it.
type issueDefect struct {
	kind, role, head, text, failureKey string
	open                               bool
}

// defectsOf is every defect of key, oldest first, open or not.
func defectsOf(t *testing.T, h *harness, key string) []issueDefect {
	t.Helper()
	rows, err := h.store.Pool().Query(t.Context(), `select kind, role, head, text, coalesce(failure_key, ''),
		withdrawn_at is null and merged_at is null from defects where issue = $1 order by id`, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var defects []issueDefect
	for rows.Next() {
		var d issueDefect
		if err := rows.Scan(&d.kind, &d.role, &d.head, &d.text, &d.failureKey, &d.open); err != nil {
			t.Fatal(err)
		}
		defects = append(defects, d)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return defects
}

// A reviewer sends its verdict, pass or fail, on any task (contract entry reviewer-verdict), and
// where its task's own pull request merged to main, the report of the step's agent alone decides the
// round (INFRA-3570 spec v135, "Work on main"): the reviewer's fail returns nothing, the issue
// records exactly one open defect, of kind defect, from the reviewer, at the head on main, naming
// the task, and the reviewer's step ends failed. Before the entry the route refused every verdict
// of a reviewer 400 VERDICT_ROLE_FORBIDDEN, so no reviewer could fail work on main at all.
func TestAReviewersFailOfWorkOnMainRecordsOneDefect(t *testing.T) {
	h, probe, reviewer := reviewingOn(t, record.PullRequestMerged)

	response := h.complete(reviewerCompletion(t, reviewer, "fail"))

	if response.Code != http.StatusOK {
		t.Fatalf("the reviewer's fail of work on main answered %d %s, want 200", response.Code, response.Body.String())
	}
	appliedThroughCore(t, probe)
	if loadedPull(probe.loaded) != coreworkflow.PullRequestMerged {
		t.Fatalf("the core loaded pull request %q, want merged: the task's own work is on main", loadedPull(probe.loaded))
	}
	if effects := coreEffects(probe); !slices.Contains(effects, "end_step(default/4/reviewer@0 failed)") {
		t.Fatalf("the core's effects are %q, want the reviewer's step at place 4 ended failed", effects)
	}
	defects := defectsOf(t, h, reviewerVerdictKey)
	if len(defects) != 1 {
		t.Fatalf("the issue holds defects %+v, want exactly one", defects)
	}
	d, task := defects[0], fmt.Sprintf("%s:1:%s:", reviewerVerdictKey, plan.DefaultTask)
	if !d.open || d.kind != string(record.DefectKindDefect) || d.role != string(claim.RoleReviewer) || d.head != headSHA ||
		!strings.HasPrefix(d.failureKey, task) || !strings.Contains(d.text, "failed task "+plan.DefaultTask+",") {
		t.Fatalf("the defect is %+v; want it open, of kind defect, from the reviewer, at head %s, its failure key under %q and its text naming task %s",
			d, headSHA, task, plan.DefaultTask)
	}
}

// reviewOutcome is what a completion of the reviewer changed: the workflow core's effects, the
// phase the issue then stands in, and how many defects it holds.
type reviewOutcome struct {
	effects []string
	phase   phase.Phase
	defects int
}

// The control of TestAReviewersFailOfWorkOnMainRecordsOneDefect: where the task's own pull request
// is open, so its work is not on main, the round stays GitHub's for now (INFRA-3570 plan task
// p-mc-review-pass widens the core's read of the reviewer's verdict), so the reviewer's pass and its
// fail are each taken and change nothing that the same completion with no verdict leaves: the same
// effects of the workflow core, the same phase, and no defect. Each runs against its own twin. The
// fault it catches is a defect, or any other move, from a reviewer's verdict on work not on main:
// a core that reads that verdict and records its fail as a failure of main fails it.
func TestAReviewersVerdictOnWorkNotOnMainChangesNothing(t *testing.T) {
	outcome := func(t *testing.T, verdict string) reviewOutcome {
		t.Helper()
		h, probe, reviewer := reviewingOn(t, record.PullRequestOpen)
		response := h.complete(reviewerCompletion(t, reviewer, verdict))
		if response.Code != http.StatusOK {
			t.Fatalf("the reviewer's completion with verdict %q answered %d %s, want 200", verdict, response.Code, response.Body.String())
		}
		appliedThroughCore(t, probe)
		if loadedPull(probe.loaded) != coreworkflow.PullRequestOpen || probe.loaded.Tasks[0].PassedHeadOnMain {
			t.Fatalf("the core loaded tasks %+v; want the one task, its own pull request open and its passed head not on main", probe.loaded.Tasks)
		}
		var stands phase.Phase
		var defects int
		if err := h.store.Pool().QueryRow(t.Context(), `select phase, (select count(*) from defects where issue = $1) from issues where key = $1`,
			reviewerVerdictKey).Scan(&stands, &defects); err != nil {
			t.Fatal(err)
		}
		return reviewOutcome{effects: coreEffects(probe), phase: stands, defects: defects}
	}
	none := outcome(t, "")
	if none.defects != 0 || none.phase != phase.Reviewing {
		t.Fatalf("the reviewer's completion with no verdict left %+v, want the issue in reviewing and no defect", none)
	}
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			got := outcome(t, verdict)
			if !slices.Equal(got.effects, none.effects) || got.phase != none.phase || got.defects != none.defects {
				t.Fatalf("the reviewer's %s left %+v, want what its completion with no verdict left, %+v", verdict, got, none)
			}
		})
	}
}

// A reviewer's verdict is pass or fail, as the tester's is. Any other, a production check's pending
// among them, is refused 400 VERDICT_ROLE_FORBIDDEN in that refusal's words, which name the
// reviewer, and nothing reaches the workflow core or is recorded.
func TestAReviewersVerdictIsPassOrFail(t *testing.T) {
	for _, verdict := range []string{"pending", "maybe"} {
		t.Run(verdict, func(t *testing.T) {
			h, probe, reviewer := reviewingOn(t, record.PullRequestOpen)
			refusedSaying(t, h.complete(reviewerCompletion(t, reviewer, verdict)), http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN",
				"only a tester, a reviewer, a role of the deployment or a role of the issue's plan reports a verdict, pass or fail")
			if probe.calls != 0 {
				t.Fatalf("the refused verdict %q reached the workflow core %d times, want none", verdict, probe.calls)
			}
			if got := recordedCompletions(t, h, claim.RoleReviewer); got != 0 {
				t.Fatalf("the refused verdict %q left %d reviewer completions recorded, want none", verdict, got)
			}
		})
	}
}

// The workflow core returns no reviewed task to a step a report names, so a reviewer's completion
// that names returnTo is refused 400 RETURN_TO_NEEDS_FAIL with its fail as with no verdict, in the
// words the refusal had before a reviewer could send a verdict, and nothing reaches the core.
func TestAReviewersCompletionNamesNoReturnTo(t *testing.T) {
	one := 1
	for _, tc := range []struct{ name, verdict string }{{"no verdict", ""}, {"fail", "fail"}} {
		t.Run(tc.name, func(t *testing.T) {
			h, probe, reviewer := reviewingOn(t, record.PullRequestOpen)
			req := reviewerCompletion(t, reviewer, tc.verdict)
			req.ReturnTo = &one
			refusedSaying(t, h.complete(req), http.StatusBadRequest, "RETURN_TO_NEEDS_FAIL",
				"this completion of phase reviewing of LEGION-208 names returnTo, and only the completion of a step that failed, with the verdict fail, names the step its task returns to: send it again without returnTo; nothing was recorded")
			if probe.calls != 0 {
				t.Fatalf("the refused returnTo reached the workflow core %d times, want none", probe.calls)
			}
		})
	}
}
