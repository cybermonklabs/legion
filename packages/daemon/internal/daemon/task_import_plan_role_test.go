package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnImportedPlanRoleStartsOnTheRoleItsPlanRegistered(t *testing.T) {
	t.Parallel()
	const (
		importID  = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fab"
		planID    = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fcb"
		art       = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fcc"
		attemptID = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fcd"
		team      = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fce"
		prompt    = "# Prober\n\nProbe the change as the registered plan asks."
		model     = "registered-model"
		recorded  = "recorded-model"
	)
	pool := isolatedOutboxPool(t)
	ctx := t.Context()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, 'LEGION', $1, 'Converted prober', 'step', 2, 'step', 'A', 1)`, custodyTestIssue); err != nil {
			return err
		}
		if err := putLegacyPlan(ctx, tx, record.PlanVersion{Issue: custodyTestIssue, Generation: 2, Version: 3,
			Source: record.PlanSourceOwner, ArtifactID: art, GivenAt: time.Now().UTC()}, nil, nil); err != nil {
			return err
		}
		if err := record.NewStore().PutPlanRoles(ctx, tx, custodyTestIssue, 2, 3, []record.PlanRole{{Issue: custodyTestIssue,
			Generation: 2, PlanVersion: 3, Role: "prober", Type: stepplan.TypeTesting, Model: model, Prompt: prompt}}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
			values ($1, 'LEGION', $2::text::uuid, 2, '[{"id":"check","generation":2}]', '{}',
			jsonb_build_object('import_id', $2::text, 'plan', jsonb_build_object(
				'id', $3::text, 'generation', 2, 'source', 'owner', 'artifact_id', $4::text, 'version', 3,
				'tasks', '[{"id":"check","role":"prober","type":"testing","needs":[]}]'::jsonb),
				'attempts', jsonb_build_array(jsonb_build_object('id', $5::text, 'team_run', $6::text,
					'task', 'check', 'current', true, 'plan_version', 3, 'role', 'prober', 'type', 'testing'))),
			jsonb_build_object('import_id', $2::text, 'plan_id', $3::text), now())`, custodyTestIssue, importID, planID, art, attemptID, team)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var served dispatch.WorkflowSnapshot
	var serveMu sync.Mutex
	booted := bootRuntimeOn(t, pool, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/issues/"+custodyTestIssue+"/workflow" {
			if !servedBootCall(t, w, r, "CAPTURE") {
				http.Error(w, "unexpected read", http.StatusNotFound)
			}
			return
		}
		serveMu.Lock()
		body := served
		serveMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	})
	for _, tc := range []struct {
		name, role, typ, recordedModel string
		wantModel                      string
	}{
		{name: "the registered role", role: "prober", typ: "testing", wantModel: model},
		{name: "the attempt's recorded model", role: "prober", typ: "testing", recordedModel: recorded, wantModel: recorded},
		{name: "a type the plan did not register", role: "prober", typ: "review"},
		{name: "a role the plan did not register", role: "ghost", typ: "testing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			converted := dispatch.WorkflowTask{ID: "check", Role: tc.role, Type: tc.typ, Model: tc.recordedModel}
			serveMu.Lock()
			served = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Plan: &dispatch.WorkflowPlan{
				ID: planID, Generation: 2, Source: "owner", ArtifactID: new(art), Version: new(3),
				Tasks: []dispatch.WorkflowTask{{ID: "check", Role: tc.role, Type: tc.typ}},
			}, Attempts: []dispatch.WorkflowAttempt{{ID: attemptID, PlanID: planID, PlanVersion: 3, Task: "check", TeamProject: "LEGION",
				TeamRun: team, Current: true, Definition: converted}}}
			serveMu.Unlock()
			read, err := booted.dispatch.(dispatch.TaskWorkflowClient).WorkflowSnapshot(ctx, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			if len(read.Attempts) != 1 || read.Plan == nil || len(read.Plan.Tasks) != 1 || read.Plan.Tasks[0].RolePrompt != nil {
				t.Fatalf("the workflow read changed the plan or lost the attempt: %+v", read)
			}
			launched := startImportedTask(t, read.Attempts[0].Definition)
			if tc.wantModel == "" {
				if launched.spawns != 0 || !strings.Contains(launched.failure, `task role "`+tc.role+`" is undefined for `+custodyTestIssue) {
					t.Fatalf("the role no registered plan defines started %d processes and failed %q, error %v; want no start and a refusal naming the undefined role",
						launched.spawns, launched.failure, launched.err)
				}
				return
			}
			spec := launched.spec
			if launched.err != nil || launched.spawns != 1 || spec.Role != claim.Role(tc.role) || spec.RoleType != "testing" || !spec.PlanRole ||
				spec.Model != tc.wantModel || !strings.Contains(launched.prompt, prompt) {
				t.Fatalf("the imported %s started %d processes as %s on %q with role type %q, a plan role %t, prompt %q, refusal %q, error %v; want one as %s on %q with role type testing and the registered prompt",
					tc.role, launched.spawns, spec.Role, spec.Model, spec.RoleType, spec.PlanRole, launched.prompt, launched.failure, launched.err, tc.role, tc.wantModel)
			}
		})
	}
	after, err := store.ReadTaskWorkflowImport(ctx, pool, custodyTestIssue)
	if err != nil || !after.Imported || !strings.Contains(string(after.Payload), importID) || strings.Contains(string(after.Payload), prompt) {
		t.Fatalf("the saved import changed on read or holds the role prompt: imported %t, %v", after.Imported, err)
	}
}

type importedTaskStart struct {
	spawns  int
	spec    runtime.SpawnSpec
	prompt  string
	failure string
	err     error
}

func startImportedTask(t *testing.T, definition dispatch.WorkflowTask) importedTaskStart {
	t.Helper()
	const attempt = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fd0"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Limits.LaunchFailures = 1
	stateDir := t.TempDir()
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	repo := ghrepo.MustParse("acme/widgets")
	r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, runtimeName: "tmux", prompts: composer,
		models: []string{"registered-model", "recorded-model"},
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) { return nil, nil }}
	client := &roleLaunchDispatch{roleTypes: map[string][]string{}}
	w := &workflowRuntime{bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "check", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	slot := dispatch.WorkflowTaskSlot{Key: "check", TeamRun: take.TeamRun, Attempt: attempt, LaunchReady: true, ReadinessRevision: 6}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Tasks: []dispatch.WorkflowTaskSlot{slot},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: "check", TeamRun: take.TeamRun, Definition: definition, Current: true}}}
	client.snapshots = map[string]dispatch.WorkflowSnapshot{custodyTestIssue: snapshot}
	var started importedTaskStart
	started.err = w.launchSelectedTask(ctx, snapshot, slot)
	spawned := r.rt.CallsOf("Spawn")
	started.spawns = len(spawned)
	if len(spawned) > 0 {
		started.spec = spawned[0].Spec
		for _, path := range started.spec.Prompt.RolePromptPaths {
			if text, err := os.ReadFile(path); err == nil {
				started.prompt += string(text)
			}
		}
	}
	if launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "check", attempt); err == nil && found {
		if held, found, err := st.ReadClaim(ctx, launch.Claim); err == nil && found && held.State == supervise.StateExhausted {
			started.failure = held.Failure
		}
	}
	return started
}
