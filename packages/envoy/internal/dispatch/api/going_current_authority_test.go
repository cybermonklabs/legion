package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCommandSourceAuthority(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"review", "pending_review", "claim", "execute", "pending_execute", "review_replay", "undo", "pending_undo", "undo_replay", "history", "cookie"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original")
			source := createTestIssue(t, w.bob, "CHART", "Private source")
			const marker = "Reviewed chart title"
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
				goingRunInput{Words: marker, Line: agentwire.LineDo}, ""))
			client := workerTLSClientFor(t, w.server)
			claim := s7Claim(t, client, id, "source-witness")
			answer, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Step: 1, Call: 1,
				Arguments: commandJSON(t, map[string]string{"issue": source}),
			})
			if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), "Private source") {
				t.Fatalf("the private worker did not read the separate source: %d %v", answer.Status, err)
			}
			workerTLSProposeRename(t, client, claim, issue, marker)
			path := commandBarRuns + "/" + id
			plan := w.readPlan(t, path)
			revoke := func() {
				s7Exec(t, w.db, `update projects set visibility='private', owner=$1 where key='CHART'`, commandWitnessBob)
			}
			approve := func() *httptest.ResponseRecorder {
				return keyedRequest(t, w.alice, http.MethodPut, path+"/plan-review", map[string]any{
					"plan": plan.Number, "version": plan.Version, "decision": "approve", "rows": []commandTick{{Row: 0, Tick: true}},
				}, "", "1443fb06-31bc-4be4-bfb1-5b459846864f")
			}
			undo := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
				req.Header.Set(contracts.IdempotencyKeyHeader, "422967be-47d2-408c-8cc7-9e8ad4d6ec16")
				out := httptest.NewRecorder()
				w.alice.ServeHTTP(out, req)
				return out
			}
			refused := func(res *httptest.ResponseRecorder) {
				t.Helper()
				if res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), marker) {
					t.Fatalf("withdrawn evidence exposed the target or result: %d %s", res.Code, res.Body)
				}
			}
			if stage == "review" {
				revoke()
				refused(approve())
				stale := plan
				stale.Version = "an earlier version"
				refused(w.review(t, path, stale, commandTick{Row: 0, Tick: true}))
				return
			}
			if stage == "pending_review" {
				hold, err := w.db.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer hold.Rollback(context.Background())
				if _, err := hold.Exec(t.Context(), `lock table going_run_events in share mode`); err != nil {
					t.Fatal(err)
				}
				result := make(chan *httptest.ResponseRecorder, 1)
				go func() { result <- approve() }()
				storetest.WaitForLockWaiters(t, hold, 1)
				if _, err := hold.Exec(t.Context(), `update projects set visibility='private' where key='CHART'`); err != nil {
					t.Fatal(err)
				}
				if err := hold.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				refused(awaitResponse(t, result))
				var state string
				if err := w.db.Pool.QueryRow(t.Context(), `select state from going_plans where run_id=$1`, plan.Run).Scan(&state); err != nil || state != "waiting" {
					t.Fatalf("revocation committed before approval but plan is %s: %v", state, err)
				}
				return
			}
			requireCommandStatus(t, "approve with live source", approve(), http.StatusOK)
			if stage == "claim" {
				revoke()
				got, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "withdrawn"})
				if got.Run != nil {
					t.Fatal("private worker received a row after its source was withdrawn")
				}
				workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
				return
			}
			if stage == "review_replay" {
				revoke()
				refused(approve())
				return
			}
			if stage == "pending_undo" || stage == "pending_execute" || stage == "cookie" {
				if stage != "pending_execute" {
					applyCommandRows(t, client, plan.Run, []int{0})
				}
				canonical := w.server.goingWrites
				defer func() { w.server.goingWrites = canonical }()
				w.server.goingWrites = http.NewServeMux()
				w.server.goingWrites.HandleFunc("/", func(out http.ResponseWriter, req *http.Request) {
					if stage == "cookie" {
						s7Exec(t, w.db, `update user_sessions set generation = generation+1 where login=$1`, commandWitnessAlice)
					} else {
						revoke()
					}
					canonical.ServeHTTP(out, req)
				})
				if stage != "pending_execute" {
					res := undo()
					if res.Code < 400 || res.Code >= 500 {
						t.Errorf("pending reversal did not refuse the lost authority: %d %s", res.Code, res.Body)
					}
					e4IssueTitle(t, w.bob, issue, "", marker)
					return
				}
			}
			if stage == "execute" || stage == "pending_execute" {
				run, step := claimCommandRows(t, client, plan.Run, []int{0})
				if stage == "execute" {
					revoke()
				}
				row := run.Rows[0]
				answer, err = client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
					Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
				if err == nil {
					t.Fatalf("worker did not refuse the lost evidence: %d %s", answer.Status, answer.Body)
				}
				workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
				e4IssueTitle(t, w.alice, issue, "", "Original")
				return
			}
			applyCommandRows(t, client, plan.Run, []int{0})
			if stage == "history" {
				read := func() string {
					res := dispatchRequest(t, w.alice, http.MethodGet, commandBarRuns, nil, "")
					requireCommandStatus(t, "read history", res, http.StatusOK)
					return res.Body.String()
				}
				if !strings.Contains(read(), marker) {
					t.Fatal("the active-run control was not in history")
				}
				revoke()
				if got := read(); strings.Contains(got, marker) || strings.Contains(got, plan.Run) || !strings.Contains(got, `"total":0`) {
					t.Errorf("withdrawn evidence revealed a history entry: %s", got)
				}
				events := dispatchRequest(t, w.alice, http.MethodGet, path+"/events", nil, "").Body.String()
				if !strings.Contains(events, `"state":"failed"`) || strings.Contains(events, "done") || strings.Count(events, "event:") != 1 {
					t.Fatalf("real state escaped the refusal: %s", events)
				}
				return
			}
			if stage == "undo_replay" {
				requireCommandStatus(t, "live undo", undo(), http.StatusOK)
			}
			revoke()
			refused(undo())
			if stage == "undo" {
				e4IssueTitle(t, w.alice, issue, "", marker)
			}
		})
	}
}

func TestCommandUnixWriteRechecksSourceAfterTargetLockWait(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"live", "withdrawn"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			const original, approved = "Original dock name", "Approved dock name"
			issue := createTestIssue(t, w.alice, commandWitnessProject, original)
			client, proposal, source := commandUnixPlanWithSource(t, w)
			id := proposal.Run
			proposal.Proposal = &agentwire.PlanProposal{Summary: "Rename the dock", Changes: []agentwire.PlanChange{
				e4Rename(t, issue, approved),
			}}
			if answer, err := client.Call(t.Context(), proposal); err != nil || answer.Status != http.StatusOK {
				t.Fatalf("propose the Unix write: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			path := commandBarRuns + "/" + id
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve with a live source", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := claimCommandRows(t, client, id, []int{0})
			row := run.Rows[0]
			ctx := testwait.Context(t)
			writer, err := w.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.WithoutCancel(ctx))
			if err := store.LockOwner(ctx, writer, store.IssueOwner(issue)); err != nil {
				t.Fatal(err)
			}
			sent := e4CallPlanAsynchronously(ctx, client, agentwire.CallRequest{
				Run: id, LeaseToken: run.LeaseToken, Kind: agentwire.KindRoute, Step: step, Call: 1,
				Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
			})
			storetest.WaitForLockWaiters(t, writer, 1)
			if name == "withdrawn" {
				by := model.Actor{Kind: "user", ID: commandWitnessBob}
				if _, _, err := access.SetVisibility(ctx, writer, w.server.deps.Events, "CHART", model.ProjectPrivate, by); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "approved Unix write after releasing the target", sent)
			var landings int
			if err := w.db.Pool.QueryRow(ctx, `select count(*) from going_plan_landings where run_id=$1 and plan=$2 and row=0`,
				id, plan.Number).Scan(&landings); err != nil {
				t.Fatal(err)
			}
			if name == "withdrawn" {
				requireCommandStatus(t, "source is no longer readable", dispatchRequest(t, w.alice,
					http.MethodGet, "/api/v2/issues/"+source, nil, ""), http.StatusNotFound)
				requireAgentCode(t, got.err, agentwire.CodeCallRefused)
				workerTLSRequireRefusalEnd(t, w.db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
				e4IssueTitle(t, w.alice, issue, "", original)
				if landings != 0 {
					t.Fatalf("withdrawn source left %d write landings", landings)
				}
				return
			}
			if got.err != nil || got.answer.Status != http.StatusOK || landings != 1 {
				t.Fatalf("live source did not commit one approved row: HTTP %d %s, %v, landings %d", got.answer.Status, got.answer.Body, got.err, landings)
			}
			e4IssueTitle(t, w.alice, issue, "", approved)
		})
	}
}

func TestCommandUnixPlanRechecksPriorSourceBeforePublication(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"live", "withdrawn"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original dock name")
			client, proposal, source := commandUnixPlanWithSource(t, w)
			proposal.Proposal = &agentwire.PlanProposal{Summary: "Rename the dock", Changes: []agentwire.PlanChange{
				e4Rename(t, issue, "Approved dock name"),
			}}
			ctx := testwait.Context(t)
			writer, err := w.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.WithoutCancel(ctx))
			if _, err := writer.Exec(ctx, `lock table going_run_events in share mode`); err != nil {
				t.Fatal(err)
			}
			sent := e4CallPlanAsynchronously(ctx, client, proposal)
			storetest.WaitForLockWaiters(t, writer, 1)
			if name == "withdrawn" {
				by := model.Actor{Kind: "user", ID: commandWitnessBob}
				if _, _, err := access.SetVisibility(ctx, writer, w.server.deps.Events, "CHART", model.ProjectPrivate, by); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "Unix proposal after the plan event lock", sent)
			if name == "withdrawn" {
				requireCommandStatus(t, "source is no longer readable", dispatchRequest(t, w.alice,
					http.MethodGet, "/api/v2/issues/"+source, nil, ""), http.StatusNotFound)
				requireAgentCode(t, got.err, agentwire.CodeCallRefused)
				e4RequirePlanCounts(t, w.db, proposal.Run, e4PlanCounts{})
				run := &agentwire.ClaimedRun{ID: proposal.Run, LeaseToken: proposal.LeaseToken}
				workerTLSRequireRefusalEnd(t, w.db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
				return
			}
			if got.err != nil || got.answer.Status != http.StatusOK {
				t.Fatalf("live source did not publish the proposal: HTTP %d %s, %v", got.answer.Status, got.answer.Body, got.err)
			}
			e4RequirePlanCounts(t, w.db, proposal.Run, e4PlanCounts{1, 1, 1})
		})
	}
}

func TestCommandUnixPlanTracksTargetsBeforeReturningFieldValues(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"live", "withdrawn"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			const original = "Private dock timetable"
			issue := workerTLSProjectIssue(t, w.alice, w.db, w.server, "VAULT", original, true)
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
				goingRunInput{Words: "Rename the dock timetable", Line: agentwire.LineDo}, ""))
			client, request := e4Lease(t, w.server, id)
			request.Proposal = &agentwire.PlanProposal{Summary: "Rename the dock timetable", Changes: []agentwire.PlanChange{
				e4Rename(t, issue, "Revised dock timetable"),
			}}
			answer, err := client.Call(t.Context(), request)
			if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), original) {
				t.Fatalf("proposal did not expose the current title: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			if name == "withdrawn" {
				accessWrite(t, w.db, "withdraw VAULT from the starter", func(tx pgx.Tx) error {
					return workerTLSRemoveProjectAccess(t.Context(), tx, w.server, "VAULT")
				})
				requireCommandStatus(t, "the starter lost access to the plan target", dispatchRequest(t, w.alice,
					http.MethodGet, "/api/v2/issues/"+issue, nil, ""), http.StatusNotFound)
			}
			run := &agentwire.ClaimedRun{ID: request.Run, LeaseToken: request.LeaseToken}
			err = workerTLSText(t.Context(), client, run, original)
			if name == "withdrawn" {
				requireAgentCode(t, err, agentwire.CodeCallRefused)
				workerTLSRequireRefusalEnd(t, w.db, client, run, agentwire.StateFailed, agentwire.CodeCallRefused)
			} else if err != nil {
				t.Fatal(err)
			}
			var published bool
			if err := w.db.Pool.QueryRow(t.Context(), `select exists (select from going_run_events
				where run_id=$1 and name='text' and strpos(data::text, $2) > 0)`, id, original).Scan(&published); err != nil {
				t.Fatal(err)
			}
			if published != (name == "live") {
				t.Fatalf("publication with %s access stored=%t", name, published)
			}
		})
	}
}

func commandUnixPlanWithSource(t *testing.T, w commandWitness) (agentwire.Client, agentwire.CallRequest, string) {
	t.Helper()
	const title = "Source chart for the dock name"
	source := createTestIssue(t, w.bob, "CHART", title)
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
		goingRunInput{Words: "Rename the dock using the chart", Line: agentwire.LineDo}, ""))
	client, proposal := e4Lease(t, w.server, id)
	read, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: id, LeaseToken: proposal.LeaseToken, Kind: agentwire.KindRoute, Step: 1, Call: 1,
		Tool: agentwire.ReadProgress, Arguments: commandJSON(t, map[string]string{"issue": source}),
	})
	if err != nil || read.Status != http.StatusOK || !strings.Contains(string(read.Body), title) {
		t.Fatalf("the Unix worker did not read its source: HTTP %d %s, %v", read.Status, read.Body, err)
	}
	return client, proposal, source
}

func TestCommandTransferUsesFreshApproval(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "First")
	path, client := w.propose(t, "Rename", e4Rename(t, issue, "Second"))
	plan := w.readPlan(t, path)
	var generation int64
	if err := w.db.Pool.QueryRow(t.Context(), `update user_sessions set generation=generation+1 where login=$1 returning generation`, commandWitnessAlice).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(commandWitnessAlice, generation, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	w.alice = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		r.AddCookie(cookie)
		w.handler.ServeHTTP(out, r.WithContext(t.Context()))
	})
	requireCommandStatus(t, "fresh owner approval", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	var bound bool
	if err := w.db.Pool.QueryRow(t.Context(), `select g.generation=$2 and g.generation=p.approver_generation and g.expires_at=p.approver_expires_at
		from going_run_grants g join going_plans p using(run_id) where run_id=$1`, plan.Run, generation).Scan(&bound); err != nil || !bound {
		t.Fatalf("approval did not transfer the executing grant: %t %v", bound, err)
	}
	applyCommandRows(t, client, plan.Run, []int{0})
	e4IssueTitle(t, w.alice, issue, "", "Second")
}

func TestCommandAutoReviewChecksParentDelivery(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	parent := createTestIssue(t, w.alice, commandWitnessProject, "Parent")
	child := w.newChild(t, "Child", parent)
	s7Exec(t, w.db, `update issues set route='session:ses_ship' where key=$1`, parent)
	j1Decider(t, w.server, func(name string, q agentloop.Question) (agentloop.Decision, bool) {
		p := .99
		return agentloop.Decision{Type: "noul", Noul: &p}, name == "requested:0"
	})
	w.server.deps.Decider.ReviewConfidence = .9
	w.server.deps.CommandReachesAgent = outbox.CommandReachesAgent
	client := workerTLSClientFor(t, w.server)
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
		goingRunInput{Words: "Start work on " + child, Line: agentwire.LineDo, Mode: "auto_review"}, ""))
	claim := s7Claim(t, client, id, "delivery")
	_, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: id, LeaseToken: claim.LeaseToken, Step: 1, Kind: agentwire.KindPlan, ParkPlan: &agentwire.Budget{},
		Proposal: &agentwire.PlanProposal{Summary: "Start work", Changes: []agentwire.PlanChange{{
			Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]string{"issue": child, "status": "in_progress"}),
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := commandBarRuns + "/" + id
	plan := w.readPlan(t, path)
	if plan.State != "waiting" || len(plan.Rows) != 1 || plan.Rows[0].State != "waiting" {
		t.Fatalf("automatic approval missed the parent's delivery: %+v", plan)
	}
	requireCommandStatus(t, "approve parent notification", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, id, []int{0})
	var count int
	if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key=$1 and type=$2
		and payload->>$3=$4`, parent, contracts.DispatchChildStatus, contracts.DispatchChildKeyField, child).Scan(&count); err != nil || count != 1 {
		t.Fatalf("manual approval did not emit the expected parent event: %d, %v", count, err)
	}
}

func TestCommandUndoLocksSessionUntilCommit(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original")
	path, client := w.propose(t, "Rename", e4Rename(t, issue, "Reviewed"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	ctx := t.Context()
	s7Exec(t, w.db, `create function gate_reversal_commit() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(158812); return new; end $$`)
	s7Exec(t, w.db, `create constraint trigger gate_reversal_commit after update on going_plan_landings
		deferrable initially deferred for each row when (new.reversal is not null) execute function gate_reversal_commit()`)
	probe := func() error {
		var generation int64
		return w.db.Pool.QueryRow(ctx, `select generation from user_sessions where login=$1 for update nowait`, commandWitnessAlice).Scan(&generation)
	}
	if err := probe(); err != nil {
		t.Fatalf("generation was not writable before reversal: %v", err)
	}
	gate, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(158812)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- reverseCommand(w.alice, path) }()
	storetest.WaitForLockWaiters(t, gate, 1)
	var locked *pgconn.PgError
	if err := probe(); !errors.As(err, &locked) || locked.Code != "55P03" {
		t.Errorf("sign-out could overtake the final authorization at COMMIT: %v", err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCommandStatus(t, "commit authorized Undo", awaitResponse(t, done), http.StatusOK)
	if err := probe(); err != nil {
		t.Fatalf("session still locked after reversal: %v", err)
	}
	e4IssueTitle(t, w.alice, issue, "", "Original")
}

func TestCommandPersonalReadGrant(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"revoked", "expired", "scope", "owner"} {
		t.Run(change, func(t *testing.T) {
			probe := &commandSnapshotClose{}
			w := newHeaderCommandWitnessWithOptions(t, testServerOptions{tracer: probe})
			const words = "Read the ferry timetable"
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
				goingRunInput{Words: words}, ""))
			path := commandBarRuns + "/" + id
			token := mintPersonalToken(t, w.alice, "", "read command history", []string{"read", "person"})
			get := func() *httptest.ResponseRecorder {
				return agentRequest(t, w.handler, http.MethodGet, path, nil, token.Token)
			}
			live := get()
			requireCommandStatus(t, "live personal read grant", live, http.StatusOK)
			if !strings.Contains(live.Body.String(), id) || !strings.Contains(live.Body.String(), words) {
				t.Fatalf("the reader did not receive the owned run: %s", live.Body)
			}
			start := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Read my runs"}, token.Token)
			requireCommandStatus(t, "a reader cannot start work", start, http.StatusForbidden)
			withdrew := false
			probe.withdraw = func() {
				switch change {
				case "revoked":
					s7Exec(t, w.db, `update agent_read_tokens set revoked_at=clock_timestamp() where id=$1`, token.ID)
				case "expired":
					s7Exec(t, w.db, `update agent_read_tokens set expires_at=clock_timestamp() where id=$1`, token.ID)
				case "scope":
					s7Exec(t, w.db, `update agent_read_tokens set scopes='{read}' where id=$1`, token.ID)
				case "owner":
					s7Exec(t, w.db, `update agent_read_tokens set owner=$2 where id=$1`, token.ID, commandWitnessBob)
				}
				withdrew = true
			}
			probe.watch.Store(true)
			stale := get()
			if !withdrew {
				t.Fatal("the admitted request did not reach the release check")
			}
			requireCommandStatus(t, "credential changed before release", stale, http.StatusNotFound)
			if strings.Contains(stale.Body.String(), id) || strings.Contains(stale.Body.String(), words) {
				t.Fatalf("the released response disclosed the run: %s", stale.Body)
			}
		})
	}
}

func TestCommandReaderRechecksGenerationAfterMembership(t *testing.T) {
	t.Parallel()
	released, release := heldUntilReleased(t)
	defer release()
	gate := &e4HeldMembership{entered: make(chan string, 1), released: released}
	w := newCommandWitnessWithMembership(t, storetest.Open(t), false, func(people auth.PeopleStore) auth.PeopleStore {
		gate.PeopleStore = people
		return gate
	})
	session, ok := auth.VerifySession(w.aliceCookie.Value, testSigningKey)
	if !ok {
		t.Fatal("missing signed browser session")
	}
	grant := goingGrant{kind: goingGrantSignIn, login: session.Login, generation: &session.Generation, expires: &session.Expires}
	if err := w.server.checkGoingReader(t.Context(), grant); err != nil {
		t.Fatalf("live reader control: %v", err)
	}
	gate.remaining.Store(1)
	result := make(chan error, 1)
	go func() { result <- w.server.checkGoingReader(t.Context(), grant) }()
	if login := testwait.Receive(t, "the reader's membership check", gate.entered); login != session.Login {
		t.Fatalf("wrong reader stopped: %s", login)
	}
	s7Exec(t, w.db, `update user_sessions set generation=generation+1 where login=$1`, session.Login)
	release()
	if err := testwait.Receive(t, "the reader's sign-out refusal", result); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("sign-out committed during membership but the reader returned %v", err)
	}
}

func TestCommandWorkerHonorsListedProjects(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	listed := createTestIssue(t, w.bob, "BERTH", "Listed public berth")
	unlisted := createTestIssue(t, w.bob, "PIER", "Unlisted public pier")
	private := createTestIssue(t, w.bob, "WHARF", "Listed private wharf")
	s7Exec(t, w.db, `update projects set visibility='private' where key='WHARF'`)
	for _, project := range []string{"BERTH", "PIER", "WHARF"} {
		seedMember(t, w.db, w.server.deps, commandWitnessAlice, "restricted", project)
	}
	minted := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "two projects", "projects": []string{"BERTH", "WHARF"},
	}, "")
	requireCommandStatus(t, "mint the restricted fixture token", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted)
	id := s7CreatedRun(t, agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Read the docks"}, token.Token))
	client := workerTLSClientFor(t, w.server)
	run := s7Claim(t, client, id, "limited-docks")
	for i, probe := range []struct {
		issue string
		want  int
	}{{listed, http.StatusOK}, {unlisted, http.StatusNotFound}, {private, http.StatusOK}} {
		route := "/api/v2/issues/" + probe.issue
		requireCommandStatus(t, "browser member sees "+probe.issue, dispatchRequest(t, w.alice, http.MethodGet, route, nil, ""), http.StatusOK)
		requireCommandStatus(t, "original token reads "+probe.issue, agentRequest(t, w.handler, http.MethodGet, route, nil, token.Token), probe.want)
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: id, LeaseToken: run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Step: i + 1, Call: 1,
			Arguments: commandJSON(t, map[string]string{"issue": probe.issue}),
		})
		if err != nil || answer.Status != probe.want || strings.Contains(string(answer.Body), "Unlisted public pier") {
			t.Errorf("worker read of %s: status %d, err %v, want %d", probe.issue, answer.Status, err, probe.want)
		}
	}
}

func TestInterruptedClarificationRequiresItsSource(t *testing.T) {
	t.Parallel()
	for _, withdraw := range []bool{false, true} {
		name := "visible"
		if withdraw {
			name = "withdrawn"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			const marker = "Private boarding procedure"
			issue := createTestIssue(t, w.bob, "VAULT", marker)
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "Review the schedule", Line: "do"}, ""))
			client := workerTLSClientFor(t, w.server)
			run := s7Claim(t, client, id, "initial")
			answer, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: id, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindIssueCandidates,
				Tool: "dispatch_read", Arguments: commandJSON(t, map[string]string{"issue": issue}),
			})
			if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), marker) {
				t.Fatalf("the worker did not receive the candidate: %d %v", answer.Status, err)
			}
			const words = "Should I review the private boarding procedure?"
			if _, err := client.Step(t.Context(), agentwire.StepRequest{
				Run: id, LeaseToken: run.LeaseToken, Step: 1, Kind: agentwire.StepModel, Note: words,
				Body:   commandJSON(t, map[string]bool{"clarification": true}),
				Frames: []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": words})}},
			}); err != nil {
				t.Fatal(err)
			}
			if withdraw {
				s7Exec(t, w.db, `update projects set visibility='private', owner=$1 where key='VAULT'`, commandWitnessBob)
			}
			s7Exec(t, w.db, `update going_runs set lease_ends_at=clock_timestamp()-interval '1 second' where id=$1`, id)
			resumed, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "initial"})
			if withdraw {
				if resumed.Run != nil {
					t.Fatal("claim released the model step after its source became private")
				}
				workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
			} else if err != nil || resumed.Run == nil || len(resumed.Run.History) != 1 || resumed.Run.History[0].Note != words {
				t.Fatalf("the live-source control did not recover the saved model step: %+v %v", resumed, err)
			}
		})
	}
}
