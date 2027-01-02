package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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

const (
	importedRolePlan     = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fcb"
	importedRoleArtifact = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fcc"
	importedRolePrompt   = "# Prober\n\nProbe the change as the registered plan asks."
	importedRoleModel    = "registered-model"
)

func TestAnImportedPlanRoleStartsOnTheRoleItsPlanRegistered(t *testing.T) {
	t.Parallel()
	const recorded = "recorded-model"
	for _, tc := range []struct {
		name, role, typ, recordedModel, wantModel string
		version                                   int
		fresh, unreadable                         bool
	}{
		{name: "the registered role", role: "prober", typ: "testing", version: 3, wantModel: importedRoleModel},
		{name: "the attempt's recorded model", role: "prober", typ: "testing", version: 3, recordedModel: recorded, wantModel: recorded},
		{name: "a type no registered plan version defines", role: "prober", typ: "review", version: 3},
		{name: "a role no registered plan version defines", role: "ghost", typ: "testing", version: 3},
		{name: "a later edit that drops the role", role: "prober", typ: "testing", version: 4, fresh: true},
		{name: "an unreadable plan document", role: "prober", typ: "testing", version: 5, fresh: true, unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const (
				importID = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fab"
				original = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fcd"
				fresh    = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fcf"
				team     = "5d6e93af-ed3a-4cb9-b80c-cd6cc4706fce"
			)
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			heldRole, heldType := tc.role, tc.typ
			if tc.fresh {
				heldRole, heldType = "prober", "testing"
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
					values ($1, 'LEGION', $1, 'Converted prober', 'step', 2, 'step', 'A', 1)`, custodyTestIssue); err != nil {
					return err
				}
				if err := putLegacyPlan(ctx, tx, record.PlanVersion{Issue: custodyTestIssue, Generation: 2, Version: 3,
					Source: record.PlanSourceOwner, ArtifactID: importedRoleArtifact, GivenAt: time.Now().UTC()}, nil, nil); err != nil {
					return err
				}
				if err := record.NewStore().PutPlanRoles(ctx, tx, custodyTestIssue, 2, 3, []record.PlanRole{{Issue: custodyTestIssue, Generation: 2,
					PlanVersion: 3, Role: "prober", Type: stepplan.TypeTesting, Model: importedRoleModel, Prompt: importedRolePrompt}}); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
					values ($1, 'LEGION', $2::text::uuid, 2, '[{"id":"check","generation":2}]', '{}',
					jsonb_build_object('import_id', $2::text, 'plan', jsonb_build_object(
						'id', $3::text, 'generation', 2, 'source', 'owner', 'artifact_id', $4::text, 'version', 3,
						'tasks', '[{"id":"check","role":"prober","type":"testing","needs":[]}]'::jsonb),
						'attempts', jsonb_build_array(jsonb_build_object('id', $5::text, 'team_run', $6::text,
							'task', 'check', 'current', true, 'plan_version', 3, 'role', $7::text, 'type', $8::text))),
					jsonb_build_object('import_id', $2::text, 'plan_id', $3::text), now())`,
					custodyTestIssue, importID, importedRolePlan, importedRoleArtifact, original, team, heldRole, heldType)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			saved := func() string {
				t.Helper()
				var row string
				if err := pool.QueryRow(ctx, `select concat_ws(' | ', i.import_id::text, i.payload::text, i.receipt::text, i.imported_at::text,
					(select count(*) from issue_plans p where p.issue = i.issue), (select count(*) from plan_roles r where r.issue = i.issue))
					from task_workflow_imports i where i.issue = $1`, custodyTestIssue).Scan(&row); err != nil {
					t.Fatal(err)
				}
				return row
			}
			before := saved()

			attempt, version := original, tc.version
			plan := &dispatch.WorkflowPlan{ID: importedRolePlan, Generation: 2, Source: "owner", ArtifactID: new(importedRoleArtifact),
				Version: new(version), Tasks: []dispatch.WorkflowTask{{ID: "check", Role: tc.role, Type: tc.typ}}}
			if tc.fresh {
				attempt, plan.TextEditBaseVersion = fresh, new(3)
			}
			served := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Plan: plan,
				Attempts: []dispatch.WorkflowAttempt{{ID: attempt, PlanID: importedRolePlan, PlanVersion: version, Task: "check", TaskKey: "check",
					TeamProject: "LEGION", TeamRun: team, Current: true,
					Definition: dispatch.WorkflowTask{ID: "check", Role: tc.role, Type: tc.typ, Model: tc.recordedModel}}}}
			var unexpected []string
			var mu sync.Mutex
			booted := bootRuntimeOn(t, pool, importedRoleBoard(t, served, func(call string) {
				mu.Lock()
				defer mu.Unlock()
				unexpected = append(unexpected, call)
			}))
			read, err := booted.dispatch.(dispatch.TaskWorkflowClient).WorkflowSnapshot(ctx, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			if read.Plan == nil || len(read.Plan.Tasks) != 1 || read.Plan.Tasks[0].RolePrompt != nil || len(read.Attempts) != 1 ||
				read.Attempts[0].ID != attempt || read.Attempts[0].Definition.Role != tc.role || read.Attempts[0].Definition.Type != tc.typ {
				t.Fatalf("the workflow read changed the plan or the attempt's role or type: %+v", read)
			}
			restored := read.Attempts[0].Definition.RolePrompt

			launched := launchImportedAttempt(t, pool, read)
			mu.Lock()
			calls := slices.Clone(unexpected)
			mu.Unlock()
			if len(calls) != 0 {
				t.Fatalf("reading the converted task called Dispatch beyond its workflow and plan document: %q", calls)
			}
			if after := saved(); after != before {
				t.Fatalf("reading and starting the converted task changed the saved import or the registered plan:\nbefore %s\nafter  %s", before, after)
			}
			if strings.Contains(before, "role_prompt") || strings.Contains(before, "Probe the change") {
				t.Fatalf("the saved import holds a role prompt: %s", before)
			}

			if tc.unreadable {
				if launched.err == nil || !strings.Contains(launched.err.Error(), "read version 5 of plan document "+importedRoleArtifact) ||
					launched.reserved || launched.confirmations != 0 || launched.spawns != 0 {
					t.Fatalf("the unreadable role reserved a launch %t, caused %d confirmations and %d starts, and returned %v; want only the document read error",
						launched.reserved, launched.confirmations, launched.spawns, launched.err)
				}
				return
			}
			if tc.wantModel == "" {
				if restored != nil || launched.spawns != 0 || !strings.Contains(launched.failure, `task role "`+tc.role+`" is undefined for `+custodyTestIssue) {
					t.Fatalf("the role no registered plan version defines was given prompt %v, started %d processes and failed %q, error %v; want no prompt, no start and a refusal naming the undefined role",
						restored, launched.spawns, launched.failure, launched.err)
				}
				return
			}
			if restored == nil || *restored != importedRolePrompt {
				t.Fatalf("the workflow read gave the converted %s the prompt %v, want the registered prompt %q", tc.role, restored, importedRolePrompt)
			}
			spec := launched.spec
			if launched.err != nil || launched.spawns != 1 || spec.Role != claim.Role(tc.role) || !spec.PlanRole || spec.Model != tc.wantModel ||
				!strings.Contains(launched.prompt, importedRolePrompt) {
				t.Fatalf("the converted %s started %d processes as %s on %q, a plan role %t, refusal %q, error %v, prompt %q; want one plan role %s on %q with the registered prompt",
					tc.role, launched.spawns, spec.Role, spec.Model, spec.PlanRole, launched.failure, launched.err, launched.prompt, tc.role, tc.wantModel)
			}
		})
	}
}

func importedRoleBoard(t *testing.T, workflow dispatch.WorkflowSnapshot, unexpected func(string)) http.HandlerFunc {
	const artifactPath = "/api/v2/artifacts/" + importedRoleArtifact
	registered := ":::plan_role{#prober type=\"testing\" model=\"" + importedRoleModel + "\"}\n" + importedRolePrompt + "\n:::"
	return func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch r.URL.Path {
		case "/api/v2/issues/" + custodyTestIssue + "/workflow":
			body = workflow
		case artifactPath:
			body = map[string]string{"issue_key": custodyTestIssue}
		case artifactPath + "/versions/3":
			body = map[string]any{"number": 3, "markdown": registered, "blocks": []map[string]any{{
				"id": "prober", "type": "plan_role", "from": 0, "to": len(registered),
				"attributes": []map[string]string{{"name": "type", "value": "testing"}, {"name": "model", "value": importedRoleModel}},
			}}}
		case artifactPath + "/versions/4":
			body = map[string]any{"number": 4, "markdown": "The edit keeps the task and drops its role.", "blocks": []map[string]any{}}
		case artifactPath + "/versions/5":
			http.Error(w, "the document store is down", http.StatusServiceUnavailable)
			return
		default:
			if !servedBootCall(t, w, r, "CAPTURE") {
				unexpected(r.Method + " " + r.URL.Path)
				http.Error(w, "unexpected call", http.StatusNotFound)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	}
}

type importedAttemptStart struct {
	spawns        int
	confirmations int
	reserved      bool
	spec          runtime.SpawnSpec
	prompt        string
	failure       string
	err           error
}

func launchImportedAttempt(t *testing.T, pool *store.Pool, read dispatch.WorkflowSnapshot) importedAttemptStart {
	t.Helper()
	ctx := t.Context()
	st := openOutboxStore(t, pool)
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
		models: []string{importedRoleModel, "recorded-model"},
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) { return nil, nil }}
	client := &roleLaunchDispatch{roleTypes: map[string][]string{}}
	w := &workflowRuntime{bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
	attempt := read.Attempts[0]
	take, err := st.ReserveTaskTake(ctx, read.Issue, attempt.TaskKey, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt.ID); err != nil {
		t.Fatal(err)
	}
	attempt.TeamRun = take.TeamRun
	slot := dispatch.WorkflowTaskSlot{Key: attempt.TaskKey, TeamRun: take.TeamRun, Attempt: attempt.ID, LaunchReady: true, ReadinessRevision: 6}
	snapshot := read
	snapshot.Attempts, snapshot.Tasks = []dispatch.WorkflowAttempt{attempt}, []dispatch.WorkflowTaskSlot{slot}
	client.snapshots = map[string]dispatch.WorkflowSnapshot{read.Issue: snapshot}
	var started importedAttemptStart
	started.err = w.launchSelectedTask(ctx, snapshot, slot)
	started.confirmations = len(client.sent(attempt.ID))
	spawned := r.rt.CallsOf("Spawn")
	started.spawns = len(spawned)
	if len(spawned) > 0 {
		started.spec = spawned[0].Spec
		started.prompt = composedPrompt(t, started.spec)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, read.Issue, attempt.TaskKey, attempt.ID)
	if err != nil {
		t.Fatalf("read the launch of %s: found %t, %v", attempt.ID, found, err)
	}
	started.reserved = found
	if !found {
		return started
	}
	held, found, err := st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("read the claim of %s: found %t, %v", attempt.ID, found, err)
	}
	if held.State == supervise.StateExhausted {
		started.failure = held.Failure
	}
	return started
}

func TestARestoredPlanRoleKeepsOnlyASessionOfItsType(t *testing.T) {
	t.Parallel()
	const role claim.Role = "prober"
	prompt := importedRolePrompt
	builder := specs{models: []string{importedRoleModel}}
	launch := taskLaunchSpec{Definition: dispatch.WorkflowTask{ID: "check", Role: string(role), Type: "testing",
		Model: importedRoleModel, RolePrompt: &prompt}}
	for recorded, want := range map[string]string{
		"testing": "",
		"":        "",
		"review":  `the task requires role type "testing" and the previous session recorded "review"`,
	} {
		worker := supervise.Claim{Issue: custodyTestIssue, Role: role,
			SessionRun: supervise.SessionRun{Role: role, RoleType: recorded, WorkerModel: importedRoleModel}}
		reason, _, err := taskSessionMismatch(t.Context(), builder, worker, role, launch, importedRoleModel)
		if err != nil || reason != want {
			t.Errorf("a session that recorded role type %q: mismatch %q, error %v; want %q", recorded, reason, err, want)
		}
	}
}

func TestSessionFitUsesTheRoleSelectedForTheTask(t *testing.T) {
	t.Parallel()
	retro := claim.RetroTaskPrefix + "delivery"
	for _, tc := range []struct {
		name, role, kind, recorded, wantType string
		id, block                            string
		prompt, attests, replaces            bool
	}{
		{name: "built-in", role: "tester", kind: "review", recorded: "implementation", prompt: true},
		{name: "Legion acceptance", role: "acceptance", kind: "testing", recorded: "testing", prompt: true},
		{name: "generated retro", role: "retro", kind: "testing", recorded: "testing", id: retro, block: retro, prompt: true},
		{name: "attesting plan role", role: "prober", kind: "testing", recorded: "testing", wantType: "testing", prompt: true, attests: true},
		{name: "implicit joiner", role: "joiner", kind: "joining", recorded: "review"},
		{name: "joiner defined by the plan", role: "joiner", kind: "testing", recorded: "review", prompt: true, replaces: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dispatch.WorkflowTask{ID: tc.id, BlockID: tc.block, Role: tc.role, Type: tc.kind}
			if tc.prompt {
				d.RolePrompt = new(importedRolePrompt)
			}
			if tc.attests {
				d.Attests = []string{"build"}
			}
			role := taskDefinitionRuntimeRole(d, "")
			worker := supervise.Claim{Issue: custodyTestIssue, Role: role,
				SessionRun: supervise.SessionRun{Role: role, RoleType: tc.recorded}}
			reason, roleType, err := taskSessionMismatch(t.Context(), specs{}, worker, role, taskLaunchSpec{Definition: d}, "")
			if err != nil || (reason != "") != tc.replaces || roleType != tc.wantType {
				t.Fatalf("session fit returned mismatch %q, role type %q and error %v", reason, roleType, err)
			}
		})
	}
}

func TestAnImportedStartWhoseWorkerTheBootExhaustedTellsTheArchitect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const role claim.Role = "prober"
	queued := mustClaimToken(t, custodyTestIssue, role)
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	recordImportedQueuedStart(t, st, queued, role, take.TeamRun)
	r.sup.deps.Specs = specs{}
	refusal := fmt.Sprintf("build the launch of %s: the role prompt of %s: the plan of %s does not define the role %s", queued, queued, custodyTestIssue, role)
	at := time.Now().UTC()
	exhausted := supervise.Claim{Token: queued, Project: "legion", Issue: custodyTestIssue, Tree: custodyTestIssue, Role: role,
		State: supervise.StateExhausted, Generation: 2, Session: "ses_prober_3", Failure: "launch failures ran out",
		FailureCause: supervise.CauseLaunchRefused, FailedAt: at, LastStartFailure: refusal, LastStartFailureAt: at,
		Budgets: supervise.Budgets{LaunchFailures: 1}}
	if _, err := st.PutClaim(ctx, exhausted); err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{bootStore: st, pool: st.Pool(), records: record.NewStore(), dispatch: &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
		dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "build", Role: string(role), Type: "testing"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	launchErr := w.launchSelectedTask(ctx, snapshot, slot)
	told := textRows(t, st.Pool(), `select payload::text from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, custodyTestIssue)
	if len(told) != 1 || !strings.Contains(told[0], custodyTestAttempt) || !strings.Contains(told[0], "does not define the role prober") {
		t.Fatalf("the start of the exhausted imported worker queued %d notices for the architect, %.600q, launch error %v; want one naming the attempt and the undefined role",
			len(told), told, launchErr)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the start of the exhausted imported worker started %d processes, want none", spawns)
	}
	if after, found, err := st.ReadClaim(ctx, queued); err != nil || !found || after.State != supervise.StateExhausted {
		t.Fatalf("after the start the worker is %s, found %t, %v; want it exhausted", after.State, found, err)
	}
	secondErr := w.launchSelectedTask(ctx, snapshot, slot)
	if again := textRows(t, st.Pool(), `select payload::text from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, custodyTestIssue); len(again) != 1 {
		t.Fatalf("a second pass (error %v) left %d notices for the architect, want the one", secondErr, len(again))
	}
}

func TestImportedRoleDocumentReadsWaitOneBoundAndKeepWhatTheyRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		calls, entered := map[int]int{}, map[int][]time.Time{}
		failLater := make(chan struct{})
		read := func(ctx context.Context, artifact string, version int) (dispatch.DocumentVersion, error) {
			mu.Lock()
			calls[version]++
			call := calls[version]
			entered[version] = append(entered[version], time.Now())
			mu.Unlock()
			switch {
			case version == 2 || version == 3:
				<-ctx.Done()
				return dispatch.DocumentVersion{}, ctx.Err()
			case version == 5:
				return dispatch.DocumentVersion{}, &dispatch.Error{Status: http.StatusNotFound}
			case version == 6 && call == 1:
				<-failLater
				return dispatch.DocumentVersion{}, &dispatch.Error{Status: http.StatusServiceUnavailable}
			}
			if err := ctx.Err(); err != nil {
				return dispatch.DocumentVersion{}, err
			}
			return dispatch.DocumentVersion{ArtifactID: artifact, IssueKey: custodyTestIssue, Version: version}, nil
		}
		count := func(version int) int {
			mu.Lock()
			defer mu.Unlock()
			return calls[version]
		}
		documents := newPlanDocuments(read)
		began := time.Now()
		held := documents.versions(context.Background(), importedRoleArtifact, []int{2, 3, 4, 5})
		if waited := time.Since(began); waited != planDocumentReadBound {
			t.Fatalf("two stalled plan document versions held the snapshot for %s, want the one bound %s", waited, planDocumentReadBound)
		}
		mu.Lock()
		stalled := [][]time.Time{entered[2], entered[3]}
		mu.Unlock()
		for _, at := range stalled {
			if len(at) != 1 || !at[0].Equal(began) {
				t.Fatalf("a stalled version was entered at %v, want both entered at once at %v", at, began)
			}
		}
		if !errors.Is(held[2].err, context.DeadlineExceeded) || !errors.Is(held[3].err, context.DeadlineExceeded) ||
			held[4].err != nil || held[4].doc.Version != 4 || !dispatch.Missing(held[5].err) {
			t.Fatalf("the first snapshot read versions 2 and 3 as %v and %v, version 4 as %+v and %v, version 5 as %v; want 2 and 3 timed out, 4 read and 5 missing",
				held[2].err, held[3].err, held[4].doc, held[4].err, held[5].err)
		}
		again := documents.versions(context.Background(), importedRoleArtifact, []int{2, 3, 4, 5})
		if count(2) != 1 || count(3) != 1 || count(4) != 1 || count(5) != 2 || again[2].err == nil || again[4].doc.Version != 4 {
			t.Fatalf("the next snapshot read versions 2, 3, 4 and 5 %d, %d, %d and %d times in all, version 2 failing with %v; want the stalled and the read versions kept and only the missing one read again",
				count(2), count(3), count(4), count(5), again[2].err)
		}
		time.Sleep(planDocumentRetry)
		documents.versions(context.Background(), importedRoleArtifact, []int{2, 4})
		if count(2) != 2 || count(4) != 1 {
			t.Fatalf("after the retry period versions 2 and 4 were read %d and %d times, want the failed version read again and the read version kept", count(2), count(4))
		}
		late := make(chan planDocumentRead)
		go func() { late <- documents.versions(context.Background(), importedRoleArtifact, []int{6})[6] }()
		synctest.Wait()
		if first := documents.versions(context.Background(), importedRoleArtifact, []int{6})[6]; first.err != nil {
			t.Fatalf("the second read of version 6 failed: %v", first.err)
		}
		close(failLater)
		if lost := <-late; lost.err != nil || lost.doc.Version != 6 {
			t.Fatalf("a failed read of version 6 that ended after a good one gave %+v, %v; want the good read", lost.doc, lost.err)
		}
		if kept := documents.versions(context.Background(), importedRoleArtifact, []int{6})[6]; kept.err != nil || count(6) != 2 {
			t.Fatalf("after the late failure version 6 reads %v and was read %d times, want the good read kept", kept.err, count(6))
		}
	})
}

func TestARunningImportedRoleKeepsItsDefinitionWhenItsDocumentReadFails(t *testing.T) {
	t.Parallel()
	const role claim.Role = "prober"
	prompt := importedRolePrompt
	running := []dispatch.WorkflowLaunch{{Number: 1, Session: "ses_prober"}}
	restored := dispatch.WorkflowTask{ID: "check", Role: string(role), Type: "testing", Model: importedRoleModel, RolePrompt: &prompt}
	unread := dispatch.WorkflowTask{ID: "check", Role: string(role), Type: "testing", RoleReadError: errors.New("the document store is down")}
	attempt := func(id string, d dispatch.WorkflowTask) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: id, TaskKey: "check", Current: true, Definition: d, Launches: running}
	}
	for _, tc := range []struct {
		name  string
		later []dispatch.WorkflowAttempt
	}{
		{name: "alone", later: []dispatch.WorkflowAttempt{attempt(custodyTestAttempt, unread)}},
		{name: "beside an attempt whose read succeeded", later: []dispatch.WorkflowAttempt{attempt(custodyTestAttempt, unread), attempt("5d6e93af-ed3a-4cb9-b80c-cd6cc4706fd0", restored)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := taskCustodyTestStore(t)
			w := &workflowRuntime{bootStore: st}
			w.expectPlanAgents(dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Open: true,
				Attempts: []dispatch.WorkflowAttempt{attempt(custodyTestAttempt, restored)}}, nil)
			if got, ok := st.PlannedRoleOf(custodyTestIssue, role); !ok || got.Prompt != importedRolePrompt {
				t.Fatalf("after the good read the role is %+v, found %t; want its prompt", got, ok)
			}
			for pass := range 2 {
				w.expectPlanAgents(dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Open: true, Attempts: tc.later}, nil)
				got, ok := st.PlannedRoleOf(custodyTestIssue, role)
				if !ok || got.Prompt != importedRolePrompt || got.Type != "testing" || got.Model != importedRoleModel {
					t.Fatalf("after failed read %d the running role is %+v, found %t; want the definition the good read gave", pass+1, got, ok)
				}
				if kept := st.ExpectedPlanRoles(custodyTestIssue); len(kept) > 2 {
					t.Fatalf("after failed read %d the issue holds %d role entries, want no more than one for each attempt: %+v", pass+1, len(kept), kept)
				}
			}
		})
	}
}
