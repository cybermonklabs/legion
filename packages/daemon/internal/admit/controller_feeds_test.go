package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func controllerNoticeKinds(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select coalesce(payload->>'kind', '') from outbox where kind = 'controller_notice' order by id`)
	if err != nil {
		t.Fatalf("read the controller notices: %v", err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the controller notices: %v", err)
	}
	return kinds
}

func countOf(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func pauses(t *testing.T, pool *pgxpool.Pool) *pause.Service {
	t.Helper()
	service, err := pause.New(pause.Options{Store: claimStore(t, pool), Records: record.NewStore(), Project: testProject,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("open the pause service: %v", err)
	}
	return service
}

// giveUpEventOf gives up a failed Dispatch event of key and answers the id of its give-up record.
func giveUpEventOf(t *testing.T, pool *pgxpool.Pool, key string, seq uint64) int64 {
	t.Helper()
	return giveUpMessageOf(t, pool, "legion-go-"+testProject+"-dispatch", "notifications.dispatch.issue."+key+".issue.updated", seq)
}

// giveUpMessageOf gives up a failed message of consumer on subject and answers the id of its give-up record.
func giveUpMessageOf(t *testing.T, pool *pgxpool.Pool, consumer, subject string, seq uint64) int64 {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	message := record.IntakeMessage{Project: testProject, Consumer: consumer, Subject: subject, StreamSeq: seq, StoredAt: fixedNow.Add(-time.Minute),
		Payload: []byte(`{"type":"issue.updated"}`), EventSource: "dispatch", EventID: fmt.Sprintf("dispatch-%d", seq)}
	var id int64
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		failed, err := records.NoteFailure(ctx, tx, message, 21, "apply the fact: the database refused the write", fixedNow)
		if err != nil {
			return err
		}
		given, gaveUp, err := records.GiveUpIntakeMessage(ctx, tx, testProject, failed.ID, record.GiveUpBound, failed.LastError, fixedNow)
		if err == nil && !gaveUp {
			err = fmt.Errorf("the give-up of the open failure %d gave nothing up", failed.ID)
		}
		id = given.ID
		return err
	}); err != nil {
		t.Fatalf("give up the message on %s: %v", subject, err)
	}
	return id
}

// Each row is a fact the daemon once told the project controller of by itself. The controller now gets
// only the creation, close and priority-change feeds, so no row queues a controller notice, while the
// daemon's own work on the fact stays.
func TestNoFactOfTheDaemonsOwnWorkQueuesAControllerNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	quietLog := slog.New(slog.NewTextHandler(io.Discard, nil))
	operator := store.PauseActor{Kind: store.PauseByOperator}
	for _, row := range []struct {
		name string
		fact func(t *testing.T, pool *pgxpool.Pool)
	}{
		{"todo: an unlabelled todo issue while a slot is free", func(t *testing.T, pool *pgxpool.Pool) {
			seedSlotted(t, pool, "LEGION-RUNNING", "A")
			apply(t, pool, newAdmission(t, 2, quietLog), "todo-1", unlabelledTodo("LEGION-1"), engineStub{})
			if got := maybeIssue(t, pool, "LEGION-1"); got != nil {
				t.Errorf("the unlabelled todo issue was recorded: %#v", got)
			}
		}},
		{"slot-free: a finished tree frees its slot", func(t *testing.T, pool *pgxpool.Pool) {
			seedSlotted(t, pool, "LEGION-750", "A")
			apply(t, pool, newAdmission(t, 1, quietLog), "phase-done", intake.DispatchIssue{Key: "LEGION-750", ResolvedRepo: "acme/widgets",
				Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "active", Rank: "A", HandedOver: handed},
				engineStub{store: record.NewStore(), done: "LEGION-750"})
			if n := countOf(t, pool, `select count(*) from slots`); n != 0 {
				t.Errorf("%d slots held after the tree finished, want its slot freed", n)
			}
		}},
		{"triage: a root handed over in triage", func(t *testing.T, pool *pgxpool.Pool) {
			apply(t, pool, newAdmission(t, 1, quietLog), "created-labelled", intake.DispatchIssue{Key: "LEGION-305", ResolvedRepo: "acme/widgets",
				Seq: 1, Type: "issue.created", Status: "triage", Title: "handed over at creation", Rank: "B", HandedOver: handed}, engineStub{})
			if got := maybeIssue(t, pool, "LEGION-305"); got != nil {
				t.Errorf("the root in triage was recorded: %#v", got)
			}
		}},
		{"parked-decision: a person's answer on a parked tree", func(t *testing.T, pool *pgxpool.Pool) {
			admission := newAdmission(t, 1, quietLog)
			parkedRoot(t, pool)
			answered := intake.DispatchAskClosed{Key: "LEGION-ROOT", Ask: "ask-1", Kind: "question", State: "answered", Actor: alice}
			if _, err := applyRankedFact(t, ctx, pool, "dispatch", "dispatch-41", answered, admission.engine, admission); err != nil {
				t.Fatalf("apply the answer: %v", err)
			}
			if n := countOf(t, pool, `select count(*) from parked_decisions where issue = 'LEGION-ROOT' and ref = 'dispatch://LEGION-ROOT/ask/ask-1'`); n != 1 {
				t.Errorf("%d kept decisions of the answer, want it kept for the tree's architect", n)
			}
		}},
		{"project-paused: the operator pauses the project", func(t *testing.T, pool *pgxpool.Pool) {
			if _, err := pauses(t, pool).Pause(ctx, operator, "the model provider is down"); err != nil {
				t.Fatalf("pause: %v", err)
			}
			if n := countOf(t, pool, `select count(*) from project_pauses where ended_at is null`); n != 1 {
				t.Errorf("%d open pauses, want the operator's", n)
			}
		}},
		{"project-resumed: the operator resumes the project", func(t *testing.T, pool *pgxpool.Pool) {
			service := pauses(t, pool)
			if _, err := service.Pause(ctx, operator, "the model provider is down"); err != nil {
				t.Fatalf("pause: %v", err)
			}
			if _, err := pool.Exec(ctx, `delete from outbox where kind = 'controller_notice'`); err != nil {
				t.Fatalf("clear what the pause queued: %v", err)
			}
			if _, _, err := service.Resume(ctx, operator); err != nil {
				t.Fatalf("resume: %v", err)
			}
			if n := countOf(t, pool, `select count(*) from project_pauses where ended_at is null`); n != 0 {
				t.Errorf("%d open pauses after the resume, want none", n)
			}
		}},
		{"intake-gave-up: a give-up of a Legion issue's event", func(t *testing.T, pool *pgxpool.Pool) {
			seedSlotted(t, pool, "LEGION-208", "A")
			id := giveUpEventOf(t, pool, "LEGION-208", 41)
			if n := countOf(t, pool, `select count(*) from outbox o join intake_failures f on f.notice_id = o.id
				where f.id = $1 and o.kind = 'notice' and o.issue = 'LEGION-208' and o.payload->>'kind' = 'message-refused'`, id); n != 1 {
				t.Errorf("%d notices to LEGION-208's architect name give-up %d, want one", n, id)
			}
		}},
		{"intake-gave-up: a give-up of an event no Legion issue owns", func(t *testing.T, pool *pgxpool.Pool) {
			id := giveUpEventOf(t, pool, "LEGION-999", 42)
			if n := countOf(t, pool, `select count(*) from intake_failures where id = $1`, id); n != 0 {
				t.Errorf("the give-up %d of an event of an issue no one records kept its record, want none", id)
			}
		}},
		{"intake-gave-up: a give-up of a GitHub event", func(t *testing.T, pool *pgxpool.Pool) {
			id := giveUpMessageOf(t, pool, "legion-go-"+testProject+"-github", "notifications.github.acme.widgets.pull_request.7", 43)
			if n := countOf(t, pool, `select count(*) from intake_failures where id = $1 and notice_id is null`, id); n != 1 {
				t.Errorf("the give-up %d of a GitHub event kept %d records told to no architect, want one: its subject names no Legion issue, and a Legion issue may still own it, so it stays for an operator", id, n)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			registerController(t, pool)
			row.fact(t, pool)
			if kinds := controllerNoticeKinds(t, pool); len(kinds) != 0 {
				t.Errorf("the fact queued the controller notices %q, want none", kinds)
			}
		})
	}
}
