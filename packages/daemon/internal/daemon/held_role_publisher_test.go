package daemon

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestTheOutboxPublishesNothingToTheRoleOfAClaimThatDoesNotHoldItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true}, []supervise.Claim{
		{Token: mustClaimToken(t, "LEGION-941", claim.RoleImplementer), Tree: "LEGION-941", Issue: "LEGION-941", Role: claim.RoleImplementer, Session: "ses_941", State: supervise.StateReady},
		{Token: mustClaimToken(t, "LEGION-942", claim.RoleImplementer), Tree: "LEGION-942", Issue: "LEGION-942", Role: claim.RoleImplementer, Session: "ses_942", State: supervise.StateReady},
		{Token: mustClaimToken(t, "LEGION-944", claim.RoleTester), Tree: "LEGION-944", Issue: "LEGION-944", Role: claim.RoleTester, Session: "ses_944", State: supervise.StateQueued},
	}, "ses_942", "ses_944")
	held, unheld, retired := mustClaimToken(t, "LEGION-941", claim.RoleImplementer), mustClaimToken(t, "LEGION-942", claim.RoleImplementer), mustClaimToken(t, "LEGION-944", claim.RoleTester)

	const noClaim = "a-topic-of-no-claim"
	for _, role := range []string{string(unheld), string(held), string(retired), noClaim} {
		row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-941", record.RoleMessage{Role: role, Body: "CI settled at head"}, time.Now()))
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("execute the role message to %s: %v", role, err)
		}
	}
	want := []string{notify.RoleTopicPrefix + string(held), notify.RoleTopicPrefix + noClaim}
	if got := publisher.topics(); !slices.Equal(got, want) {
		t.Fatalf("published to %v, want %v: %s and the retired %s record sessions another claim holds, so nothing goes to their roles", got, want, unheld, retired)
	}
}

func TestTheOutboxKeepsNothingForTheRoleOfAClaimThatDoesNotHoldItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true}, []supervise.Claim{
		{Token: mustClaimToken(t, "LEGION-941", claim.RoleTester), Tree: "LEGION-941", Issue: "LEGION-941", Role: claim.RoleTester, Session: "ses_941", State: supervise.StateReady},
		{Token: mustClaimToken(t, "LEGION-942", claim.RoleTester), Tree: "LEGION-942", Issue: "LEGION-942", Role: claim.RoleTester, Session: "ses_942", State: supervise.StateReady},
	}, "ses_942")
	held, unheld := mustClaimToken(t, "LEGION-941", claim.RoleTester), mustClaimToken(t, "LEGION-942", claim.RoleTester)

	hook := record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleTester, From: phase.Testing, To: phase.Implementing,
		Count: 1, Counts: map[string]int{"testing-implementing": 1}, Prompt: "Read the tester's thread before you write anything."}
	for _, issue := range []string{"LEGION-942", "LEGION-941"} {
		row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, issue, hook, time.Now()))
		row.CreatedAt = time.Now()
		err := runner.execute(ctx, row)
		if issue == "LEGION-942" {
			if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, notify.ErrNoHolder) {
				t.Fatalf("execute %s's hook prompt row = %v, want a wait on the gate's no-holder answer", issue, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("execute %s's hook prompt row: %v", issue, err)
		}
	}
	publisher.mu.Lock()
	published := slices.Clone(publisher.publish)
	publisher.mu.Unlock()
	want := notify.RoleTopicPrefix + string(held)
	if len(published) != 1 {
		t.Fatalf("published %d messages, want 1, to %s: %s records a session another claim holds, so nothing goes to its role, kept or not: %+v",
			len(published), want, unheld, published)
	}
	for _, p := range published {
		if p.topic != want || !p.keep {
			t.Fatalf("published to %s (keep %v), want %s with keep: %s records a session another claim holds", p.topic, p.keep, want, unheld)
		}
	}
}

func TestAFreshSessionWaitsUntilTheListenerNoLongerNamesTheSharedSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	contained := mustClaimToken(t, "LEGION-942", claim.RoleImplementer)
	const shared = "ses_942"
	listener := &fakeRoleListener{holders: map[string]string{string(contained): shared}}
	var logs syncBuffer
	sup, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, roleHolder: listener.RoleHolder, log: slog.New(slog.NewJSONHandler(&logs, nil))},
		[]supervise.Claim{{Token: contained, Tree: "LEGION-942", Issue: "LEGION-942", Role: claim.RoleImplementer, Session: shared, State: supervise.StateQueued}},
		shared)
	m, ok := sup.Machine(contained)
	if !ok {
		t.Fatalf("no machine for %s", contained)
	}
	rows := map[int64]record.OutboxRow{}
	message := func(id int64) {
		t.Helper()
		row, queued := rows[id]
		if !queued {
			row = leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-942", record.RoleMessage{Role: string(contained), Body: "CI settled at head"}, time.Now()))
			rows[id] = row
		}
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("execute role message %d: %v", id, err)
		}
		runner.settle(ctx, row, nil)
	}

	fresh := m.Handle(ctx, supervise.RequestFreshSession{Claim: contained, By: supervise.AskedByOperator})
	for _, id := range []int64{90, 91, 90, 91} {
		message(id)
	}
	if got := publisher.topics(); fresh == nil || len(got) != 0 {
		t.Fatalf("while the listener names %s as the holder of %s's role, the fresh session = %v and the outbox published to %v: a fresh session admitted then sends the role's messages to the process under %s, which another claim holds",
			shared, contained, fresh, got, shared)
	}
	if !strings.Contains(fresh.Error(), "legion claims stop") {
		t.Fatalf("the refused fresh session = %v, want it to name the stop that ends the process under %s", fresh, shared)
	}
	const warned = "outbox: not publishing to a claim that records a session it does not hold"
	if n := strings.Count(logs.String(), warned); n != 1 {
		t.Fatalf("the gate wrote its Warn %d times while two rows of %s took turns, want once", n, contained)
	}

	listener.free(string(contained))
	if err := m.Handle(ctx, supervise.RequestFreshSession{Claim: contained, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("the fresh session once the listener names no holder of the role = %v, want it admitted", err)
	}
	message(92)
	if got, want := publisher.topics(), []string{notify.RoleTopicPrefix + string(contained)}; !slices.Equal(got, want) {
		t.Fatalf("published to %v once the fresh session went on, want %v", got, want)
	}
	if _, still := runner.unheldWarned.Load(contained); still {
		t.Fatalf("the gate still records a Warn for %s after its hold passed", contained)
	}
}

func TestTheControllerRoleTopicIsHeldOnlyToTheDaemonsOwnController(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := claim.ControllerToken("legion")
	message := func(t *testing.T, runner *outbox) record.OutboxRow {
		return leasedOutboxRow(t, runner.pool, runner.records,
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			mustOutboxRow(t, "LEGION-941", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "escalated"}, time.Now()))
=======
			mustOutboxRow(t, "LEGION-941", record.RoleMessage{Role: string(controller), Body: "Please review the admission queue."}, time.Now()))
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	}
	t.Run("controller: operator, a retired launched claim not holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{controllerSession: "ses_operator"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateQueued},
		}, "ses_controller")
		if err := runner.execute(ctx, message(t, runner)); err != nil {
			t.Fatalf("execute the addressed message under controller: operator: %v", err)
		}
		if got, want := publisher.topics(), []string{controllerRoleTopic}; !slices.Equal(got, want) {
			t.Fatalf("published to %v, want %v: the operator's controller holds the role", got, want)
		}
	})
	t.Run("controller: daemon, its claim not holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, controllerSession: "ses_controller"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateReady},
		}, "ses_controller")
		if err := runner.execute(ctx, message(t, runner)); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("execute the addressed message while the controller claim waits for its own session = %v, want it waiting: a message sent to the controller is never dropped", err)
		}
		if got := publisher.topics(); len(got) != 0 {
			t.Fatalf("published to %v while the daemon's controller claim records a session it does not hold", got)
		}
	})
	t.Run("controller: daemon, its claim holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, controllerSession: "ses_controller"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateReady},
		})
		if err := runner.execute(ctx, message(t, runner)); err != nil {
			t.Fatalf("execute the addressed message while the controller claim holds its own session: %v", err)
		}
		if got, want := publisher.topics(), []string{controllerRoleTopic}; !slices.Equal(got, want) {
			t.Fatalf("published to %v, want %v: the controller claim holds its own session", got, want)
		}
	})
}

type fakeRoleListener struct {
	mu      sync.Mutex
	holders map[string]string
}

func (l *fakeRoleListener) RoleHolder(_ context.Context, role string) (notify.Holder, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if session, ok := l.holders[role]; ok {
		return notify.Holder{Session: session, State: notify.StateLive, Side: notify.Listener}, nil
	}
	return notify.Holder{}, nil
}

func (l *fakeRoleListener) WaitsForAnswer() bool { return false }

func (l *fakeRoleListener) holds(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holders == nil {
		l.holders = map[string]string{}
	}
	l.holders[role] = session
}

func (l *fakeRoleListener) free(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.holders, role)
}

type heldTopicsOptions struct {
	launched          bool
	roleHolder        func(ctx context.Context, role string) (notify.Holder, error)
	log               *slog.Logger
	controllerSession string
}

func heldTopicsRig(t *testing.T, opts heldTopicsOptions, claims []supervise.Claim, taken ...string) (*supervisor, *outboxPublisher, *outbox) {
	t.Helper()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.RoleHolder = opts.roleHolder
	claimStore := sup.deps.Store.(*outboxClaimStore)
	holder := mustClaimToken(t, "LEGION-943", claim.RoleImplementer)
	for _, s := range taken {
		if _, err := claimStore.HoldSessions(ctx, "legion", holder, supervise.RecordedHolds(s, "")); err != nil {
			t.Fatalf("hold %s for %s, the claim that recorded it first: %v", s, holder, err)
		}
	}
	for _, c := range claims {
		c.Project, c.Generation, c.SessionFile = "legion", 1, "/sessions/"+c.Session+".jsonl"
		if _, _, err := createPinnedForTest(t, sup, ctx, c); err != nil {
			t.Fatalf("create %s: %v", c.Token, err)
		}
	}
	publisher := &outboxPublisher{}
	pool, records := isolatedOutboxPool(t), record.Store(record.NewStore())
	if opts.controllerSession != "" {
		registerProjectControllerAs(t, pool.Config().ConnString(), "LEGION", opts.controllerSession)
		publisher.holds(legionController, opts.controllerSession)
	}
	runner := newOutbox(pool, records, &outboxDispatch{}, publisher, sup, outboxTreeStore(t, pool), nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil, "legion", "LEGION", t.TempDir(), "", nil, ownActs{}, opts.launched, cmp.Or(opts.log, quietLogger()))
	return sup, publisher, runner
}
