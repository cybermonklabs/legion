package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestImplementationStartWaitsForItsCitedScopeAndVersion(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
	d := &implementationApprovalDispatch{approvedSpec: 2, latestSpec: 2}
	r.runner.dispatch = d

	old := implementationStart(startsRoot, "old", claim.RoleImplementer, phase.Implementing)
	stillReady := implementationStart(startsRoot, "still-ready", "builder", phase.Step)
	changed := implementationStart(startsRoot, "changed", "coder", phase.Step)
	ready := implementationStart(startsRoot, "ready", claim.RolePlanner, phase.Planning)
	wrongScope := implementationStart(startsRoot, "wrong-scope", claim.RoleImplementer, phase.Implementing)
	seedImplementationStarts(t, r, startsRoot, old, changed, stillReady, ready)
	seedImplementationStarts(t, r, startsChild, wrongScope)

	drain := func() {
		t.Helper()
		if err := r.runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	launched := func(token claim.Token) bool {
		_, found := r.runner.supervisor.Machine(token)
		return found
	}
	queue := func(key string, start record.SuperviseRequest) {
		t.Helper()
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, key, start, r.clock))
	}
	queue(startsRoot, old)
	drain()
	oldToken := mustClaimToken(t, startsRoot, old.Role)
	oldWorker, found := r.runner.supervisor.Machine(oldToken)
	if !found || r.spawns() != 1 {
		t.Fatalf("approved v2 worker did not launch: claim=%t, spawns=%d, rows=%d", found, r.spawns(), outboxRowsOfKind(t, r.pool, startsRoot, record.OutboxKindSupervise))
	}
	before := oldWorker.Claim()
	d.latestSpec = 3
	queue(startsRoot, changed)
	queue(startsRoot, ready)
	queue(startsRoot, stillReady)
	queue(startsChild, wrongScope)
	drain()
	changedToken := mustClaimToken(t, startsRoot, changed.Role)
	if launched(changedToken) || launched(mustClaimToken(t, startsChild, wrongScope.Role)) {
		t.Fatal("implementation launched for a v3 draft or for a requirement outside the approved scope")
	}
	if !launched(mustClaimToken(t, startsRoot, ready.Role)) || !launched(mustClaimToken(t, startsRoot, stillReady.Role)) || r.spawns() != 3 {
		t.Fatalf("the draft held unrelated planning or approved v2 work: spawns=%d", r.spawns())
	}
	if after := oldWorker.Claim(); after.LastStartRow != before.LastStartRow || after.SuspendedBy != before.SuspendedBy {
		t.Fatalf("newer draft changed the running v2 claim: suspension %s -> %s, start row %d -> %d", before.SuspendedBy, after.SuspendedBy, before.LastStartRow, after.LastStartRow)
	}
	if got := outboxRowsOfKind(t, r.pool, startsRoot, record.OutboxKindSupervise); got != 1 {
		t.Fatalf("v3 approval wait left %d supervise rows, want the original start to remain due for retry", got)
	}

	retry := func() {
		t.Helper()
		if err := r.pool.QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = 'supervise'`, startsRoot).Scan(&r.clock); err != nil {
			t.Fatal(err)
		}
		drain()
	}
	d.approvedSpec = 3
	retry()
	if launched(changedToken) {
		t.Fatal("verification scoped to v2 allowed implementation of v3")
	}
	d.approvedVerification = 8
	d.unreadableVerification = true
	retry()
	if launched(changedToken) {
		t.Fatal("implementation launched without a readable verification approval")
	}
	d.unreadableVerification = false
	retry()
	if launched(changedToken) {
		t.Fatal("implementation launched with verification of a different requirement")
	}
	d.approvedVerification = 9
	retry()
	if !launched(changedToken) || r.spawns() != 4 || outboxRowsOfKind(t, r.pool, startsRoot, record.OutboxKindSupervise) != 0 {
		t.Fatalf("the original start did not launch after both v3 approvals: spawns=%d", r.spawns())
	}
	if launched(mustClaimToken(t, startsChild, wrongScope.Role)) {
		t.Fatal("root approval started a child with a different, unapproved scope")
	}
}

func TestImplementationRejectsASessionApprovalEvenWithMatchingVerification(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
	d := &implementationApprovalDispatch{approvedSpec: 2, latestSpec: 3, approvedVerification: 9}
	r.runner.dispatch = d
	start := implementationStart(startsRoot, "changed", "coder", phase.Step)
	seedImplementationStarts(t, r, startsRoot, start)
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsRoot, start, r.clock))
	drain := func() {
		t.Helper()
		if err := r.runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	if r.spawns() != 0 {
		t.Fatal("the session's review allowed implementation with matching Verification")
	}
	if err := r.pool.QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = 'supervise'`, startsRoot).Scan(&r.clock); err != nil {
		t.Fatal(err)
	}
	d.approvedSpec = 3
	drain()
	if r.spawns() != 1 {
		t.Fatalf("with the same Verification and a person's approval: spawns=%d, want one", r.spawns())
	}
}

func TestImplementationStartWithApprovalOffReadsNoApproval(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, nil, nil)
	r.runner.dispatch = struct{ dispatch.Client }{}
	start := implementationStart(startsRoot, "off", "coder", phase.Step)
	seedImplementationStarts(t, r, startsRoot, start)
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsRoot, start, r.clock))
	if err := r.runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r.spawns() != 1 {
		t.Fatalf("approval off: spawns=%d, want one without a Dispatch approval client", r.spawns())
	}
}

func implementationStart(tree, task string, role claim.Role, at phase.Phase) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: tree, Role: role, PlanTask: task, Generation: 1, Phase: at, Entry: 1, Task: "Do the work."}
}

func seedImplementationStarts(t *testing.T, r *startsRig, issue string, starts ...record.SuperviseRequest) {
	t.Helper()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.DeletePlan(ctx, tx, issue, 1); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: issue + "-plan",
			Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue, claim.RoleArchitect), GivenAt: r.clock}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		var roles []record.PlanRole
		for _, start := range starts {
			task, typ := start.PlanTask, stepplan.TypeImplementation
			if start.Role == claim.RolePlanner {
				typ = stepplan.TypePlanning
			}
			tasks = append(tasks, record.PlanTask{Issue: issue, Generation: 1, Task: task, PlanVersion: 1, BlockText: start.Task, State: record.TaskWaiting})
			steps = append(steps, record.PlanStep{Issue: issue, Generation: 1, Task: task, Position: 1, Role: string(start.Role), Type: typ})
			if start.Phase == phase.Step {
				roles = append(roles, record.PlanRole{Issue: issue, Generation: 1, PlanVersion: 1, Role: string(start.Role), Type: typ, Prompt: "Implement the task."})
			}
		}
		if err := r.records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		if err := r.records.PutPlanRoles(ctx, tx, issue, 1, 1, roles); err != nil {
			return err
		}
		for i, start := range starts {
			id := storedTaskID(t, tx, r.records, issue, 1, start.PlanTask)
			token := mustClaimToken(t, issue, start.Role)
			place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			if err := r.records.MoveTask(ctx, tx, id, place, record.TaskRunning); err != nil {
				return err
			}
			at := r.clock.Add(time.Duration(i+1) * time.Microsecond)
			if _, err := r.records.StartRun(ctx, tx, id, place, record.RunStart{Claim: token, StartedAt: at,
				Entry: record.RunEntry{Entry: start.Entry, Task: start.Task},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: start.PlanTask, Step: 1, Kind: record.PlaceStep, Role: string(start.Role),
						Type: string(steps[i].Type), Agent: string(token), Generation: 1, StartedAt: &at}
				}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed real runs of %s: %v", issue, err)
	}
}

type implementationApprovalDispatch struct {
	dispatch.Client
	approvedSpec           int
	latestSpec             int
	approvedVerification   int
	unreadableVerification bool
}

func (d *implementationApprovalDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	issue := dispatch.Issue{Key: key, PrimaryArtifactID: key + "-spec", VerificationArtifactID: key + "-verification"}
	if key == startsChild {
		issue.Parent = new(startsRoot)
	}
	return issue, nil
}

func (d *implementationApprovalDispatch) Approval(_ context.Context, artifact string) (dispatch.Approval, error) {
	switch artifact {
	case startsRoot + "-spec":
		answer := dispatch.Approval{IssueKey: startsRoot, State: "approved", Primary: true, LatestVersion: d.latestSpec,
			Version: &d.approvedSpec, By: dispatch.Actor{Kind: "user", ID: "alice"}}
		if d.latestSpec > d.approvedSpec {
			answer.State = "draft"
		}
		return answer, nil
	case startsRoot + "-verification":
		return dispatch.Approval{IssueKey: startsRoot, State: "approved", Role: dispatch.ArtifactRoleVerification,
			LatestVersion: 7, Version: new(7), By: dispatch.Actor{Kind: "user", ID: "alice"}}, nil
	case startsChild + "-spec", startsChild + "-verification":
		return dispatch.Approval{IssueKey: startsChild, State: "draft", LatestVersion: 2}, nil
	default:
		return dispatch.Approval{}, fmt.Errorf("unexpected approval read of %s", artifact)
	}
}

func (d *implementationApprovalDispatch) Reviews(_ context.Context, artifact string) ([]dispatch.Review, error) {
	person := dispatch.Actor{Kind: "user", ID: "alice"}
	switch artifact {
	case startsRoot + "-spec":
		reviews := []dispatch.Review{{Version: 2, State: "approved", Actor: person}}
		if d.approvedSpec == 3 {
			reviews = append([]dispatch.Review{{Version: 3, State: "approved", Actor: person}}, reviews...)
		} else if d.latestSpec == 3 {
			reviews = append([]dispatch.Review{{Version: 3, State: "approved", Actor: dispatch.Actor{Kind: "session", ID: "architect"}}}, reviews...)
		}
		return reviews, nil
	case startsRoot + "-verification":
		if d.unreadableVerification {
			return nil, fmt.Errorf("verification read unavailable")
		}
		reviews := []dispatch.Review{{Version: 7, State: "approved", Actor: person}}
		for v := 8; v <= d.approvedVerification; v++ {
			reviews = append([]dispatch.Review{{Version: v, State: "approved", Actor: person}}, reviews...)
		}
		return reviews, nil
	case startsChild + "-spec", startsChild + "-verification":
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected review read of %s", artifact)
	}
}

func (d *implementationApprovalDispatch) PlanDocument(_ context.Context, artifact string, version int) (dispatch.DocumentVersion, error) {
	doc := dispatch.DocumentVersion{ArtifactID: artifact, Version: version}
	switch artifact {
	case startsRoot + "-plan":
		doc.IssueKey = startsRoot
		doc.Blocks = []dispatch.DocumentBlock{
			{ID: "old", Type: "plan_task", Attributes: map[string]string{"serves": "dispatch://LEGION-720/spec#b-r1@v2"}},
			{ID: "changed", Type: "plan_task", Attributes: map[string]string{"serves": "dispatch://LEGION-720/spec#b-r1@v3"}},
			{ID: "still-ready", Type: "plan_task", Attributes: map[string]string{"serves": "dispatch://LEGION-720/spec#b-r1@v2"}},
			{ID: "ready", Type: "plan_task"},
		}
	case startsChild + "-plan":
		doc.IssueKey = startsChild
		doc.Blocks = []dispatch.DocumentBlock{{ID: "wrong-scope", Type: "plan_task", Attributes: map[string]string{"serves": "dispatch://LEGION-720/spec#b-r2@v2"}}}
	case startsRoot + "-spec", startsChild + "-spec":
		doc.IssueKey = artifact[:len(artifact)-len("-spec")]
		doc.Blocks = []dispatch.DocumentBlock{{ID: "r1", Type: "requirement"}}
	case startsRoot + "-verification":
		doc.IssueKey = startsRoot
		target := "dispatch://LEGION-720/spec#b-r1@v2"
		switch version {
		case 8:
			target = "dispatch://LEGION-720/spec#b-r2@v3"
		case 9:
			target = "dispatch://LEGION-720/spec#b-r1@v3"
		}
		doc.Blocks = []dispatch.DocumentBlock{{ID: "check", Type: "check", Attributes: map[string]string{"serves": target}}}
	default:
		return dispatch.DocumentVersion{}, fmt.Errorf("unexpected version read of %s", artifact)
	}
	return doc, nil
}
