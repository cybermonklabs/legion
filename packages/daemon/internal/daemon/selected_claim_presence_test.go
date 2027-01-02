package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func bootSelectedPresence(t *testing.T, r *stateGoldenRig) int {
	t.Helper()
	if err := store.Transact(t.Context(), r.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
		schema, err := r.claims.SchemaVersionTx(ctx, tx)
		if err != nil {
			return err
		}
		return r.workflow.queueStateBoot(ctx, tx, stateTestRun, api.SettingsOf(r.cfg), int64(schema), nil)
	}); err != nil {
		t.Fatalf("boot the selected claim publication: %v", err)
	}
	r.drain(t)
	return len(r.publisher.publishes())
}

type selectedPresenceWakes struct {
	mu      sync.Mutex
	visible []int
}

func watchSelectedPresenceWakes(t *testing.T, r *stateRig, workflow *workflowRuntime) *selectedPresenceWakes {
	t.Helper()
	wakes := &selectedPresenceWakes{}
	workflow.outboxWake.Store(&outbox{runs: func(lane record.OutboxLane) bool {
		if lane == record.LaneState {
			var visible int
			if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'state_change'`).Scan(&visible); err != nil {
				t.Errorf("read the committed state rows at their wake: %v", err)
			}
			wakes.mu.Lock()
			wakes.visible = append(wakes.visible, visible)
			wakes.mu.Unlock()
		}
		return false
	}})
	return wakes
}

func (w *selectedPresenceWakes) take() []int {
	w.mu.Lock()
	defer w.mu.Unlock()
	visible := w.visible
	w.visible = nil
	return visible
}

func expectSelectedPresence(t *testing.T, r *stateRig, read *int, wantEvents int, wantPhases ...string) {
	t.Helper()
	r.drain(t)
	published := statesPublished(t, r.publisher, *read)
	*read += len(published)
	var phases []string
	events := 0
	for _, message := range published {
		if message.message.Project != "LEGION" || message.message.Run != stateTestRun {
			t.Fatalf("the selected state message names project %q and run %q, want LEGION and %s", message.message.Project, message.message.Run, stateTestRun)
		}
		events += len(message.events)
		for _, event := range message.events {
			for _, change := range event.Changes {
				if change.Field == stateevent.FieldPhase {
					phases = append(phases, fmt.Sprintf("%s %s -> %s", event.Issue, change.Old, change.New))
				}
			}
		}
	}
	if events != wantEvents || !slices.Equal(phases, wantPhases) {
		t.Fatalf("the selected publisher sent %d events and the phase changes %q, want %d and %q", events, phases, wantEvents, wantPhases)
	}
}

func TestSelectedClaimAdmissionPublishesSyntheticPresenceOnce(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("task launch holds the claim: %t", held), func(t *testing.T) {
			r := newStateGoldenRig(t)
			read := bootSelectedPresence(t, r)
			ctx := t.Context()
			const issue = "LEGION-301"
			c := supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleImplementer), Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RoleImplementer, Generation: 1, State: supervise.StateLaunching}
			if held {
				take, err := r.claims.ReserveTaskTake(ctx, issue, "work", 1)
				if err != nil {
					t.Fatal(err)
				}
				attempt := uuid.NewString()
				if err := r.claims.RecordTaskTake(ctx, take, attempt); err != nil {
					t.Fatal(err)
				}
				if _, err := r.claims.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: "work", Attempt: attempt, Launch: 1}, take.TeamRun, c.Token); err != nil {
					t.Fatal(err)
				}
			}
			wakes := watchSelectedPresenceWakes(t, r.stateRig, r.workflow)
			if err := seedTransact(pg.InClass(ctx, pg.ClassFacts), r.claims.Pool(), func(ctx context.Context, _ pgx.Tx) error {
				if _, err := r.claims.OpenTreeLifecycle(ctx, "legion", issue, treelifecycle.AuthorityWorkflow); err != nil {
					return err
				}
				if held {
					return r.claims.AdmitTaskClaim(ctx, c)
				}
				var err error
				c, err = r.claims.AdmitClaim(ctx, c)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			expectSelectedPresence(t, r.stateRig, &read, 1, issue+` null -> "unrecorded"`)
			if visible := wakes.take(); !slices.Equal(visible, []int{1}) {
				t.Fatalf("the first admission woke with %v state rows visible, want [1]", visible)
			}
			var state api.State
			if err := json.Unmarshal(r.getState(t), &state); err != nil {
				t.Fatal(err)
			}
			if got := state.Issues[issue].Phase; got != "unrecorded" {
				t.Fatalf("the state shows phase %q, want unrecorded", got)
			}
			if _, err := r.claims.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			expectSelectedPresence(t, r.stateRig, &read, 0)
			if visible := wakes.take(); len(visible) != 0 {
				t.Fatalf("the repeated claim woke with %v state rows visible, want no wake", visible)
			}
			c.State = supervise.StateWorking
			if _, err := r.claims.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			expectSelectedPresence(t, r.stateRig, &read, 1)
			other := c
			other.Token, other.Role = mustClaimToken(t, issue, claim.RoleTester), claim.RoleTester
			if _, err := r.claims.AdmitClaim(ctx, other); err != nil {
				t.Fatal(err)
			}
			expectSelectedPresence(t, r.stateRig, &read, 1)
		})
	}
	t.Run("recorded issue claim writes keep the selected reader current", func(t *testing.T) {
		r := newShownWorkerRig(t, taskImplementer)
		r.publish(t)
		r.startFromTheObservedState(t)
		wakes := watchSelectedPresenceWakes(t, r.stateRig, r.workflow)
		ctx := t.Context()
		c := supervise.Claim{Token: taskImplementer.token, Project: "legion", Tree: r.issue, Issue: r.issue,
			Role: taskImplementer.role, Generation: 1, Session: taskImplementer.session()}
		delivery := supervise.Delivery{ID: "selected-delivery", Task: "implement it", Generation: 1,
			QueuedAt: stateGoldenStart, DeliveredAt: stateGoldenStart, ConfirmedAt: stateGoldenStart}
		otherDelivery := delivery
		otherDelivery.ID = "same-state-delivery"
		admit := func(next supervise.Claim) error {
			var err error
			c, err = r.claims.AdmitClaim(ctx, next)
			return err
		}
		check := func(after string, events int, word, inTurn string, shown taskAgent) {
			t.Helper()
			read := r.read
			expectSelectedPresence(t, r.stateRig, &read, events)
			r.follow(t, after)
			r.agree(t, after, shown)
			if state, turn := r.reader[workerField{stateevent.FieldClaim, shown.role}], r.reader[workerField{stateevent.FieldInTurn, shown.role}]; state != word || turn != inTurn {
				t.Fatalf("after %s the reader holds state %s and inTurn %s, want %s and %s", after, state, turn, word, inTurn)
			}
			var wantWakes []int
			if events != 0 {
				wantWakes = []int{1}
			}
			if visible := wakes.take(); !slices.Equal(visible, wantWakes) {
				t.Fatalf("after %s the state wakes saw %v committed rows, want %v", after, visible, wantWakes)
			}
		}
		for _, step := range []struct {
			name   string
			state  supervise.ClaimState
			write  func(supervise.Claim) error
			events int
			word   string
			inTurn string
		}{
			{"AdmitClaim", supervise.StateLaunching, admit, 1, `"starting"`, "false"},
			{"repeated AdmitClaim", supervise.StateLaunching, admit, 0, `"starting"`, "false"},
			{"PutClaim", supervise.StateRegistered, func(c supervise.Claim) error { _, err := r.claims.PutClaim(ctx, c); return err }, 0, `"starting"`, "false"},
			{"PutClaimAndDelivery", supervise.StateWorking, func(c supervise.Claim) error { _, err := r.claims.PutClaimAndDelivery(ctx, c, delivery); return err }, 1, `"running"`, "true"},
			{"repeated PutClaimAndDelivery", supervise.StateWorking, func(c supervise.Claim) error { _, err := r.claims.PutClaimAndDelivery(ctx, c, delivery); return err }, 0, `"running"`, "true"},
			{"RetireDelivery", supervise.StateIdle, func(c supervise.Claim) error { _, err := r.claims.RetireDelivery(ctx, c, delivery.ID); return err }, 1, `"running"`, "false"},
			{"same-state PutClaimAndDelivery", supervise.StateIdle, func(c supervise.Claim) error {
				_, err := r.claims.PutClaimAndDelivery(ctx, c, otherDelivery)
				return err
			}, 0, `"running"`, "false"},
			{"same-state RetireDelivery", supervise.StateIdle, func(c supervise.Claim) error { _, err := r.claims.RetireDelivery(ctx, c, otherDelivery.ID); return err }, 0, `"running"`, "false"},
			{"readmitted claim", supervise.StateLaunching, admit, 1, `"starting"`, "false"},
			{"queued claim", supervise.StateQueued, func(c supervise.Claim) error { _, err := r.claims.PutClaim(ctx, c); return err }, 1, `"queued"`, "false"},
		} {
			c.State = step.state
			if err := step.write(c); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			check(step.name, step.events, step.word, step.inTurn, taskImplementer)
			if _, err := r.claims.PutClaim(ctx, c); err != nil {
				t.Fatalf("%s, written again: %v", step.name, err)
			}
			check(step.name+", written again", 0, step.word, step.inTurn, taskImplementer)
		}
		restarted := taskImplementer
		restarted.name = "implementer-restarted"
		c.Session = restarted.session()
		for range 2 {
			if _, err := r.claims.PutClaim(ctx, c); err != nil {
				t.Fatalf("change only the session: %v", err)
			}
			check("the session-only write", 0, `"queued"`, "false", restarted)
		}
	})
}

func TestControllerClaimWritesDoNotPublishSelectedPresence(t *testing.T) {
	t.Parallel()
	r := newStateGoldenRig(t)
	trace := &claimsTrace{}
	st := tracedStore(t, r.pool.Config().ConnString(), trace)
	r.claims, r.pool, r.runner.pool, r.workflow.pool = st, st.Pool(), st.Pool(), st.Pool()
	r.workflow.selectedClaims = installSelectedClaimPublication(st, r.workflow.dispatchProject, r.workflow.projectID, r.workflow.clockNow, r.workflow)
	read := bootSelectedPresence(t, r)
	wakes := watchSelectedPresenceWakes(t, r.stateRig, r.workflow)
	ctx := t.Context()
	controller := supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, Generation: 1}
	delivery := supervise.Delivery{ID: "controller-delivery", Task: "test it", Generation: 1,
		QueuedAt: stateGoldenStart, DeliveredAt: stateGoldenStart, ConfirmedAt: stateGoldenStart}
	for _, step := range []struct {
		name  string
		state supervise.ClaimState
		write func(supervise.Claim) error
	}{
		{"AdmitClaim", supervise.StateLaunching, func(c supervise.Claim) error { _, err := st.AdmitClaim(ctx, c); return err }},
		{"PutClaim", supervise.StateRegistered, func(c supervise.Claim) error { _, err := st.PutClaim(ctx, c); return err }},
		{"PutClaimAndDelivery", supervise.StateWorking, func(c supervise.Claim) error { _, err := st.PutClaimAndDelivery(ctx, c, delivery); return err }},
		{"RetireDelivery", supervise.StateIdle, func(c supervise.Claim) error { _, err := st.RetireDelivery(ctx, c, delivery.ID); return err }},
		{"PutClaim", supervise.StateQueued, func(c supervise.Claim) error { _, err := st.PutClaim(ctx, c); return err }},
	} {
		controller.State = step.state
		mark := trace.mark()
		if err := step.write(controller); err != nil {
			t.Fatalf("the controller's %s: %v", step.name, err)
		}
		if begun := selectedPresenceTransactions(trace.since(mark)); begun != 1 {
			t.Fatalf("the controller's %s began %d transactions, want one", step.name, begun)
		}
		expectSelectedPresence(t, r.stateRig, &read, 0)
		if visible := wakes.take(); len(visible) != 0 {
			t.Fatalf("the controller's %s woke with %v state rows visible, want no wake", step.name, visible)
		}
	}
	const issue = "LEGION-302"
	mark := trace.mark()
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleTester), Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleTester, Generation: 1, State: supervise.StateRegistered}); err != nil {
		t.Fatal(err)
	}
	if begun := selectedPresenceTransactions(trace.since(mark)); begun != 1 {
		t.Fatalf("the tester's PutClaim began %d transactions, want one with its selected state event", begun)
	}
	expectSelectedPresence(t, r.stateRig, &read, 1, issue+` null -> "unrecorded"`)
	if visible := wakes.take(); !slices.Equal(visible, []int{1}) {
		t.Fatalf("the tester woke with %v state rows visible, want [1]", visible)
	}
}

func selectedPresenceTransactions(statements []tracedStatement) int {
	begun := 0
	for _, statement := range statements {
		if sql := strings.ToLower(statement.SQL); sql == "begin" || strings.HasPrefix(sql, "begin ") {
			begun++
		}
	}
	return begun
}

func TestRefusedClaimDeliveriesDoNotPublishSelectedPresence(t *testing.T) {
	t.Parallel()
	r := newStateGoldenRig(t)
	read := bootSelectedPresence(t, r)
	ctx := t.Context()
	const issue = "LEGION-303"
	c := supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleTester), Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleTester, Generation: 1, State: supervise.StateWorking}
	wakes := watchSelectedPresenceWakes(t, r.stateRig, r.workflow)
	var before int64
	if err := r.pool.QueryRow(ctx, `select last_seq from state_publication where project = 'LEGION'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, refused := range []struct {
		name  string
		write func() error
		want  func(error) bool
	}{
		{"a delivery whose generation does not fit", func() error {
			_, err := r.claims.PutClaimAndDelivery(ctx, c, supervise.Delivery{ID: "refused", Task: "test it", Generation: 1 << 63, QueuedAt: stateGoldenStart})
			return err
		}, func(err error) bool {
			var row *supervise.RowRefusedError
			return errors.As(err, &row) && row.Rule == supervise.RuleBigintFit
		}},
		{"a retirement of a delivery the claim does not hold", func() error {
			_, err := r.claims.RetireDelivery(ctx, c, "not-held")
			return err
		}, func(err error) bool { return errors.Is(err, supervise.ErrNoSuchDelivery) }},
		{"a commit refused after selected publication", func() error {
			return store.Transact(ctx, r.claims.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if _, err := r.claims.PutClaim(ctx, c); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `create temporary table selected_presence_commit_refusal (id int unique deferrable initially deferred) on commit drop;
					insert into selected_presence_commit_refusal values (1), (1)`)
				return err
			})
		}, func(err error) bool {
			var pgErr *pgconn.PgError
			return errors.As(err, &pgErr) && pgErr.Code == "23505"
		}},
	} {
		if err := refused.write(); err == nil || !refused.want(err) {
			t.Fatalf("%s answered %v, want its refusal", refused.name, err)
		}
		expectSelectedPresence(t, r.stateRig, &read, 0)
		if visible := wakes.take(); len(visible) != 0 {
			t.Fatalf("%s woke with %v state rows visible, want no wake", refused.name, visible)
		}
		if stored, found, err := r.claims.ReadClaim(ctx, c.Token); err != nil || found {
			t.Fatalf("after %s the claim is %+v, found %t, error %v; want no claim", refused.name, stored, found, err)
		}
		var baselines int
		if err := r.pool.QueryRow(ctx, `select count(*) from selected_claim_states where project = 'LEGION' and issue = $1`, issue).Scan(&baselines); err != nil || baselines != 0 {
			t.Fatalf("after %s the baseline count is %d, error %v; want zero", refused.name, baselines, err)
		}
		var after int64
		if err := r.pool.QueryRow(ctx, `select last_seq from state_publication where project = 'LEGION'`).Scan(&after); err != nil || after != before {
			t.Fatalf("after %s the state sequence is %d, error %v; want %d", refused.name, after, err, before)
		}
	}
	if _, err := r.claims.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	expectSelectedPresence(t, r.stateRig, &read, 1, issue+` null -> "unrecorded"`)
	if visible := wakes.take(); !slices.Equal(visible, []int{1}) {
		t.Fatalf("the next claim write woke with %v state rows visible, want [1]", visible)
	}
	t.Run("refusals restore the existing launching claim and its full baseline", func(t *testing.T) {
		r := newShownWorkerRig(t, taskImplementer, taskTester)
		r.publish(t)
		r.startFromTheObservedState(t)
		ctx := t.Context()
		c := supervise.Claim{Token: taskTester.token, Project: "legion", Tree: r.issue, Issue: r.issue,
			Role: taskTester.role, Generation: 1, Session: taskTester.session(), State: supervise.StateLaunching}
		var err error
		c, err = r.claims.AdmitClaim(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		read := r.read
		expectSelectedPresence(t, r.stateRig, &read, 1)
		r.follow(t, "the launching claim")
		r.agree(t, "the launching claim", taskTester)
		beforeClaim, found, err := r.claims.ReadClaim(ctx, c.Token)
		if err != nil || !found || beforeClaim.State != supervise.StateLaunching || beforeClaim.Pending != nil {
			t.Fatalf("before the refusals the claim is %+v, found %t, error %v; want launching with no delivery", beforeClaim, found, err)
		}
		const baseline = `select to_jsonb(b)::text from selected_claim_states b where b.project = 'LEGION' and b.issue = $1`
		var beforeBaseline string
		if err := r.pool.QueryRow(ctx, baseline, r.issue).Scan(&beforeBaseline); err != nil {
			t.Fatal(err)
		}
		var before int64
		if err := r.pool.QueryRow(ctx, `select last_seq from state_publication where project = 'LEGION'`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		wakes := watchSelectedPresenceWakes(t, r.stateRig, r.workflow)
		working, idle := c, c
		working.State, idle.State = supervise.StateWorking, supervise.StateIdle
		delivery := supervise.Delivery{ID: "valid-after-refusals", Task: "test it", Generation: 1,
			QueuedAt: stateGoldenStart, DeliveredAt: stateGoldenStart, ConfirmedAt: stateGoldenStart}
		oversized := delivery
		oversized.Generation = 1 << 63
		for _, refused := range []struct {
			name  string
			write func() error
			want  func(error) bool
		}{
			{"a delivery whose generation does not fit", func() error {
				_, err := r.claims.PutClaimAndDelivery(ctx, working, oversized)
				return err
			}, func(err error) bool {
				var row *supervise.RowRefusedError
				return errors.As(err, &row) && row.Rule == supervise.RuleBigintFit
			}},
			{"a retirement of a delivery the claim does not hold", func() error {
				_, err := r.claims.RetireDelivery(ctx, idle, "not-held")
				return err
			}, func(err error) bool { return errors.Is(err, supervise.ErrNoSuchDelivery) }},
			{"a commit refused after selected publication", func() error {
				return store.Transact(ctx, r.claims.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					if _, err := r.claims.PutClaimAndDelivery(ctx, working, delivery); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `create temporary table selected_presence_existing_commit_refusal (id int unique deferrable initially deferred) on commit drop;
						insert into selected_presence_existing_commit_refusal values (1), (1)`)
					return err
				})
			}, func(err error) bool {
				var pgErr *pgconn.PgError
				return errors.As(err, &pgErr) && pgErr.Code == "23505"
			}},
		} {
			if err := refused.write(); err == nil || !refused.want(err) {
				t.Fatalf("%s answered %v, want its refusal", refused.name, err)
			}
			expectSelectedPresence(t, r.stateRig, &read, 0)
			if visible := wakes.take(); len(visible) != 0 {
				t.Fatalf("%s woke with %v state rows visible, want no wake", refused.name, visible)
			}
			if stored, found, err := r.claims.ReadClaim(ctx, c.Token); err != nil || !found || !reflect.DeepEqual(stored, beforeClaim) {
				t.Fatalf("after %s the claim is %+v, found %t, error %v; want the unchanged launching claim %+v", refused.name, stored, found, err, beforeClaim)
			}
			var afterBaseline string
			if err := r.pool.QueryRow(ctx, baseline, r.issue).Scan(&afterBaseline); err != nil || afterBaseline != beforeBaseline {
				t.Fatalf("after %s the selected baseline is %s, error %v; want %s", refused.name, afterBaseline, err, beforeBaseline)
			}
			var after int64
			if err := r.pool.QueryRow(ctx, `select last_seq from state_publication where project = 'LEGION'`).Scan(&after); err != nil || after != before {
				t.Fatalf("after %s the state sequence is %d, error %v; want %d", refused.name, after, err, before)
			}
			r.follow(t, refused.name)
			r.agree(t, refused.name, taskTester)
		}
		for i := range 2 {
			if _, err := r.claims.PutClaimAndDelivery(ctx, working, delivery); err != nil {
				t.Fatal(err)
			}
			events := 1 - i
			expectSelectedPresence(t, r.stateRig, &read, events)
			visible := wakes.take()
			if i == 0 && !slices.Equal(visible, []int{1}) || i == 1 && len(visible) != 0 {
				t.Fatalf("the valid delivery write %d woke with %v state rows visible, want %d wake", i+1, visible, events)
			}
			r.follow(t, "the valid delivery after refusals")
			r.agree(t, "the valid delivery after refusals", taskTester)
			if state, turn := r.reader[workerField{stateevent.FieldClaim, taskTester.role}], r.reader[workerField{stateevent.FieldInTurn, taskTester.role}]; state != `"running"` || turn != "true" {
				t.Fatalf("the valid delivery reader holds state %s and inTurn %s, want running and true", state, turn)
			}
			if stored, found, err := r.claims.ReadClaim(ctx, c.Token); err != nil || !found || stored.State != supervise.StateWorking || stored.Pending == nil || stored.Pending.ID != delivery.ID {
				t.Fatalf("after the valid delivery the claim is %+v, found %t, error %v; want working with delivery %s", stored, found, err, delivery.ID)
			}
		}
	})
}

func TestStandaloneClaimWritesDoNotPublishStateEvents(t *testing.T) {
	t.Parallel()
	for _, holders := range []bool{false, true} {
		t.Run(fmt.Sprintf("role holders published: %t", holders), func(t *testing.T) {
			r := newStateRig(t)
			st := r.serveState(t, source{runtime: "tmux", admissionCap: 1, standalone: true})
			if holders {
				st.PublishRoleHolders(nil)
			}
			ctx := t.Context()
			publication := installSelectedClaimPublication(st, r.runner.dispatchProject, r.runner.project, r.runner.now, nil)
			workflow := &workflowRuntime{records: projectRecords{Store: r.records, project: r.runner.dispatchProject}, dispatchProject: r.runner.dispatchProject}
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				schema, err := st.SchemaVersionTx(ctx, tx)
				if err != nil {
					return err
				}
				return workflow.queueStateBoot(ctx, tx, stateTestRun, api.Settings{}, int64(schema), nil)
			}); err != nil {
				t.Fatalf("enable the state publication as a boot with a workflow does: %v", err)
			}
			read := 0
			expectSelectedPresence(t, r, &read, 1)
			const published, issue = "LEGION-303", "LEGION-304"
			if _, err := st.PutClaim(ctx, supervise.Claim{Token: mustClaimToken(t, published, claim.RoleTester), Project: "legion", Tree: published, Issue: published,
				Role: claim.RoleTester, Generation: 1, State: supervise.StateRegistered}); err != nil {
				t.Fatal(err)
			}
			expectSelectedPresence(t, r, &read, 1, published+` null -> "unrecorded"`)
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return publication.records.DisableSelectedClaims(ctx, tx)
			}); err != nil {
				t.Fatalf("disable the standalone state publication: %v", err)
			}
			if _, err := st.OpenTreeLifecycle(ctx, "legion", issue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			c := supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleTester), Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RoleTester, Generation: 1}
			delivery := supervise.Delivery{ID: "standalone-delivery", Task: "test it", Generation: 1,
				QueuedAt: stateGoldenStart, DeliveredAt: stateGoldenStart, ConfirmedAt: stateGoldenStart}
			for _, step := range []struct {
				name  string
				state supervise.ClaimState
				write func(supervise.Claim) error
			}{
				{"AdmitClaim", supervise.StateLaunching, func(c supervise.Claim) error { _, err := st.AdmitClaim(ctx, c); return err }},
				{"PutClaim", supervise.StateRegistered, func(c supervise.Claim) error { _, err := st.PutClaim(ctx, c); return err }},
				{"PutClaimAndDelivery", supervise.StateWorking, func(c supervise.Claim) error { _, err := st.PutClaimAndDelivery(ctx, c, delivery); return err }},
				{"RetireDelivery", supervise.StateIdle, func(c supervise.Claim) error { _, err := st.RetireDelivery(ctx, c, delivery.ID); return err }},
			} {
				c.State = step.state
				if err := step.write(c); err != nil {
					t.Fatalf("standalone %s: %v", step.name, err)
				}
				expectSelectedPresence(t, r, &read, 0)
			}
			var state api.State
			if err := json.Unmarshal(r.getState(t), &state); err != nil {
				t.Fatal(err)
			}
			if got := state.Issues[issue].Phase; got != "unrecorded" {
				t.Fatalf("the standalone state shows phase %q, want unrecorded without publishing it", got)
			}
		})
	}
}

func TestConcurrentSelectedClaimWritesUseOneTransactionEach(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer, taskTester)
	r.issue = "LEGION-305"
	implementer, tester := taskImplementer, taskTester
	implementer.token = mustClaimToken(t, r.issue, claim.RoleImplementer)
	tester.token = mustClaimToken(t, r.issue, claim.RoleTester)
	trace := &claimsTrace{}
	st := tracedStore(t, r.pool.Config().ConnString(), trace)
	r.runWorkflow(st)
	r.publish(t)
	r.startFromTheObservedState(t)
	mark := trace.mark()
	r.secondWhileFirstIsUncommitted(t, r.put(implementer, supervise.StateWorking), r.put(tester, supervise.StateReady))
	if begun := selectedPresenceTransactions(trace.since(mark)); begun != 2 {
		t.Fatalf("the two overlapping claim writes began %d transactions, want one per claim including selected publication", begun)
	}
	if rows := r.stateRows(t); len(rows) != 2 {
		t.Fatalf("the two overlapping claim writes queued %d state events, want one per committed write", len(rows))
	}
	read := r.read
	r.follow(t, "the overlapping claim writes")
	r.agree(t, "the overlapping claim writes", implementer, tester)
	published := statesPublished(t, r.publisher, read)
	if len(published) != 2 {
		t.Fatalf("the two overlapping claim writes published %d messages, want two commits", len(published))
	}
	var phases []string
	for _, message := range published {
		if len(message.events) != 1 || message.events[0].Issue != r.issue {
			t.Fatalf("the committed claim write published %+v, want one event of %s", message.events, r.issue)
		}
		for _, change := range message.events[0].Changes {
			if change.Field == stateevent.FieldPhase {
				phases = append(phases, fmt.Sprintf("%s -> %s", change.Old, change.New))
			}
		}
	}
	if !slices.Equal(phases, []string{`null -> "unrecorded"`}) {
		t.Fatalf("the two first claims published phase changes %q, want one synthetic presence", phases)
	}
}
