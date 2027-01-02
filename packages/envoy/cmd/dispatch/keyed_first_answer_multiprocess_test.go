//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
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
		pair, commit := startPairWithAHeldCommit(t)
		const key, path = "priority-killed-after-commit", "/api/v2/priorities"
		content := `{"id":"kept-answer","title":"Keep the first answer","description":"Of a server that died."}`

		commit.arm()
		held := startHeldCall(t, pair.a, path, content, asKeyed(dispatchTestLogin, key))
		commit.await(t)
		requireCommittedKey(t, pair, key)
		held.killServer(t, pair.a, "the priority")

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

type heldCommit struct {
	fault *commitfaulttest.Fault
	done  chan struct{}
}

func startPairWithAHeldCommit(t *testing.T) (*dispatchPair, *heldCommit) {
	t.Helper()
	pair := newPair(t)
	held, ended := &heldCommit{fault: commitfaulttest.New(), done: make(chan struct{})}, make(chan struct{})
	held.fault.AfterCommit = func() {
		close(held.done)
		<-ended
	}
	relay := startConnectionRelayOver(t, pair.databaseURL(t), held.fault.Wrap(nil))
	t.Cleanup(func() { close(ended) })
	pair.a = pair.startProcess(t, map[string]string{"DATABASE_URL": relay.url})
	pair.b = pair.startProcess(t, nil)
	pair.a.waitHealthy(t)
	pair.b.waitHealthy(t)
	return pair, held
}

func (h *heldCommit) arm() {
	h.fault.Arm(commitfaulttest.LostAnswer, "set committed_at = coalesce(committed_at, now())")
}

func (h *heldCommit) await(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the commit of the keyed write, whose server waits for Postgres to answer it", h.done)
}
