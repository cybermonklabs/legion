package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type movingWorkflow struct {
	engine *workflow.Engine
	move   func(ctx context.Context, tx pgx.Tx) error
}

func (w *movingWorkflow) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if move := w.move; move != nil {
		w.move = nil
		if err := move(ctx, tx); err != nil {
			return intake.Result{}, err
		}
	}
	return w.engine.Apply(ctx, tx, fact)
}

func testerStarts(t *testing.T, h *harness) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select coalesce(payload->>'entry', '') from outbox
		where issue = 'LEGION-209' and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'tester' order by id`)
	if err != nil {
		t.Fatalf("read the tester's starts: %v", err)
	}
	defer rows.Close()
	starts := []string{}
	for rows.Next() {
		var entry string
		if err := rows.Scan(&entry); err != nil {
			t.Fatalf("scan a tester's start: %v", err)
		}
		starts = append(starts, entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the tester's starts: %v", err)
	}
	return starts
}

func TestAControllersFreshSessionWhoseStepMovesUnderItRestartsNoOtherAgentsStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   string
	}{
		{name: "control: nothing moves the step while the fresh session runs"},
		{name: "a later entry of the step lands before the request's first act on the claim", at: "act"},
		{name: "a later entry of the step lands before the phase's restart", at: "fact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, nil, workflowtest.Core)
			moving := &movingWorkflow{engine: engine}
			h := freshSessionHarness(t, moving)
			keyed, err := claim.NewToken(testProject, "LEGION-209", claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			later, err := claim.NewToken(testProject, "LEGION-209", claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			keyedTester(t, h, keyed)
			if _, err := h.store.OpenTreeLifecycle(ctx, testProject, "LEGION-208", treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the lifecycle of LEGION-208: %v", err)
			}
			m, _, _, err := h.supervisor.Create(ctx, supervise.Claim{Token: keyed, Project: testProject, Tree: "LEGION-208", Issue: "LEGION-209",
				Role: claim.RoleTester, State: supervise.StateQueued})
			if err != nil {
				t.Fatalf("create key a's claim: %v", err)
			}
			if err := m.Handle(ctx, supervise.RequestSpawn{Claim: keyed}); err != nil {
				t.Fatalf("spawn key a's agent: %v", err)
			}
			h.ready(keyed, "ses_keyed", m.Claim().Generation)
			if err := m.Handle(ctx, supervise.RequestEnd{Claim: keyed, Reason: "its turn ended"}); err != nil {
				t.Fatalf("end key a's session: %v", err)
			}
			if c := m.Claim(); c.State != supervise.StateQueued || c.Session != "ses_keyed" {
				t.Fatalf("key a's claim is %s recording %q, want it queued on its session: the case's premise", c.State, c.Session)
			}
			move := func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				runs, err := records.OpenRuns(ctx, tx, []string{"LEGION-209"})
				if err != nil {
					return err
				}
				run, found := recordtest.RunOfRole(runs, "LEGION-209", claim.RoleTester)
				if !found {
					return fmt.Errorf("the tester of LEGION-209 has no open run to replace")
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
				at, place := time.Now().UTC(), run.Ref.Place()
				if _, err := records.StartRun(ctx, tx, run.Ref.Task(), place.TaskPlace(), record.RunStart{
					Claim: later, StartedAt: at, Entry: record.RunEntry{Entry: 3},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
							Task: place.Task, Step: place.Place, Kind: place.Kind, Role: string(claim.RoleTester),
							Agent: string(later), Generation: ref.Generation(), StartedAt: &at}
					},
				}); err != nil {
					return err
				}
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: later,
					StepTask: place.Task, StepPlace: place.Place})
			}
			switch tc.at {
			case "act":
				h.supervisor.beforeMachine = func() {
					if err := store.Transact(ctx, h.store.Pool(), move); err != nil {
						t.Errorf("move the tester's step: %v", err)
					}
				}
			case "fact":
				moving.move = move
			}

			recorder := h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
				ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleTester)}, nil)
			starts, after := testerStarts(t, h), m.Claim()
			switch tc.at {
			case "":
				if recorder.Code != http.StatusOK || after.Session != "" || len(starts) != 1 || starts[0] != "2" {
					t.Fatalf("the fresh session = %d (%s), the claim records %q, the tester's starts carry the entries %v; want 200, no session, and one start of entry 2",
						recorder.Code, recorder.Body, after.Session, starts)
				}
			case "act":
				if recorder.Code != http.StatusConflict {
					t.Fatalf("the fresh session of a step that moved before its first act = %d (%s), want 409", recorder.Code, recorder.Body)
				}
				if after.State != supervise.StateQueued || after.Session != "ses_keyed" {
					t.Fatalf("key a's claim is %s recording %q, want it untouched: queued on ses_keyed", after.State, after.Session)
				}
				if len(starts) != 0 {
					t.Fatalf("the tester's starts carry the entries %v, want none: the step is %s's at entry 3", starts, later)
				}
			case "fact":
				var answer FreshSessionResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK || answer.PhaseNotRestarted == "" {
					t.Fatalf("the fresh session = %d (%s), want 200 saying the phase was not restarted", recorder.Code, recorder.Body)
				}
				if after.Session != "" {
					t.Fatalf("key a's claim records %q, want it back in a new session: the request's acts ran before the move", after.Session)
				}
				if len(starts) != 0 {
					t.Fatalf("the tester's starts carry the entries %v, want none: the step is %s's at entry 3, not restarted for another claim", starts, later)
				}
			}
		})
	}
}

func TestAControllersFreshSessionReachesTheClaimItNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		role    claim.Role
		named   func(own, keyed claim.Token) string
		code    int
		refusal string
		fresh   func(own, keyed claim.Token) claim.Token
	}{
		{name: "the tester's own claim, by its token", named: func(own, _ claim.Token) string { return string(own) },
			code: http.StatusOK, fresh: func(own, _ claim.Token) claim.Token { return own }},
		{name: "the step's worker, by its token", named: func(_, keyed claim.Token) string { return string(keyed) },
			code: http.StatusOK, fresh: func(_, keyed claim.Token) claim.Token { return keyed }},
		{name: "no claim or plan task: the role is ambiguous", named: func(_, _ claim.Token) string { return "" },
			code: http.StatusConflict, refusal: "CLAIM_REQUIRED", fresh: func(_, _ claim.Token) claim.Token { return "" }},
		{name: "a claim of another issue", named: func(_, _ claim.Token) string { return "legion-legion-legion-210-tester" },
			code: http.StatusBadRequest, refusal: "INVALID_CLAIM", fresh: func(_, _ claim.Token) claim.Token { return "" }},
		{name: "a claim of the issue that holds another role", named: func(_, _ claim.Token) string { return "legion-legion-legion-209-reviewer" },
			code: http.StatusConflict, refusal: "CLAIM_NOT_OF_ROLE", fresh: func(_, _ claim.Token) claim.Token { return "" }},
		{name: "key a's agent's own token, named as the implementer it no longer is", role: claim.RoleImplementer,
			named: func(_, keyed claim.Token) string { return string(keyed) },
			code:  http.StatusConflict, refusal: "CLAIM_NOT_OF_ROLE", fresh: func(_, _ claim.Token) claim.Token { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, nil, workflowtest.Core)
			h := freshSessionHarness(t, engine)
			keyed, err := claim.NewToken(testProject, "LEGION-209", claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			own, err := claim.NewToken(testProject, "LEGION-209", claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			keyedTester(t, h, keyed)
			if _, err := h.store.OpenTreeLifecycle(ctx, testProject, "LEGION-208", treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the lifecycle of LEGION-208: %v", err)
			}
			machines := map[claim.Token]*supervise.Machine{}
			for token, role := range map[claim.Token]claim.Role{keyed: claim.RoleTester, own: claim.RoleTester, "legion-legion-legion-209-reviewer": claim.RoleReviewer} {
				m, _, _, err := h.supervisor.Create(ctx, supervise.Claim{Token: token, Project: testProject, Tree: "LEGION-208", Issue: "LEGION-209",
					Role: role, State: supervise.StateQueued})
				if err != nil {
					t.Fatalf("create %s: %v", token, err)
				}
				if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
					t.Fatalf("spawn %s: %v", token, err)
				}
				h.ready(token, "ses_"+string(token), m.Claim().Generation)
				if err := m.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: "its turn ended"}); err != nil {
					t.Fatalf("end the session of %s: %v", token, err)
				}
				machines[token] = m
			}

			role := tc.role
			if role == "" {
				role = claim.RoleTester
			}
			recorder := h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
				ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(role),
					Claim: tc.named(own, keyed)}, nil)
			if recorder.Code != tc.code {
				t.Fatalf("the fresh session = %d (%s), want %d", recorder.Code, recorder.Body, tc.code)
			}
			if tc.refusal != "" {
				var refused Failure
				if err := json.Unmarshal(recorder.Body.Bytes(), &refused); err != nil || refused.Code != tc.refusal {
					t.Fatalf("the refusal = %+v (%v), want the code %s: %s", refused, err, tc.refusal, recorder.Body)
				}
			}
			fresh := tc.fresh(own, keyed)
			for token, m := range machines {
				c := m.Claim()
				if token == fresh {
					if c.Session != "" {
						t.Errorf("%s records %q, want it back in a new session: the request named it", token, c.Session)
					}
					continue
				}
				if c.State != supervise.StateQueued || c.Session != "ses_"+string(token) {
					t.Errorf("%s is %s recording %q, want it untouched: queued on its session", token, c.State, c.Session)
				}
			}
			starts := testerStarts(t, h)
			switch fresh {
			case own:
				var answer FreshSessionResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.PhaseNotRestarted == "" {
					t.Fatalf("the fresh session answered %s, want it saying the phase was not restarted: the tester's own claim works no step", recorder.Body)
				}
				if len(starts) != 0 {
					t.Fatalf("the tester's starts carry the entries %v, want none: the step is key a's", starts)
				}
			case keyed:
				if len(starts) != 1 || starts[0] != "2" {
					t.Fatalf("the tester's starts carry the entries %v, want one start of entry 2 for the step's worker", starts)
				}
			default:
				if len(starts) != 0 {
					t.Fatalf("the tester's starts carry the entries %v, want none: the request was refused", starts)
				}
			}
		})
	}
}
