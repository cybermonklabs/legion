package daemon

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type bootIntakeRig struct {
	*busRig
	held *heldDaemon
}

func newBootIntakeRig(t *testing.T) *bootIntakeRig {
	t.Helper()
	return &bootIntakeRig{busRig: newBusRig(t)}
}

func (r *bootIntakeRig) stopForRestart() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.rt, r.built = fake.NewRuntime(), &built{}
	r.rt.InPod = true
}

func (r *bootIntakeRig) bootHeld(tune ...func(*overrides)) {
	r.t.Helper()
	o := r.bootOverrides()
	for _, change := range tune {
		change(&o)
	}
	r.held = startDaemonHeldAtSettle(r.t, r.cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.d = r.held.d
}

func (r *bootIntakeRig) acknowledgedDuringSettle(consumer string, seq uint64, what string) {
	r.t.Helper()
	name := "legion-go-" + r.cfg.Project + "-" + consumer
	stream, err := r.js.Stream(r.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.Eventually(r.t, what+" while the settle is held", func() bool {
		durable, err := stream.Consumer(r.t.Context(), name)
		return err == nil && durable.CachedInfo().AckFloor.Stream >= seq
	})
	r.held.requireHeld(r.t, what)
}
func TestAnEventTheStoppedDaemonAppliedIsAppliedOnceWhileTheSettleIsHeld(t *testing.T) {
	t.Parallel()
	r := newBootIntakeRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Implementing))
	token, err := claim.NewToken(r.project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(t.Context(), supervise.Claim{Token: token, Project: r.project, Tree: key, Issue: key,
		Role: claim.RoleImplementer, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	event := r.issueUpdated(key, "in_progress", 2).with(map[string]any{"title": "a title a person changed", "changed": []string{"title"}})
	r.store(event)
	var applies atomic.Int64
	count := func(o *overrides) {
		o.dropConsumedEvent = func(fact intake.Fact) bool {
			if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == key && issue.Seq == event.Seq {
				applies.Add(1)
			}
			return false
		}
	}
	r.boot(count)
	r.applied(event)
	if got := applies.Load(); got != 1 {
		t.Fatalf("the first daemon applied dispatch-%d %d times, want once", event.ID, got)
	}

	r.stopForRestart()
	if _, err := r.st.Pool().Exec(t.Context(), `insert into claim_launches (claim, generation) values ($1, 1)
		on conflict (claim, generation) do nothing`, string(token)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(t.Context(), `delete from processed_events where source = $1 and event_id = $2`,
		terminalSource, launchEventID(token, 1)); err != nil {
		t.Fatal(err)
	}
	r.bootHeld(count)
	seq := r.publish(event)
	r.acknowledgedDuringSettle("dispatch", seq, "the second delivery of an event the stopped daemon applied acknowledged")
	var marks int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`,
		intake.DispatchEventID(event.ID)).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if got := applies.Load(); got != 1 || marks != 1 {
		t.Fatalf("dispatch-%d applied %d times with %d processed marks once its second delivery was acknowledged, want one apply and one mark",
			event.ID, got, marks)
	}
	r.held.letGo(t)
	if got := applies.Load(); got != 1 {
		t.Fatalf("dispatch-%d applied %d times once the settle ended, want once", event.ID, got)
	}
}
