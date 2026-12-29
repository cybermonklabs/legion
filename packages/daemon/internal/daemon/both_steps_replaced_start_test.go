package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *owingStart) owedApprovals() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select step || ' ' || approved_version || '/' || latest_version
		|| case when held_by_delivery is null then '' else ' held' end from readmitted_approvals where issue = $1 order by step`, r.key)
	if err != nil {
		r.t.Fatalf("read the approvals owed: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the approvals owed: %v", err)
	}
	return owed
}

func (r *owingStart) wantOwed(when string, want ...string) {
	r.t.Helper()
	if owed := r.owedApprovals(); !slices.Equal(owed, want) {
		r.t.Fatalf("the approvals owed %s are %q, want %q", when, owed, want)
	}
}

func (r *owingStart) hears(ev supervise.Event) {
	r.t.Helper()
	if err := r.machine().Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T for the architect: %v", ev, err)
	}
	r.waitMachine()
}

func (r *owingStart) turnOfTheStartBegins() string {
	r.t.Helper()
	r.admitPass()
	r.finishes(r.runs(r.startRow()))
	r.bringUp()
	task := r.machine().Claim().Pending
	if task == nil {
		r.t.Fatal("the ready architect holds no task, want its start's")
	}
	r.wantOwed("while the start is held", "criteria 7/8 held", "spec 7/8")
	r.hears(supervise.StreamTurnStart{Claim: r.token, DeliveryID: task.ID})
	r.wantOwed("once the start's turn began", "spec 7/8")
	return task.ID
}

func (r *owingStart) turnOfTheStartEndsInAProviderError(start string) {
	r.t.Helper()
	r.hears(supervise.StreamTurnEnd{Claim: r.token})
	r.hears(supervise.StreamPromptResult{Claim: r.token, DeliveryID: start, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
	owed := r.machine().Claim().Pending
	if owed == nil || owed.ID != start || !owed.ConfirmedAt.IsZero() || owed.ProviderErrorRetries != 1 {
		r.t.Fatalf("the architect holds %+v after the provider error, want its start's task taken back", owed)
	}
}

func (r *owingStart) sendsTheCatchUps() {
	r.t.Helper()
	for range 4 {
		rows := catchUpRows(r.t, r.pool, r.key)
		if len(rows) == 0 {
			return
		}
		r.finishes(r.runs(rows[0]))
	}
	r.t.Fatalf("the catch-ups of %s do not end, after %q", r.key, r.sentCatchUps())
}

func (r *owingStart) sentCatchUps() []string {
	var sent []string
	for _, payload := range r.runner.notices.(*outboxPublisher).payloads() {
		if notice, ok := payload.(record.Notice); ok && notice.CatchUp != nil {
			sent = append(sent, notice.CatchUp.Decided)
		}
	}
	return sent
}

func aReplacedStartLosesNoApproval(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace func(r *owingStart)
	}{
		{"by the root's next start", func(r *owingStart) {
			root := r.issue()
			r.write("start the architect again", func(ctx context.Context, tx pgx.Tx) error { return r.engine.StartArchitect(ctx, tx, root) })
			r.finishes(r.runs(r.startRow()))
		}},
		{"by the task of an owner's step", func(r *owingStart) {
			root := r.issue()
			root.Phase, root.Status = phase.Accepting, "needs_review"
			r.put(root)
			seedAcceptanceRun(r.t, r.pool, r.key, "default", 1, r.token, record.RunOpen, time.Now())
			enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, r.key, record.SuperviseRequest{Op: "start", Tree: r.key, Role: claim.RoleArchitect,
				Generation: root.GenerationOf("start", claim.RoleArchitect), Phase: phase.Accepting, Task: "Accept the widget.",
				OwnerStep: &record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}}, time.Now()))
			r.finishes(r.runs(r.startRow()))
		}},
		{"by the operator's task", func(r *owingStart) {
			r.hears(supervise.RequestDeliver{Claim: r.token, Task: "Read the log of the last run."})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			start := r.turnOfTheStartBegins()
			r.turnOfTheStartEndsInAProviderError(start)
			r.wantOwed("after the provider error", "criteria 7/8 held", "spec 7/8")
			before := len(r.prompts())
			r.sendsTheCatchUps()
			r.wantOwed("once the other step's catch-up was told", "criteria 7/8 held")
			tc.replace(r)
			if task := r.machine().Claim().Pending; task == nil || task.ID == start {
				t.Fatalf("the architect holds %+v, want the newer task in the place of its start's %s", task, start)
			}
			r.takeTheTask()
			r.sendsTheCatchUps()
			heard := r.sentCatchUps()
			for _, prompt := range r.prompts()[before:] {
				heard = append(heard, prompt.Message)
			}
			for _, words := range []string{toldCriteria, toldSpec} {
				if times := strings.Count(strings.Join(heard, "\n"), words); times != 1 {
					t.Errorf("the architect was told %q %d times after its start was replaced, want once, in %q", words, times, heard)
				}
			}
			r.wantOwed("once every message was sent")
		})
	}
}

func aTakenBackStartRestoresNoOldApproval(t *testing.T) {
	newer := criteriaApproval
	newer.Approved, newer.Latest = 8, 9
	gate := func(change func(gate *record.DesignGate)) func(*owingStart) {
		return func(r *owingStart) {
			criteria := approvedOlder(r.key, criteriaApproval)
			change(&criteria)
			r.write("change the gate of the criteria", func(ctx context.Context, tx pgx.Tx) error { return r.records.PutGate(ctx, tx, criteria) })
		}
	}
	for _, tc := range []struct {
		name   string
		during func(r *owingStart)
		want   []string
	}{
		{"nothing", func(*owingStart) {}, []string{"criteria 7/8 held", "spec 7/8"}},
		{"a person approved the latest version", gate(func(gate *record.DesignGate) { gate.ApprovedVersion = new(8) }), []string{"spec 7/8"}},
		{"the step was registered on another document", gate(func(gate *record.DesignGate) {
			gate.ArtifactID, gate.LatestVersion, gate.ApprovedVersion, gate.ApprovedMark = "artifact-other", 1, nil, record.EventMark{}
		}), []string{"spec 7/8"}},
		{"the step was registered on the approved version", gate(func(gate *record.DesignGate) { gate.LatestVersion = 7 }), []string{"spec 7/8"}},
		{"a later admission decided on the step", func(r *owingStart) {
			r.write("decide on the criteria in the next run", func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `update issues set generation = generation + 1, tree_generation = tree_generation + 1 where key = $1`, r.key); err != nil {
					return err
				}
				root, err := r.records.Issue(ctx, tx, r.key)
				if err != nil {
					return err
				}
				return record.MarkApprovalDecided(ctx, tx, r.records, *root, record.DesignStepCriteria)
			})
		}, []string{"spec 7/8"}},
		{"a newer approval was kept", func(r *owingStart) {
			r.write("keep the newer approval", func(ctx context.Context, tx pgx.Tx) error {
				return r.records.KeepReadmittedApproval(ctx, tx, r.key, newer)
			})
		}, []string{"criteria 8/9", "spec 7/8"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			start := r.turnOfTheStartBegins()
			tc.during(r)
			r.turnOfTheStartEndsInAProviderError(start)
			r.wantOwed("after the provider error", tc.want...)
		})
	}
}

func eachWriteThatTakesATaskBackRestoresItsApproval(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, claims supervise.Store, c supervise.Claim, d supervise.Delivery) error
	}{
		{"the task alone", func(ctx context.Context, claims supervise.Store, c supervise.Claim, d supervise.Delivery) error {
			return claims.PutDelivery(ctx, c.Token, d)
		}},
		{"the task with its claim", func(ctx context.Context, claims supervise.Store, c supervise.Claim, d supervise.Delivery) error {
			_, err := claims.PutClaimAndDelivery(ctx, supervise.StoredClaim(c), d)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			r.turnOfTheStartBegins()
			held := r.machine().Claim()
			task := *held.Pending
			task.ConfirmedAt = time.Time{}
			if err := tc.write(r.ctx, r.sup.deps.Store, held, task); err != nil {
				t.Fatalf("write the start's task back unconfirmed: %v", err)
			}
			r.wantOwed("once the task was taken back", "criteria 7/8 held", "spec 7/8")
		})
	}
}
