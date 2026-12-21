package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// goingModelBearer is the bearer the model's endpoint presents to the fake model. The model loop
// under test is the production one, so it signs each call; a static token is the whole
// credential this test needs, and no deployment's own is read.
const goingModelBearer = "going-test-bearer"

// newGoingModelAnswerer is the answerer a deployment runs - going.NewAnswerer over agentloop's
// openai-chat model - pointed at goingtest's chat-completions model over httptest. The model is
// the one thing faked: the search, the bodies, the filter, the model loop's route, its sign-in
// and its reading of the stream are production's, and nothing here calls a service or names a
// real model endpoint.
func newGoingModelAnswerer(t *testing.T, replies ...goingtest.Reply) (*going.Answerer, *goingtest.Model) {
	t.Helper()
	model := goingtest.NewModel(t, replies...)
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: agentloop.Model{
		Endpoint: agentloop.Endpoint{
			Kind:    agentloop.OpenAIChat,
			BaseURL: model.URL + "/openai/v1",
			Token:   func(context.Context) (string, error) { return goingModelBearer, nil },
		},
		ID: "going-test-deployment",
	}})
	if err != nil {
		t.Fatalf("build the answerer: %v", err)
	}
	return answerer, model
}

// liveGoingFrame is one frame of a stream as a reader on a real connection saw it: the event's
// name and the data it carried.
type liveGoingFrame struct {
	name string
	data string
}

// liveGoingStream is one run's stream on a real HTTP server, read frame by frame as the server
// flushes each, on a goroutine of its own, so a test reads what had reached a reader by a point it
// chooses, such as while the model is held (goingtest.Reply.Hold). It is a real connection and not
// httptest.NewRecorder because a recorder buffers the whole response: nothing of what reached a
// reader before the run ended survives it. Each read's one bound is the test binary's deadline
// (testwait.Receive), so a stream that never sends the frame a test reads for fails that read by
// name rather than hanging the package.
type liveGoingStream struct {
	reads <-chan liveGoingRead
	// frames is every frame read so far, in order.
	frames []liveGoingFrame
}

// liveGoingRead is one frame the stream's reader read, or, once the stream stopped, the error it
// stopped on.
type liveGoingRead struct {
	frame liveGoingFrame
	err   error
}

// openLiveGoingStream opens run id's stream as login, on a goroutine that reads it until it stops
// or the test ends.
func openLiveGoingStream(t *testing.T, server *httptest.Server, id, login string) *liveGoingStream {
	t.Helper()
	ctx := t.Context()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v2/going-requests/"+id+"/stream", nil)
	if err != nil {
		t.Fatalf("build the stream request: %v", err)
	}
	request.Header.Set("X-Dispatch-User", login)
	reads := make(chan liveGoingRead)
	go func() {
		send := func(read liveGoingRead) bool {
			select {
			case reads <- read:
				return true
			case <-ctx.Done():
				return false
			}
		}
		response, err := server.Client().Do(request)
		if err != nil {
			send(liveGoingRead{err: fmt.Errorf("open the stream: %w", err)})
			return
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			send(liveGoingRead{err: fmt.Errorf("stream: status=%d", response.StatusCode)})
			return
		}
		var frame liveGoingFrame
		reader := bufio.NewReader(response.Body)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				send(liveGoingRead{err: err})
				return
			}
			switch line = strings.TrimSuffix(line, "\n"); {
			case line == "":
				if frame.name != "" && !send(liveGoingRead{frame: frame}) {
					return
				}
				frame = liveGoingFrame{}
			case strings.HasPrefix(line, "event: "):
				frame.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				frame.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return &liveGoingStream{reads: reads}
}

// next waits for the stream's next frame, or for the error it stopped on, what saying what the
// test reads for.
func (s *liveGoingStream) next(t *testing.T, what string) liveGoingRead {
	t.Helper()
	read := testwait.Receive(t, what, s.reads)
	if read.err == nil {
		s.frames = append(s.frames, read.frame)
	}
	return read
}

// until reads frames up to the first one named name and answers it. A stream that stops first
// fails the test, naming what it was read for.
func (s *liveGoingStream) until(t *testing.T, name, what string) liveGoingFrame {
	t.Helper()
	for {
		read := s.next(t, what)
		if read.err != nil {
			t.Fatalf("the stream stopped after %d frames %v (%v) before %s", len(s.frames), goingFrameNames(s.frames), read.err, what)
		}
		if read.frame.name == name {
			return read.frame
		}
	}
}

// rest reads the stream to its end and answers every frame it carried, those read before
// included. A stream that does not end on its terminal frame fails the test.
func (s *liveGoingStream) rest(t *testing.T) []liveGoingFrame {
	t.Helper()
	for {
		read := s.next(t, fmt.Sprintf("frame %d of the stream, or its end", len(s.frames)+1))
		if read.err != nil {
			if len(s.frames) == 0 || !(going.Event{Name: s.frames[len(s.frames)-1].name}).Terminal() {
				t.Fatalf("the stream stopped after %d frames (%v), want it to end on its terminal frame", len(s.frames), read.err)
			}
			return s.frames
		}
	}
}

// answerText is everything the text frames carried, which is the answer a reader saw.
func answerText(t *testing.T, frames []liveGoingFrame) string {
	t.Helper()
	var out strings.Builder
	for _, frame := range frames {
		if frame.name != contracts.GoingEventText {
			continue
		}
		var data struct {
			Text string `json:"text"`
		}
		decodeGoingFrameData(t, frame, &data)
		out.WriteString(data.Text)
	}
	return out.String()
}

// decodeGoingFrameData reads one frame's data into value.
func decodeGoingFrameData(t *testing.T, frame liveGoingFrame, value any) {
	t.Helper()
	if err := json.Unmarshal([]byte(frame.data), value); err != nil {
		t.Fatalf("decode the %s frame %s: %v", frame.name, frame.data, err)
	}
}

// firstGoingFrame is the first frame of that name, and fails the test when the stream holds none.
func firstGoingFrame(t *testing.T, frames []liveGoingFrame, name string) liveGoingFrame {
	t.Helper()
	for _, frame := range frames {
		if frame.name == name {
			return frame
		}
	}
	t.Fatalf("the stream holds no %s frame, only %v", name, goingFrameNames(frames))
	return liveGoingFrame{}
}

// goingFrameNames is every frame's name, in order, for a failure to read.
func goingFrameNames(frames []liveGoingFrame) []string {
	names := make([]string, len(frames))
	for index, frame := range frames {
		names[index] = frame.name
	}
	return names
}

// The whole answer, end to end, with the answerer a deployment runs: Dispatch's own search and
// stored text reach the model, and what the model writes reaches a reader as the stream's frames.
// The item the answer links is named as an item frame carrying that item's own href, the link's
// visible text reaches the reader in the text frames while no byte of its target does, and the
// text the model was given is the item's own stored text - goingItemText's, the text search
// ranked.
//
// The reader here is a real connection, because what it proves is a matter of order and not only
// of bytes: the model is held after the frames that write the answer's first words until this
// test has read those words from the stream (goingtest.Reply.Hold), so they were readable while
// the model still had the rest to write. A recorder would buffer the whole response and say
// nothing about what reached a reader before the run ended.
func TestGoingAnswersFromWhatDispatchHoldsWhileTheModelIsStillWriting(t *testing.T) {
	t.Parallel()
	const project = "GOA"
	// The project's first issue, as seedGoingProject creates it: the reply the fake model is built
	// with has to name the hit before the row exists, and the seeded key is checked against it
	// below rather than assumed. The model links a hit by the reference number the call gave it,
	// its rank in the seed, and search ranks the issue first (below), so the reply links reference 1.
	const issueKey = project + "-1"
	const href = "/issues/" + issueKey
	const linkText = "The pelican migration"
	link := "[" + linkText + "](1)"
	// held holds the model after the frames that write the answer's first words until the test
	// has read those words from the stream (release), so no clock decides whether they came
	// before the end.
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	answerer, model := newGoingModelAnswerer(t, goingtest.Reply{
		Final: &goingtest.Final{
			Answer: "The pelicans arrive in spring, and the note Dispatch holds says so: " + link + ".",
			Block: goingtest.Block{
				Kind:  "chart",
				Title: "Pelicans by season",
				Spec:  `{"series":[{"name":"pelicans","points":[3,5,2]}]}`,
			},
		},
		// Six runes a frame over the Final object that answer is written in: the first five frames
		// write `{"answer":"The pelicans arrive`, the object's opening and the answer's first words,
		// and the model is held there until the test has read those words from the stream.
		Chunk:     6,
		HoldAfter: 5,
		Hold:      held,
	})
	rig := newGoingRoutesRig(t, answerer)
	seededKey, issueTitle := seedGoingProject(t, rig.handler, project)
	if seededKey != issueKey {
		t.Fatalf("the seeded issue is %s, want %s: the model's reply links that href", seededKey, issueKey)
	}
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	// Registered after the model, the rig and this server, so it runs before their cleanups: the
	// rig's wait for its background work and the model's server both wait on the held reply, so a
	// row that fails before it releases the model still ends.
	testcleanup.Add(t, release)

	// Every word of the question that is not a stopword is one the seeded issue is indexed under,
	// so search ranks the issue itself - the item with a body and an href the answer can link -
	// and not only the document beside it.
	const words = "what is the pelican migration?"
	response := rig.ask(t, "alice", map[string]any{"words": words, "project": project})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := decodeBody[askedRun](t, response)

	// When it arrived, and not only what: the first text frame is readable while the model is
	// still held with the rest of its reply unwritten. A stream that handed its reader the answer
	// only once the reply had ended would send no text here, and this read would wait until the
	// test binary's deadline.
	stream := openLiveGoingStream(t, server, run.ID, "alice")
	stream.until(t, contracts.GoingEventText, "the answer's first text frame, while the model holds the rest of its reply")
	release()
	frames := stream.rest(t)
	ended := frames[len(frames)-1]
	if ended.name != contracts.GoingEventEnd {
		t.Fatalf("the stream ended with %s %s, want %s: %v", ended.name, ended.data, contracts.GoingEventEnd, goingFrameNames(frames))
	}
	// The provider also supplied a chart, but the live short-answer route must not emit it.
	for _, frame := range frames {
		switch frame.name {
		case contracts.GoingEventText, contracts.GoingEventItem, contracts.GoingEventEnd:
		default:
			t.Errorf("short-answer HTTP stream emitted %q, want only text, item and end: %v", frame.name, goingFrameNames(frames))
		}
	}

	// What the answer says, and what it links: the item frame names the issue search found, and
	// the markdown of the link reaches the reader whole.
	item := firstGoingFrame(t, frames, contracts.GoingEventItem)
	var cited struct {
		ID    string `json:"id"`
		Href  string `json:"href"`
		Kind  string `json:"kind"`
		Title string `json:"title"`
	}
	decodeGoingFrameData(t, item, &cited)
	if cited.Kind != "issue" || cited.ID != issueKey || cited.Href != href || cited.Title != issueTitle {
		t.Errorf("the item frame is %+v, want the seeded issue (issue %s %s %q)", cited, issueKey, href, issueTitle)
	}
	// A text frame carries plain text: the link the model wrote reaches the reader as its own
	// visible text, and the link itself is the item frame above. So the answer still names the
	// item it used, and no target of the model's is ever written into the text.
	answer := answerText(t, frames)
	if !strings.Contains(answer, linkText) {
		t.Errorf("the answer reads %q, want the linked item's own text %q in it", answer, linkText)
	}
	if strings.Contains(answer, href) || strings.Contains(answer, "](") {
		t.Errorf("the answer reads %q, want no target and no link syntax: the item frame is the link", answer)
	}
	for _, unwanted := range []string{contracts.GoingEventChanged, contracts.GoingEventError, contracts.GoingEventNone} {
		for _, frame := range frames {
			if frame.name == unwanted {
				t.Errorf("the stream holds a %s frame (%s), want the answer kept as the model wrote it", unwanted, frame.data)
			}
		}
	}

	// What the model was given: one call, carrying the question and the issue's own stored text,
	// which is what goingItemText reads for the hit and what goingBodies hands the answerer.
	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("the model served %d calls, want the one this answer needed", len(requests))
	}
	var asked string
	for _, message := range requests[0].Messages {
		if message.Role == "user" {
			asked = message.Content
		}
	}
	if frame := "\nid: " + issueKey + "\ntitle: " + issueTitle + "\nref: 1\n"; !strings.Contains(asked, words) ||
		!strings.Contains(asked, frame) || strings.Contains(asked, href) {
		t.Fatalf("the model was asked %q, want the question and the issue named as reference 1 (%q), with no href", asked, frame)
	}
	stored, err := goingItemText(context.Background(),
		rig.database.Pool, []going.Hit{{Kind: "issue", ID: issueKey}}, contracts.GoingHitRuneMax)
	if err != nil {
		t.Fatalf("read the issue's stored text: %v", err)
	}
	body := stored["issue:"+issueKey]
	if strings.TrimSpace(body.Passage+body.Fields) == "" {
		t.Fatalf("the seeded issue holds no stored text, so there is nothing to have shown the model")
	}
	if text := body.Passage + "\n" + body.Fields; !strings.Contains(asked, text) {
		t.Errorf("the model was given %q, want the issue's own stored text %q within it", asked, text)
	}
}

// One key, one run (INFRA-258): the same POST sent twice under one Idempotency-Key records one
// question and answers that one run's id both times, the repeat replayed from the key rather than
// run again, so a double press or a client's retry never starts a second answer.
//
// A key holds nothing of the answer: this POST's answer is the run row, which is small enough to
// keep, and the frames of the answer are read from a GET of their own, so the key keeps no part of
// what the model wrote and the repeat is not ANSWER_NOT_KEPT.
func TestGoingRequestUnderOneKeyRecordsOneRun(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{frames: []going.Event{
		going.Text("Once, "), going.Text("and only once."), going.End(4, 0),
	}}
	rig := newGoingRoutesRig(t, answerer)
	question := map[string]any{"words": "how many runs does one key make?"}
	const key = "going-one-key-one-run"

	first := keyedRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", question, "alice", key)
	if first.Code != http.StatusCreated || replayed(first) {
		t.Fatalf("the first ask: status=%d replayed=%v body=%s, want a 201 that ran", first.Code, replayed(first), first.Body.String())
	}
	run := decodeBody[askedRun](t, first)
	frames := rig.awaitTerminal(t, run.ID)

	repeat := keyedRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", question, "alice", key)
	if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() || !replayed(repeat) {
		t.Fatalf("the repeat: %d %s replayed=%v, want the first answer %d %s replayed",
			repeat.Code, repeat.Body.String(), replayed(repeat), first.Code, first.Body.String())
	}
	if again := decodeBody[askedRun](t, repeat); again.ID != run.ID {
		t.Fatalf("the repeat answered run %s, want the first run %s", again.ID, run.ID)
	}
	var runs int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from going_requests`).Scan(&runs); err != nil {
		t.Fatalf("count the recorded runs: %v", err)
	}
	if runs != 1 {
		t.Fatalf("%d runs were recorded, want one: the repeat is answered from the key, never run again", runs)
	}
	if asked, _, _ := answerer.read(); len(asked) != 1 {
		t.Fatalf("the answerer was asked %v, want the one question", asked)
	}

	// The key answers the run and nothing of the answer: the frames are the stream's, which is a
	// GET of its own, and both answers of the POST carry the run row alone.
	for _, body := range []string{first.Body.String(), repeat.Body.String()} {
		if strings.Contains(body, "Once, ") || strings.Contains(body, contracts.GoingEventText) {
			t.Errorf("the POST answered %s, want the run row with no part of the answer in it", body)
		}
	}
	if code := repeat.Header().Get(contracts.IdempotencyKeyHeader); code != key {
		t.Errorf("the repeat echoed %s = %q, want the key it was judged under", contracts.IdempotencyKeyHeader, key)
	}
	if strings.Contains(repeat.Body.String(), contracts.IdempotencyAnswerNotKept) {
		t.Errorf("the repeat answered %s, want the kept answer: this POST's own is a few hundred bytes", repeat.Body.String())
	}
	want := []string{
		`1 text {"text":"Once, "}`,
		`2 text {"text":"and only once."}`,
		`3 end {"items":0,"words":4}`,
	}
	if strings.Join(frames, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the one run holds\n%s\nwant\n%s", strings.Join(frames, "\n"), strings.Join(want, "\n"))
	}
	stream := rig.stream(t, run.ID, "alice", "")
	if stream.Code != http.StatusOK || !strings.Contains(stream.Body.String(), "and only once.") {
		t.Fatalf("the stream of the keyed run: status=%d body=%q, want the answer's own frames", stream.Code, stream.Body.String())
	}
}

// TestGoingAnswerWritesOneBarCardRecord: a run of the answer route logs one run record
// (modelrun.Log) once the answerer returns, beside the records of Rewrite and Define: its aid is
// bar-card, and it names the run, the build this server was built from, that the run answered,
// and the tokens the provider reported its model call used. The same reader of the log finds no
// record of Rewrite's, which this server never ran, so it tells the aids apart.
func TestGoingAnswerWritesOneBarCardRecord(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	answerer, _ := newGoingModelAnswerer(t, goingtest.Reply{
		Final: &goingtest.Final{Answer: "The pelicans arrive in spring: [ARZ-1](/issues/ARZ-1)."},
		Usage: json.RawMessage(`{"prompt_tokens":1200,"completion_tokens":40,"total_tokens":1240}`),
	})
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		answerer: answerer, clock: clocktest.Held(), logger: logger, buildCommit: "3482759d",
	})
	rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
	if key, _ := seedGoingProject(t, handler, "ARZ"); key != "ARZ-1" {
		t.Fatalf("the seeded issue is %s, want ARZ-1", key)
	}
	response := rig.ask(t, "alice", map[string]any{"words": "what is the pelican migration?", "project": "ARZ"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := decodeBody[askedRun](t, response)
	frames := rig.awaitTerminal(t, run.ID)
	// The run logs its record as the answerer returns, in the detached work the POST started.
	served.detached.Wait()
	records := runRecords(t, logged, "bar-card")
	want := map[string]string{"run": run.ID, "build": "3482759d", "outcome": "answered", "input_tokens": "1200", "output_tokens": "40"}
	if len(records) != 1 {
		t.Fatalf("the run %s ended %v and logged the bar-card records %v, want one", run.ID, frames, records)
	}
	for field, value := range want {
		if records[0][field] != value {
			t.Errorf("the bar-card record's %s is %q, want %q: %v", field, records[0][field], value, records[0])
		}
	}
	if rewrites := runRecords(t, logged, "rewrite"); len(rewrites) != 0 {
		t.Errorf("this server ran no Rewrite, but the log holds its records %v", rewrites)
	}
}

// TestTheBarCardRecordCountsThinkingTokens: the bar-card record counts the reasoning tokens the
// provider reported, and carries the card's own observations: its model calls and searches, its
// first call's prompt tokens with those served from the cache, and each seed body's characters. A
// provider that reports no reasoning gives a record with no thinking_tokens at all, never a 0.
func TestTheBarCardRecordCountsThinkingTokens(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, usage, thinking string
	}{
		{"reported", `{"prompt_tokens":1200,"completion_tokens":130,"total_tokens":1330,"prompt_tokens_details":{"cached_tokens":800},"completion_tokens_details":{"reasoning_tokens":90}}`, "90"},
		{"not reported", `{"prompt_tokens":1200,"completion_tokens":40,"total_tokens":1240,"prompt_tokens_details":{"cached_tokens":800}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logged, logger := serverLog()
			answerer, _ := newGoingModelAnswerer(t, goingtest.Reply{
				Final: &goingtest.Final{Answer: "The pelicans arrive in spring: [ARZ-1](/issues/ARZ-1)."},
				Usage: json.RawMessage(c.usage),
			})
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
				answerer: answerer, clock: clocktest.Held(), logger: logger, buildCommit: "3482759d",
			})
			rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
			seedGoingProject(t, handler, "ARZ")
			response := rig.ask(t, "alice", map[string]any{"words": "what is the pelican migration?", "project": "ARZ"})
			if response.Code != http.StatusCreated {
				t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
			}
			run := decodeBody[askedRun](t, response)
			rig.awaitTerminal(t, run.ID)
			served.detached.Wait()
			records := runRecords(t, logged, "bar-card")
			if len(records) != 1 {
				t.Fatalf("the run logged the bar-card records %v, want one", records)
			}
			record := records[0]
			if got, logged := record["thinking_tokens"]; got != c.thinking || logged != (c.thinking != "") {
				t.Errorf("the record's thinking_tokens is %q (logged %t), want %q: %v", got, logged, c.thinking, record)
			}
			for field, value := range map[string]string{
				"model_calls": "1", "searches": "1", "first_call_input_tokens": "400", "first_call_cache_read_tokens": "800",
				"first_call_cache_write_tokens": "0",
			} {
				if record[field] != value {
					t.Errorf("the record's %s is %q, want %q: %v", field, record[field], value, record)
				}
			}
			if record["seed_body_chars"] == "" {
				t.Errorf("the record names no seed body sizes: %v", record)
			}
		})
	}
}

// TestGoingAnswerEndedUnderItsAnswerKeepsItsTokens: a run that a reader ends under its answer, as
// one past ends_at by goingRunEndingGrace does, stores none of the answer's frames, so the
// answerer returns on the failed write and tells the route no outcome. Its one bar-card record is
// failed, and it still carries the tokens the provider reported for the model call the run made:
// the record counts the run's model calls on every path, as Rewrite's and Define's records do
// (modelAidRecord).
func TestGoingAnswerEndedUnderItsAnswerKeepsItsTokens(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	hold := make(chan struct{})
	// In a project the search finds nothing in, a no-answer reply is the answer the run accepts,
	// which the answerer holds back until its model call has ended: so the run's first frame is
	// written only after the call reported its tokens.
	answerer, model := newGoingModelAnswerer(t, goingtest.Reply{
		Final: &goingtest.Final{Answer: "Dispatch holds no answer to that question."},
		Usage: json.RawMessage(`{"prompt_tokens":1200,"completion_tokens":40,"total_tokens":1240}`),
		Chunk: 100_000, Hold: hold, HoldAfter: 1,
	})
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		answerer: answerer, clock: clocktest.Held(), logger: logger, buildCommit: "3482759d",
	})
	rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "ZQD", "name": "ZQD project"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project ZQD: status=%d body=%s", created.Code, created.Body.String())
	}
	response := rig.ask(t, "alice", map[string]any{"words": "zzqx frobnicate quuxle", "project": "ZQD"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := decodeBody[askedRun](t, response)
	testwait.Eventually(t, "the model call to be out", func() bool { return model.Calls() >= 1 })
	if _, err := endGoingRun(context.Background(), database.Pool, run.ID, going.Fault(contracts.GoingErrorAnswerDidNotArrive)); err != nil {
		t.Fatalf("end the run under its answer: %v", err)
	}
	close(hold)
	testwait.Returns(t, "the detached run to return", served.detached.Wait)
	records := runRecords(t, logged, "bar-card")
	if len(records) != 1 || records[0]["outcome"] != "failed" || records[0]["input_tokens"] != "1200" || records[0]["output_tokens"] != "40" {
		t.Fatalf("the run ended under its answer logged the bar-card records %v, want one failed record with the call's 1200 input and 40 output tokens", records)
	}
}
