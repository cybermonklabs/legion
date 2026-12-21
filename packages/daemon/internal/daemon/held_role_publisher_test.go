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

// A role message cannot use the session another claim holds. The running claim that
// cannot hold its session waits; the retired claim's issue gets its fallback. A
// correctly held claim takes its own message, and the publisher's gate does not
// block a plain publish to a topic of no supervised claim.
func TestTheOutboxPublishesNothingToTheRoleOfAClaimThatDoesNotHoldItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true}, []supervise.Claim{
		{Token: mustClaimToken(t, "LEGION-941", claim.RoleImplementer), Tree: "LEGION-941", Issue: "LEGION-941", Role: claim.RoleImplementer, Session: "ses_941", State: supervise.StateReady},
		{Token: mustClaimToken(t, "LEGION-942", claim.RoleImplementer), Tree: "LEGION-942", Issue: "LEGION-942", Role: claim.RoleImplementer, Session: "ses_942", State: supervise.StateReady},
		{Token: mustClaimToken(t, "LEGION-944", claim.RoleTester), Tree: "LEGION-944", Issue: "LEGION-944", Role: claim.RoleTester, Session: "ses_944", State: supervise.StateRetired},
	}, "ses_942", "ses_944")
	held, unheld, retired := mustClaimToken(t, "LEGION-941", claim.RoleImplementer), mustClaimToken(t, "LEGION-942", claim.RoleImplementer), mustClaimToken(t, "LEGION-944", claim.RoleTester)

	outputs := captureNoticeOutputs(t, runner)
	for _, tc := range []struct {
		issue string
		token claim.Token
		waits bool
	}{
		{issue: "LEGION-942", token: unheld, waits: true},
		{issue: "LEGION-941", token: held, waits: true},
		{issue: "LEGION-944", token: retired},
	} {
		putOutboxIssue(t, runner.pool, runner.records, rolePublisherIssue(tc.issue))
		row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, tc.issue,
			record.RoleMessage{Role: string(tc.token), Body: "CI settled at head"}, time.Now()))
		err := runner.execute(ctx, row)
		if tc.waits && !errors.Is(err, wait.ErrWaiting) || !tc.waits && err != nil {
			t.Fatalf("execute role message for %s with wait=%t: %v", tc.token, tc.waits, err)
		}
		switch tc.token {
		case held:
			published := publisher.delivered()
			if len(published) != 1 {
				t.Fatalf("the held session got %+v; want one stored role message", published)
			}
			takePublishedNotice(t, runner, published[0], runner.now())
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("settle the held role's take: %v", err)
			}
		case unheld:
			continue
		}
		if err := runner.finish(ctx, row); err != nil {
			t.Fatalf("finish the row of %s: %v", tc.token, err)
		}
	}
	want := []string{notify.RoleTopicPrefix + string(held)}
	if got := publisher.topics(); !slices.Equal(got, want) {
		t.Fatalf("the notice engine published to %v, want only %v", got, want)
	}
	outputs.requireCount(t, "LEGION-944", 1)
	if posts := outputs.board.postsOn("LEGION-942"); len(posts) != 0 {
		t.Fatalf("the open retry fell back to its issue: %q", posts)
	}
	const noClaim = "a-topic-of-no-claim"
	if err := runner.publish(ctx, notify.RoleTopicPrefix+noClaim, "Unsupervised test topic", nil, "unowned-topic"); err != nil {
		t.Fatalf("publish to an unsupervised topic: %v", err)
	}
	want = append(want, notify.RoleTopicPrefix+noClaim)
	if got := publisher.topics(); !slices.Equal(got, want) {
		t.Fatalf("published to %v, want %v: %s and the retired %s record sessions another claim holds, so nothing goes to their roles", got, want, unheld, retired)
	}
}

func rolePublisherIssue(issue string) record.Issue {
	return record.Issue{Key: issue, Tree: issue, Project: "LEGION", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Title: "Held role publication", Rank: "U", Generation: 1, Phase: phase.Testing, Status: "testing"}
}

// A hook prompt uses the same session gate for a kept publish. It must not be
// stored for the claim that does not hold its session, even for a future turn.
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
		putOutboxIssue(t, runner.pool, runner.records, rolePublisherIssue(issue))
		row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, issue, hook, time.Now()))
		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("execute %s's hook prompt row = %v, want a wait until the role can take it", issue, err)
		}
		if _, found := outboxRowOf(t, runner.pool, row.ID); !found {
			t.Fatalf("hook prompt row %d for %s was removed before a take", row.ID, issue)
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

// A claim's forget of a session another claim holds opens the claim's role topic, since a claim
// recording no session holds what it records, and the Envoy listener still names that session as
// the role's holder while the other claim's process lives under it (as after a rollback). So the
// forget waits until the listener no longer does (supervise's mayForget, review round 16 of
// #4220): while it names the session the forget is refused and the claim's role messages are not
// published, and the gate writes its Warn once while two rows of the claim take turns; once the
// role has no holder the forget goes on, the message is published to the claim's own role, and
// the gate's Warn record of the claim is gone.
//
// The controls (the pull request records the runs): today's forget, mayForget admitting every
// clear, is admitted while the listener names ses_942 and the role message is published to the
// role whose holder is ses_942, the process of the claim that holds that session; the gate keyed
// by row writes its Warn twice.
func TestAForgetWaitsUntilTheListenerNoLongerNamesTheSharedSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	contained := mustClaimToken(t, "LEGION-942", claim.RoleImplementer)
	const shared = "ses_942"
	listener := &fakeRoleListener{holders: map[string]string{string(contained): shared}}
	var logs syncBuffer
	sup, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, roleHolder: listener.RoleHolder, log: slog.New(slog.NewJSONHandler(&logs, nil))},
		[]supervise.Claim{{Token: contained, Tree: "LEGION-942", Issue: "LEGION-942", Role: claim.RoleImplementer, Session: shared, State: supervise.StateSuspended}},
		shared)
	m, ok := sup.Machine(contained)
	if !ok {
		t.Fatalf("no machine for %s", contained)
	}
	message := func(id int64) {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-942", record.RoleMessage{Role: string(contained), Body: "CI settled at head"}, time.Now())
		row.ID = id
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("execute role message %d: %v", id, err)
		}
	}

	forgot := m.Handle(ctx, supervise.RequestForgetSession{Claim: contained, Session: shared, By: supervise.SuspendedByOperator})
	for _, id := range []int64{90, 91, 90, 91} {
		message(id)
	}
	if got := publisher.topics(); forgot == nil || len(got) != 0 {
		t.Fatalf("while the listener names %s as the holder of %s's role, the forget = %v and the outbox published to %v: a forget admitted then sends the role's messages to the process under %s, which another claim holds",
			shared, contained, forgot, got, shared)
	}
	if !strings.Contains(forgot.Error(), "legion claims suspend") {
		t.Fatalf("the refused forget = %v, want it to name the suspend that stops the process under %s", forgot, shared)
	}
	const warned = "outbox: not publishing to a claim that records a session it does not hold"
	if n := strings.Count(logs.String(), warned); n != 1 {
		t.Fatalf("the gate wrote its Warn %d times while two rows of %s took turns, want once", n, contained)
	}

	listener.free(string(contained))
	if err := m.Handle(ctx, supervise.RequestForgetSession{Claim: contained, Session: shared, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("the forget once the listener names no holder of the role = %v, want it admitted", err)
	}
	message(92)
	if got, want := publisher.topics(), []string{notify.RoleTopicPrefix + string(contained)}; !slices.Equal(got, want) {
		t.Fatalf("published to %v once the forget went on, want %v", got, want)
	}
	if _, still := runner.unheldWarned.Load(contained); still {
		t.Fatalf("the gate still records a Warn for %s after its hold passed", contained)
	}
}

// R2 (f) of dispatch://INFRA-1585: the controller's role topic follows the deployment's controller
// mode (heldTopic, review round 15 of #4220). Under `controller: operator` the role is the
// operator's own controller's, so a launched controller claim an earlier boot retired
// (stopLaunchedController), whose session another claim holds, holds no controller notice back:
// it is published once the operator's registered session holds the role live. Under `controller:
// daemon` the launched claim is the project's controller, so a notice waits while that claim
// records a session it does not hold, logged as a wait rather than as a failure, and is published
// while it holds its own.
//
// The controls (the pull request records the runs): the code before this change, which publishes
// every one of them to the controller topic, notifications.legion.legion.controller; heldTopic
// holding the controller's role topic under either mode, which holds the notice under `controller:
// operator` too; and controllerNotice answering the gate's refusal as a plain failure, which fails
// the wait assertion.
func TestTheControllerRoleTopicIsHeldOnlyToTheDaemonsOwnController(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	controller := claim.ControllerToken("legion")
	message := func(t *testing.T, runner *outbox) record.OutboxRow {
		t.Helper()
		return leasedOutboxRow(t, runner.pool, runner.records,
			mustOutboxRow(t, "LEGION-941", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	}
	publishAndTake := func(t *testing.T, runner *outbox, publisher *outboxPublisher) {
		t.Helper()
		row := message(t, runner)
		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the controller's notice = %v, want it published and waiting for its take", err)
		}
		if got, want := publisher.topics(), []string{controllerRoleTopic}; !slices.Equal(got, want) {
			t.Fatalf("published to %v, want %v", got, want)
		}
		takePublishedNotice(t, runner, publisher.delivered()[0], runner.now())
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("settle the notice after its take: %v", err)
		}
		if err := runner.finish(ctx, row); err != nil {
			t.Fatalf("finish the notice under its lease: %v", err)
		}
		if rows := outboxRows(t, runner.pool); rows != 0 || len(publisher.topics()) != 1 {
			t.Fatalf("after the take: %d rows and %d publications, want no row and the original publish alone", rows, len(publisher.topics()))
		}
	}
	t.Run("controller: operator, a retired launched claim not holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{controllerSession: "ses_operator"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateRetired},
		}, "ses_controller")
		publishAndTake(t, runner, publisher)
	})
	t.Run("controller: daemon, its claim not holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, controllerSession: "ses_controller"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateReady},
		}, "ses_controller")
		row := message(t, runner)
		err := runner.execute(ctx, row)
		if !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the controller notice = %v, want a wait while its claim does not hold its session", err)
		}
		if got := publisher.topics(); len(got) != 0 {
			t.Fatalf("published to %v while the daemon's controller claim records a session it does not hold", got)
		}
		if rows := outboxRows(t, runner.pool); rows != 1 {
			t.Fatalf("%d outbox rows, want the original notice still owed", rows)
		}
	})
	t.Run("controller: daemon, its claim holding its session", func(t *testing.T) {
		t.Parallel()
		_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true, controllerSession: "ses_controller"}, []supervise.Claim{
			{Token: controller, Role: claim.RoleController, Session: "ses_controller", State: supervise.StateReady},
		})
		publishAndTake(t, runner, publisher)
	})
}

// fakeRoleListener is the Envoy listener's role lookup (GET /v1/roles/<role>), as a forget asks it
// (supervise.Deps.RoleHolder) and as the outbox asks it before a controller notice
// (outboxNotices.RoleHolder): the session each role a test named (holds) is held by, live, and no
// holder for any other role. A test publisher embeds it for its role read.
type fakeRoleListener struct {
	mu      sync.Mutex
	holders map[string]string
}

// RoleHolder is the listener's answer for role, as a forget and the outbox's publisher ask it.
func (l *fakeRoleListener) RoleHolder(_ context.Context, role string) (string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if session, ok := l.holders[role]; ok {
		return session, notify.StateLive, nil
	}
	return "", "", nil
}

// holds makes session the live holder of role, as its claim on the listener does.
func (l *fakeRoleListener) holds(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holders == nil {
		l.holders = map[string]string{}
	}
	l.holders[role] = session
}

// free is the role claim reaper taking role's claim: the listener names no holder of it.
func (l *fakeRoleListener) free(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.holders, role)
}

// heldTopicsOptions is how heldTopicsRig builds its daemon: launched is `controller: daemon`,
// roleHolder the supervisor's listener lookup (nil asks none), log the outbox's (nil is quiet),
// and controllerSession the project's registered controller session, which the rig records in the
// outbox's store and names the controller role's live holder at its publisher ("" records none).
type heldTopicsOptions struct {
	launched          bool
	roleHolder        func(ctx context.Context, role string) (string, string, error)
	log               *slog.Logger
	controllerSession string
}

// heldTopicsRig is a supervisor with a machine for each of claims, in project legion at generation
// 1, and an outbox built as newOutbox builds it, as opts says. Each of taken is a session another
// claim, legion-943's implementer, recorded first.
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
		if _, _, err := sup.Create(ctx, c, ""); err != nil {
			t.Fatalf("create %s: %v", c.Token, err)
		}
	}
	publisher := &outboxPublisher{}
	// The runner always has a store and a tree store, as the daemon's outbox does. Of the executors
	// these tests run, only the controller notice reads the store, for the registered controller
	// (controllerHolds): a role message publishes to the claim its row names, and a hook prompt to
	// the claim its row names, else its role's own token (record.ClaimOrOwn), and neither reads a
	// claim from the record. A role message the listener answers with no holder reads the claim's
	// open resume from the tree store (wokenMessageOwed).
	pool, records := isolatedOutboxPool(t), record.Store(record.NewStore())
	if opts.controllerSession != "" {
		registerProjectControllerAs(t, pool.Config().ConnString(), "LEGION", opts.controllerSession)
		publisher.holds(legionController, opts.controllerSession)
	}
	runner := newOutbox(pool, records, &outboxDispatch{}, publisher, sup, outboxTreeStore(t, pool), nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil, "legion", "LEGION", t.TempDir(), "", nil, ownActs{}, opts.launched, cmp.Or(opts.log, quietLogger()))
	return sup, publisher, runner
}
