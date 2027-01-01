package intake_test

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func ownWakeHub(t *testing.T, scope string, projects ...string) (*testnatscallout.Hub, jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	hub := intake.DaemonLoginHub(t, scope, projects...)
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := admin.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS",
		Subjects: testnatsstream.Subjects()})
	if err != nil {
		t.Fatal(err)
	}
	return hub, admin, stream
}

type wakingDaemon struct {
	consumers *intake.Consumers
	engine    *workflow.Engine
}

func openWakingDaemon(t *testing.T, hub *testnatscallout.Hub, pool *pgxpool.Pool, project string, scoped bool) wakingDaemon {
	t.Helper()
	ctx := testwait.Context(t)
	logs := &testlog.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	conn, err := intake.DaemonLogin(t, hub, scoped, log)(ctx, "legion-daemon "+project)
	if err != nil {
		t.Fatalf("connect the daemon of %s: %v\n%s", project, err, hub.ServiceLog())
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	pods, err := st.PodRecordsOf(project)
	if err != nil {
		t.Fatal(err)
	}
	own := store.NewPool(pool)
	own.UseProject(project)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: project, Pods: pods, Repositories: drainRepositories{},
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	consumers, err := intake.OpenConsumers(ctx, js, own, intake.ConsumerSpec{
		Project: project, Scoped: scoped, AckWait: testwait.Remaining(t), NakDelay: time.Second, Logger: log,
		ReadDispatchEvent: (&dispatchtest.Feed{}).Read, ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the waking daemon"),
		KnowsSession: engine.KnowsSession,
	})
	if err != nil {
		t.Fatalf("open the consumers of %s: %v\n%s", project, err, logs)
	}
	return wakingDaemon{consumers, engine}
}

func (d wakingDaemon) run(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.consumers.Run(ctx, d.engine) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := testwait.Receive(t, "the consumers' Run to end", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	}
	t.Cleanup(stop)
	return stop
}

func stoppedArchitectOf(t *testing.T, project string) (token claim.Token, session string) {
	t.Helper()
	own, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	token, err = claim.NewToken(own, project+"-12", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	return token, "session-of-" + own
}

func seedStoppedArchitect(t *testing.T, pool *pgxpool.Pool, project string) {
	t.Helper()
	ctx := testwait.Context(t)
	root := project + "-12"
	token, session := stoppedArchitectOf(t, project)
	own, _ := token.Project()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{Key: root, Tree: root, Project: project, Title: "the root",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "M", HandedOver: true,
			LastDispatchSeq: 1, Repo: drainRepo, DefaultBranch: "main", GitHubRepo: drainRepo}, phase.Implementing); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $3, 'architect', 1, $4, '', 'queued', 1, 0, 0, 0, 0)`, string(token), own, root, session)
		return err
	}); err != nil {
		t.Fatalf("seed the stopped architect of %s: %v", root, err)
	}
}

func wakeEnvelope(id, payload string) []byte {
	return drainJSON(map[string]any{"event_id": id, "source": "envoy", "source_event_id": id, "topic": "notifications.legion.wake", "dedupe_key": id,
		"issued_at": time.Now().UnixMilli(), "payload_summary": "legion wake", "payload": payload, "trace_id": id})
}

func storeWake(t *testing.T, js jetstream.JetStream, subject string, data []byte) uint64 {
	t.Helper()
	ack, err := js.Publish(testwait.Context(t), subject, data)
	if err != nil {
		t.Fatalf("publish a wake on %s: %v", subject, err)
	}
	return ack.Sequence
}

func wakeAcknowledged(t *testing.T, stream jetstream.Stream, consumer string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, fmt.Sprintf("%s acknowledged the wake %d", consumer, seq), func() bool {
		item, err := stream.Consumer(ctx, consumer)
		return err == nil && item.CachedInfo().AckFloor.Stream >= seq
	})
}

func architectStarts(t *testing.T, pool *pgxpool.Pool, project string) int {
	t.Helper()
	var starts int
	if err := pool.QueryRow(testwait.Context(t), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, project+"-12").Scan(&starts); err != nil {
		t.Fatal(err)
	}
	return starts
}

func wakeMarks(t *testing.T, pool *pgxpool.Pool, id string) int {
	t.Helper()
	var marks int
	if err := pool.QueryRow(testwait.Context(t), `select count(*) from processed_events where source = 'envoy' and event_id = $1`, id).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	return marks
}

func TestAWakeOnTheProjectsOwnSubjectAloneWakesItsStoppedAgentOnce(t *testing.T) {
	t.Parallel()
	const project, id = "ACME", "the-wake"
	for _, login := range []struct {
		name, scope string
		scoped      bool
	}{{"the login of every project", "*", false}, {"the login of its own project", "-", true}} {
		for _, own := range []struct{ consumer, subject string }{
			{"legion-go-ACME-wake-project", "notifications.legion.acme.wake"},
			{"legion-go-ACME-private-wake", "private.ACME.notifications.legion.wake"},
		} {
			t.Run(login.name+", "+own.subject, func(t *testing.T) {
				t.Parallel()
				hub, admin, stream := ownWakeHub(t, login.scope, project)
				pool := testpg.ClonePool(t, "legion_intake_own_wakes_test")
				seedStoppedArchitect(t, pool, project)
				_, session := stoppedArchitectOf(t, project)
				openWakingDaemon(t, hub, pool, project, login.scoped).run(t)

				wake := wakeEnvelope(id, fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, session, time.Now().UnixMilli()))
				wakeAcknowledged(t, stream, own.consumer, storeWake(t, admin, own.subject, wake))
				if starts, marks := architectStarts(t, pool, project), wakeMarks(t, pool, id); starts != 1 || marks != 1 {
					t.Fatalf("a wake on %s alone queued %d starts of the stopped architect and left %d marks, want one of each", own.subject, starts, marks)
				}
				if _, err := pool.Exec(testwait.Context(t), `delete from outbox where kind = 'supervise'`); err != nil {
					t.Fatalf("end the queued start: %v", err)
				}
				wakeAcknowledged(t, stream, "legion-go-ACME-wake", storeWake(t, admin, "notifications.legion.wake", wake))
				if starts := architectStarts(t, pool, project); starts != 0 {
					t.Fatalf("the same wake on the shared subject queued %d more starts of the architect, want none", starts)
				}
			})
		}
	}
}

func TestAWakeOfAnotherProjectsAgentIsLeftToThatProjectsDaemon(t *testing.T) {
	t.Parallel()
	const first, second, id = "ACME", "BETA", "the-wake"
	token, session := stoppedArchitectOf(t, second)
	at := time.Now().UnixMilli()
	for _, row := range []struct{ kind, payload string }{
		{"role", fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d}`, string(token), at)},
		{"agent", fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, session, at)},
		{"followed", fmt.Sprintf(`{"kind":"followed_topic","session":%q,"topic":"notifications.team.x","at":%d}`, session, at)},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			hub, admin, stream := ownWakeHub(t, "*", first, second)
			pool := testpg.ClonePool(t, "legion_intake_own_wakes_test")
			seedStoppedArchitect(t, pool, first)
			seedStoppedArchitect(t, pool, second)
			foreign, owner := openWakingDaemon(t, hub, pool, first, false), openWakingDaemon(t, hub, pool, second, false)

			holder, err := pool.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := treelock.HoldExclusiveForTests(testwait.Context(t), holder, first); err != nil {
				t.Fatal(err)
			}
			sent := storeWake(t, admin, "notifications.legion.wake", wakeEnvelope(id, row.payload))
			stop := foreign.run(t)
			wakeAcknowledged(t, stream, "legion-go-ACME-wake", sent)
			stop()
			if err := holder.Rollback(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			if marks := wakeMarks(t, pool, id); marks != 0 {
				t.Errorf("the daemon of %s left %d marks on a wake of %s's agent, want none", first, marks, second)
			}

			owner.run(t)
			wakeAcknowledged(t, stream, "legion-go-BETA-wake", sent)
			if starts, marks := architectStarts(t, pool, second), wakeMarks(t, pool, id); starts != 1 || marks != 1 {
				t.Errorf("the daemon of %s queued %d starts of its architect and left %d marks, want one of each", second, starts, marks)
			}
			if starts := architectStarts(t, pool, first); starts != 0 {
				t.Errorf("the wake queued %d starts of %s's architect, want none", starts, first)
			}
		})
	}
}

func TestARoleWakeOlderThanItsAgentStartsNothingWhenItIsReadAgain(t *testing.T) {
	t.Parallel()
	const project, id, reader = "ACME", "the-role-wake", "legion-go-ACME-wake-project"
	const subject = "notifications.legion.acme.wake"
	for _, row := range []struct {
		name     string
		unmarked bool
		starts   int
	}{
		{"as the daemon leaves it", false, 0},
		{"control: with no mark", true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			hub, admin, stream := ownWakeHub(t, "*", project)
			pool := testpg.ClonePool(t, "legion_intake_own_wakes_test")
			token, _ := stoppedArchitectOf(t, project)
			stop := openWakingDaemon(t, hub, pool, project, false).run(t)
			wakeAcknowledged(t, stream, reader, storeWake(t, admin, subject,
				wakeEnvelope(id, fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d}`, string(token), time.Now().UnixMilli()))))
			stop()
			if marks := wakeMarks(t, pool, id); marks != 1 {
				t.Fatalf("the wake of a role with no agent has %d marks, want one", marks)
			}
			if row.unmarked {
				if _, err := pool.Exec(ctx, `delete from processed_events where event_id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}

			seedStoppedArchitect(t, pool, project)
			if err := stream.DeleteConsumer(ctx, reader); err != nil {
				t.Fatal(err)
			}
			openWakingDaemon(t, hub, pool, project, false).run(t)
			wakeAcknowledged(t, stream, reader, storeWake(t, admin, subject,
				wakeEnvelope("a-later-wake", fmt.Sprintf(`{"kind":"agent_message","session":"nobody","at":%d}`, time.Now().UnixMilli()))))
			if starts := architectStarts(t, pool, project); starts != row.starts {
				t.Errorf("the role wake read again queued %d starts of the architect that came after it, want %d", starts, row.starts)
			}
		})
	}
}
