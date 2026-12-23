package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type fakeAnswerer struct {
	frames   []going.Event
	searches string

	mu     sync.Mutex
	asked  []string
	hits   []going.Hit
	bodies map[string]going.Body
}

func (f *fakeAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	f.mu.Lock()
	f.asked = append(f.asked, request.Words)
	f.mu.Unlock()
	if f.searches != "" {
		hits, err := request.Search(ctx, f.searches)
		if err != nil {
			return emit(going.Fault(contracts.GoingErrorAnswerFailed))
		}
		bodies, err := request.Bodies(ctx, hits)
		if err != nil {
			return emit(going.Fault(contracts.GoingErrorAnswerFailed))
		}
		f.mu.Lock()
		f.hits, f.bodies = hits, bodies
		f.mu.Unlock()
	}
	for _, frame := range f.frames {
		if err := emit(frame); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeAnswerer) read() ([]string, []going.Hit, map[string]going.Body) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked, f.hits, f.bodies
}

type goingRoutesRig struct {
	handler  http.Handler
	server   *server
	database *store.Store
}

func newGoingRoutesRig(t *testing.T, answerer Answerer) goingRoutesRig {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: answerer, clock: clocktest.Held()})
	return goingRoutesRig{handler: handler, server: directServer(deps), database: database}
}

func (rig goingRoutesRig) ask(t *testing.T, login string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", body, login)
}

type askedRun struct {
	ID        string    `json:"id"`
	Project   string    `json:"project"`
	Words     string    `json:"words"`
	CreatedAt time.Time `json:"created_at"`
	EndsAt    time.Time `json:"ends_at"`
}

func (rig goingRoutesRig) stream(t *testing.T, id, login, lastEventID string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

func (rig goingRoutesRig) askUnder(t *testing.T, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", body, token)
}

func (rig goingRoutesRig) streamUnder(t *testing.T, id, token string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

func (rig goingRoutesRig) awaitTerminal(t *testing.T, id string) []string {
	t.Helper()
	var stored []goingEvent
	testwait.Until(t, "the run to store its ending (the frames it holds)", func() (int, bool) {
		var err error
		stored, _, err = rig.server.readGoingStream(context.Background(), id, 0)
		if err != nil {
			t.Fatalf("read the run's frames: %v", err)
		}
		return len(stored), len(stored) > 0 && stored[len(stored)-1].Event.Terminal()
	})
	rendered := make([]string, 0, len(stored))
	for _, frame := range stored {
		data, err := json.Marshal(frame.Event.Data)
		if err != nil {
			t.Fatalf("marshal frame %d: %v", frame.Sequence, err)
		}
		rendered = append(rendered, fmt.Sprintf("%d %s %s", frame.Sequence, frame.Event.Name, data))
	}
	return rendered
}

func seedGoingProject(t *testing.T, handler http.Handler, project string) (string, string) {
	t.Helper()
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": project, "name": project + " project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
	const title = "The pelican migration"
	issue := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": "# Spec\n\nThe pelicans arrive in spring.",
	}, "alice")
	if issue.Code != http.StatusCreated {
		t.Fatalf("create an issue in %s: status=%d body=%s", project, issue.Code, issue.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key, title
}

func TestGoingRequestRecordsTheQuestionAndItsFramesReachTheRecord(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{
		searches: "pelican",
		frames: []going.Event{
			going.Text("The pelicans "),
			going.Text("arrive in spring."),
			going.Item(going.Hit{Kind: "issue", ID: "SEED-1", Title: "The pelican migration", Href: "/issues/SEED-1"}),
			going.End(4, 1),
		},
	}
	rig := newGoingRoutesRig(t, answerer)
	issueKey, issueTitle := seedGoingProject(t, rig.handler, "GOI")

	response := rig.ask(t, "alice", map[string]any{"words": "when do the pelicans arrive?", "project": "GOI"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := decodeBody[askedRun](t, response)
	if run.ID == "" || run.Words != "when do the pelicans arrive?" || run.Project != "GOI" {
		t.Fatalf("the POST answered %+v, want the stored run of that question", run)
	}
	if window := run.EndsAt.Sub(run.CreatedAt); window != contracts.GoingRunWindow {
		t.Errorf("the run's window is %v, want %v", window, contracts.GoingRunWindow)
	}
	recorded, err := rig.server.readGoingRequest(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("read the recorded run: %v", err)
	}
	if !recorded.Author.SameAs(goingAsker) || recorded.Words != run.Words || recorded.Project != "GOI" {
		t.Fatalf("the record holds %+v, want alice's GOI question", recorded)
	}

	frames := rig.awaitTerminal(t, run.ID)
	want := []string{
		`1 text {"text":"The pelicans "}`,
		`2 text {"text":"arrive in spring."}`,
		`3 item {"id":"SEED-1","href":"/issues/SEED-1","kind":"issue","title":"The pelican migration"}`,
		`4 end {"items":1,"words":4}`,
	}
	if strings.Join(frames, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the record holds\n%s\nwant\n%s", strings.Join(frames, "\n"), strings.Join(want, "\n"))
	}

	asked, hits, bodies := answerer.read()
	if len(asked) != 1 || asked[0] != run.Words {
		t.Fatalf("the answerer was asked %q, want the one question %q", asked, run.Words)
	}
	var found *going.Hit
	for index, hit := range hits {
		if hit.Kind == "issue" && hit.ID == issueKey {
			found = &hits[index]
		}
	}
	if found == nil {
		t.Fatalf("the answerer's search answered %+v, want the seeded issue %s among them", hits, issueKey)
	}
	if found.Title != issueTitle || found.Href == "" {
		t.Errorf("the issue hit is %+v, want the issue's own title %q and its href", *found, issueTitle)
	}
	if body := bodies[found.Key()]; !strings.Contains(body.Passage, "pelican") || !strings.HasPrefix(body.Fields, "status: ") {
		t.Errorf("the hit's body is %+v, want its snippet as its passage and its fields apart", body)
	}
}

func TestGoingRequestRefusesAQuestionItCannotAsk(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, &fakeAnswerer{frames: []going.Event{going.End(0, 0)}})

	for name, words := range map[string]any{"missing": nil, "blank": "   "} {
		t.Run("words "+name, func(t *testing.T) {
			response := rig.ask(t, "alice", map[string]any{"words": words, "project": ""})
			refusal := decodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "GOING_INPUT" {
				t.Fatalf("status=%d code=%q, want 400 GOING_INPUT", response.Code, refusal.Code)
			}
		})
	}
	for name, over := range overCapCases(contracts.GoingWordsMax) {
		t.Run("words "+name, func(t *testing.T) {
			response := rig.ask(t, "alice", map[string]any{"words": over.text})
			assertCapExceeded(t, "ask", response, "words", over.length, contracts.GoingWordsMax, "")
		})
	}

	var runs int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from going_requests`).Scan(&runs); err != nil {
		t.Fatalf("count the recorded runs: %v", err)
	}
	if runs != 0 {
		t.Fatalf("%d runs were recorded, want none: a question the route refuses is never asked", runs)
	}
}

func TestAProjectScopedCallerAsksAnotherProjectAndEveryProject(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-token-scoped-to-one-project"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	seedProject(t, rig, brokerTestProject, "Broker")
	seedProject(t, rig, "OTH", "Other")

	for _, asked := range []struct{ name, project string }{
		{"another project", "OTH"},
		{"every project", ""},
		{"its own project", brokerTestProject},
	} {
		t.Run(asked.name, func(t *testing.T) {
			response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/going-requests", token, map[string]any{
				"words": "what is going on in " + asked.name + "?", "project": asked.project,
			}))
			if response.Code != http.StatusCreated {
				t.Fatalf("asking of %s: status=%d body=%s, want 201", asked.name, response.Code, response.Body.String())
			}
			if recorded := decodeBody[goingRequest](t, response); recorded.Project != asked.project {
				t.Fatalf("the question was recorded of project %q, want %q", recorded.Project, asked.project)
			}
		})
	}
}

func TestGoingStreamReplaysStoredFramesAndResumes(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	run, err := rig.server.recordGoingRequest(context.Background(), goingAsker, "GOI", "who closed it?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	ctx := context.Background()
	for _, frame := range []going.Event{going.Text("Nobody "), going.Text("has.")} {
		if _, err := appendGoingEvent(ctx, rig.database.Pool, run.ID, frame); err != nil {
			t.Fatalf("append %s: %v", frame.Name, err)
		}
	}
	if _, err := endGoingRun(ctx, rig.database.Pool, run.ID, going.End(2, 0)); err != nil {
		t.Fatalf("end the run: %v", err)
	}

	whole := rig.stream(t, run.ID, "alice", "")
	if whole.Code != http.StatusOK {
		t.Fatalf("stream: status=%d body=%s", whole.Code, whole.Body.String())
	}
	if kind := whole.Header().Get("Content-Type"); kind != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", kind)
	}
	if cache := whole.Header().Get("Cache-Control"); cache != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", cache)
	}
	const ending = "id: 3\nevent: end\ndata: {\"items\":0,\"words\":2}\n\n"
	want := "id: 1\nevent: text\ndata: {\"text\":\"Nobody \"}\n\n" +
		"id: 2\nevent: text\ndata: {\"text\":\"has.\"}\n\n" + ending
	if whole.Body.String() != want {
		t.Fatalf("the stream wrote\n%q\nwant\n%q", whole.Body.String(), want)
	}

	resumed := rig.stream(t, run.ID, "alice", "2")
	if resumed.Code != http.StatusOK {
		t.Fatalf("resumed stream: status=%d body=%s", resumed.Code, resumed.Body.String())
	}
	if got := resumed.Body.String(); got != ending {
		t.Fatalf("resuming after frame 2 wrote %q, want the ending alone", got)
	}
	if done := rig.stream(t, run.ID, "alice", "3"); done.Body.String() != "" {
		t.Fatalf("resuming after the ending wrote %q, want nothing: the stream is over", done.Body.String())
	}
}

type goingStreamSink struct {
	header  http.Header
	flushed chan struct{}

	mu   sync.Mutex
	body strings.Builder
}

func (s *goingStreamSink) Header() http.Header { return s.header }

func (s *goingStreamSink) WriteHeader(int) {}

func (s *goingStreamSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.Write(p)
}

func (s *goingStreamSink) Flush() {
	select {
	case s.flushed <- struct{}{}:
	default:
	}
}

func (s *goingStreamSink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.String()
}

// If this test fails because it is brittle, delete it.
func TestGoingStreamCarriesAnEndingStoredBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	polls := clocktest.New(time.Now())
	start := polls.Now()
	reads := &goingFramesReads{}
	base := storetest.Open(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{store: storetest.SingleConnection(t, base), clock: clocktest.Held(), goingStreamPollClock: polls, tracer: reads})
	rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
	ctx := context.Background()
	run, err := rig.server.recordGoingRequest(ctx, goingAsker, "", "who is answering this?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	staged, err := base.Pool.Exec(ctx, `update going_requests set ends_at = now() + make_interval(secs => $2) where id = $1::uuid`,
		run.ID, pastTheRun.Seconds())
	if err != nil || staged.RowsAffected() != 1 {
		t.Fatalf("stage the run's ends_at ahead of the database's now(): %d rows (%v)", staged.RowsAffected(), err)
	}
	for _, frame := range []going.Event{going.Text("Nobody "), going.Text("has.")} {
		if _, err := appendGoingEvent(ctx, rig.database.Pool, run.ID, frame); err != nil {
			t.Fatalf("append %s: %v", frame.Name, err)
		}
	}

	sink := &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 4)}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Last-Event-ID", "2")
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.handler.ServeHTTP(sink, request)
	}()
	polls.AwaitArmedAt(t, "the stream's wait after its first poll, which read nothing past frame 2", start.Add(goingStreamPoll))

	var backend uint32
	var prepared int
	if err := rig.database.Pool.QueryRow(ctx, `
		select pg_backend_pid(), count(distinct statement) from pg_prepared_statements where statement = any($1::text[])
	`, []string{goingEventsAfter, goingRunStateOf}).Scan(&backend, &prepared); err != nil {
		t.Fatalf("read the statements the stream's connection has prepared: %v", err)
	}
	if prepared != 2 {
		t.Fatalf("the stream's connection (backend %d) has prepared %d of its poll's two statements, want both: its second poll would prepare the state read, and wait on the lock there, before its frames read runs", backend, prepared)
	}

	ending, err := base.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction that ends the run: %v", err)
	}
	defer ending.Rollback(ctx)
	if _, err := ending.Exec(ctx, `lock table going_requests in access exclusive mode`); err != nil {
		t.Fatalf("lock going_requests: %v", err)
	}
	if _, err := ending.Exec(ctx, `
		insert into going_events (request_id, sequence, name, data)
		values ($1::uuid, 3, $2, '{"items":0,"words":2}'::jsonb)
	`, run.ID, contracts.GoingEventEnd); err != nil {
		t.Fatalf("store the ending: %v", err)
	}
	polls.Advance(goingStreamPoll)
	testwait.Until(t, "the stream's state read waiting on going_requests (the waiters pg_locks holds)", func() (int, bool) {
		var waiting int
		if err := base.Pool.QueryRow(ctx, `
			select count(*) from pg_locks where relation = 'going_requests'::regclass and not granted
			  and database = (select oid from pg_database where datname = current_database())
		`).Scan(&waiting); err != nil {
			t.Fatalf("read what is waiting on going_requests: %v", err)
		}
		return waiting, waiting > 0
	})
	var waitingAt string
	if err := base.Pool.QueryRow(ctx, `
		select coalesce((select a.query from pg_stat_activity a where a.pid = $1 and exists (
		  select from pg_locks l where l.pid = a.pid and l.relation = 'going_requests'::regclass and not l.granted
		)), '')
	`, backend).Scan(&waitingAt); err != nil {
		t.Fatalf("read where the stream's backend waits: %v", err)
	}
	if waitingAt != goingRunStateOf {
		t.Fatalf("the stream's backend %d waits on going_requests at %q, want its state read (goingRunStateOf): the lock the row holds is not what the second poll's state read waits on", backend, waitingAt)
	}

	if err := ending.Commit(ctx); err != nil {
		t.Fatalf("commit the ending: %v", err)
	}

	testwait.Until(t, "the stream's end once its run's ending committed (the waits it armed since)", func() ([]time.Time, bool) {
		armed := polls.Armed()
		select {
		case <-served:
			return armed, true
		default:
		}
		if len(armed) > 0 {
			t.Fatalf("the stream armed another wait (%v) once the ending committed: the state read the lock held did not answer the ending, so no ending fell between the stream's two reads", armed)
		}
		return armed, false
	})
	want := "id: 3\nevent: " + contracts.GoingEventEnd + "\ndata: {\"items\":0,\"words\":2}\n\n"
	if got := sink.text(); got != want {
		t.Fatalf("the stream wrote %q, want the ending %q: the frame a run ended on reaches the reader waiting for it", got, want)
	}
	if n := reads.n.Load(); n != 3 {
		t.Fatalf("the stream read its frames %d times, want 3 (the first poll, the second whose frames read missed the ending its state read held, and the read that state sent it to): "+
			"no ending was stored between the stream's two reads, so the row proves nothing of a stream that ends on the run merely holding one", n)
	}
}

type goingFramesReads struct{ n atomic.Int64 }

func (r *goingFramesReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (r *goingFramesReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *goingFramesReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *goingFramesReads) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if data.SQL == goingEventsAfter {
		r.n.Add(1)
	}
}

func (r *goingFramesReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestGoingStreamAnswersEveryRunItWillNotServeAlike(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	mine, err := rig.server.recordGoingRequest(context.Background(), goingAsker, "", "what is going on?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}

	answers := map[string]*httptest.ResponseRecorder{
		"a run nobody asked for":   rig.stream(t, "00000000-0000-4000-8000-00000000000a", "alice", ""),
		"an id that is not a uuid": rig.stream(t, "not-a-uuid", "alice", ""),
		"another caller's run":     rig.stream(t, mine.ID, "bob", ""),
	}
	for name, response := range answers {
		if response.Code != http.StatusNotFound {
			t.Fatalf("%s: status=%d body=%s, want 404", name, response.Code, response.Body.String())
		}
		refusal := decodeBody[refusalAnswer](t, response)
		if refusal.Code != apicode.GoingRequestNotFound.V1Name() {
			t.Fatalf("%s: code=%q, want %s", name, refusal.Code, apicode.GoingRequestNotFound.V1Name())
		}
	}
	bodies := map[string]bool{}
	for _, response := range answers {
		bodies[response.Body.String()] = true
	}
	if len(bodies) != 1 {
		t.Fatalf("the three refusals read %v, want one body for all three", bodies)
	}
}

func TestGoingStreamEndsARunWhosePodIsGone(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	var id string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into going_requests (author, project, words, created_at, ends_at)
		values ('{"kind":"user","id":"alice"}'::jsonb, '', 'what happened to the pod?',
		        now() - interval '2 minutes', now() - interval '90 seconds')
		returning id::text
	`).Scan(&id); err != nil {
		t.Fatalf("write the run of a pod that died: %v", err)
	}

	response := rig.stream(t, id, "alice", "")
	if response.Code != http.StatusOK {
		t.Fatalf("stream: status=%d body=%s", response.Code, response.Body.String())
	}
	want := fmt.Sprintf("id: 1\nevent: %s\ndata: {\"code\":\"%s\"}\n\n", contracts.GoingEventError, contracts.GoingErrorAnswerDidNotArrive)
	if response.Body.String() != want {
		t.Fatalf("the stream wrote %q, want the deadline's error %q", response.Body.String(), want)
	}
	stored, err := readGoingTerminalEvent(context.Background(), rig.database.Pool, id)
	if err != nil {
		t.Fatalf("read the stored ending: %v", err)
	}
	if stored.Sequence != 1 || stored.Event.Name != contracts.GoingEventError {
		t.Fatalf("the record holds %+v, want the deadline's error stored as the run's one ending", stored)
	}
	if again := rig.stream(t, id, "alice", ""); again.Body.String() != want {
		t.Fatalf("reading it again wrote %q, want the stored ending %q", again.Body.String(), want)
	}
}

func TestTheCapabilityRouteNamesTheGroupsModel(t *testing.T) {
	t.Parallel()
	none, _, _, _ := newRegisteredTestServer(t, testServerOptions{})
	for path, want := range map[string]string{
		"/api/v1/going/capability":    `{"model_configured":false,"answer":{"configured":false,"model":""}}`,
		"/api/v2/settings/text-model": `{"model_configured":false}`,
	} {
		if response := sessionRequest(t, none, http.MethodGet, path, nil); response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
			t.Fatalf("%s with no model: status=%d body=%s, want %s", path, response.Code, response.Body.String(), want)
		}
	}
	configured, _, _, _ := newRegisteredTestServer(t, testServerOptions{answerer: &fakeAnswerer{}, answerModel: "claude-opus-5-5"})
	for path, want := range map[string]string{
		"/api/v1/going/capability":    `{"model_configured":true,"answer":{"configured":true,"model":"claude-opus-5-5"}}`,
		"/api/v2/settings/text-model": `{"model_configured":true}`,
	} {
		if response := sessionRequest(t, configured, http.MethodGet, path, nil); response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
			t.Fatalf("%s with a model: status=%d body=%s, want %s", path, response.Code, response.Body.String(), want)
		}
	}
	if unauthenticated := dispatchRequest(t, configured, http.MethodGet, "/api/v1/going/capability", nil, ""); unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("with no credential: status=%d body=%s, want 401", unauthenticated.Code, unauthenticated.Body.String())
	}
}

func TestGoingRequestWithNoModelConfiguredStreamsThatFault(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)

	response := rig.ask(t, "alice", map[string]any{"words": "is anybody answering?"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask with no model: status=%d body=%s", response.Code, response.Body.String())
	}
	run := decodeBody[askedRun](t, response)
	if frames := rig.awaitTerminal(t, run.ID); len(frames) != 1 ||
		frames[0] != fmt.Sprintf(`1 %s {"code":"%s"}`, contracts.GoingEventError, contracts.GoingErrorNoModelConfigured) {
		t.Fatalf("the record holds %v, want the one no-model-configured frame", frames)
	}

	stream := rig.stream(t, run.ID, "alice", "")
	want := fmt.Sprintf("id: 1\nevent: %s\ndata: {\"code\":\"%s\"}\n\n", contracts.GoingEventError, contracts.GoingErrorNoModelConfigured)
	if stream.Code != http.StatusOK || stream.Body.String() != want {
		t.Fatalf("the stream wrote %q (status %d), want %q", stream.Body.String(), stream.Code, want)
	}
}

func TestGoingStreamRefusesAnotherOwnersPersonalToken(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	alice := personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	bob := personalTokenOwnedBy(t, rig.database, "bob", model.ScopePerson)

	asked := rig.askUnder(t, alice, map[string]any{"words": "who owns the broadcast order?"})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask under alice's token: status=%d body=%s", asked.Code, asked.Body.String())
	}
	run := decodeBody[askedRun](t, asked)
	rig.awaitTerminal(t, run.ID)

	refused := rig.streamUnder(t, run.ID, bob)
	if refused.Code != http.StatusNotFound {
		t.Fatalf("bob's token reading alice's run: status=%d body=%s, want 404", refused.Code, refused.Body.String())
	}
	if refusal := decodeBody[refusalAnswer](t, refused); refusal.Code != apicode.GoingRequestNotFound.V1Name() {
		t.Fatalf("bob's token reading alice's run: code=%q, want %s", refusal.Code, apicode.GoingRequestNotFound.V1Name())
	}
	own := rig.streamUnder(t, run.ID, alice)
	if own.Code != http.StatusOK || own.Body.String() == "" {
		t.Fatalf("alice's own token reading her run: status=%d body=%q, want the run's frames", own.Code, own.Body.String())
	}
}

func TestAGoingRunAskedUnderAnEarlierBuildsOwnerAnswersItsCanonicalOwner(t *testing.T) {
	t.Parallel()
	const owner, stored = "dana@example.com", "Dana@Example.COM"
	rig := newGoingRoutesRig(t, nil)
	dana := personalTokenOwnedBy(t, rig.database, owner, model.ScopePerson)

	asked := rig.askUnder(t, dana, map[string]any{"words": "who asked this run?"})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask under dana's token: status=%d body=%s", asked.Code, asked.Body.String())
	}
	run := decodeBody[askedRun](t, asked)
	rig.awaitTerminal(t, run.ID)
	if moved, err := rig.database.Pool.Exec(context.Background(),
		`update going_requests set author = jsonb_set(author, '{owner}', to_jsonb($2::text)) where id = $1::uuid`, run.ID, stored); err != nil {
		t.Fatalf("store the run under the owner %s: %v", stored, err)
	} else if moved.RowsAffected() != 1 {
		t.Fatalf("restated %d run(s) with id %s, want the run", moved.RowsAffected(), run.ID)
	}
	recorded, err := rig.server.readGoingRequest(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("read the recorded run: %v", err)
	}
	if recorded.Author.Owner == nil || *recorded.Author.Owner != stored {
		t.Fatalf("the record holds the author %+v, want the owner %s an earlier build stored", recorded.Author, stored)
	}

	response := rig.streamUnder(t, run.ID, dana)
	if response.Code != http.StatusOK {
		t.Fatalf("the going run asked under the owner %s answers %d to the same token's canonical owner %s, want 200", stored, response.Code, owner)
	}
	want := fmt.Sprintf("id: 1\nevent: %s\ndata: {\"code\":\"%s\"}\n\n", contracts.GoingEventError, contracts.GoingErrorNoModelConfigured)
	if response.Body.String() != want {
		t.Fatalf("the stream wrote %q, want the run's one frame %q", response.Body.String(), want)
	}
}

func TestGoingRequestRefusesAnAskerThatNamesNobody(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{frames: []going.Event{going.End(1, 0)}}
	rig := newGoingRoutesRig(t, answerer)

	asked := rig.askUnder(t, "agent-token", map[string]any{"words": "whose run is this?"})
	if asked.Code != http.StatusForbidden {
		t.Fatalf("ask under the shared token: status=%d body=%s, want 403", asked.Code, asked.Body.String())
	}
	if refusal := decodeBody[refusalAnswer](t, asked); refusal.Code != apicode.GoingAskerNamesNobody.V1Name() {
		t.Fatalf("ask under the shared token: code=%q, want %s", refusal.Code, apicode.GoingAskerNamesNobody.V1Name())
	}
	var recorded int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from going_requests`).Scan(&recorded); err != nil {
		t.Fatalf("count the recorded runs: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("the refused ask recorded %d runs, want none", recorded)
	}
	if questions, _, _ := answerer.read(); len(questions) != 0 {
		t.Fatalf("the refused ask reached the model with %q, want nothing asked of it", questions)
	}
}

func TestGoingStreamRefusesARunWhoseAuthorNamesNobody(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)

	nobodys, err := rig.server.recordGoingRequest(context.Background(), model.Actor{}, "", "whose run is this?")
	if err != nil {
		t.Fatalf("record a run naming nobody: %v", err)
	}
	refused := rig.streamUnder(t, nobodys.ID, "agent-token")
	if refused.Code != http.StatusNotFound {
		t.Fatalf("the shared token reading a run naming nobody: status=%d body=%s, want 404", refused.Code, refused.Body.String())
	}
	if refusal := decodeBody[refusalAnswer](t, refused); refusal.Code != apicode.GoingRequestNotFound.V1Name() {
		t.Fatalf("the shared token reading a run naming nobody: code=%q, want %s", refusal.Code, apicode.GoingRequestNotFound.V1Name())
	}

	subject := "system:serviceaccount:dispatch:answerer"
	pod, err := rig.server.recordGoingRequest(context.Background(), model.Actor{Service: &subject}, "", "what is this pod running?")
	if err != nil {
		t.Fatalf("record a pod's run: %v", err)
	}
	crossed := rig.streamUnder(t, pod.ID, "agent-token")
	if crossed.Code != http.StatusNotFound {
		t.Fatalf("the shared token reading a pod's run: status=%d body=%s, want 404", crossed.Code, crossed.Body.String())
	}
}

func TestGoingStreamReadsAResumePointPastTheSequenceColumnAsNone(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	ctx := context.Background()
	run, err := rig.server.recordGoingRequest(ctx, goingAsker, "", "how far can a reader resume?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	if _, err := appendGoingEvent(ctx, rig.database.Pool, run.ID, going.Text("Nobody has.")); err != nil {
		t.Fatalf("append the answer: %v", err)
	}
	if _, err := endGoingRun(ctx, rig.database.Pool, run.ID, going.End(2, 0)); err != nil {
		t.Fatalf("end the run: %v", err)
	}

	want := "id: 1\nevent: text\ndata: {\"text\":\"Nobody has.\"}\n\n" +
		"id: 2\nevent: end\ndata: {\"items\":0,\"words\":2}\n\n"
	for _, resume := range []string{"2147483648", "9223372036854775808", "-1"} {
		response := rig.stream(t, run.ID, "alice", resume)
		if response.Code != http.StatusOK || response.Body.String() != want {
			t.Fatalf("resuming from %s wrote %q (status %d), want the whole stream %q",
				resume, response.Body.String(), response.Code, want)
		}
	}
}

type cursorAnswerer struct {
	pool    *store.Pool
	opened  chan struct{}
	release chan struct{}
	failed  error
}

func (c *cursorAnswerer) Run(ctx context.Context, _ going.Request, emit func(going.Event) error) error {
	rows, err := c.pool.Query(ctx, `select 1`)
	if err == nil {
		close(c.opened)
		<-c.release
		rows.Close()
	} else {
		c.failed = err
		close(c.opened)
	}
	return emit(going.Fault(contracts.GoingErrorAnswerFailed))
}

func TestGoingRequestGivesItsRunAConnectionMarkOfItsOwn(t *testing.T) {
	t.Parallel()
	answerer := &cursorAnswerer{opened: make(chan struct{}), release: make(chan struct{})}
	rig := newGoingRoutesRig(t, answerer)
	answerer.pool = rig.database.Pool
	release := sync.OnceFunc(func() { close(answerer.release) })
	defer release()

	marked := poolguard.WithTransactionTracking(context.Background())
	request := httptest.NewRequestWithContext(marked, http.MethodPost, "/api/v2/going-requests", nil)
	request = withDecodedV2(request, &v2Request{bodyRead: true, body: createGoingRequestInput{Words: "who holds the connection?"}})
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	rig.server.createGoingRequestV2(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := decodeBody[askedRun](t, response)

	testwait.Receive(t, "the detached run to open its cursor", answerer.opened)
	if answerer.failed != nil {
		t.Fatalf("the detached run could not open a cursor: %v", answerer.failed)
	}
	if _, err := rig.database.Pool.Exec(marked, `select 1`); err != nil {
		t.Fatalf("the key's settle was refused while the run held a cursor: %v", err)
	}
	release()
	rig.awaitTerminal(t, run.ID)
}

func TestGoingRequestAnswersTheFailureWhenItsRunCannotBeDetached(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{frames: []going.Event{going.End(1, 0)}}
	rig := newGoingRoutesRig(t, answerer)
	signedIn := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
	signedIn.Header.Set("X-Dispatch-User", "alice")
	actor, human, err := rig.server.optionalActor(signedIn)
	if err != nil {
		t.Fatalf("resolve alice before the hold: %v", err)
	}
	resolved := context.WithValue(context.Background(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human})
	held, release := poolguard.HoldsConnection(resolved)
	defer release()

	request := httptest.NewRequestWithContext(held, http.MethodPost, "/api/v2/going-requests", nil)
	request = withDecodedV2(request, &v2Request{bodyRead: true, body: createGoingRequestInput{Words: "who answers a run nothing can detach?"}})
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	rig.server.createGoingRequestV2(response, request)

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("ask: status=%d body=%s, want 500, the refusal of a second connection, and not a run nothing answers", response.Code, response.Body.String())
	}
	var recorded int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from going_requests`).Scan(&recorded); err != nil {
		t.Fatalf("count the recorded runs: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("the failed ask recorded %d runs, want none: nothing would ever answer them", recorded)
	}
	if questions, _, _ := answerer.read(); len(questions) != 0 {
		t.Fatalf("the failed ask reached the model with %q, want nothing asked of it", questions)
	}
}
