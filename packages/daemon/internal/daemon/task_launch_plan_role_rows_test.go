package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestImportedPlanRoleRows(t *testing.T) {
	t.Parallel()
	const role claim.Role = "checker"
	const model, session, prompt = "test-provider/model", "ses-old", "Check the evidence as the plan asks."
	for _, row := range []struct {
		name, planType, servedType string
		kept                       bool
		reason                     string
	}{
		{name: "P1 plan role without a type, the served run says testing, keeps its session",
			servedType: "testing", kept: true},
		{name: "P2 plan role with the incompatible type review, the served run says testing, starts fresh",
			planType: "review", servedType: "testing", reason: `the task requires role type "review" and the previous session recorded "testing"`},
	} {
		id, _, _ := strings.Cut(row.name, " ")
		t.Run(id, func(t *testing.T) {
			ctx := t.Context()
			planID := importUUID(bootStoreImportID, "plan")
			task := dispatch.WorkflowTask{ID: "build", Role: string(role), Type: row.planType, Repository: pacedLaunchRepo}
			p := &importedStart{pacedLaunchRig: newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
				a := &s.Attempts[0]
				a.Task, a.PlanID, a.PlanVersion, a.TeamProject = "build", planID, 1, "LEGION"
			}), worker: mustClaimToken(t, custodyTestIssue, role)}
			p.sup.deps.TaskSessionOwed = p.st.TaskSessionOwed
			team := p.dispatch.snapshot.Attempts[0].TeamRun
			recordImportedQueuedStart(t, p.st, p.worker, role, team)
			p.queued = supervise.Delivery{ID: bootStoreQueuedDelivery, Task: "Check the evidence.", Role: role,
				Generation: 1, Entry: 7, PlanTask: task.ID, QueuedAt: time.Now().UTC().Add(-time.Minute)}
			held := supervise.Claim{
				Token: p.worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue, Role: role, Pending: &p.queued,
				State: supervise.StateQueued, Generation: 1, Session: session, SessionFile: "/sessions/old.jsonl", AnsweredModel: model,
				SessionRun: supervise.SessionRun{WorkerModel: model, Backend: runtime.BackendOmp, Role: role},
			}
			p.sup.deps.Specs = reuseModelSpecs{specs{
				models: []string{model},
				repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
					return nil, nil
				},
			}}
			if _, err := p.st.PutClaimAndDelivery(ctx, held, p.queued); err != nil {
				t.Fatal(err)
			}
			if _, err := p.sup.restore(ctx, []supervise.Claim{held}); err != nil {
				t.Fatal(err)
			}
			p.conns.Register(p.worker, fake.NewConn())
			if err := store.Transact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := putLegacyPlan(ctx, tx, record.PlanVersion{Issue: custodyTestIssue, Generation: 1, Version: 1,
					Source: record.PlanSourceOwner, ArtifactID: "plan", GivenAt: time.Now().UTC()}, nil, nil); err != nil {
					return err
				}
				return record.NewStore().PutPlanRoles(ctx, tx, custodyTestIssue, 1, 1, []record.PlanRole{{Issue: custodyTestIssue,
					Generation: 1, PlanVersion: 1, Role: string(role), Type: stepplan.Type(row.planType), Model: model, Prompt: prompt}})
			}); err != nil {
				t.Fatal(err)
			}
			legacy := fmt.Sprintf(`{"plan_versions":[{"generation":1,"version":1,"source":"owner","artifact_id":"plan"}],
				"claims":[{"token":%[1]q,"role":"checker","state":"queued","session":%[2]q,"generation":1,"serving_generation":1,"served_entry":5}],
				"runs":[{"generation":1,"task":"build","kind":"step","place":1,"starts":1,"entry":5,"claim":%[1]q,"role":"checker","run":"ended","plan_version":1,"record":{"type":%[3]q}},
				{"generation":1,"task":"build","kind":"step","place":1,"starts":2,"entry":7,"claim":%[1]q,"role":"checker","run":"open","plan_version":1,"record":{"id":%[4]q}}],
				"deliveries":[{"claim_token":%[1]q,"delivery_id":%[5]q,"generation":1,"entry":7,"role":"checker","plan_task":"build","queued_at":%[6]q}]}`,
				string(p.worker), session, row.servedType, custodyTestAttempt, p.queued.ID, p.queued.QueuedAt.Format(time.RFC3339Nano))
			payload := fmt.Sprintf(`{"import_id":%[1]q,
				"plan":{"id":%[2]q,"generation":1,"source":"owner","artifact_id":"plan","version":1,
					"tasks":[{"id":"build","role":"checker","type":%[3]q,"needs":[]}]},
				"attempts":[{"id":%[4]q,"task":"build","team_run":%[5]q,"current":true,"plan_version":1,"role":"checker","type":%[3]q}]}`,
				bootStoreImportID, planID, row.planType, custodyTestAttempt, team)
			if _, err := p.st.Pool().Exec(ctx, `update task_workflow_imports set legacy = $2::jsonb, payload = $3::jsonb,
				tasks = '[{"id":"build","generation":1}]'::jsonb,
				receipt = jsonb_build_object('import_id', import_id::text, 'plan_id', $4::text) where issue = $1`,
				custodyTestIssue, legacy, payload, planID); err != nil {
				t.Fatal(err)
			}
			var restoreErr error
			var imported dispatch.WorkflowTask
			p.dispatch.change(func() {
				read := *p.dispatch.snapshot
				read.Attempts = slices.Clone(read.Attempts)
				read.Plan = &dispatch.WorkflowPlan{ID: planID, Generation: 1, Source: record.PlanSourceOwner, ArtifactID: new("plan"),
					Version: new(1), Tasks: []dispatch.WorkflowTask{task}}
				restoreErr = restoreImportedWorkflowRoles(ctx, p.st.Pool(), &read, func(context.Context, string, int) (dispatch.DocumentVersion, error) {
					return dispatch.DocumentVersion{}, errors.New("the daemon's store holds no registered role for the attempt")
				})
				p.dispatch.snapshot.Attempts[0].Definition = read.Attempts[0].Definition
				imported = read.Attempts[0].Definition
			})
			t.Logf("ROW %s IMPORT restored the role prompt %t, type %q, model %q, error %v",
				id, imported.RolePrompt != nil, imported.Type, imported.Model, restoreErr)
			if restoreErr != nil || imported.RolePrompt == nil || *imported.RolePrompt != prompt ||
				imported.Type != row.planType || imported.Model != model {
				t.Errorf("ROW %s the import did not restore the registered plan role %q of type %q: prompt %t, type %q, model %q, error %v",
					id, role, row.planType, imported.RolePrompt != nil, imported.Type, imported.Model, restoreErr)
			}
			p.deliverSettled()
			p.machine().Wait()
			spawns, resumes := p.rt.CallsOf("Spawn"), p.rt.CallsOf("Resume")
			var said []string
			for line := range strings.SplitSeq(p.logs.String(), "\n") {
				for _, words := range []string{"role type", "undefined", "unavailable model", "previous session"} {
					if strings.Contains(line, words) {
						said = append(said, line)
						break
					}
				}
			}
			starts := slices.Concat(spawns, resumes)
			var resumed []string
			for _, s := range starts {
				resumed = append(resumed, fmt.Sprintf("resume %q", s.Spec.ResumeSessionID))
			}
			why := p.stored().Abandoned.Why
			t.Logf("ROW %s START %d spawns, %d resumes: %s; abandoned because %q; log: %s",
				id, len(spawns), len(resumes), strings.Join(resumed, ", "), why, strings.Join(said, " | "))
			switch {
			case len(starts) != 1:
				t.Errorf("ROW %s VERDICT RED: %d process starts, want one", id, len(starts))
			case row.kept && (len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != session):
				t.Errorf("ROW %s VERDICT RED: the session %q was not kept: %s", id, session, strings.Join(resumed, ", "))
			case !row.kept && (len(spawns) != 1 || spawns[0].Spec.ResumeSessionID != ""):
				t.Errorf("ROW %s VERDICT RED: the session %q was kept, want a fresh one: %s", id, session, strings.Join(resumed, ", "))
			case why != row.reason:
				t.Errorf("ROW %s VERDICT RED: the old session was abandoned because %q, want %q", id, why, row.reason)
			default:
				t.Logf("ROW %s VERDICT GREEN: kept %t", id, row.kept)
			}
		})
	}
}
