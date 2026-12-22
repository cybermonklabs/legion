package daemon

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const ancestorApprovalTask = "carried"

type ancestorScopeDispatch struct {
	implementationApprovalDispatch
	planIssue           string
	citation            string
	rootUnapproved      bool
	dropRootRequirement bool
	ancestorUnreadable  bool
	rootVerification    []dispatch.Review
}

func (d *ancestorScopeDispatch) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if d.ancestorUnreadable && key == startsRoot {
		return dispatch.Issue{}, errors.New("ancestor read unavailable")
	}
	return d.implementationApprovalDispatch.IssueRow(ctx, key)
}

func (d *ancestorScopeDispatch) PlanDocument(ctx context.Context, artifact string, version int) (dispatch.DocumentVersion, error) {
	if artifact != d.planIssue+"-plan" {
		doc, err := d.implementationApprovalDispatch.PlanDocument(ctx, artifact, version)
		if d.dropRootRequirement && artifact == startsRoot+"-spec" && version == 3 {
			doc.Blocks = nil
		}
		return doc, err
	}
	task := dispatch.DocumentBlock{ID: ancestorApprovalTask, Type: "plan_task"}
	if d.citation != "" {
		task.Attributes = map[string]string{"serves": d.citation}
	}
	return dispatch.DocumentVersion{ArtifactID: artifact, Version: version, IssueKey: d.planIssue, Blocks: []dispatch.DocumentBlock{task}}, nil
}

func (d *ancestorScopeDispatch) Artifacts(_ context.Context, issue string) ([]dispatch.Artifact, error) {
	if issue == startsChild {
		return []dispatch.Artifact{{ID: startsChild + "-details", Slug: "details", Kind: "doc"}}, nil
	}
	return nil, nil
}

func (d *ancestorScopeDispatch) Reviews(ctx context.Context, artifact string) ([]dispatch.Review, error) {
	if artifact == startsChild+"-details" || (d.rootUnapproved && artifact == startsRoot+"-spec") {
		return nil, nil
	}
	if artifact == startsRoot+"-verification" && d.rootVerification != nil {
		return d.rootVerification, nil
	}
	return d.implementationApprovalDispatch.Reviews(ctx, artifact)
}

func TestImplementationStartUsesOnlyItsCitedAncestorApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, citation     string
		spec, verification int
		wantSpawns         int
	}{
		{name: "approved citation covered by Verification", citation: "dispatch://LEGION-720/spec#b-r1@v2", spec: 2, verification: 7, wantSpawns: 1},
		{name: "approved citation not covered by Verification", citation: "dispatch://LEGION-720/spec#b-r1@v3", spec: 3, verification: 7},
		{name: "citation with only a session review", citation: "dispatch://LEGION-720/spec#b-r1@v3", spec: 2, verification: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
			r.runner.dispatch = &ancestorScopeDispatch{
				implementationApprovalDispatch: implementationApprovalDispatch{approvedSpec: tc.spec, latestSpec: 3, approvedVerification: tc.verification},
				planIssue:                      startsChild,
				citation:                       tc.citation,
			}
			start := implementationStart(startsRoot, ancestorApprovalTask, claim.RoleImplementer, phase.Implementing)
			seedImplementationStarts(t, r, startsChild, start)
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsChild, start, r.clock))
			if err := r.runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, launched := r.runner.supervisor.Machine(mustClaimToken(t, startsChild, start.Role))
			if spawned := r.spawns(); launched != (tc.wantSpawns > 0) || spawned != tc.wantSpawns {
				t.Fatalf("child implementation with citation %q: launched=%t, spawns=%d; want %d spawns", tc.citation, launched, spawned, tc.wantSpawns)
			}
		})
	}
}

func TestImplementationChildUsesRootApprovalsWhilePublicationIsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, citation string
		outside        bool
	}{
		{name: "child's own pinned spec", citation: "dispatch://LEGION-721/spec#b-r1@v17"},
		{name: "child's own artifact", citation: "dispatch://LEGION-721/artifact/details#b-r1@v2"},
		{name: "no citations"},
		{name: "outside issue", citation: "dispatch://LEGION-999/spec#b-r1@v2", outside: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
			d := &ancestorScopeDispatch{planIssue: startsChild, citation: tc.citation, rootUnapproved: true}
			r.runner.dispatch = d
			start := implementationStart(startsRoot, ancestorApprovalTask, claim.RoleImplementer, phase.Implementing)
			seedImplementationStarts(t, r, startsChild, start)
			if err := r.execute(startsChild, start); !errors.Is(err, wait.ErrWaiting) || r.spawns() != 0 {
				t.Fatalf("child start before the root's approval: %v, spawns=%d; want a wait and no spawn", err, r.spawns())
			}
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsChild, start, r.clock))
			if err := r.runner.RunOnce(t.Context()); err != nil || r.spawns() != 0 {
				t.Fatalf("queued child start before the root's approval: %v, spawns=%d; want no spawn", err, r.spawns())
			}
			var retryAt time.Time
			if err := r.pool.QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = 'supervise'`, startsChild).Scan(&retryAt); err != nil {
				t.Fatal(err)
			}
			if !retryAt.After(r.clock) {
				t.Fatalf("the held child start is due at %v, want it to need an approval wake", retryAt)
			}
			d.rootUnapproved = false
			applyImplementationReview(t, r, d, startsRoot+"-spec", 2, 1, intake.DispatchArtifactApproved)
			if tc.outside {
				d.ancestorUnreadable = true
				err := r.execute(startsChild, start)
				if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "ancestor read unavailable") || r.spawns() != 0 {
					t.Errorf("child start with an unreadable ancestry: %v, spawns=%d; want a wait and no spawn", err, r.spawns())
				}
				d.ancestorUnreadable = false
			}
			if drained, _ := r.runner.drain(t.Context(), startsChild, []record.OutboxKind{record.OutboxKindSupervise}); !drained || r.spawns() != 1 {
				t.Fatalf("child start after the root's approval event, with its opening still unmarked: drained=%t, spawns=%d; want one spawn", drained, r.spawns())
			}
		})
	}
}

func applyImplementationReview(t *testing.T, r *startsRig, d *ancestorScopeDispatch, document string, version int, seq int64, kind intake.DispatchArtifactKind) {
	t.Helper()
	issue, err := d.IssueRow(t.Context(), startsRoot)
	if err != nil {
		t.Fatal(err)
	}
	issue.Status = "in_progress"
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: r.runner.gatedSteps, Clock: r.runner.now}, quietLogger(), workflowtest.Core)
	fact := intake.DispatchArtifact{Key: startsRoot, Issue: &issue, ArtifactID: document, Kind: kind, Version: version,
		Mark: record.EventMark{Seq: seq, At: r.clock}, Actor: dispatch.Actor{Kind: "user", ID: "alice"}}
	if kind == intake.DispatchArtifactChangesRequested {
		fact.Reason = "Check the rollback."
	}
	result, err := intake.ApplyFact(t.Context(), r.pool, "dispatch", document+":"+strconv.FormatInt(seq, 10), fact, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the root's review of %s: %+v (%v)", document, result, err)
	}
}

func TestImplementationChildWaitsForWithdrawnRootVerificationDespiteOpenPublication(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
	person := dispatch.Actor{Kind: "user", ID: "alice"}
	d := &ancestorScopeDispatch{
		planIssue: startsChild,
		citation:  "dispatch://LEGION-721/spec#b-r1@v2",
		rootVerification: []dispatch.Review{
			{Version: 7, State: "changes_requested", Actor: person},
			{Version: 7, State: "approved", Actor: person},
		},
	}
	r.runner.dispatch = d
	applyImplementationReview(t, r, d, startsRoot+"-verification", 7, 1, intake.DispatchArtifactApproved)
	applyImplementationReview(t, r, d, startsRoot+"-verification", 7, 2, intake.DispatchArtifactChangesRequested)
	markRootPublication(t, r)
	start := implementationStart(startsRoot, ancestorApprovalTask, claim.RoleImplementer, phase.Implementing)
	seedImplementationStarts(t, r, startsChild, start)
	err := r.execute(startsChild, start)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "Verification approval") ||
		!strings.Contains(err.Error(), "dispatch://"+startsRoot+"/spec") || r.spawns() != 0 {
		t.Fatalf("child start with withdrawn root Verification: %v, spawns=%d; want a wait naming the root's missing Verification approval and no spawn", err, r.spawns())
	}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsChild, start, r.clock))
	if drained, _ := r.runner.drain(t.Context(), startsChild, []record.OutboxKind{record.OutboxKindSupervise}); !drained || r.spawns() != 0 {
		t.Fatalf("queued start without root Verification approval: drained=%t, spawns=%d; want a wait and no spawn", drained, r.spawns())
	}
	state, readErr := store.ReadOnly(t.Context(), r.pool, "project the issue's record", func(ctx context.Context, tx pgx.Tx) (api.State, error) {
		return projection.Project(ctx, projection.Inputs{Tx: tx, Store: r.records, Project: "LEGION", Issue: startsChild, Cap: 2, Now: r.clock})
	})
	if readErr != nil {
		t.Fatal(readErr)
	}
	if why, want := state.Issues[startsChild].Why, (api.WhyView{State: api.WhyWaiting, Reason: err.Error()}); why == nil || *why != want {
		t.Fatalf("served why of %s = %+v, want %+v", startsChild, why, want)
	}
	d.rootVerification = []dispatch.Review{{Version: 7, State: "approved", Actor: person}}
	applyImplementationReview(t, r, d, startsRoot+"-verification", 7, 3, intake.DispatchArtifactApproved)
	if drained, _ := r.runner.drain(t.Context(), startsChild, []record.OutboxKind{record.OutboxKindSupervise}); !drained || r.spawns() != 1 {
		t.Fatalf("child start after the root's Verification reapproval event: drained=%t, spawns=%d; want one spawn", drained, r.spawns())
	}
}

func TestImplementationChildIsNotReleasedByPublicationAlone(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
	r.runner.dispatch = &ancestorScopeDispatch{planIssue: startsChild, rootUnapproved: true, rootVerification: []dispatch.Review{}}
	start := implementationStart(startsRoot, ancestorApprovalTask, claim.RoleImplementer, phase.Implementing)
	seedImplementationStarts(t, r, startsChild, start)
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsChild, start, r.clock))
	if err := r.runner.RunOnce(t.Context()); err != nil || r.spawns() != 0 {
		t.Fatalf("child start before the publication: %v, spawns=%d; want no spawn", err, r.spawns())
	}
	markRootPublication(t, r)
	if err := r.pool.QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = 'supervise'`, startsChild).Scan(&r.clock); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.RunOnce(t.Context()); err != nil || r.spawns() != 0 {
		t.Fatalf("child start after publishing without approvals: %v, spawns=%d; want no spawn", err, r.spawns())
	}
	if rows := outboxRowsOfKind(t, r.pool, startsChild, record.OutboxKindSupervise); rows != 1 {
		t.Fatalf("publication left %d starts, want the original start still waiting", rows)
	}
}

func markRootPublication(t *testing.T, r *startsRig) {
	t.Helper()
	root := readIssue(t, r.pool, startsRoot)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		marked, err := r.records.MarkDesignOpen(ctx, tx, *root)
		if err == nil && !marked {
			t.Fatal("the root already had an opening mark")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestImplementationRootWithoutCitationsStillNeedsItsOwnApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, citation string }{
		{"no citations", ""},
		{"outside issue", "dispatch://LEGION-999/spec#b-r1@v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
			d := &ancestorScopeDispatch{planIssue: startsRoot, citation: tc.citation, rootUnapproved: true}
			r.runner.dispatch = d
			start := implementationStart(startsRoot, ancestorApprovalTask, claim.RoleImplementer, phase.Implementing)
			seedImplementationStarts(t, r, startsRoot, start)
			root := readIssue(t, r.pool, startsRoot)
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.records.MarkDesignOpen(ctx, tx, *root)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.execute(startsRoot, start); !errors.Is(err, wait.ErrWaiting) || r.spawns() != 0 {
				t.Fatalf("uncited root start before approval: %v, spawns=%d; want a wait and no spawn", err, r.spawns())
			}
			d.rootUnapproved = false
			if err := r.execute(startsRoot, start); err != nil || r.spawns() != 1 {
				t.Fatalf("uncited root start after approval: %v, spawns=%d; want one spawn", err, r.spawns())
			}
		})
	}
}

func TestImplementationReturnStartsAfterAnApprovedChangeRemovesItsCitation(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
	d := &ancestorScopeDispatch{
		implementationApprovalDispatch: implementationApprovalDispatch{approvedSpec: 2, latestSpec: 2},
		planIssue:                      startsRoot,
		citation:                       "dispatch://LEGION-720/spec#b-r1",
	}
	r.runner.dispatch = d
	start := implementationStart(startsRoot, ancestorApprovalTask, claim.RoleImplementer, phase.Implementing)
	seedImplementationStarts(t, r, startsRoot, start)
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsRoot, start, r.clock))
	if err := r.runner.RunOnce(t.Context()); err != nil || r.spawns() != 1 {
		t.Fatalf("first implementation start: %v, spawns=%d; want one spawn", err, r.spawns())
	}
	machine, _ := connectWorker(t, t.Context(), r.runner.supervisor, startsRoot, start.Role)
	token := machine.Claim().Token
	first := deliveredTask(t, machine)
	if first.Entry != start.Entry {
		t.Fatalf("first prompt entry = %d, want %d", first.Entry, start.Entry)
	}
	if err := machine.Handle(t.Context(), supervise.StreamTurnStart{Claim: token, DeliveryID: first.ID}); err != nil {
		t.Fatal(err)
	}
	endTurn(t.Context(), t, machine, token)
	machine.Wait()
	if held := machine.Claim(); held.Pending != nil {
		t.Fatalf("first implementation still holds a prompt after its turn: %+v", held.Pending)
	}
	d.approvedSpec, d.latestSpec, d.dropRootRequirement = 3, 3, true
	r.clock = r.clock.Add(time.Second)
	start.Entry++
	start.Task = "Fix the failure the tester found."
	prior := roleEntryRun(t, r.pool, startsRoot, start.Role)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := restartRun(ctx, tx, r.records, prior, token, record.RunEntry{
			Entry: start.Entry, Task: start.Task, From: phase.Testing, MovedBack: true,
		}, r.clock)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsRoot, start, r.clock))
	if err := r.runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	held := machine.Claim()
	if held.GivenEntryOf(start.Role) != start.Entry && !held.HoldsEntryOf(start.Role, start.Entry) {
		var reason string
		err := r.pool.QueryRow(t.Context(), `select last_error from outbox where issue = $1 and kind = 'supervise'`, startsRoot).Scan(&reason)
		t.Fatalf("returned implementation entry %d did not reach its claim after the approval changed: given=%d, pending=%+v, wait=%q (read: %v)",
			start.Entry, held.GivenEntryOf(start.Role), held.Pending, reason, err)
	}
}

func TestImplementationApprovalWaitIsRoutineAndWakesOnApproval(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
	d := &ancestorScopeDispatch{
		implementationApprovalDispatch: implementationApprovalDispatch{approvedSpec: 2, latestSpec: 3, approvedVerification: 9},
		planIssue:                      startsRoot,
		citation:                       "dispatch://LEGION-720/spec#b-r1@v3",
	}
	r.runner.dispatch = d
	start := implementationStart(startsRoot, ancestorApprovalTask, claim.RoleImplementer, phase.Implementing)
	seedImplementationStarts(t, r, startsRoot, start)
	err := r.execute(startsRoot, start)
	var routine routineWaiting
	if !errors.Is(err, wait.ErrWaiting) || !errors.As(err, &routine) {
		t.Errorf("implementation start without a person's approval: %v; want a routine wait", err)
	}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsRoot, start, r.clock))
	if err := r.runner.RunOnce(t.Context()); err != nil || r.spawns() != 0 {
		t.Fatalf("start without approval: %v, spawns=%d; want no spawn", err, r.spawns())
	}
	var retryAt time.Time
	var reason string
	if err := r.pool.QueryRow(t.Context(), `select next_at, last_error from outbox where issue = $1 and kind = 'supervise'`, startsRoot).Scan(&retryAt, &reason); err != nil {
		t.Fatal(err)
	}
	if retryAt.Before(r.clock.Add(9 * time.Minute)) {
		t.Errorf("start retry time = %v, want about ten minutes after %v", retryAt, r.clock)
	}
	for _, want := range []string{ancestorApprovalTask, "dispatch://LEGION-720/spec@v3", "spec approval"} {
		if !strings.Contains(reason, want) {
			t.Errorf("persisted approval wait = %q, missing %q", reason, want)
		}
	}
	d.approvedSpec = 3
	d.unreadableVerification = true
	if err := r.execute(startsRoot, start); !errors.Is(err, wait.ErrWaiting) || !routineWait(err) ||
		!strings.Contains(err.Error(), startsRoot+"-verification") || r.spawns() != 0 {
		t.Fatalf("start during a failed Verification history read: %v, spawns=%d; want a routine wait naming the read and no spawn", err, r.spawns())
	}
	d.unreadableVerification = false
	applyImplementationReview(t, r, d, startsRoot+"-spec", 3, 1, intake.DispatchArtifactApproved)
	if drained, _ := r.runner.drain(t.Context(), startsRoot, []record.OutboxKind{record.OutboxKindSupervise}); !drained || r.spawns() != 1 {
		t.Fatalf("approval event did not wake its original start: drained=%t, spawns=%d; want one spawn", drained, r.spawns())
	}
}

type independentSpecApprovalDispatch struct {
	ancestorScopeDispatch
	newerVerification bool
}

func (d *independentSpecApprovalDispatch) Reviews(ctx context.Context, artifact string) ([]dispatch.Review, error) {
	const paired = "paired-review"
	person := dispatch.Actor{Kind: "user", ID: "alice"}
	switch artifact {
	case startsRoot + "-spec":
		return []dispatch.Review{
			{Version: 3, State: "approved", AskID: "spec-review", Actor: person},
			{Version: 2, State: "approved", AskID: paired, Actor: person},
		}, nil
	case startsRoot + "-verification":
		earlier := dispatch.Review{Version: 7, State: "approved", AskID: paired, Actor: person}
		if d.newerVerification {
			return []dispatch.Review{{Version: 8, State: "approved", AskID: "verification-review", Actor: person}, earlier}, nil
		}
		return []dispatch.Review{earlier}, nil
	default:
		return d.ancestorScopeDispatch.Reviews(ctx, artifact)
	}
}

func (d *independentSpecApprovalDispatch) PlanDocument(ctx context.Context, artifact string, version int) (dispatch.DocumentVersion, error) {
	doc, err := d.ancestorScopeDispatch.PlanDocument(ctx, artifact, version)
	if err == nil && artifact == startsRoot+"-verification" && version == 7 {
		doc.Blocks[0].Attributes["serves"] = "dispatch://LEGION-720/spec#b-r1"
	}
	return doc, err
}

func TestImplementationStartUsesVerificationAfterAnIndependentSpecApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		newerVerification bool
		wantSpawns        int
	}{
		{name: "earlier Verification still covers r1", wantSpawns: 1},
		{name: "newest approved Verification no longer covers r1", newerVerification: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
			r.runner.dispatch = &independentSpecApprovalDispatch{
				ancestorScopeDispatch: ancestorScopeDispatch{planIssue: startsRoot, citation: "dispatch://LEGION-720/spec#b-r1"},
				newerVerification:     tc.newerVerification,
			}
			start := implementationStart(startsRoot, ancestorApprovalTask, claim.RoleImplementer, phase.Implementing)
			seedImplementationStarts(t, r, startsRoot, start)
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsRoot, start, r.clock))
			if err := r.runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := r.spawns(); got != tc.wantSpawns {
				t.Fatalf("implementation after standalone spec approval v3: spawns=%d, want %d", got, tc.wantSpawns)
			}
		})
	}
}
