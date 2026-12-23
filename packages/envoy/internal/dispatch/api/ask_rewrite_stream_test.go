package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// ageHeartbeat dates the ask id's run back by age, its start and its heartbeat both, as that much
// time with no beat leaves it.
func (rig *rewriteRig) ageHeartbeat(id string, age time.Duration) {
	rig.t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update ask_rewrites set heartbeat_at = heartbeat_at - $2::interval, started_at = started_at - $2::interval
		where ask_id = $1::uuid`, id, intervalOf(age)); err != nil {
		rig.t.Fatalf("date ask %s's run back: %v", id, err)
	}
}

// pressStopped is alice's Rewrite of the ask id on a process that stops right after the press
// commits: no goroutine of the run runs, so nothing beats its heartbeat and no model call goes.
// It answers the run the press started.
func (rig *rewriteRig) pressStopped(id string) string {
	rig.t.Helper()
	rig.served.detached.Stop()
	if pressed := rig.rewrite(id); !pressed.Started {
		rig.t.Fatalf("the press answered %+v, want a run started", pressed)
	}
	return rig.runRow(id).run
}

// streamFrames splits an event stream's text into its frames, each `<event> <data>`.
func streamFrames(text string) []string {
	var frames []string
	for _, block := range strings.Split(strings.TrimSpace(text), "\n\n") {
		var event, data string
		for _, line := range strings.Split(block, "\n") {
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				event = value
			} else if value, ok := strings.CutPrefix(line, "data: "); ok {
				data = value
			}
		}
		if event != "" {
			frames = append(frames, event+" "+data)
		}
	}
	return frames
}

// The stream of a running Rewrite sends the question as the model writes it, a draft that is part
// of the rewrite before the whole, and one end frame once the run applied it.
func TestARewriteStreamSendsTheDraftThenEnds(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"}, modeltest.Rule{
		Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t), ChunkDelay: 250 * time.Millisecond},
	})
	id := rig.ask(rewriteQuestion)
	rig.rewrite(id)
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+id+"/rewrites/stream", nil, "alice")
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("the stream answered %d %q %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	frames := streamFrames(response.Body.String())
	if len(frames) < 2 || frames[len(frames)-1] != "end {}" {
		t.Fatalf("the frames = %q, want drafts then one end frame", frames)
	}
	partial := false
	for _, frame := range frames[:len(frames)-1] {
		data, ok := strings.CutPrefix(frame, "draft ")
		var draft struct {
			Body string `json:"body"`
		}
		if !ok || json.Unmarshal([]byte(data), &draft) != nil || draft.Body == "" || !strings.HasPrefix(rewriteBody, draft.Body) {
			t.Fatalf("frame %q is no draft of the rewrite %q", frame, rewriteBody)
		}
		partial = partial || len(draft.Body) < len(rewriteBody)
	}
	if !partial {
		t.Fatalf("the frames = %q, want a draft that is part of the rewrite before its end", frames)
	}
	if state := rig.runRow(id).state; state != model.RewriteRewritten {
		t.Fatalf("the stream ended with the run %s, want it rewritten first", state)
	}
}

// The draft holds the presser's own reader words and Preserve has not checked it yet, so the
// stream serves it to the person who pressed alone: another reader of the ask, and a credential
// that acts for no person, read no word of it, only the end frame once the run applied its
// rewrite.
func TestARewriteStreamServesTheDraftToThePresserAlone(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"}, modeltest.Rule{
		Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t), ChunkDelay: 250 * time.Millisecond},
	})
	id := rig.ask(rewriteQuestion)
	rig.rewrite(id)
	target := "/api/v1/asks/" + id + "/rewrites/stream"
	// Each stream runs until the run ends, so the other two read on goroutines of their own while
	// alice reads hers; their requests are built here, on the test's goroutine.
	serve := func(request *http.Request) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			answered <- response
		}()
		return answered
	}
	token := httptest.NewRequest(http.MethodGet, target, nil)
	token.Header.Set("Authorization", "Bearer agent-token")
	others := map[string]<-chan *httptest.ResponseRecorder{
		"bob":              serve(newDispatchRequest(t, http.MethodGet, target, nil, "bob")),
		"the shared token": serve(token),
	}
	presser := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
	if frames := streamFrames(presser.Body.String()); len(frames) < 2 || !strings.HasPrefix(frames[0], "draft ") ||
		frames[len(frames)-1] != "end {}" {
		t.Fatalf("alice's stream of her own run sent %q, want her drafts then the end frame", frames)
	}
	for name, answered := range others {
		response := awaitResponse(t, answered)
		if frames := streamFrames(response.Body.String()); response.Code != http.StatusOK || len(frames) != 1 || frames[0] != "end {}" {
			t.Errorf("%s's stream of alice's run answered %d with frames %q, want the end frame alone", name, response.Code, frames)
		}
	}
}

// An ask with no run in progress, none ever or one that ended, answers one end frame at once.
func TestARewriteStreamOfAnAskWithNoRunEndsAtOnce(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	for _, when := range []string{"with no run", "after its run ended"} {
		if when == "after its run ended" {
			rig.rewrite(id)
			rig.waitRewrite(id, model.RewriteRewritten)
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, version+"/asks/"+id+"/rewrites/stream", nil, "alice")
			if frames := streamFrames(response.Body.String()); response.Code != http.StatusOK || len(frames) != 1 || frames[0] != "end {}" {
				t.Fatalf("%s, %s: the stream answered %d with frames %q, want one end frame", when, version, response.Code, frames)
			}
		}
	}
}

// The stream reads as the ask reads: once the ask's project is private and the shared token does
// not read it, the token's read of the stream answers exactly as an ask that does not exist, and
// the project's owner still reads it.
func TestARewriteStreamIsRefusedToACallerWhoCannotReadTheAsk(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	const missing = "00000000-0000-4000-8000-000000000001"
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update projects set owner = 'alice', visibility = 'private' where key = (select project_key from issues where key = $1)`,
		rig.issue); err != nil {
		t.Fatalf("make the ask's project private: %v", err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		absent := dispatchRequestBearer(t, rig.handler, version+"/asks/"+missing+"/rewrites/stream")
		hidden := dispatchRequestBearer(t, rig.handler, version+"/asks/"+id+"/rewrites/stream")
		if want := strings.ReplaceAll(absent.Body.String(), missing, id); absent.Code != http.StatusNotFound ||
			hidden.Code != absent.Code || hidden.Body.String() != want {
			t.Fatalf("%s: the stream of an ask the token cannot read: %d %s, want what a missing ask answers: %d %s",
				version, hidden.Code, hidden.Body.String(), absent.Code, want)
		}
		owner := dispatchRequest(t, rig.handler, http.MethodGet, version+"/asks/"+id+"/rewrites/stream", nil, "alice")
		if frames := streamFrames(owner.Body.String()); owner.Code != http.StatusOK || len(frames) != 1 || frames[0] != "end {}" {
			t.Fatalf("%s: the owner's stream answered %d with frames %q, want one end frame", version, owner.Code, frames)
		}
	}
}

// A Rewrite records when its first words were stored for the page: its first draft's time, which
// comes before the whole rewrite while the model still writes it. Its run record says when the
// model's own first piece came, at or before those first words, so a reader of the records sees
// which of the two the wait went to.
func TestARewriteRecordsWhenItsFirstWordsWereStored(t *testing.T) {
	t.Parallel()
	const every = 300 * time.Millisecond
	logged, logger := serverLog()
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{logger: logger, rules: []modeltest.Rule{{
		Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t), ChunkDelay: every},
	}}})
	id := rig.ask(rewriteQuestion)
	rig.rewrite(id)
	rig.waitRewrite(id, model.RewriteRewritten)
	row := rig.runRow(id)
	if row.firstTextAt == nil || row.finishedAt == nil || row.firstTextAt.Before(row.startedAt) ||
		row.finishedAt.Sub(*row.firstTextAt) < every {
		t.Fatalf("the run started at %v, stored its first words at %v and its rewrite at %v, want the first words at least %s before the rewrite",
			row.startedAt, row.firstTextAt, row.finishedAt, every)
	}
	// The run logs its record when it ends, after the rewritten row the wait above reads.
	awaitRunRecord(t, logged, row.run)
	records := runRecords(t, logged, "rewrite")
	if len(records) != 1 {
		t.Fatalf("the Rewrite logged %d run records, want one: %v", len(records), records)
	}
	piece, text := recordMS(t, records[0], "first_piece_ms"), recordMS(t, records[0], "first_text_ms")
	if piece <= 0 || piece > text {
		t.Fatalf("the run record is %v, want the model's first piece after the start and at or before the first words at %d ms", records[0], text)
	}
}

// recordMS is the whole milliseconds a run record's field holds.
func recordMS(t *testing.T, record map[string]string, field string) int64 {
	t.Helper()
	ms, err := strconv.ParseInt(record[field], 10, 64)
	if err != nil {
		t.Fatalf("the run record's %s is %q: %v", field, record[field], err)
	}
	return ms
}

// A process that stops right after a Rewrite's commit runs nothing of it, and the heartbeat the
// commit wrote lapses: 14 s on the run still reads rewriting, and 20 s on it reads failed with
// "the rewrite did not finish".
func TestARewriteKilledRightAfterItsCommitReadsFailedWithinTwentySeconds(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	rig.pressStopped(id)
	rig.ageHeartbeat(id, 14*time.Second)
	if rewrite := rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id); rewrite == nil || rewrite.State != model.RewriteRewriting {
		t.Fatalf("14 s after the commit the ask's read carries %+v, want rewriting", rewrite)
	}
	rig.ageHeartbeat(id, 6*time.Second)
	if rewrite := rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id); rewrite == nil ||
		rewrite.State != model.RewriteFailed || rewrite.Reason != askRewriteStopped {
		t.Fatalf("20 s after the commit the ask's read carries %+v, want failed with %q", rewrite, askRewriteStopped)
	}
	if calls := len(rig.rewriteRequests()); calls != 0 {
		t.Fatalf("the stopped run made %d model calls, want none", calls)
	}
}

// A press while a run's heartbeat is fresh starts nothing, and a press once it lapsed replaces the
// run at once, long before the run's age bound, with none of its draft.
func TestANewPressAfterTheHeartbeatLapsedReplacesTheRunAtOnce(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	stopped := rig.pressStopped(id)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update ask_rewrites set draft = 'Ship the rev' where ask_id = $1::uuid`, id); err != nil {
		t.Fatalf("leave a draft on the run: %v", err)
	}
	rig.ageHeartbeat(id, 10*time.Second)
	if early := rig.rewrite(id); early.Started {
		t.Fatalf("a press while the heartbeat is 10 s old answered %+v, want the running run's state", early)
	}
	rig.ageHeartbeat(id, 6*time.Second)
	if again := rig.rewrite(id); !again.Started || again.Rewrite.State != model.RewriteRewriting {
		t.Fatalf("a press once the heartbeat lapsed answered %+v, want a new run started", again)
	}
	var (
		run   string
		draft *string
		fresh bool
	)
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select run::text, draft, heartbeat_at > now() - interval '5 seconds' from ask_rewrites where ask_id = $1::uuid`,
		id).Scan(&run, &draft, &fresh); err != nil {
		t.Fatal(err)
	}
	if run == stopped || draft != nil || !fresh {
		t.Fatalf("the row holds run %s (the stopped one was %s), draft %v and a fresh heartbeat %v, want a new run with no draft and a fresh heartbeat",
			run, stopped, draft, fresh)
	}
}

// The stream of a run whose process stopped sends the draft the run left, and ends once the run's
// heartbeat lapsed.
func TestTheStreamEndsWhenTheRunStops(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	rig.pressStopped(id)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update ask_rewrites set draft = 'Ship the rev' where ask_id = $1::uuid`, id); err != nil {
		t.Fatalf("leave a draft on the run: %v", err)
	}
	served := httptest.NewServer(rig.handler)
	testcleanup.Add(t, served.Close)
	request, err := http.NewRequest(http.MethodGet, served.URL+"/api/v1/asks/"+id+"/rewrites/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewReader(response.Body)
	frame := func() string {
		var block strings.Builder
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return streamFrames(block.String() + line)[0]
			}
			if line == "\n" {
				return streamFrames(block.String())[0]
			}
			block.WriteString(line)
		}
	}
	if first := frame(); first != `draft {"body":"Ship the rev"}` {
		t.Fatalf("the stream's first frame = %q, want the run's draft", first)
	}
	rig.ageHeartbeat(id, runHeartbeatLapse+time.Second)
	if last := frame(); last != "end {}" {
		t.Fatalf("the frame after the heartbeat lapsed = %q, want the end frame", last)
	}
}

// A run of the build before the heartbeat, whose row has none, is still read by its age: it reads
// rewriting and holds the ask's row until askRewriteBound has passed since it started, then reads
// failed with "the rewrite did not finish" and the next press replaces it.
func TestARunOfTheBuildBeforeStillReadsByItsAge(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	stopped := rig.pressStopped(id)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update ask_rewrites set heartbeat_at = null where ask_id = $1::uuid`, id); err != nil {
		t.Fatalf("write the row as the build before writes it: %v", err)
	}
	if rewrite := rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id); rewrite == nil || rewrite.State != model.RewriteRewriting {
		t.Fatalf("the young run's read carries %+v, want rewriting", rewrite)
	}
	if early := rig.rewrite(id); early.Started {
		t.Fatalf("a press within the run's age bound answered %+v, want the running run's state", early)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update ask_rewrites set started_at = started_at - $2::interval where ask_id = $1::uuid`,
		id, intervalOf(askRewriteBound()+time.Minute)); err != nil {
		t.Fatalf("date the run back: %v", err)
	}
	if rewrite := rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id); rewrite == nil ||
		rewrite.State != model.RewriteFailed || rewrite.Reason != askRewriteStopped {
		t.Fatalf("the read of a run past its bound carries %+v, want failed with %q", rewrite, askRewriteStopped)
	}
	if again := rig.rewrite(id); !again.Started {
		t.Fatalf("the press after the run's bound answered %+v, want a new run started", again)
	}
	if run := rig.runRow(id).run; run == stopped {
		t.Fatalf("the ask's run is still %s, want the new press's", stopped)
	}
}

// During a rolling deploy the build before the heartbeat starts a run on a row this build
// finished: its upsert sets started_at and leaves the heartbeat the finished run wrote, which is
// not the new run's. So that run is read by its age, as any run of the build before: it reads
// rewriting and holds the ask's row against a press on this build, and once past its bound it
// stopped at its bound's end, not before it started, and a press replaces it.
func TestARunTheBuildBeforeStartsOnARowThisBuildFinishedReadsByItsAge(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	rig.rewrite(id)
	rig.waitRewrite(id, model.RewriteRewritten)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update ask_rewrites set started_at = started_at - interval '1 minute', heartbeat_at = heartbeat_at - interval '1 minute',
			finished_at = finished_at - interval '1 minute'
		where ask_id = $1::uuid`, id); err != nil {
		t.Fatalf("date this build's finished run back a minute: %v", err)
	}
	person, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	original, err := json.Marshal(model.TextWording{Body: rig.question(id)})
	if err != nil {
		t.Fatal(err)
	}
	// The build before's press, its upsert as it stands at 6fa6a547 (ask_rewrite.go).
	if tag, err := rig.database.Pool.Exec(context.Background(), `
		insert into ask_rewrites (ask_id, run, state, asked_by, original)
		values ($1, $2, 'rewriting', $3, $4)
		on conflict (ask_id) do update
		set run = excluded.run, state = 'rewriting', asked_by = excluded.asked_by, original = excluded.original,
			question_message = null, reason = null, calls = '[]', started_at = now(), finished_at = null,
			first_text_at = null, refined_at = null
		where ask_rewrites.state <> 'rewriting' or ask_rewrites.started_at <= now() - $5::interval`,
		id, uuid.NewString(), person, original, intervalOf(askRewriteBound())); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("start a run as the build before starts one: %d rows, %v", tag.RowsAffected(), err)
	}
	if rewrite := rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id); rewrite == nil || rewrite.State != model.RewriteRewriting {
		t.Fatalf("the build before's new run reads %+v on this build, want rewriting", rewrite)
	}
	if again := rig.rewrite(id); again.Started {
		t.Fatalf("a press on this build answered %+v, want the build before's run's state", again)
	}
	back := askRewriteBound() + time.Minute
	var (
		startedAt   time.Time
		heartbeatAt *time.Time
	)
	if err := rig.database.Pool.QueryRow(context.Background(), `
		update ask_rewrites set started_at = started_at - $2::interval, heartbeat_at = heartbeat_at - $2::interval
		where ask_id = $1::uuid returning started_at, heartbeat_at`, id, intervalOf(back)).Scan(&startedAt, &heartbeatAt); err != nil {
		t.Fatalf("date the run back past its bound: %v", err)
	}
	if got, want := stoppedAt(startedAt, heartbeatAt, askRewriteBound()), startedAt.Add(askRewriteBound()); !got.Equal(want) {
		t.Fatalf("the run that started at %v, with the heartbeat %v the run before left, stopped at %v, want its bound's end %v",
			startedAt, heartbeatAt, got, want)
	}
	if again := rig.rewrite(id); !again.Started {
		t.Fatalf("a press after the run's bound answered %+v, want a new run started", again)
	}
}
