package api

// going_run_stream_test.go holds a run's life as History and its stream meet it: a conversation is
// deleted whole once its newest run is seven days old, and a stream of a run's events resumes from
// a reader's last sequence and refuses a reader past its bound.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// conversationRun records an ended run of login's, started age ago, following continues in its
// conversation, or the first of a conversation of its own where continues is empty, with a step,
// an event, a grant, a plan with one row and a landing of its own, and answers its id.
func (rig goingAgentRig) conversationRun(t *testing.T, login, words, continues string, age time.Duration) string {
	t.Helper()
	id := uuid.NewString()
	var follows *string
	if continues != "" {
		follows = &continues
	}
	rig.exec(t, `
		insert into going_runs (id, author_login, words, conversation_id, continues, level, mode, state, shape, created_at, finished_at)
		values ($1::uuid, $2, $3, coalesce((select coalesce(conversation_id, id) from going_runs where id = $4::uuid), $1::uuid), $4::uuid,
		  'standard', 'ask', 'done', $5, now() - $6::interval, now() - $6::interval)
	`, id, login, words, follows, goingRunShape, age.String())
	rig.exec(t, `insert into going_run_steps (run_id, step, kind, body, note) values ($1::uuid, 1, 'model', '{}'::jsonb, 'a step')`, id)
	rig.exec(t, `insert into going_run_events (run_id, sequence, name, data) values ($1::uuid, 1, 'text', '{}'::jsonb)`, id)
	rig.exec(t, `insert into going_run_grants (run_id, kind, login) values ($1::uuid, 'header', $2)`, id, login)
	rig.exec(t, `insert into going_plans (run_id, plan, state) values ($1::uuid, 1, 'done')`, id)
	rig.exec(t, `insert into going_plan_rows (run_id, plan, row, change, state) values ($1::uuid, 1, 0, '{}'::jsonb, 'done')`, id)
	rig.exec(t, `
		insert into going_landings (run_id, phase, step, call, request, method, path, body_digest, answer)
		values ($1::uuid, 'do', 1, 1, 1, 'POST', '/api/v1/issues/DEMO-1/comments', 'digest', '{}'::jsonb)
	`, id)
	return id
}

// goingRunHeld counts what the store holds of run: its row, and its steps, events, grants, plans,
// plan rows and landings together.
func (rig goingAgentRig) goingRunHeld(t *testing.T, run string) (row, below int) {
	t.Helper()
	row = rig.count(t, `select count(*) from going_runs where id = $1::uuid`, run)
	below = rig.count(t, `
		select (select count(*) from going_run_steps where run_id = $1::uuid) + (select count(*) from going_run_events where run_id = $1::uuid)
		  + (select count(*) from going_run_grants where run_id = $1::uuid) + (select count(*) from going_plans where run_id = $1::uuid)
		  + (select count(*) from going_plan_rows where run_id = $1::uuid) + (select count(*) from going_landings where run_id = $1::uuid)
	`, run)
	return row, below
}

// TestAConversationIsDeletedWhole: the sweep deletes a conversation whole, every run of it with
// its steps, events, grant, plans and landings, once its newest run is seven days old; and a
// follow-up's earlier run is kept, with everything below it, while the conversation's newest run
// is younger than seven days, so History lists the conversation whole and the earlier run reads.
func TestAConversationIsDeletedWhole(t *testing.T) {
	t.Parallel()
	rig := newGoingAgentRig(t, nil)
	rig.served.deps.Identity = headerIdentity(rig.database)
	const day = 24 * time.Hour
	keptFirst := rig.conversationRun(t, "alice", "asked eight days ago", "", 8*day)
	keptNext := rig.conversationRun(t, "alice", "followed up yesterday", keptFirst, day)
	alone := rig.conversationRun(t, "alice", "asked eight days ago, never followed up", "", 8*day)
	oldFirst := rig.conversationRun(t, "alice", "asked nine days ago", "", 9*day)
	oldNext := rig.conversationRun(t, "alice", "followed up eight days ago", oldFirst, 8*day)

	if err := sweepGoingRuns(context.Background(), rig.database.Pool); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	for name, run := range map[string]string{"the earlier run": keptFirst, "the follow-up": keptNext} {
		if row, below := rig.goingRunHeld(t, run); row != 1 || below != 6 {
			t.Errorf("%s of the conversation whose newest run is a day old holds %d rows and %d below them, want 1 and 6", name, row, below)
		}
	}
	if response := dispatchRequest(t, rig.mux, http.MethodGet, "/api/v1/going/runs/"+keptFirst, nil, "alice"); response.Code != http.StatusOK {
		t.Errorf("GET the earlier run 8 days old answered %d %s, want 200 while its conversation is listed", response.Code, response.Body.String())
	}
	page := goingHistory(t, rig.mux, "alice", "")
	if len(page.Rows) != 1 || page.Rows[0].ID != keptFirst || len(page.Rows[0].Runs) != 2 ||
		page.Rows[0].Runs[0].ID != keptNext || page.Rows[0].Runs[1].ID != keptFirst {
		t.Errorf("History lists %+v, want the one conversation %s with its follow-up and its earlier run", page.Rows, keptFirst)
	}
	for name, run := range map[string]string{
		"the run of a conversation of its own": alone, "the earlier run of the old conversation": oldFirst, "its follow-up": oldNext,
	} {
		if row, below := rig.goingRunHeld(t, run); row != 0 || below != 0 {
			t.Errorf("%s, 8 days old and newest of its conversation, holds %d rows and %d below them, want none", name, row, below)
		}
	}
}

// goingStreamFrame is one frame a stream of a run's events wrote: its id, its name and its data.
type goingStreamFrame struct {
	id, name, data string
}

// goingRunStream is one open stream of a run's events: its frames as the server writes them,
// closed when the stream ends, and close, which ends it from the reader's side.
type goingRunStream struct {
	frames <-chan goingStreamFrame
	close  func()
}

// openGoingRunStream opens GET /api/v1/going/runs/{run}/events on server as login, resuming after
// last where it is set, and answers the status with the stream, or the refusal's code.
func openGoingRunStream(t *testing.T, server *httptest.Server, run, login, last string) (int, string, goingRunStream) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/going/runs/"+run+"/events", nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", login)
	if last != "" {
		request.Header.Set("Last-Event-ID", last)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		cancel()
		t.Fatalf("open the stream of %s: %v", run, err)
	}
	if response.StatusCode != http.StatusOK {
		var refusal refusalAnswer
		_ = json.NewDecoder(response.Body).Decode(&refusal)
		_ = response.Body.Close()
		cancel()
		return response.StatusCode, refusal.Code, goingRunStream{}
	}
	frames := make(chan goingStreamFrame, 64)
	go func() {
		defer close(frames)
		defer response.Body.Close()
		reader := bufio.NewReader(response.Body)
		var frame goingStreamFrame
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if frame.take(strings.TrimSuffix(line, "\n")) {
				if frame.name != "" {
					frames <- frame
				}
				frame = goingStreamFrame{}
			}
		}
	}()
	testcleanup.Add(t, cancel)
	return http.StatusOK, "", goingRunStream{frames: frames, close: cancel}
}

// take reads one line of a stream's frame into f, and reports whether the line ends the frame: the
// empty line after it.
func (f *goingStreamFrame) take(line string) bool {
	switch {
	case line == "":
		return true
	case strings.HasPrefix(line, "id: "):
		f.id = strings.TrimPrefix(line, "id: ")
	case strings.HasPrefix(line, "event: "):
		f.name = strings.TrimPrefix(line, "event: ")
	case strings.HasPrefix(line, "data: "):
		f.data = strings.TrimPrefix(line, "data: ")
	}
	return false
}

// next is the stream's next frame, which must come within within.
func (s goingRunStream) next(t *testing.T, within time.Duration, what string) goingStreamFrame {
	t.Helper()
	select {
	case frame, open := <-s.frames:
		if !open {
			t.Fatalf("the stream ended before %s", what)
		}
		return frame
	case <-time.After(within):
		t.Fatalf("%s did not come within %s", what, within)
		return goingStreamFrame{}
	}
}

// TestTheRunStreamResumes: a stream of a run's events writes each frame the run stores, as it
// stores it, woken by the run's NOTIFY well before its own re-read, whatever form of the run's id
// the writer named it by; a reader that drops and comes back with its Last-Event-ID is written the
// frames after it and none before; past 4 streams of one run the next is refused 429
// GOING_RUN_READERS_FULL, and once one closes another is admitted; and the run's Stop ends every
// stream with the run's end frame.
func TestTheRunStreamResumes(t *testing.T) {
	t.Parallel()
	rig := newGoingAgentRig(t, nil)
	rig.served.deps.Identity = headerIdentity(rig.database)
	server := httptest.NewServer(rig.mux)
	testcleanup.Add(t, server.Close)
	// At a shape no build reads, so nothing claims it while the streams read it.
	run := rig.queued(t, "alice", goingRunShape+1, "a run the streams read")
	stored := 0
	// store appends count frames to the run its writer names id.
	store := func(t *testing.T, id string, count int) {
		t.Helper()
		ctx := context.Background()
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		frames := make([]agentwire.Frame, 0, count)
		for range count {
			stored++
			frames = append(frames, agentwire.Frame{Name: "text", Data: json.RawMessage(fmt.Sprintf(`{"n": %d}`, stored))})
		}
		if err := appendGoingRunFrames(ctx, tx, id, frames); err != nil {
			t.Fatalf("store frames: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	read := func(t *testing.T, stream goingRunStream, within time.Duration, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if frame := stream.next(t, within, "frame "+id); frame.id != id || frame.name != "text" {
				t.Fatalf("the stream wrote the frame %+v, want frame %s", frame, id)
			}
		}
	}

	t.Run("a reader resumes from its last sequence", func(t *testing.T) {
		store(t, run, 3)
		status, code, first := openGoingRunStream(t, server, run, "alice", "")
		if status != http.StatusOK {
			t.Fatalf("the stream answered %d %s", status, code)
		}
		read(t, first, 5*time.Second, "1", "2", "3")
		store(t, run, 1)
		// Woken by the run's NOTIFY, well before the stream would read again of itself.
		read(t, first, goingRunStreamCheck/3, "4")
		first.close()
		store(t, run, 2)
		status, code, again := openGoingRunStream(t, server, run, "alice", "4")
		if status != http.StatusOK {
			t.Fatalf("the stream resumed after 4 answered %d %s", status, code)
		}
		read(t, again, 5*time.Second, "5", "6")
		again.close()
	})

	t.Run("a writer that names the run in capitals wakes its stream", func(t *testing.T) {
		status, code, stream := openGoingRunStream(t, server, run, "alice", fmt.Sprint(stored))
		if status != http.StatusOK {
			t.Fatalf("the stream answered %d %s", status, code)
		}
		// Stored once the stream waits for the run's next frame, so only a NOTIFY wakes it.
		goingEventually(t, "the stream to wait for the run's next frame", func() bool {
			rig.served.goingRunEvents.mu.Lock()
			defer rig.served.goingRunEvents.mu.Unlock()
			return rig.served.goingRunEvents.runs[run] != nil
		})
		store(t, strings.ToUpper(run), 1)
		// Woken by the run's NOTIFY, which names the run as its stream waits on it.
		read(t, stream, goingRunStreamCheck/3, fmt.Sprint(stored))
		stream.close()
	})

	t.Run("the fifth reader of a run is refused", func(t *testing.T) {
		goingEventually(t, "the streams of the row before to close", func() bool {
			rig.served.goingReaders.mu.Lock()
			defer rig.served.goingReaders.mu.Unlock()
			return rig.served.goingReaders.byRun[run] == 0
		})
		var open []goingRunStream
		for reader := 1; reader <= goingReadersPerRun; reader++ {
			status, code, stream := openGoingRunStream(t, server, run, "alice", fmt.Sprint(stored))
			if status != http.StatusOK {
				t.Fatalf("reader %d of the run answered %d %s, want 200", reader, status, code)
			}
			open = append(open, stream)
		}
		if status, code, _ := openGoingRunStream(t, server, run, "alice", ""); status != http.StatusTooManyRequests || code != apicode.GoingRunReadersFull.V1Name() {
			t.Fatalf("the fifth reader of the run answered %d %s, want 429 %s", status, code, apicode.GoingRunReadersFull.V1Name())
		}
		open[0].close()
		goingEventually(t, "a reader admitted once one closed", func() bool {
			status, _, stream := openGoingRunStream(t, server, run, "alice", fmt.Sprint(stored))
			if status == http.StatusOK {
				open[0] = stream
				return true
			}
			return false
		})
		if response := dispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/going/runs/"+run+"/stop", nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("stop the run answered %d %s", response.Code, response.Body.String())
		}
		for index, stream := range open {
			frame := stream.next(t, goingRunStreamCheck/3, fmt.Sprintf("reader %d's end frame", index+1))
			var end agentwire.EndFrame
			if frame.name != agentwire.FrameEnd || json.Unmarshal([]byte(frame.data), &end) != nil || end.State != agentwire.StateStopped || end.Reason != goingStoppedByPerson {
				t.Errorf("reader %d was written %+v after the stop, want the end frame of the stopped run", index+1, frame)
			}
			select {
			case _, more := <-stream.frames:
				if more {
					t.Errorf("reader %d's stream went on past the run's end", index+1)
				}
			case <-time.After(goingRunStreamCheck / 3):
				t.Errorf("reader %d's stream did not end within %s of the run's end frame", index+1, goingRunStreamCheck/3)
			}
		}
	})
}

func TestAnUnavailableAgentRunIsCreatedFailedWithItsTerminalFrame(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		answerer Answerer
		reason   string
	}{
		"no answerer":              {reason: contracts.GoingErrorNoModelConfigured},
		"endpoint quota unknown":   {answerer: &fakeAnswerer{}, reason: contracts.GoingErrorAgentUnavailable + ": DISPATCH_CHAT_TOKENS_PER_MINUTE is missing or invalid. Set it to the chat model's tokens a minute"},
		"server quarter too small": {answerer: &fakeAnswerer{}, reason: contracts.GoingErrorAgentUnavailable + ": DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE=2000 leaves a 25% share of 500, not more than the least charge 1000. Set it to at least 4004"},
	} {
		t.Run(name, func(t *testing.T) {
			options := testServerOptions{answerer: row.answerer}
			if row.answerer != nil {
				options.agentUnavailable = row.reason
			}
			handler, database, _, served := newRegisteredTestServer(t, options)
			watch, err := database.Pool.Dedicated(t.Context(), "unavailable-run-notifications")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = watch.Close(context.Background()) })
			if _, err := watch.Exec(t.Context(), "listen "+GoingRunsChannel); err != nil {
				t.Fatal(err)
			}
			var capability struct {
				ModelConfigured  bool   `json:"model_configured"`
				AgentUnavailable string `json:"agent_unavailable"`
			}
			if err := json.Unmarshal([]byte(readGoingCapability(t, handler)), &capability); err != nil {
				t.Fatal(err)
			}
			reason := contracts.GoingErrorNoModelConfigured
			if row.answerer != nil {
				reason = capability.AgentUnavailable
			}
			if capability.ModelConfigured != (row.answerer != nil) || reason != row.reason {
				t.Fatalf("capability = %+v, want reason %q", capability, row.reason)
			}
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/going/runs",
				map[string]any{"words": "what changed?", "mode": goingModeAsk}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
			run := decodeBody[goingRun](t, response)
			if run.State != agentwire.StateFailed || run.StopReason == nil || *run.StopReason != reason || run.FinishedAt == nil {
				t.Fatalf("created run = %+v, want failed with %q and a finish time", run, reason)
			}
			read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/runs/"+run.ID, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("read: status=%d body=%s", read.Code, read.Body.String())
			}
			stored := decodeBody[goingRun](t, read)
			if stored.State != agentwire.StateFailed || stored.StopReason == nil || *stored.StopReason != reason || stored.FinishedAt == nil {
				t.Fatalf("stored run = %+v, want failed with %q", stored, reason)
			}
			stream := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/runs/"+run.ID+"/events", nil, "alice")
			if stream.Code != http.StatusOK {
				t.Fatalf("stream: status=%d body=%s", stream.Code, stream.Body.String())
			}
			var frames []goingStreamFrame
			var frame goingStreamFrame
			for _, line := range strings.Split(stream.Body.String(), "\n") {
				if frame.take(line) && frame.name != "" {
					frames = append(frames, frame)
					frame = goingStreamFrame{}
				}
			}
			if len(frames) != 1 || frames[0].id != "1" || frames[0].name != agentwire.FrameEnd {
				t.Fatalf("stream = %q, want the one terminal frame", stream.Body.String())
			}
			var end agentwire.EndFrame
			if err := json.Unmarshal([]byte(frames[0].data), &end); err != nil || end.State != agentwire.StateFailed || end.Reason != reason {
				t.Fatalf("terminal frame = %+v, want failed with %q: %v", end, reason, err)
			}
			listener := &AgentListener{s: served}
			if claimed, err := listener.claimOne(t.Context(), "unavailable-worker", []string{run.ID}, 0); err != nil || claimed != nil {
				t.Errorf("worker claim = %+v, %v, want no run", claimed, err)
			}
			const barrier = "unavailable-run-notification-barrier"
			if _, err := watch.Exec(t.Context(), "select pg_notify($1, $2)", GoingRunsChannel, barrier); err != nil {
				t.Fatal(err)
			}
			for {
				notification, err := watch.WaitForNotification(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if notification.Payload == barrier {
					break
				}
				t.Errorf("an unavailable run notified a worker: %+v", notification)
			}
		})
	}
}

// TestEveryAgentWorkerHandoffEndsUnavailableWorkAtomically covers each production hand-off.
// Negative control for every hand-off row: bypass queueGoingRuns' nonempty-reason branch.
// The unavailable rows must then fail because no terminal-frame insert was attempted.
// They also check the failed state, exact reason and finite stream. Healthy work stays claimable.
func TestEveryAgentWorkerHandoffEndsUnavailableWorkAtomically(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"new run", "new issue", "follow-up", "continue", "approve", "revise",
		"hello recovery", "exit recovery", "shutdown recovery", "reject on server",
	} {
		t.Run(path, func(t *testing.T) {
			for _, availability := range []struct {
				name, reason string
				noAnswerer   bool
			}{
				{name: "healthy"},
				{name: "no answerer", reason: contracts.GoingErrorNoModelConfigured, noAnswerer: true},
				{name: "unknown quota", reason: contracts.GoingErrorAgentUnavailable + ": DISPATCH_CHAT_TOKENS_PER_MINUTE is missing or is not a positive integer"},
				{name: "small quarter", reason: contracts.GoingErrorAgentUnavailable + ": the server quarter cannot serve its least call"},
			} {
				t.Run(availability.name, func(t *testing.T) {
					ctx := t.Context()
					handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: &fakeAnswerer{}})
					served.deps.Identity = headerIdentity(database)
					rig := goingAgentRig{goingWritesRig: goingWritesRig{mux: handler, served: served, database: database}}
					listener := &AgentListener{s: served, instances: map[string]bool{"prior": true}, suspects: map[string]bool{}}
					var run, parent string
					var plan goingPlanAnswer
					input := map[string]any{"words": "What changed?", "mode": goingModeAsk}
					create := func(body any) (goingRun, error) {
						response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/going/runs", body, "alice")
						if response.Code != http.StatusCreated {
							return goingRun{}, fmt.Errorf("create: status=%d body=%s", response.Code, response.Body.String())
						}
						return decodeBody[goingRun](t, response), nil
					}
					isPlan := path == "approve" || path == "revise" || path == "reject on server"
					isRecovery := path == "hello recovery" || path == "exit recovery" || path == "shutdown recovery"
					if path == "follow-up" || path == "continue" || isPlan || isRecovery {
						started, err := create(input)
						if err != nil {
							t.Fatal(err)
						}
						run = started.ID
						claimed, err := listener.claimOne(ctx, "prior", []string{run}, 0)
						if err != nil || claimed == nil {
							t.Fatalf("prepare claim = %+v, %v", claimed, err)
						}
						if isPlan {
							issue := createInteractionIssue(t, handler, "DEMO", "The original title", "Context\n").Key
							arguments, err := json.Marshal(retitle(issue, "The approved title"))
							if err != nil {
								t.Fatal(err)
							}
							result := listener.runCall(ctx, agentwire.CallRequest{
								Run: run, LeaseToken: claimed.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan,
								Proposal: &agentwire.PlanProposal{Summary: "Retitle the issue.", Changes: []agentwire.PlanChange{
									{Tool: "dispatch_issue_update", Arguments: arguments},
								}},
							})
							if result.refusal != nil {
								t.Fatalf("prepare plan: %v", result.refusal)
							}
							if _, refusal := listener.end(ctx, agentwire.EndRequest{Run: run, LeaseToken: claimed.LeaseToken, State: agentwire.StateWaiting}); refusal != nil {
								t.Fatalf("prepare waiting run: %v", refusal)
							}
							response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/runs/"+run+"/plan", nil, "alice")
							if response.Code != http.StatusOK {
								t.Fatalf("read waiting plan: status=%d body=%s", response.Code, response.Body.String())
							}
							plan = decodeBody[goingPlanAnswer](t, response)
						} else if !isRecovery {
							if _, refusal := listener.end(ctx, agentwire.EndRequest{
								Run: run, LeaseToken: claimed.LeaseToken, State: agentwire.StateStopped,
								Reason: "BOUND: the run reached its bound", Offers: []string{agentwire.OfferContinue},
							}); refusal != nil {
								t.Fatalf("prepare ended run: %v", refusal)
							}
							parent, run = run, ""
							input["continues"] = parent
							if path == "continue" {
								input["words"], input["level"] = "Continue", "deep"
							} else {
								input["words"] = "What about the next issue?"
							}
						}
					}
					if path == "new issue" {
						input["kind"], input["level"] = agentwire.RunNewIssue, "fast"
					}
					// Preparation used an available server. The resumed paths now see the
					// configuration of the server receiving the hand-off, not the old agent's.
					served.deps.AgentUnavailable = availability.reason
					if availability.noAnswerer {
						served.deps.Answerer = nil
					}
					var capability struct {
						ModelConfigured  bool   `json:"model_configured"`
						AgentUnavailable string `json:"agent_unavailable"`
					}
					if err := json.Unmarshal([]byte(readGoingCapability(t, handler)), &capability); err != nil {
						t.Fatal(err)
					}
					reason := capability.AgentUnavailable
					if !capability.ModelConfigured {
						reason = contracts.GoingErrorNoModelConfigured
					}
					if reason != availability.reason {
						t.Fatalf("capability reason = %q, want %q", reason, availability.reason)
					}
					watch, err := database.Pool.Dedicated(ctx, "handoff-notifications")
					if err != nil {
						t.Fatal(err)
					}
					testcleanup.Add(t, func() { _ = watch.Close(context.Background()) })
					if _, err := watch.Exec(ctx, "listen "+GoingRunsChannel); err != nil {
						t.Fatal(err)
					}
					act := func() error {
						switch path {
						case "approve", "revise", "reject on server":
							verb := path
							if path == "reject on server" {
								verb = "reject"
							}
							body := map[string]any{"plan": plan.Plan}
							if path == "approve" {
								body["version"] = plan.Version
							} else if path == "revise" {
								body["words"] = "Propose a smaller change."
							}
							response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/going/runs/"+run+"/plan/"+verb, body, "alice")
							if response.Code != http.StatusOK {
								return fmt.Errorf("%s: status=%d body=%s", verb, response.Code, response.Body.String())
							}
							answered := decodeBody[goingPlanAnswer](t, response)
							want := "rejected"
							if path == "approve" {
								want = "approved"
							}
							if answered.State != want || len(answered.Rows) != 1 {
								t.Fatalf("answered plan = %+v, want %s with its row", answered, want)
							}
						case "hello recovery":
							answer, refusal := listener.hello(ctx, agentwire.HelloRequest{Instance: "next"})
							if refusal != nil {
								return refusal
							}
							if answer.Freed != 1 {
								t.Fatalf("hello freed %d runs, want 1", answer.Freed)
							}
						case "exit recovery", "shutdown recovery":
							stopping := path == "shutdown recovery"
							alone, err := listener.AgentExited(ctx, stopping)
							if err != nil {
								return err
							}
							if alone != !stopping {
								t.Fatalf("alone = %t, stopping = %t", alone, stopping)
							}
						default:
							started, err := create(input)
							if err != nil {
								return err
							}
							run = started.ID
							if parent != "" && (started.Conversation != parent || started.Continues == nil || *started.Continues != parent) {
								t.Fatalf("follow-up = %+v, want conversation and continues %s", started, parent)
							}
							if path == "continue" && started.Level != "deep" {
								t.Fatalf("Continue level = %s, want deep", started.Level)
							}
						}
						return nil
					}
					if reason != "" {
						// A refused terminal-frame insert must roll back the hand-off, including
						// the plan answer, person step, grant and run creation.
						snapshot := func() string {
							t.Helper()
							var held string
							if err := database.Pool.QueryRow(ctx, `
								select jsonb_build_object(
								  'runs', (select jsonb_agg(to_jsonb(r) order by id) from going_runs r),
								  'plans', (select jsonb_agg(to_jsonb(p) order by run_id, plan) from going_plans p),
								  'rows', (select jsonb_agg(to_jsonb(r) order by run_id, plan, row) from going_plan_rows r),
								  'steps', (select jsonb_agg(to_jsonb(s) order by run_id, step) from going_run_steps s),
								  'frames', (select jsonb_agg(to_jsonb(e) order by run_id, sequence) from going_run_events e),
								  'grants', (select jsonb_agg(to_jsonb(g) order by run_id) from going_run_grants g)
								)::text
							`).Scan(&held); err != nil {
								t.Fatal(err)
							}
							return held
						}
						before := snapshot()
						rig.exec(t, `
							create function refuse_handoff_end() returns trigger language plpgsql as $$
							begin
							  if new.name = 'end' then raise exception 'the test refuses the terminal frame'; end if;
							  return new;
							end $$;
							create trigger refuse_handoff_end before insert on going_run_events
							  for each row execute function refuse_handoff_end()
						`)
						if err := act(); err == nil {
							t.Fatal("hand-off succeeded despite its refused terminal frame")
						}
						if after := snapshot(); after != before {
							t.Fatalf("refused hand-off changed its record:\nbefore %s\nafter  %s", before, after)
						}
						rig.exec(t, `drop trigger refuse_handoff_end on going_run_events; drop function refuse_handoff_end()`)
					}
					if err := act(); err != nil {
						t.Fatal(err)
					}
					read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/runs/"+run, nil, "alice")
					if read.Code != http.StatusOK {
						t.Fatalf("read: status=%d body=%s", read.Code, read.Body.String())
					}
					stored := decodeBody[goingRun](t, read)
					wantState, wantReason := "queued", reason
					if reason != "" {
						wantState = agentwire.StateFailed
					}
					if path == "reject on server" {
						wantState, wantReason = agentwire.StateDone, goingPlanRejected
					}
					if stored.State != wantState {
						t.Fatalf("run state = %s, want %s", stored.State, wantState)
					}
					if wantState == "queued" {
						if stored.StopReason != nil || stored.FinishedAt != nil {
							t.Fatalf("queued run has a terminal record: %+v", stored)
						}
					} else {
						if stored.StopReason == nil || *stored.StopReason != wantReason || stored.FinishedAt == nil {
							t.Fatalf("terminal run = %+v, want reason %q and finish time", stored, wantReason)
						}
						stream := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/runs/"+run+"/events", nil, "alice")
						if stream.Code != http.StatusOK {
							t.Fatalf("stream: status=%d body=%s", stream.Code, stream.Body.String())
						}
						var frames []goingStreamFrame
						var frame goingStreamFrame
						for _, line := range strings.Split(stream.Body.String(), "\n") {
							if frame.take(line) && frame.name != "" {
								frames = append(frames, frame)
								frame = goingStreamFrame{}
							}
						}
						if len(frames) == 0 {
							t.Fatal("terminal stream has no frames")
						}
						endAt := len(frames) - 1
						if path == "reject on server" {
							// Rejection's existing order is end, then the rejected plan frame.
							endAt--
						}
						if endAt < 0 || frames[endAt].name != agentwire.FrameEnd {
							t.Fatalf("stream lacks its terminal frame: %s", stream.Body.String())
						}
						var end agentwire.EndFrame
						if err := json.Unmarshal([]byte(frames[endAt].data), &end); err != nil || end.State != wantState || end.Reason != wantReason {
							t.Fatalf("terminal frame = %+v, want %s %q: %v", end, wantState, wantReason, err)
						}
						if isPlan && path != "reject on server" && (endAt == 0 || frames[endAt-1].name != goingFramePlan) {
							t.Fatalf("answered plan frame must precede its terminal frame: %s", stream.Body.String())
						}
					}
					if isPlan && path != "reject on server" {
						var step agentwire.PersonStep
						var body []byte
						if err := database.Pool.QueryRow(ctx, `select body from going_run_steps where run_id = $1::uuid and kind = $2`,
							run, agentwire.StepPerson).Scan(&body); err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(body, &step); err != nil || step.Plan != plan.Plan ||
							(path == "approve" && len(step.Approved) != 1) || (path == "revise" && step.Revise != "Propose a smaller change.") {
							t.Fatalf("person step = %+v, error %v", step, err)
						}
					}
					if wantState == agentwire.StateFailed && !isPlan && !isRecovery {
						if grants := rig.count(t, `select count(*) from going_run_grants where run_id = $1::uuid`, run); grants != 0 {
							t.Fatalf("unavailable new run has %d worker grants, want none", grants)
						}
					}
					const barrier = "handoff-notification-barrier"
					if _, err := watch.Exec(ctx, "select pg_notify($1, $2)", GoingRunsChannel, barrier); err != nil {
						t.Fatal(err)
					}
					ready := 0
					for {
						notification, err := watch.WaitForNotification(ctx)
						if err != nil {
							t.Fatal(err)
						}
						if notification.Payload == barrier {
							break
						}
						if notification.Payload != "ready" {
							t.Fatalf("unexpected worker notification: %+v", notification)
						}
						ready++
					}
					wantReady := 0
					if wantState == "queued" {
						wantReady = 1
					}
					if ready != wantReady {
						t.Fatalf("worker ready notifications = %d, want %d", ready, wantReady)
					}
					claimed, err := listener.claimOne(ctx, "witness", []string{run}, 0)
					if err != nil || (claimed != nil) != (wantState == "queued") {
						t.Fatalf("worker claim = %+v, %v, want claimable %t", claimed, err, wantState == "queued")
					}
				})
			}
		})
	}
}

// TestTheInboxReadsAPageOfWaitingPlansInTwoRoundTrips: GET /api/v1/me/going-plans reads a page of
// the person's waiting plans, each with its version, in two round trips however many plans the
// page holds: the list, and every listed plan's rows in one read.
func TestTheInboxReadsAPageOfWaitingPlansInTwoRoundTrips(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	// The caller is named on the untraced pool, so the count is the read's own statements.
	handler, _, _ := newTestServer(t, testServerOptions{store: traced, identity: headerIdentity(database)})
	waiting := func(t *testing.T, rows int) {
		t.Helper()
		id := uuid.NewString()
		for _, write := range []struct {
			statement string
			arguments []any
		}{
			{`insert into going_runs (id, author_login, words, conversation_id, level, mode, state, shape, created_at)
			  values ($1::uuid, 'alice', 'a plan to approve', $1::uuid, 'standard', 'ask', 'waiting', $2, now())`, []any{id, goingRunShape}},
			{`insert into going_plans (run_id, plan, state, summary) values ($1::uuid, 1, 'waiting', 'The changes the words ask for.')`, []any{id}},
			{`insert into going_plan_rows (run_id, plan, row, change, state)
			  select $1::uuid, 1, n, jsonb_build_object('tool', 'dispatch_issue_update', 'arguments', jsonb_build_object('issue', 'DEMO-' || n)), 'waiting'
			  from generate_series(0, $2::int - 1) n`, []any{id, rows}},
		} {
			if _, err := database.Pool.Exec(context.Background(), write.statement, write.arguments...); err != nil {
				t.Fatalf("record a waiting plan: %v", err)
			}
		}
	}
	read := func(t *testing.T) (goingWaitingPlansPage, []string) {
		t.Helper()
		ctx := context.WithValue(context.Background(), countedRead{}, true)
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/me/going-plans", nil)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		trips := counter.take()
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/me/going-plans answered %d %s", response.Code, response.Body.String())
		}
		return decodeBody[goingWaitingPlansPage](t, response), trips
	}
	waiting(t, 2)
	one, oneTrips := read(t)
	waiting(t, 1)
	waiting(t, 3)
	three, threeTrips := read(t)
	if len(one.Rows) != 1 || len(three.Rows) != 3 {
		t.Fatalf("the Inbox lists %d and then %d waiting plans, want 1 and then 3", len(one.Rows), len(three.Rows))
	}
	for _, row := range three.Rows {
		if row.Version == "" {
			t.Fatalf("the Inbox lists run %s's plan with no version", row.Run)
		}
	}
	if len(oneTrips) != 2 || len(threeTrips) != 2 {
		t.Fatalf("a page of one plan made %d round trips and one of three %d, want 2 each: %v, then %v",
			len(oneTrips), len(threeTrips), oneTrips, threeTrips)
	}
}
