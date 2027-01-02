//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARepeatGetsTheFirstAnswerOfAKilledServer kills a server between the commit of a keyed write and its answer. The
// answer of a priority is whole at that commit, so the next server gives it at once. Only a step after the commit knows
// whether an edit still stands in the document, so its repeat waits for the lease of the dead server, and then gets the
// answer without that part.
func TestARepeatGetsTheFirstAnswerOfAKilledServer(t *testing.T) {
	t.Run("whose answer was whole at the commit", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		pair := startPair(t, nil)
		const key, path = "priority-killed-after-commit", "/api/v2/priorities"
		content := `{"id":"kept-answer","title":"Keep the first answer","description":"Of a server that died."}`

		reads := holdTable(t, pair, "artifacts")
		held := startHeldCall(t, pair.a, path, content, asKeyed(dispatchTestLogin, key))
		requireCommittedKey(t, pair, key)
		held.killServer(t, pair.a, "the priority")
		reads.release(t)

		replacement := startReplacement(t, pair)
		for range 2 {
			repeat := replacement.send(t, http.MethodPost, path, content, asKeyed(dispatchTestLogin, key))
			var priority struct {
				ID, Title, Description string
				Recipients             *struct {
					EventIDs []int64 `json:"event_ids"`
				} `json:"write_recipients"`
			}
			if err := json.Unmarshal(repeat.body, &priority); err != nil || repeat.status != http.StatusCreated ||
				repeat.header.Get(contracts.IdempotencyReplayedHeader) != "?1" || priority.ID != "kept-answer" ||
				priority.Title != "Keep the first answer" || priority.Description != "Of a server that died." ||
				priority.Recipients == nil || len(priority.Recipients.EventIDs) != 1 {
				t.Fatalf("the repeat = %v replayed %q, want the priority's first answer, with the id of its event", repeat,
					repeat.header.Get(contracts.IdempotencyReplayedHeader))
			}
		}
		var events int
		if err := pair.database.Pool.QueryRow(t.Context(),
			`select count(*) from events where payload->>'id' = 'kept-answer'`).Scan(&events); err != nil || events != 1 {
			t.Fatalf("the write left %d events, %v, want the one of the killed server", events, err)
		}
	})

	t.Run("before the last step of an edit", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		pair := startPair(t, nil)
		project := uniqueProjectKey(t, "KFA")
		pair.a.createProject(t, project, "An edit committed before its answer")
		_, artifactID := pair.a.createIssueIn(t, project, "An edit committed before its answer", "Before the kill.")
		const key, marker = "edit-killed-after-commit", "Stored once."
		path := editPath(artifactID)
		content := fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, marker+"\n")

		pair.a.armLiveWritePause(t, artifactID, docs.PauseAfterCommit)
		held := startHeldCall(t, pair.a, path, content, asKeyed(dispatchTestLogin, key))
		pair.a.awaitLiveWriteParked(t, artifactID, docs.PauseAfterCommit)
		requireCommittedKey(t, pair, key)
		requireCreateInFlight(t, "while the server that holds the key is alive",
			pair.a.send(t, http.MethodPost, path, content, asKeyed(dispatchTestLogin, key)))
		held.killServer(t, pair.a, "the edit")

		replacement := startReplacement(t, pair)
		repeat := func() httpAnswer {
			return replacement.send(t, http.MethodPost, path, content, asKeyed(dispatchTestLogin, key))
		}
		setKeyLeaseAge(t, pair.database, key, contracts.IdempotencyLease-leaseMargin)
		requireCreateInFlight(t, "before the dead server's lease ends", repeat())
		setKeyLeaseAge(t, pair.database, key, contracts.IdempotencyLease+time.Second)
		for range 2 {
			answer := repeat()
			var edit struct {
				Applied int             `json:"applied"`
				Changed bool            `json:"changed"`
				Token   string          `json:"token"`
				Lost    json.RawMessage `json:"lost_ops"`
			}
			if err := json.Unmarshal(answer.body, &edit); err != nil || answer.status != http.StatusOK ||
				answer.header.Get(contracts.IdempotencyReplayedHeader) != "?1" || edit.Applied != 1 || !edit.Changed ||
				edit.Token == "" || string(edit.Lost) != "null" {
				t.Fatalf("the repeat = %v replayed %q, want the edit's first answer with lost_ops not known", answer,
					answer.header.Get(contracts.IdempotencyReplayedHeader))
			}
		}
		if text, _ := replacement.textAndToken(t, artifactID); strings.Count(text, marker) != 1 {
			t.Fatalf("the document reads %q, want the edit once", text)
		}
	})
}

func requireCommittedKey(t *testing.T, pair *dispatchPair, key string) {
	t.Helper()
	testwait.Eventually(t, "the commit of the write under "+key, func() bool {
		var committed bool
		if err := pair.database.Pool.QueryRow(t.Context(), `
			select exists (select from request_keys where idempotency_key = $1 and committed_at is not null)
		`, key).Scan(&committed); err != nil {
			t.Fatal(err)
		}
		return committed
	})
}

type heldTable struct {
	tx      pgx.Tx
	granted chan error
}

func holdTable(t *testing.T, pair *dispatchPair, table string) heldTable {
	t.Helper()
	held := queueForTable(t, pair, table)
	held.hold(t)
	return held
}

func queueForTable(t *testing.T, pair *dispatchPair, table string) heldTable {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), pair.databaseURL(t))
	if err != nil {
		t.Fatalf("connect to hold %s: %v", table, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin to hold %s: %v", table, err)
	}
	held := heldTable{tx: tx, granted: make(chan error, 1)}
	go func() {
		_, err := tx.Exec(t.Context(), `lock table `+pgx.Identifier{table}.Sanitize()+` in access exclusive mode`)
		held.granted <- err
	}()
	testwait.Eventually(t, "the lock on "+table+" to be asked for", func() bool {
		var asked bool
		if err := pair.database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_locks where pid = $1 and relation = $2::regclass and mode = 'AccessExclusiveLock')
		`, conn.PgConn().PID(), table).Scan(&asked); err != nil {
			t.Fatal(err)
		}
		return asked
	})
	return held
}

func (h heldTable) hold(t *testing.T) {
	t.Helper()
	if err := testwait.Receive(t, "the lock on the table", h.granted); err != nil {
		t.Fatalf("hold the table: %v", err)
	}
}

func (h heldTable) release(t *testing.T) {
	t.Helper()
	if err := h.tx.Rollback(t.Context()); err != nil {
		t.Fatalf("release the table: %v", err)
	}
}
