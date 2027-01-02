package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// sharedWakeSubject is the shared subject on which Envoy's listener and the role service publish a wake, and
// sharedWakeConsumer the daemon's durable consumer of it.
const sharedWakeSubject = "notifications.legion.wake"

var sharedWakeConsumer = "legion-go-" + testpg.Project + "-wake"

// wakeAckBound bounds the wait for the daemon's acknowledgement of one wake, which takes well under a second: a daemon
// that never reads the subject fails the test in this bound, not at the case's cap.
const wakeAckBound = 30 * time.Second

// wakingActor is the daemon's actor runtime and quiet decision over atefake (quietActors), with the daemon's intake
// of a real NATS server: its consumers read the wake lanes and apply each wake through the workflow engine, whose
// listener wake writes the wake into the actor's owner record (issueWake). The issue's tester runs in its actor and
// holds a claim of the session its launcher reports.
type wakingActor struct {
	q       *quietActors
	d       *quiet.Decider
	issue   string
	actor   substrate.Actor
	agent   quiet.Agent
	session string
	js      jetstream.JetStream
	stream  jetstream.Stream
}

func newWakingActor(t *testing.T) *wakingActor {
	t.Helper()
	q := newQuietActors(t)
	d, w := q.decider()
	issue := testpg.Project + "-1"
	actor, agent := q.actor(issue)
	q.noWaits(issue)
	a := &wakingActor{q: q, d: d, issue: issue, actor: actor, agent: agent, session: "session-" + actor.UID}
	// The tester's claim, of the session that its launcher reports (quietActors.serve).
	if _, err := q.pool.Exec(q.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'tester', 1, $4, '', 'idle', 1, 0, 0, 0, 0)`, string(agent.Token), q.project, issue, a.session); err != nil {
		t.Fatalf("seed the tester's claim: %v", err)
	}

	url := workflowNATS(t)
	js, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if a.stream, err = js.Stream(testwait.Context(t), "ENVOY_NOTIFICATIONS"); err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	a.js = js
	pods, err := q.st.PodRecordsOf(testpg.Project)
	if err != nil {
		t.Fatal(err)
	}
	log := q.log()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testpg.Project, Pods: pods, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), IssueWake: w.issueWake}, log, workflowtest.Core)
	consumers, err := intake.OpenConsumers(testwait.Context(t), js, q.pool, intake.ConsumerSpec{
		Project: testpg.Project, AckWait: 5 * time.Second, NakDelay: 10 * time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the waking daemon's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the waking daemon's consumers"),
		KnowsSession:             engine.KnowsSession,
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, engine) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the consumers' Run to end", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return a
}

// suspend lets the tester's quiet period pass, and checks that its actor suspended with the open that it owes.
func (a *wakingActor) suspend(t *testing.T) {
	t.Helper()
	a.d.Told(quiet.Report{Agent: a.agent, Admits: true})
	a.q.timers.Advance(quiet.Period)
	a.d.Wait()
	if got := a.q.state(a.actor).State; got != substrate.StateSuspended {
		t.Fatalf("after the quiet period the actor is %s, want suspended", got)
	}
	token := string(a.agent.Token)
	if want, got := []string{token + " close", token + " release", token + " status"}, orderNames(a.q.launchers.Orders()); !slices.Equal(got, want) {
		t.Fatalf("before the wake the tester's launcher got %q, want %q", got, want)
	}
}

// publish stores one wake on the shared subject as Envoy publishes it: an Envoy envelope whose payload is the
// listener's wake report, and waits until the daemon's consumer of the shared subject has acknowledged it, and the
// quiet decision has taken what the wake gave it.
func (a *wakingActor) publish(t *testing.T, id string, report map[string]any) {
	t.Helper()
	report["at"] = time.Now().UnixMilli()
	payload, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]any{"event_id": id, "source": "envoy", "source_event_id": id, "topic": sharedWakeSubject,
		"dedupe_key": id, "issued_at": time.Now().UnixMilli(), "payload_summary": "legion wake", "payload": string(payload), "trace_id": id})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := a.js.Publish(testwait.Context(t), sharedWakeSubject, envelope)
	if err != nil {
		t.Fatalf("publish the wake %s on %s: %v", id, sharedWakeSubject, err)
	}
	ctx := testwait.Context(t)
	testwait.WithinPolling(t, testwait.Bounded(t, wakeAckBound, 5*time.Second), testwait.Poll,
		fmt.Sprintf("the daemon's consumer %s acknowledging the wake %s at %d (a daemon that does not read %s never does)",
			sharedWakeConsumer, id, ack.Sequence, sharedWakeSubject), func() bool {
			consumer, err := a.stream.Consumer(ctx, sharedWakeConsumer)
			return err == nil && consumer.CachedInfo().AckFloor.Stream >= ack.Sequence
		})
	a.d.Wait()
}

// stillSuspended checks that the wake that was just acknowledged left the actor suspended and sent no order.
func (a *wakingActor) stillSuspended(t *testing.T, what string) {
	t.Helper()
	if got := a.q.state(a.actor).State; got != substrate.StateSuspended {
		t.Fatalf("after %s the actor is %s, want it still suspended", what, got)
	}
	if got := orderNames(a.q.launchers.Orders()); len(got) != 3 {
		t.Fatalf("after %s the tester's launcher got %q, want no order after the suspend", what, got)
	}
}

// resumed checks that the actor runs again, the same actor in atefake, that the tester's launcher got its open, so
// that the agent registers and holds its roles again, and that the runtime deleted and started nothing.
func (a *wakingActor) resumed(t *testing.T, what string) {
	t.Helper()
	if got := a.q.state(a.actor).State; got != substrate.StateRunning {
		t.Fatalf("after %s the actor is %s, want the same actor running", what, got)
	}
	token := string(a.agent.Token)
	if got := orderNames(a.q.launchers.Orders()); len(got) != 4 || got[3] != token+" open" {
		t.Errorf("after %s the tester's launcher got %q, want one open after the suspend", what, got)
	}
	if status := a.q.launchers.Status(a.agent.Token); status.Closed || status.Released {
		t.Errorf("after %s the tester's gate is %+v, want open", what, status)
	}
	a.q.mu.Lock()
	deletes, starts := a.q.deletes, a.q.starts
	a.q.mu.Unlock()
	if deletes != 0 || starts != 0 {
		t.Errorf("the runtime sent %d DeleteActor and %d starts, want none: no delete and no relaunch", deletes, starts)
	}
}

// marks counts the daemon's marks of the Envoy event id as applied.
func (a *wakingActor) marks(t *testing.T, id string) int {
	t.Helper()
	var marks int
	if err := a.q.pool.QueryRow(testwait.Context(t), `select count(*) from processed_events where source = 'envoy' and event_id = $1`, id).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	return marks
}

// v-wake-legion case (a), as the daemon takes it: an issue actor whose tester had no turn for the quiet period is
// suspended. A wake for the tester's session on the shared subject `notifications.legion.wake` alone, and no role
// message, reaches the daemon on its durable consumer `legion-go-<project>-wake`; the daemon finds the tester's claim by
// the session, writes the wake into the actor's owner record, and resumes the same actor, whose tester's launcher gets
// the open.
//
// Rows: a wake on the shared subject for a session that no claim holds is acknowledged and leaves the actor
// suspended, so the check can see a suspended actor after an acknowledged wake; then the wake for the tester's
// session resumes it.
//
// Control (run first): a daemon build that reads only a project wake subject (its intake opens no consumer of the
// shared subject) leaves the actor suspended, and the test fails.
func TestAWakeOnTheSharedSubjectResumesTheSuspendedActor(t *testing.T) {
	t.Parallel()
	a := newWakingActor(t)
	a.suspend(t)

	a.publish(t, "wake-of-another-session", map[string]any{"kind": intake.ListenerWakeAgent, "session": "session-of-no-claim"})
	a.stillSuspended(t, "a shared-subject wake for a session that no claim holds")

	const id = "wake-of-the-testers-session"
	t.Logf("%d", id)
	a.publish(t, id, map[string]any{"kind": intake.ListenerWakeAgent, "session": a.session})
	a.resumed(t, "a shared-subject wake for the tester's session")
	if marks := a.marks(t, id); marks != 1 {
		t.Errorf("the daemon marked the wake %s applied %d times, want once", id, marks)
	}
}

// v-wake-legion case (a2), as the daemon takes it: the agent of a suspended issue actor has released its role, and
// a message to the role is kept by the role service, which publishes its own wake: kind role_message, the role's
// claim key, kept, under the wake id the role service made. The daemon finds the claim by the role token, not by a
// session, writes the wake into the actor's owner record, resumes the same actor, whose tester's launcher gets the
// open so that the agent claims the role again, and marks the wake applied by the role service's id. That the agent
// then reads the kept message with the id that the role service kept is for the real role service
// (TestARoleWakeThroughTheRealRoleServiceReadsTheKeptMessageByID): the daemon never holds the message.
//
// Rows: a role wake for a role of the project that no claim holds is acknowledged and leaves the actor suspended;
// then the role wake for the tester's role resumes it.
//
// Controls (run first): a daemon build that reads no role wake (intake drops the role_message kind), and one that
// looks a role wake up by its session, as an agent wake is, each leave the actor suspended, and the test fails.
func TestARoleWakeResumesTheSuspendedActorAndIsMarkedByItsID(t *testing.T) {
	t.Parallel()
	a := newWakingActor(t)
	a.suspend(t)

	other, err := claim.AgentToken(a.q.project, testpg.Project+"-2", claim.Agent(claim.RoleTester))
	if err != nil {
		t.Fatal(err)
	}
	a.publish(t, "legion.wake.role.of-no-claim", map[string]any{"kind": intake.ListenerWakeRole, "role": string(other), "kept": true})
	a.stillSuspended(t, "a role wake for a role that no claim holds")

	const id = "legion.wake.role.of-the-tester"
	a.publish(t, id, map[string]any{"kind": intake.ListenerWakeRole, "role": string(a.agent.Token), "kept": true})
	a.resumed(t, "the role service's wake for the tester's role")
	if marks := a.marks(t, id); marks != 1 {
		t.Errorf("the daemon marked the role service's wake %s applied %d times, want once by its id", id, marks)
	}
}
