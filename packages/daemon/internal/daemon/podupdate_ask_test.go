package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The round every case below asks for, the pod it was opened over, and the text the sweep built.
const (
	askedRound = "pod:9d3f0c7a"
	askedPod   = "9d3f0c7a"
	askedText  = "The daemon must replace the pod that runs this issue's roles. The reasons are: image a, now b."
)

// The five lines the executor writes, one for each way a row ends without an error. The first
// is the line the production check reads (requirement R8).
const (
	askPublishedLine = "outbox update ask published to the role topic"
	askLeftLine      = "outbox update ask finished without a publish: the claim no longer records its round"
	askSuspendedLine = "outbox update ask finished without a publish: the daemon suspended the claim"
	askAnsweredLine  = "outbox update ask finished without a publish: the role has answered its round"
)

// askRunner is an outbox runner as hook_prompt_test.go's unit case builds one — a project, a
// publisher and a log — with the claim supervisor the executor reads the round from. Each role in
// rounds gets a ready claim on LEGION-208 in the round given, "" for no round; a role not in rounds
// has no claim this daemon supervises. LEGION-208 is recorded in the workflow, so the notice core
// reads each claim as a holder that runs a session and its issue as eligible, and a notice it writes
// on its issue goes to the runner's Dispatch (noticeDispatch), with one alert on the log.
func askRunner(t *testing.T, publisher outboxNotices, rounds map[claim.Role]string) (*outbox, *syncBuffer) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Asked", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	for role, round := range rounds {
		if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role), Project: "legion",
			Tree: "LEGION-208", Issue: "LEGION-208", Role: role, State: supervise.StateReady, UpdateRound: round}, ""); err != nil {
			t.Fatalf("create the %s's claim: %v", role, err)
		}
	}
	logs := &syncBuffer{}
	log := jsonLogger(logs)
	return &outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: records, notices: publisher, supervisor: sup,
		dispatch: &noticeDispatch{}, log: log, now: time.Now, alerts: noticeAlertsForTest(t, log), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}, logs
}

// askRow is the ask of askedRound to role, queued and leased on runner's outbox as the runner
// leases a row before it runs it: the notice core runs only a row it finds under its lease.
func askRow(t *testing.T, runner *outbox, role claim.Role) record.OutboxRow {
	t.Helper()
	return leasedOutboxRow(t, runner.pool, runner.records,
		mustOutboxRow(t, "LEGION-208", record.UpdateAsk{Role: role, Round: askedRound, Pod: askedPod, Text: askedText}, time.Now()))
}

// askAlerts is the number of alerts keyed by row on the JSON log logs: the line a route with no
// topic writes for each alert (alertline).
func askAlerts(t *testing.T, logs string, row int64) int {
	t.Helper()
	count := 0
	for _, line := range loggedLines(t, logs, `"msg":"legion alert"`) {
		if line["key"] == fmt.Sprintf("outbox/%d", row) {
			count++
		}
	}
	return count
}

// The ask reaches the role it names on that role's own topic, a worker and the architect alike,
// since the architect's process runs in the pod too. The message is the sweep's text unchanged,
// under this claim's key of the row (record.UpdateAskKey), so a retried row is one delivery and the
// wait route tells the ask from news for this claim alone (record.IsUpdateAskKey). When the
// publisher has taken it, the executor writes the one line the production check greps for, with
// the row, the issue, the round, the pod, the claim, the role and the topic. Restated for the notice
// core: before it, the row ended at the publish; the core holds a publish its holder answered until
// Envoy's receipt that a session took it, so the run answers that wait, and the receipt ends the row.
func TestPodUpdateAskReachesEachRoleOnItsOwnTopic(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleArchitect} {
		t.Run(string(role), func(t *testing.T) {
			publisher := &outboxPublisher{}
			runner, logs := askRunner(t, publisher, map[claim.Role]string{role: askedRound})
			row := askRow(t, runner, role)
			if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("run the ask to the %s = %v, want the wait for Envoy's receipt of the publish", role, err)
			}
			sessionsTakeDelivered(t, runner, publisher.delivered(), time.Now())
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("run the ask to the %s after Envoy's receipt = %v, want the row finished", role, err)
			}
			token := mustClaimToken(t, "LEGION-208", role)
			topic := notify.RoleTopicPrefix + string(token)
			published := publisher.publishes()
			if len(published) != 1 {
				t.Fatalf("publishes = %#v, want the one ask", published)
			}
			if got := published[0]; got.topic != topic || got.message != askedText || got.payload != any(askedText) {
				t.Fatalf("the ask went as %#v, want %q on %s", got, askedText, topic)
			}
			other := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			if key := published[0].key; key != record.UpdateAskKey(token, row.ID) || !record.IsUpdateAskKey(token, key) || record.IsUpdateAskKey(other, key) {
				t.Fatalf("the ask went under the key %q, want the %s's update-ask key of row %d, %q, which the implementer's claim does not read as its own",
					key, role, row.ID, record.UpdateAskKey(token, row.ID))
			}
			lines := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`)
			if len(lines) != 1 {
				t.Fatalf("lines %q = %d in\n%s\nwant one", askPublishedLine, len(lines), logs.String())
			}
			want := map[string]any{"row": float64(row.ID), "issue": "LEGION-208", "round": askedRound, "pod": askedPod, "claim": string(token), "role": string(role), "topic": topic}
			for field, value := range want {
				if lines[0][field] != value {
					t.Errorf("the line's %s = %v, want %v", field, lines[0][field], value)
				}
			}
			if lines[0]["level"] != "INFO" {
				t.Errorf("the line's level = %v, want INFO", lines[0]["level"])
			}
			t.Logf("the %s was asked on %s: %v", role, topic, lines[0])
		})
	}
}

// A role no live session holds — its session has not registered its topic yet, the ordinary case —
// is not woken to be asked. Restated for the notice core (dispatch://INFRA-6532 L19): before it, the
// row finished undelivered with one Info line and no mark, so the ask was lost and the sweep asked
// again. Under the core the ask is published kept: Envoy keeps it for the role's next session, which
// reads it there, so the ask is given and the claim is marked asked, and the sweep asks no more. The
// row waits for Envoy's receipt or the core's bound, and no published line is written, since no
// live session took it.
func TestPodUpdateAskNobodyHoldsIsKeptForTheRolesNextSession(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	topic := notify.RoleTopicPrefix + string(token)
	publisher := &holderPublisher{}
	publisher.setAbsent(topic)
	runner, logs := askRunner(t, publisher, map[claim.Role]string{claim.RoleTester: askedRound})
	row := askRow(t, runner, claim.RoleTester)
	if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the ask no session holds = %v, want the wait for Envoy's receipt of the kept ask", err)
	}
	if kept := publisher.keptCopies(); len(kept) != 1 || kept[0].topic != topic || kept[0].key != record.UpdateAskKey(token, row.ID) {
		t.Fatalf("Envoy kept %+v, want the one ask on %s under the row's key", kept, topic)
	}
	if marked := runner.supervisedClaim(token).UpdateTaskedAt; marked == nil {
		t.Fatalf("the tester's claim holds no ask mark after Envoy kept the ask, want it marked: the ask is given")
	}
	if published := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`); len(published) != 0 {
		t.Fatalf("the ask nobody took logged %v, want no published line", published)
	}
}

// An outbox row cannot be withdrawn, and the round it names can end while it waits. Where the
// claim no longer records that round — another round replaced it, the round ended, or this daemon
// supervises no claim of the role — the row finishes with one Info line and publishes nothing:
// a role is never asked about a round that is not its own.
func TestPodUpdateAskForARoundTheClaimLeftPublishesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rounds  map[claim.Role]string
		current string
	}{
		{name: "a claim another round replaced it on", rounds: map[claim.Role]string{claim.RoleTester: "pod:51c2e8aa"}, current: "pod:51c2e8aa"},
		{name: "a claim whose round ended", rounds: map[claim.Role]string{claim.RoleTester: ""}, current: ""},
		{name: "a role this daemon supervises no claim of", rounds: map[claim.Role]string{}, current: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher := &outboxPublisher{}
			runner, logs := askRunner(t, publisher, tc.rounds)
			row := askRow(t, runner, claim.RoleTester)
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("the ask of a round the claim left = %v, want the row finished", err)
			}
			if published := publisher.publishes(); len(published) != 0 {
				t.Fatalf("publishes = %#v, want none: the round is not the claim's", published)
			}
			lines := loggedLines(t, logs.String(), `"msg":"`+askLeftLine+`"`)
			if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] != float64(row.ID) ||
				lines[0]["round"] != askedRound || lines[0]["pod"] != askedPod || lines[0]["current"] != tc.current {
				t.Fatalf("lines %q = %v in\n%s\nwant one Info line naming row %d, its round, its pod and the claim's %q", askLeftLine, lines, logs.String(), row.ID, tc.current)
			}
		})
	}
}

// Every publish failure but a refusal keeps the row's retry: a holder that did not confirm the ask
// in time can take it on the next attempt. No published line is written for it. Each attempt of
// the row publishes under one key, the attempt that goes through among them, and a second row of
// the round under a key of its own: the listener takes a key once, so the retried row is one
// delivery and the second row is not taken for its repeat.
//
// Restated for the notice core: before it, a holder that does not advertise the delivery mode and a
// forward the listener's own NATS grant denies kept the retry too, and each run answered the
// publish's error. The core takes both as refusals, which it writes on the ask's issue at once with
// one alert, since no agent carries a notice for another (CHECK's issue-page rule,
// dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39). A failed attempt leaves the ask
// held, so the run answers a wait until the row's next attempt, and an attempt whose holder answered
// waits for Envoy's receipt.
func TestPodUpdateAskKeepsItsRetryOnEveryOtherFailure(t *testing.T) {
	t.Parallel()
	timeout := notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_i"}
	publisher := &outboxPublisher{err: fmt.Errorf("publish to the implementer's topic: %w", timeout)}
	runner, logs := askRunner(t, publisher, map[claim.Role]string{claim.RoleImplementer: askedRound})
	row := askRow(t, runner, claim.RoleImplementer)
	for attempt := range 2 {
		if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("attempt %d of the ask its holder did not confirm = %v, want the wait for the row's retry", attempt, err)
		}
	}
	if published := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`); len(published) != 0 {
		t.Fatalf("the failed asks logged %v, want no published line", published)
	}
	second := askRow(t, runner, claim.RoleImplementer)
	if err := runner.execute(context.Background(), second); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the ask of row %d while every publish fails = %v, want the wait for its retry", second.ID, err)
	}
	publisher.err = nil
	if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the attempt of row %d once the publish goes through = %v, want the wait for Envoy's receipt", row.ID, err)
	}
	token, tester := mustClaimToken(t, "LEGION-208", claim.RoleImplementer), mustClaimToken(t, "LEGION-208", claim.RoleTester)
	keys := publisher.keys()
	if len(keys) != 4 {
		t.Fatalf("the attempts published under the keys %q, want four: row %d's three and row %d's one", keys, row.ID, second.ID)
	}
	if first := keys[0]; keys[1] != first || keys[3] != first || keys[2] == first {
		t.Fatalf("the attempts published under the keys %q, want row %d's one key on each of its attempts and row %d's own key",
			keys, row.ID, second.ID)
	}
	for _, key := range []string{keys[0], keys[2]} {
		if !record.IsUpdateAskKey(token, key) || record.IsUpdateAskKey(tester, key) {
			t.Fatalf("the key %q is not the implementer's update-ask key alone", key)
		}
	}
	if published := loggedLines(t, logs.String(), `"msg":"`+askPublishedLine+`"`); len(published) != 1 {
		t.Fatalf("published lines %v, want one: the attempt that went through", published)
	}
	for _, cause := range []error{
		notify.ErrRefusedByHolder{Holder: "ses_i"},
		notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish"},
	} {
		t.Run(fmt.Sprintf("%T", cause), func(t *testing.T) {
			publisher := &outboxPublisher{err: fmt.Errorf("publish to the implementer's topic: %w", cause)}
			runner, logs := askRunner(t, publisher, map[claim.Role]string{claim.RoleImplementer: askedRound})
			row := askRow(t, runner, claim.RoleImplementer)
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("the ask refused with %v = %v, want the row finished: the core writes it on its issue", cause, err)
			}
			// The message on the issue is an outbox row of its own (record.MessagePost), which the
			// runner posts on its next run.
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the message on the issue: %v", err)
			}
			if posts := runner.dispatch.(*noticeDispatch).postsOn("LEGION-208"); len(posts) != 1 {
				t.Fatalf("messages on LEGION-208 %q, want the refused ask written there once", posts)
			}
			if alerts := askAlerts(t, logs.String(), row.ID); alerts != 1 {
				t.Fatalf("%d alerts keyed outbox/%d, want one\nlog:\n%s", alerts, row.ID, logs.String())
			}
		})
	}
}

// wakeCountingTrees is the runner's tree store with every pod wake counted: TakeDeliveryWake is
// the step that brings a released pod back for a delivery (wakeForDelivery), and every other call
// goes to the store it wraps.
type wakeCountingTrees struct {
	outboxTrees
	mu    sync.Mutex
	takes int
}

func (w *wakeCountingTrees) TakeDeliveryWake(ctx context.Context, project, issue string, token claim.Token, role claim.Role, generation uint64, at time.Time, mark int64) (store.DeliveryWake, error) {
	w.mu.Lock()
	w.takes++
	w.mu.Unlock()
	return w.outboxTrees.TakeDeliveryWake(ctx, project, issue, token, role, generation, at, mark)
}

func (w *wakeCountingTrees) taken() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.takes
}

// The ask wakes nothing and publishes nothing to a role whose pod an idle release took
// (dispatch://INFRA-2981 R1, dispatch://INFRA-4109 R1). The machine refuses the ask of a claim the
// daemon suspended (supervise's Claim.PassedOverByRound), a released claim included, so it ends
// the row at UpdateAskSuspended before any publish, and the row finishes with one Info line of its
// own. No publish reaches the listener, which raises a role wake for every publish to a role with
// no holder. No pod wake is taken, no process is resumed, and the claim stays released. The sweep
// asks a claim only once its agent is ready (askRound reads supervise.SaidReady), and a released
// claim is not ready, so this row stands for one that the sweep queued before the release. The
// negative control is c-one-channel's: an executor that called wakeForDelivery first, as
// hookPrompt does, takes a wake and resumes the claim here.
func TestPodUpdateAskWakesNoReleasedPod(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	rig.drain(t)
	if got := rig.machine.Claim(); !got.Released() {
		t.Fatalf("the claim after the release = %s by %s, want it released", got.State, got.SuspendedBy)
	}
	if err := rig.machine.Handle(ctx, supervise.PodUpdateOpen{Claim: rig.token, Round: askedRound, Reasons: "image"}); err != nil {
		t.Fatalf("record the round on the released claim: %v", err)
	}
	trees := &wakeCountingTrees{outboxTrees: rig.runner.trees}
	rig.runner.trees = trees
	publisher := &outboxPublisher{}
	rig.runner.notices = publisher
	logs := &syncBuffer{}
	rig.runner.log = jsonLogger(logs)
	resumes := len(rig.rt.CallsOf("Resume"))

	row := mustOutboxRow(t, rig.issue.Key, record.UpdateAsk{Role: claim.RoleImplementer, Round: askedRound, Pod: askedPod, Text: askedText}, time.Now())
	row.ID = 81
	if err := rig.runner.execute(ctx, row); err != nil {
		t.Fatalf("the ask to a released role = %v, want the row finished", err)
	}

	lines := loggedLines(t, logs.String(), `"msg":"`+askSuspendedLine+`"`)
	if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] != float64(row.ID) ||
		lines[0]["round"] != askedRound || lines[0]["claim"] != string(rig.token) {
		t.Errorf("lines %q = %v in\n%s\nwant one Info line naming row %d, its round and the claim %s", askSuspendedLine, lines, logs.String(), row.ID, rig.token)
	}
	if published := publisher.publishes(); len(published) != 0 {
		t.Errorf("the ask published %+v, want no publish: a publish to a role with no holder raises a role wake", published)
	}
	if n := trees.taken(); n != 0 {
		t.Errorf("the ask took %d pod wakes, want none: a released pod is not brought back to be asked", n)
	}
	if n := len(rig.rt.CallsOf("Resume")) - resumes; n != 0 {
		t.Errorf("the ask resumed %d processes, want none", n)
	}
	if got := rig.machine.Claim(); !got.Released() || got.UpdateTaskedAt != nil {
		t.Errorf("the claim after the ask = %s by %s, asked at %v; want it still released and not asked", got.State, got.SuspendedBy, got.UpdateTaskedAt)
	}
	if _, _, open, err := rig.st.OpenPodResume(ctx, "legion", rig.issue.Key, rig.token); err != nil || open {
		t.Errorf("the role's open resume after the ask = %t, %v; want none", open, err)
	}
}
