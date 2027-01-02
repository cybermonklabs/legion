package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sideQuestionKillSweepInterval = 100 * time.Millisecond

func TestASideQuestionAKilledProcessLeftUnsentIsSentOnceByItsSuccessor(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	const sideQuestionWait = time.Minute
	const writer = "s-define-writer"

	database := storetest.Open(t)
	type receivedFrame struct {
		key, session, id, body, mode string
		arrived                      time.Time
	}
	var mu sync.Mutex
	arrived := map[string]time.Time{}
	var answer atomic.Bool
	held := make(chan struct{}, 1)
	release := make(chan struct{})
	letRelease := sync.OnceFunc(func() { close(release) })
	asked := envoytest.Live(writer, "", "btw", "steer")
	asked.MachineID, asked.Host = "m1", "m1"
	listener := startBusEnvoy(t, asked)
	listener.Before(func(ctx context.Context, call envoytest.Call) error {
		if call.Ask != envoytest.AskResolve {
			return nil
		}
		if answer.Load() {
			mu.Lock()
			defer mu.Unlock()
			arrived[call.Send.EventID] = time.Now()
			return nil
		}
		select {
		case held <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return envoytest.Unanswered("the process that asked is gone")
	})
	received := func() []receivedFrame {
		sends := listener.Sends()
		type frame struct {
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
		frames := make([]receivedFrame, len(sends))
		mu.Lock()
		defer mu.Unlock()
		for i, sent := range envoytest.Frames[frame](t, sends) {
			frames[i] = receivedFrame{
				key: sends[i].Key, session: sends[i].Session,
				id: sent.Event.Payload.ID, body: sent.Event.Payload.Body, mode: sent.Delivery.Mode,
				arrived: arrived[sends[i].EventID],
			}
		}
		return frames
	}
	t.Cleanup(letRelease)
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"definitions":[{"words":"store","meaning":"The table that keeps the drafts.","links":[]}]}`}})
	env := listener.env()
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = sideQuestionKillSweepInterval.String()
	env["DISPATCH_TEST_MODEL_URL"] = stand.URL
	options := dispatchOptions{
		NATSURL:    listener.natsURL,
		SigningKey: "define-side-question-kill-key",
		Env:        standInGroup(rewriteDefineModel, "anthropic", env),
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
	opened := killed.send(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", fmt.Sprintf(`{
		"question":"Should the store keep the drafts for a week?",
		"options":[{"label":"Keep them","description":"A week."},{"label":"Drop them","description":"At once."}],
		"actor":{"kind":"session","id":%q}
	}`, writer), agentBearer())
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(opened.body, &ask); err != nil || opened.status != http.StatusCreated || ask.ID == "" {
		t.Fatalf("open the writer's ask: %v: %s", err, opened)
	}
	posted := make(chan error, 1)
	go func() {
		_, err := killed.trySend(http.MethodPost, "/api/v2/definitions",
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
		sent := len(held) > 0
		row, err := readRow()
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the committed definition: %v", err)
		}
		read := beforeKill{row: row, held: sent}
		return readWith(read, killed.Output), err == nil && read.held
	}).read.row
	if committed.writer != writer || committed.question == "" || committed.claimedAt == nil {
		t.Fatalf("the definition before SIGKILL = %+v, want the writer %q and a claimed side question", committed, writer)
	}
	wantKey := "definition:" + committed.id
	killed.awaitLinesQueuedSoFar(t)
	if err := killed.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL Dispatch: %v", err)
	}
	<-killed.Exited
	if n := len(stand.Requests()); n != 0 {
		t.Fatalf("the killed process made %d model calls, want none", n)
	}
	if strings.Contains(killed.Output.String(), "dispatch: send a definition's side question") {
		t.Fatalf("the side question's send ended before SIGKILL; this is not a process killed between the commit and the send:\n%s", killed.Output.String())
	}
	t.Logf("the killed process's Define request ended with: %v", testwait.Receive(t, "the killed process's Define request to end", posted))

	const agedBy = dispatchenvoy.CallWindow + time.Second
	if err := database.Pool.QueryRow(ctx, `
		update definitions set created_at = created_at - make_interval(secs => $2),
			heartbeat_at = now() - interval '20 seconds', started_at = now() - interval '20 seconds',
			side_question_claimed_at = now() - interval '20 seconds'
		where id = $1::uuid
		returning created_at`, committed.id, agedBy.Seconds()).Scan(&committed.createdAt); err != nil {
		t.Fatalf("age definition %s by %s, past the window of a call to Envoy: %v", committed.id, agedBy, err)
	}

	answer.Store(true)
	letRelease()
	next = startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	next.waitHealthy(t)
	healthyAt := time.Now()
	definitionFrames := func() []receivedFrame {
		var matching []receivedFrame
		for _, frame := range received() {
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
		matching := definitionFrames()
		var latest time.Time
		passRan := logLine("dispatch duty: leased pass ran", "lease", "suggestion-outcomes")
		for _, line := range next.serverLines() {
			if line.Message == "dispatch: delivery sweep failed" {
				t.Fatalf("delivery sweep failed before the qualifying pass: %s", line.Raw)
			}
			if !passRan.holds(line) {
				continue
			}
			stamp, _ := line.Field("due")
			due, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				t.Fatalf("read the completed maintenance pass's due: %v: %s", err, line.Raw)
			}
			latest = due
			afterFrame := len(matching) > 0 && due.After(matching[0].arrived)
			halfway := !due.Before(committed.createdAt.Add(sideQuestionWait/2)) && !due.Before(healthyAt.Add(sideQuestionKillSweepInterval))
			if afterFrame || halfway {
				return readWith(due, next.Output), true
			}
		}
		return readWith(latest, next.Output), false
	}).read

	matching := definitionFrames()
	read, readErr := next.trySend(http.MethodGet, "/api/v2/definitions/"+committed.id, "", asUser(dispatchTestLogin))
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
	sent := readable && len(matching) == 1 && matching[0].key == wantKey &&
		matching[0].session == writer && matching[0].id == committed.id && matching[0].mode == "btw" && matching[0].body == committed.question &&
		defined.Agent.State == wantState && defined.Agent.Session == writer && defined.Agent.Question == committed.question &&
		row.writer == writer && row.question == committed.question
	cleared := readable && !qualifying.Before(until) && len(matching) == 0 && row.writer == "" && row.question == "" &&
		defined.Agent.State == "none" && defined.Agent.Session == "" && defined.Agent.Question == ""
	branch := "sent"
	if cleared {
		branch = "cleared"
	}
	if !sent && !cleared {
		t.Fatalf("the successor neither sent the side question once nor cleared it after its wait: frames=%+v; GET=%s decoded=%+v request_error=%v decode_error=%v; row=%+v row_error=%v; created_at=%s successor_healthy=%s qualifying_due=%s wait_until=%s",
			matching, read, defined, readErr, decodeErr, row, rowErr,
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
