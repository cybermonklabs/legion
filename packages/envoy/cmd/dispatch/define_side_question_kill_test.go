package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sideQuestionKillSweepInterval is the maintenance loop's period
// (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL) in the two Dispatch processes the test starts, in
// place of a deployment's minute; the test's own process sets no period. The side question has a
// minute to be answered, so a successor must have passes within that wait; 100 ms gives it those
// passes soon after it starts without changing the side question's own wait.
const sideQuestionKillSweepInterval = 100 * time.Millisecond

// A process killed after a Define commits but before its side question reaches the asking session
// leaves the question for its successor. The listener holds the first process's send without
// reading its frame, and closes that connection only after SIGKILL, so neither a graceful drain
// nor send-error cleanup can settle the question. The successor serves the same database without
// another Define: it sends the question once under the definition's key while its wait is open,
// or clears it when the wait has ended. A completed maintenance pass after the frame arrived, or
// halfway through the wait when no frame arrives, decides when to read the outcome, so a missing
// send fails on the frames, the person's read and the stored row rather than a wait for that send.
//
// Both processes use the same DISPATCH_SIGNING_KEY, as a deployment does: the killed process's
// registry row is still live when its successor starts, and a different key would make that
// successor wait for the row to lapse (processes.Register).
func TestASideQuestionAKilledProcessLeftUnsentIsSentOnceByItsSuccessor(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	// sideQuestionWait is api.sideQuestionWait, declared in internal/dispatch/api/rewrite_define.go,
	// independent of when the delivery sweep considers a question ready to send.
	const sideQuestionWait = time.Minute
	const writer = "s-define-writer"

	database := storetest.Open(t)
	type receivedFrame struct {
		key, session, id, body, mode string
		arrived                      time.Time
	}
	var mu sync.Mutex
	var frames []receivedFrame
	seen := map[string]bool{}
	var answer atomic.Bool
	held := make(chan struct{}, 1)
	release := make(chan struct{})
	letRelease := sync.OnceFunc(func() { close(release) })
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+writer:
			_, _ = fmt.Fprintf(w, `{"session_id":%q,"state":"live","machine_id":"m1","host":"m1","capabilities":["btw","steer"],"roles":[]}`, writer)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			if !answer.Load() {
				select {
				case held <- struct{}{}:
				default:
				}
				// With an unread body, a client's close alone does not cancel r.Context().
				// Hijacking after release closes the connection without reading that body,
				// including the bytes net/http would otherwise discard when the handler ends.
				<-release
				connection, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack the killed process's held send: %v", err)
					return
				}
				_ = connection.Close()
				return
			}
			var send struct {
				TargetSession  string `json:"target_session"`
				IdempotencyKey string `json:"idempotency_key"`
				Payload        string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
				t.Errorf("decode the successor's send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var frame struct {
				Event struct {
					Payload struct {
						ID   string `json:"id"`
						Body string `json:"body"`
					} `json:"payload"`
				} `json:"event"`
				Delivery struct {
					Mode string `json:"mode"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(send.Payload), &frame); err != nil {
				t.Errorf("decode the successor's frame: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			duplicate := seen[send.IdempotencyKey]
			seen[send.IdempotencyKey] = true
			frames = append(frames, receivedFrame{
				key: send.IdempotencyKey, session: send.TargetSession,
				id: frame.Event.Payload.ID, body: frame.Event.Payload.Body, mode: frame.Delivery.Mode,
				arrived: time.Now(),
			})
			count := len(frames)
			mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"event_id":"definition-envelope-%d","recipient":%q,"duplicate":%t}`, count, send.TargetSession, duplicate)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	t.Cleanup(letRelease)
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The table that keeps the drafts.","links":[]}]}`}})
	options := dispatchOptions{
		SigningKey: "define-side-question-kill-key",
		Env: standInGroup(rewriteDefineModel, "anthropic", map[string]string{
			"ENVOY_URL": listener.URL,
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": sideQuestionKillSweepInterval.String(),
			"DISPATCH_TEST_MODEL_URL":                  stand.URL,
		}),
	}
	killed := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	var next *dispatchProcess
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the killed process's output:\n%s", killed.Output.String())
			if next != nil {
				t.Logf("the successor's output:\n%s", next.Output.String())
			}
		}
	})
	killed.waitHealthy(t)
	key, _ := killed.createIssue(t)
	asked := killed.send(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", fmt.Sprintf(`{
		"question":"Should the store keep the drafts for a week?",
		"options":[{"label":"Keep them","description":"A week."},{"label":"Drop them","description":"At once."}],
		"actor":{"kind":"session","id":%q}
	}`, writer), agentBearer())
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(asked.body, &ask); err != nil || asked.status != http.StatusCreated || ask.ID == "" {
		t.Fatalf("open the writer's ask: %v: %s", err, asked)
	}
	posted := make(chan error, 1)
	go func() {
		_, err := killed.trySend(http.MethodPost, "/api/v1/definitions",
			fmt.Sprintf(`{"ask_id":%q,"words":["store"]}`, ask.ID), asUser(dispatchTestLogin))
		posted <- err
	}()

	type definitionRow struct {
		id, writer, question string
		createdAt            time.Time
		claimedAt            *time.Time
	}
	ctx := testwait.Context(t)
	readRow := func() (definitionRow, error) {
		var row definitionRow
		err := database.Pool.QueryRow(ctx, `
			select id::text, coalesce(writer, ''), coalesce(agent_question, ''), created_at, side_question_claimed_at
			from definitions where ask_id = $1::uuid`, ask.ID).Scan(&row.id, &row.writer, &row.question, &row.createdAt, &row.claimedAt)
		return row, err
	}
	type beforeKill struct {
		row  definitionRow
		held bool
	}
	committed := testwait.Until(t, "the ask's committed definition and its send held without reading the frame", func() (withOutput[beforeKill], bool) {
		select {
		case <-killed.Exited:
			t.Fatalf("the first Dispatch exited before the definition's send was held:\n%s", killed.Output.String())
		default:
		}
		row, err := readRow()
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the committed definition: %v", err)
		}
		read := beforeKill{row: row, held: len(held) > 0}
		return readWith(read, killed.Output), err == nil && read.held
	}).read.row
	if committed.writer != writer || committed.question == "" || committed.claimedAt == nil {
		t.Fatalf("the definition before SIGKILL = %+v, want the writer %q and a claimed side question", committed, writer)
	}
	if n := len(stand.Requests()); n != 0 {
		t.Fatalf("the stopped process already made %d model calls, want none while the side question's send is held", n)
	}
	wantKey := "definition:" + committed.id
	if err := killed.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL Dispatch: %v", err)
	}
	<-killed.Exited
	if strings.Contains(killed.Output.String(), "dispatch: send a definition's side question") {
		t.Fatalf("the side question's send ended before SIGKILL; this is not a process killed between the commit and the send:\n%s", killed.Output.String())
	}
	t.Logf("the killed process's Define request ended with: %v", testwait.Receive(t, "the killed process's Define request to end", posted))

	// Age the killed process's definition heartbeat and sending claim. Its
	// successor should claim both without waiting for their real windows.
	const agedBy = dispatchenvoy.CallWindow + time.Second
	if err := database.Pool.QueryRow(ctx, `
		update definitions set created_at = created_at - make_interval(secs => $2),
			heartbeat_at = now() - interval '20 seconds', started_at = now() - interval '20 seconds',
			side_question_claimed_at = now() - interval '20 seconds'
		where id = $1::uuid
		returning created_at`, committed.id, agedBy.Seconds()).Scan(&committed.createdAt); err != nil {
		t.Fatalf("age definition %s by %s, past the listener client's window: %v", committed.id, agedBy, err)
	}

	answer.Store(true)
	letRelease()
	next = startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	next.waitHealthy(t)
	healthyAt := time.Now()
	definitionFrames := func() []receivedFrame {
		mu.Lock()
		defer mu.Unlock()
		var matching []receivedFrame
		for _, frame := range frames {
			if frame.id == committed.id || frame.key == wantKey {
				matching = append(matching, frame)
			}
		}
		return matching
	}
	qualifying := testwait.Until(t, "a completed maintenance pass after the side question arrived, or halfway through its wait and one sweep after the successor became healthy", func() (withOutput[time.Time], bool) {
		select {
		case <-next.Exited:
			t.Fatalf("the successor exited before the qualifying maintenance pass:\n%s", next.Output.String())
		default:
		}
		received := definitionFrames()
		var latest time.Time
		for line := range strings.Lines(next.Output.String()) {
			if strings.Contains(line, `msg="dispatch: delivery sweep failed"`) {
				t.Fatalf("delivery sweep failed before the qualifying pass: %s", line)
			}
			if !holdsAll(line, `msg="dispatch duty: leased pass ran"`, "lease=suggestion-outcomes") {
				continue
			}
			stamp, _ := horizontest.Field(line, "due")
			due, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				t.Fatalf("read the completed maintenance pass's due: %v: %s", err, line)
			}
			latest = due
			afterFrame := len(received) > 0 && due.After(received[0].arrived)
			halfway := !due.Before(committed.createdAt.Add(sideQuestionWait/2)) && !due.Before(healthyAt.Add(sideQuestionKillSweepInterval))
			if afterFrame || halfway {
				return readWith(due, next.Output), true
			}
		}
		return readWith(latest, next.Output), false
	}).read

	received := definitionFrames()
	read, readErr := next.trySend(http.MethodGet, "/api/v1/definitions/"+committed.id, "", asUser(dispatchTestLogin))
	var defined struct {
		ID    string `json:"id"`
		Agent struct {
			State    string `json:"state"`
			Session  string `json:"session"`
			Question string `json:"question"`
		} `json:"agent"`
	}
	decodeErr := json.Unmarshal(read.body, &defined)
	row, rowErr := readRow()
	until := committed.createdAt.Add(sideQuestionWait)
	wantState := "waiting"
	if !qualifying.Before(until) {
		wantState = "unanswered"
	}
	readable := readErr == nil && read.status == http.StatusOK && decodeErr == nil && defined.ID == committed.id &&
		rowErr == nil && row.id == committed.id && row.createdAt.Equal(committed.createdAt)
	sent := readable && len(received) == 1 && received[0].key == wantKey &&
		received[0].session == writer && received[0].id == committed.id && received[0].mode == "btw" && received[0].body == committed.question &&
		defined.Agent.State == wantState && defined.Agent.Session == writer && defined.Agent.Question == committed.question &&
		row.writer == writer && row.question == committed.question
	cleared := readable && !qualifying.Before(until) && len(received) == 0 && row.writer == "" && row.question == "" &&
		defined.Agent.State == "none" && defined.Agent.Session == "" && defined.Agent.Question == ""
	branch := "sent"
	if cleared {
		branch = "cleared"
	}
	if !sent && !cleared {
		t.Fatalf("the successor neither sent the side question once nor cleared it after its wait: frames=%+v; GET=%s decoded=%+v request_error=%v decode_error=%v; row=%+v row_error=%v; created_at=%s successor_healthy=%s qualifying_due=%s wait_until=%s",
			received, read, defined, readErr, decodeErr, row, rowErr,
			committed.createdAt.Format(time.RFC3339Nano), healthyAt.Format(time.RFC3339Nano), qualifying.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	}
	testwait.Until(t, "the successor defines the words", func() (string, bool) {
		var meaning, failure string
		err := database.Pool.QueryRow(ctx, `
			select coalesce(definitions->0->>'meaning', ''), coalesce(failure, '')
			from definitions where id = $1::uuid`, committed.id).Scan(&meaning, &failure)
		if err != nil {
			t.Fatalf("read the recovered definition: %v", err)
		}
		if failure != "" {
			t.Fatalf("the recovered definition failed: %s", failure)
		}
		return meaning, meaning == "The table that keeps the drafts."
	})
	if row, err := readRow(); err != nil || row.claimedAt != nil {
		t.Fatalf("the successor did not settle the sending claim: %+v, %v", row, err)
	}
	if n := len(stand.Requests()); n != 1 {
		t.Fatalf("the successor made %d model calls, want one", n)
	}
	t.Logf("the successor's side question was %s: created_at=%s successor_healthy=%s qualifying_due=%s wait_until=%s",
		branch, committed.createdAt.Format(time.RFC3339Nano), healthyAt.Format(time.RFC3339Nano), qualifying.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
}
