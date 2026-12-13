package daemon

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A server of another build can hide the filter-update behavior these tests exercise.

type heardReplayServer struct {
	t       *testing.T
	url     string
	monitor string
	client  *http.Client
	probe   *nats.Conn
	js      jetstream.JetStream
	stream  jetstream.Stream
}

func newHeardReplayServer(t *testing.T) *heardReplayServer {
	t.Helper()
	binary := os.Getenv("LEGION_TEST_NATS_SERVER_BIN")
	if binary == "" {
		t.Fatal("precondition: LEGION_TEST_NATS_SERVER_BIN must name the nats-server binary pinned in .github/ci-tools.yaml")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logs := &testlog.Buffer{}
	process := exec.Command(binary, "-js", "-a", testnats.LoopbackIP().String(), "-p", "-1", "-m", "-1", "-sd", filepath.Join(dir, "store"), "-ports_file_dir", dir)
	process.Stdout, process.Stderr = logs, logs
	if err := process.Start(); err != nil {
		t.Fatalf("precondition: start the pinned nats-server: %v", err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = process.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			if err := process.Process.Signal(os.Interrupt); err != nil && err != os.ErrProcessDone {
				t.Errorf("stop the test's nats-server: %v", err)
			}
			testwait.Receive(t, "the test's nats-server process to exit", done)
		}
		if waitErr != nil {
			t.Errorf("the test's nats-server exited: %v\n%s", waitErr, logs.String())
		}
	})
	var ports struct {
		Nats       []string `json:"nats"`
		Monitoring []string `json:"monitoring"`
	}
	testwait.Eventually(t, "the pinned nats-server's client and monitoring ports", func() bool {
		select {
		case <-done:
			t.Fatalf("precondition: pinned nats-server exited before reporting its ports: %v\n%s", waitErr, logs.String())
		default:
		}
		files, err := filepath.Glob(filepath.Join(dir, "*.ports"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 1 {
			return false
		}
		raw, err := os.ReadFile(files[0])
		return err == nil && json.Unmarshal(raw, &ports) == nil && len(ports.Nats) == 1 && len(ports.Monitoring) == 1
	})
	s := &heardReplayServer{t: t, url: ports.Nats[0], monitor: ports.Monitoring[0],
		client: &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}}
	var version struct {
		Version string `json:"version"`
	}
	s.readMonitor("/varz", &version)
	t.Logf("NATS server version=%s read from %s/varz", version.Version, s.monitor)
	t.Logf("effective test.timeout=%s", flag.Lookup("test.timeout").Value.String())
	if version.Version != "2.15.3" {
		t.Fatalf("precondition: connected NATS server version=%s, want 2.15.3", version.Version)
	}
	if _, err := testnatsstream.Provision([]string{s.url}, testnatsstream.Settings{}); err != nil {
		t.Fatalf("precondition: provision ENVOY_NOTIFICATIONS: %v", err)
	}
	s.probe = testnats.Connect(t, s.url, nats.Name("heard-replay-probe/"+t.Name()))
	if s.js, err = jetstream.New(s.probe); err != nil {
		t.Fatal(err)
	}
	if s.stream, err = s.js.Stream(testwait.Context(t), "ENVOY_NOTIFICATIONS"); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *heardReplayServer) readMonitor(path string, value any) {
	s.t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(s.t), http.MethodGet, s.monitor+path, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	response, err := s.client.Do(request)
	if err != nil {
		s.t.Fatalf("read nats-server monitoring %s: %v", path, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		s.t.Fatalf("read nats-server monitoring %s: %s", path, response.Status)
	}
	if err := json.NewDecoder(response.Body).Decode(value); err != nil {
		s.t.Fatalf("decode nats-server monitoring %s: %v", path, err)
	}
}

func (s *heardReplayServer) delivered() uint64 {
	s.t.Helper()
	var varz struct {
		OutMsgs uint64 `json:"out_msgs"`
	}
	var connz struct {
		Connections []struct {
			Name    string `json:"name"`
			OutMsgs uint64 `json:"out_msgs"`
		} `json:"connections"`
	}
	s.readMonitor("/varz", &varz)
	s.readMonitor("/connz?state=all&limit=1024", &connz)
	var probes uint64
	for _, connection := range connz.Connections {
		if strings.HasPrefix(connection.Name, "heard-replay-probe/") {
			probes += connection.OutMsgs
		}
	}
	if probes > varz.OutMsgs {
		s.t.Fatalf("precondition: own connection out_msgs=%d exceeds server out_msgs=%d", probes, varz.OutMsgs)
	}
	return varz.OutMsgs - probes
}

func (s *heardReplayServer) deliveredWindow(name string, before uint64) {
	s.t.Helper()
	after := s.delivered()
	if after < before {
		s.t.Fatalf("precondition: server delivered count moved backwards: %d to %d", before, after)
	}
	count := after - before
	s.t.Logf("delivered window=%s server_out_msgs_less_probe_connections=%d", name, count)
	if count >= 10000 {
		s.t.Errorf("%s delivered %d messages, want fewer than 10000", name, count)
	}
}

func (s *heardReplayServer) consumer(durable string) *jetstream.ConsumerInfo {
	s.t.Helper()
	consumer, err := s.stream.Consumer(testwait.Context(s.t), durable)
	if err != nil {
		s.t.Fatalf("read consumer %s: %v", durable, err)
	}
	return consumer.CachedInfo()
}

func (s *heardReplayServer) pendingZero(durables []string) bool {
	for _, durable := range durables {
		info := s.consumer(durable)
		if info.NumPending != 0 || info.NumAckPending != 0 {
			return false
		}
	}
	return true
}

func (s *heardReplayServer) consuming(durables []string) bool {
	return testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		for _, durable := range durables {
			if s.consumer(durable).NumWaiting == 0 {
				return false
			}
		}
		return true
	})
}

type heardReplayApplication struct {
	Source    string
	EventID   string
	XID       string
	Committed time.Time
}

type heardReplayCounter struct {
	mu      sync.Mutex
	applied []heardReplayApplication
}

func (c *heardReplayCounter) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	var application heardReplayApplication
	if err := tx.QueryRow(ctx, `select source, event_id, pg_current_xact_id()::text from processed_events
		where xmin = pg_current_xact_id()::text::xid`).Scan(&application.Source, &application.EventID, &application.XID); err != nil {
		return intake.Result{}, fmt.Errorf("identify the event whose handlers ran: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into heard_replay_applications (source, event_id, xid) values ($1, $2, $3)`,
		application.Source, application.EventID, application.XID); err != nil {
		return intake.Result{}, err
	}
	store.OnCommit(ctx, func() {
		application.Committed = time.Now()
		c.mu.Lock()
		c.applied = append(c.applied, application)
		c.mu.Unlock()
	})
	return intake.Result{}, nil
}

func (c *heardReplayCounter) applications(source, id string) []heardReplayApplication {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(c.applied), func(application heardReplayApplication) bool {
		return application.Source != source || application.EventID != id
	})
}

func heardReplayAudit(t *testing.T, pool *store.Pool) {
	t.Helper()
	_, err := pool.Exec(testwait.Context(t), `
		create table heard_replay_applications (source text not null, event_id text not null, xid text not null);
		create table heard_replay_effects (
			source text not null, event_id text not null, published_at timestamptz not null,
			table_name text not null, row_key jsonb not null, field text[] not null, value jsonb not null);
		create table heard_replay_writes (
			id bigserial primary key, xid text not null, written_at timestamptz not null,
			table_name text not null, before_row jsonb, after_row jsonb);
		create function heard_replay_write() returns trigger language plpgsql as $$
		begin
			insert into heard_replay_writes (xid, written_at, table_name, before_row, after_row)
			values (pg_current_xact_id()::text, clock_timestamp(), tg_table_name,
				case when tg_op = 'INSERT' then null else to_jsonb(old) end,
				case when tg_op = 'DELETE' then null else to_jsonb(new) end);
			return null;
		end $$;
		create trigger heard_replay_write after insert or update or delete on phases for each row execute function heard_replay_write();
		create trigger heard_replay_write after insert or update or delete on pull_requests for each row execute function heard_replay_write();
		create trigger heard_replay_write after insert or update or delete on dispatch_issues for each row execute function heard_replay_write();
		create trigger heard_replay_write after insert or update or delete on admission_rank for each row execute function heard_replay_write();
		create trigger heard_replay_write after insert or update or delete on outbox for each row execute function heard_replay_write();`)
	if err != nil {
		t.Fatalf("install the event transaction and effect write counters: %v", err)
	}
}

// Evidence runs keep fixed read windows; ordinary CI waits only as long as the property needs.
func heardReplayRead(t *testing.T, start time.Time, window time.Duration, what string, ready func() bool) bool {
	t.Helper()
	deadline := start.Add(window)
	if os.Getenv("LEGION_HEARD_REPLAY_WINDOWS") == "check" {
		if left := time.Until(deadline); left > 0 {
			timer := time.NewTimer(left)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-testwait.Context(t).Done():
				t.Fatalf("%s: test deadline passed before the fixed %s read", what, window)
			}
		}
		return ready()
	}
	return testwait.Holds(max(0, time.Until(deadline)), testwait.Poll, ready)
}

func heardReplayBarrier(t *testing.T, pool *store.Pool, server *heardReplayServer, durables []string) bool {
	t.Helper()
	var pending int
	if err := pool.QueryRow(testwait.Context(t), `select count(*) from consumer_positions where consumer like '%/widen/%'`).Scan(&pending); err != nil {
		t.Errorf("read pending subject replay rows: %v", err)
		return false
	}
	return pending == 0 && server.pendingZero(durables)
}

const heardReplayHead = "abcdef1234567890abcdef1234567890abcdef12"

type heardReplayRig struct {
	t       *testing.T
	server  *heardReplayServer
	w       *workflowRuntime
	client  *heardReplayDispatch
	counter *heardReplayCounter
	stop    func()
}

type heardReplayDispatch struct {
	*repositoryDispatch
	projects shelvedEvents
	rank     func(context.Context, string, []string, []string, []string, []string) (dispatch.DeliveryRankAnswer, error)
}

func (d *heardReplayDispatch) ProjectEvent(ctx context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return d.projects.readOr(ctx, project, id, d.outboxDispatch.ProjectEvent)
}

func (d *heardReplayDispatch) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	if d.rank != nil {
		return d.rank(ctx, project, returned, starting, holding, waiting)
	}
	return d.repositoryDispatch.DeliveryRank(ctx, project, returned, starting, holding, waiting)
}

type heardReplayEvent struct {
	name, source, id, subject string
	envelope                  map[string]any
	sequence                  uint64
	effects                   []heardReplayEffect
	published                 time.Time
}

// Some effects disappear before the read: the outbox finishes a read, and a rank read clears unread.
type heardReplayEffect struct {
	table    string
	key      map[string]any
	field    []string
	value    any
	captured bool
}

func newHeardReplayRig(t *testing.T, slots int) *heardReplayRig {
	t.Helper()
	s := newHeardReplayServer(t)
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Merging, "in_progress")
	captureHeadAt(t, pool, heardReplayHead)
	w := copyRuntime(t, pool, &copyBoard{}, slots)
	client := &heardReplayDispatch{repositoryDispatch: &repositoryDispatch{outboxDispatch: outboxDispatch{t: t}}}
	client.show(issue("CAPTURE-1", "acme/widgets", "in_progress", false, "", 1))
	w.dispatch = client
	w.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(out http.ResponseWriter, in *http.Request) {
		switch {
		case strings.HasSuffix(in.URL.Path, "/collaborators/a-writer/permission"):
			fmt.Fprint(out, `{"permission":"write","user":{"login":"a-writer"}}`)
		case strings.HasSuffix(in.URL.Path, "/pulls/102"):
			fmt.Fprintf(out, `{"number":102,"state":"open","merged":false,"mergeable":true,"mergeable_state":"clean","head":{"sha":%q,"ref":"legion/CAPTURE-3"},"base":{"ref":"main"}}`, heardReplayHead)
		case strings.HasPrefix(in.URL.Path, "/repos/") && len(strings.Split(strings.TrimPrefix(in.URL.Path, "/repos/"), "/")) == 2:
			fmt.Fprintf(out, `{"full_name":%q,"default_branch":"main"}`, strings.TrimPrefix(in.URL.Path, "/repos/"))
		default:
			githubtest.Unexpected(t, out, in)
		}
	}})
	w.defaultBranches = newDefaultBranches(w.tokens, w.repositories, w.githubAPI, defaultBranchTTL, time.Now)
	heardReplayAudit(t, w.pool)
	r := &heardReplayRig{t: t, server: s, w: w, client: client, counter: &heardReplayCounter{}}
	r.seedHistory()
	r.boot()
	return r
}

func (r *heardReplayRig) boot() time.Time {
	r.t.Helper()
	started := time.Now()
	cfg := config.Config{Project: "CAPTURE", NatsURLs: []string{r.server.url}, WorkerRPCTimeout: hangGuardAckWait(r.t),
		Projects: map[string]config.Project{"CAPTURE": {}}}
	if err := r.w.connect(testwait.Context(r.t), cfg, natsConnection{}); err != nil {
		r.t.Fatalf("open the daemon's durable consumers: %v", err)
	}
	ctx, cancel := context.WithCancel(store.ForConcurrentWorker(r.t.Context()))
	done := make(chan error, 1)
	handlers := append([]intake.Handler{r.counter}, r.w.handlers...)
	go func() { done <- r.w.consumers.Run(ctx, handlers...) }()
	var once sync.Once
	r.stop = func() {
		once.Do(func() {
			cancel()
			if err := testwait.Receive(r.t, "the daemon's consumers to stop", done); err != nil {
				r.t.Errorf("stop intake: %v", err)
			}
			r.w.closeNATS()
		})
	}
	r.t.Cleanup(r.stop)
	return started
}

func (r *heardReplayRig) seedHistory() {
	r.t.Helper()
	const count = 10000
	githubIDs, dispatchIDs := make([]string, count), make([]string, count)
	var lastGitHub, lastDispatch uint64
	for i := range count {
		id := fmt.Sprintf("heard-history-%d", i)
		subject := "notifications.github.acme.widgets.push.branch.legion/CAPTURE-1"
		envelope := heardReplayEnvelope(subject, "github", id, map[string]any{
			"kind": "push", "repo": "acme/widgets", "ref": "refs/heads/legion/CAPTURE-1", "before": heardReplayHead, "after": heardReplayHead,
		})
		lastGitHub = r.publish(subject, envelope)
		githubIDs[i] = "github." + id
		event := busEvent{ID: int64(i + 1), Key: "CAPTURE-1", Seq: int64(i + 1), Type: "issue.updated", At: time.Now(),
			Payload: map[string]any{"title": "history", "status": "in_progress", "resolved_repo": "acme/widgets"}}
		subject = dispatchSubject(event.Key, event.Type)
		lastDispatch = r.publish(subject, dispatchEnvelope(subject, event.ID, event.raw()))
		dispatchIDs[i] = intake.DispatchEventID(event.ID)
	}
	if err := store.Transact(testwait.Context(r.t), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for source, ids := range map[string][]string{"github": githubIDs, "dispatch": dispatchIDs} {
			if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) select $1, unnest($2::text[])`, source, ids); err != nil {
				return err
			}
		}
		for durable, sequence := range map[string]uint64{"github": lastGitHub, "dispatch": lastDispatch} {
			message, err := r.server.stream.GetMsg(ctx, sequence)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into consumer_positions (consumer, stream_seq, stream_time) values ($1, $2, $3)`,
				"legion-go-CAPTURE-"+durable, int64(sequence), message.Time.Truncate(time.Microsecond)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("precondition: seed 20000 applied events and durable positions: %v", err)
	}
	r.t.Log("seeded 20000 applied events: 10000 GitHub pushes on A and 10000 Dispatch issue events")
}

func (r *heardReplayRig) verifySeed() {
	r.t.Helper()
	before := r.server.delivered()
	subject := "notifications.github.acme.widgets.push.branch.legion/CAPTURE-1"
	sequence := r.publish(subject, heardReplayEnvelope(subject, "github", "heard-history-0", map[string]any{
		"kind": "push", "repo": "acme/widgets", "ref": "refs/heads/legion/CAPTURE-1", "before": heardReplayHead, "after": heardReplayHead}))
	r.acknowledged("github", sequence)
	if got := len(r.counter.applications("github", "github.heard-history-0")); got != 0 {
		r.t.Fatalf("precondition: redelivered seeded event applied %d handlers, want 0", got)
	}
	if got := r.server.delivered(); got <= before {
		r.t.Fatalf("precondition: seeded redelivery is absent from server out_msgs: before=%d after=%d", before, got)
	}
	r.t.Log("seeded redelivery: processed mark retained, 0 handler applications, server out_msgs increased")
}

func heardReplayEnvelope(subject, source, id string, payload map[string]any) map[string]any {
	raw, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return map[string]any{"event_id": id, "source": source, "source_event_id": id, "dedupe_key": source + "." + id,
		"topic": subject, "issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": string(raw), "trace_id": id}
}

func (r *heardReplayRig) publish(subject string, envelope map[string]any) uint64 {
	r.t.Helper()
	raw, err := json.Marshal(envelope)
	if err != nil {
		r.t.Fatal(err)
	}
	ack, err := r.server.js.Publish(testwait.Context(r.t), subject, raw)
	if err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

func (r *heardReplayRig) register(event *heardReplayEvent) {
	r.t.Helper()
	if err := r.w.pool.QueryRow(testwait.Context(r.t), `select clock_timestamp()`).Scan(&event.published); err != nil {
		r.t.Fatalf("precondition: read the publication clock for %s: %v", event.name, err)
	}
	for _, effect := range event.effects {
		key, _ := json.Marshal(effect.key)
		value, _ := json.Marshal(effect.value)
		if _, err := r.w.pool.Exec(testwait.Context(r.t), `insert into heard_replay_effects
			(source,event_id,published_at,table_name,row_key,field,value) values ($1,$2,$3,$4,$5,$6,$7)`,
			event.source, event.id, event.published, effect.table, key, effect.field, value); err != nil {
			r.t.Fatalf("precondition: record %s's effect predicate: %v", event.name, err)
		}
	}
}

func (r *heardReplayRig) github(name string, number int, kind string, payload map[string]any, effects ...heardReplayEffect) *heardReplayEvent {
	r.t.Helper()
	repository := "orbit/gadgets"
	if number == 86 {
		repository = "acme/widgets"
	}
	subject := intake.GitHubRepositoryPrefix(ghrepo.MustParse(repository)) + ".pr." + strconv.Itoa(number)
	if kind == "review" || kind == "checks" {
		subject += "." + kind
	}
	payload["repo"], payload["number"], payload["kind"] = repository, strconv.Itoa(number), kind
	id := "heard-" + name
	envelope := heardReplayEnvelope(subject, "github", id, payload)
	eventID := "github." + id
	if kind == "checks" {
		envelope["dedupe_key"] = "github.settlement." + name
		eventID = id
	}
	event := &heardReplayEvent{name: name, source: "github", id: eventID, subject: subject, envelope: envelope, effects: effects}
	r.register(event)
	event.sequence = r.publish(subject, envelope)
	return event
}

// A failing settlement could undo the review-round or merge-queue fixture before its value read.
func (r *heardReplayRig) checks(name string, number, generation int) *heardReplayEvent {
	key := map[string]any{"repo": "orbit/gadgets", "number": number}
	if number == 86 {
		key["repo"] = "acme/widgets"
	}
	var effects []heardReplayEffect
	for _, field := range []struct {
		path  []string
		value any
	}{
		{[]string{"checked_head"}, heardReplayHead}, {[]string{"check_runs", "0", "name"}, "unit"},
		{[]string{"check_runs", "0", "id"}, 1000 + generation}, {[]string{"generation"}, generation}, {[]string{"snapshot"}, name},
	} {
		effects = append(effects, heardReplayEffect{table: "pull_requests", key: key, field: field.path, value: field.value})
	}
	return r.github(name, number, "checks", map[string]any{"sha": heardReplayHead, "generation": generation, "snapshot": name,
		"check_runs": []map[string]any{{"name": "unit", "id": 1000 + generation}}, "failed": map[string]any{"count": 0, "checks": []string{}},
		"cancelled": map[string]any{"count": 0, "checks": []string{}}, "statuses": []any{}}, effects...)
}

func (r *heardReplayRig) review(name string) *heardReplayEvent {
	reviewer := map[string]any{"issue": "CAPTURE-2", "role": "reviewer"}
	return r.github(name, 101, "review", map[string]any{"action": "submitted", "state": "changes_requested", "author": "a-writer",
		"review_id": "100", "body": name, "commit_id": heardReplayHead, "head_sha": heardReplayHead, "submitted_at": time.Now().UTC().Format(time.RFC3339Nano)},
		heardReplayEffect{table: "phases", key: reviewer, field: []string{"decision", "state"}, value: "changes_requested"},
		heardReplayEffect{table: "phases", key: reviewer, field: []string{"decision", "head"}, value: heardReplayHead},
		heardReplayEffect{table: "phases", key: reviewer, field: []string{"decision", "person"}, value: true})
}

func (r *heardReplayRig) dequeue(name string) *heardReplayEvent {
	read := map[string]any{"issue": "CAPTURE-3", "kind": "merge_queue_read"}
	return r.github(name, 102, "pr", map[string]any{"action": "dequeued", "head_ref": "legion/CAPTURE-3",
		"head_repo": "orbit/gadgets", "head_sha": heardReplayHead},
		heardReplayEffect{table: "outbox", key: read, field: []string{"payload", "repo"}, value: "orbit/gadgets", captured: true},
		heardReplayEffect{table: "outbox", key: read, field: []string{"payload", "number"}, value: 102, captured: true},
		heardReplayEffect{table: "outbox", key: read, field: []string{"payload", "head"}, value: heardReplayHead, captured: true})
}

func (r *heardReplayRig) project(name string, id, seq int64, captured bool) *heardReplayEvent {
	r.t.Helper()
	subject := "notifications.dispatch.project.Q.project.updated"
	raw, err := json.Marshal(map[string]any{"id": id, "issue_key": nil, "artifact_id": nil, "project": "Q", "seq": seq,
		"type": "project.updated", "actor": map[string]any{"kind": "session", "id": "00000000-0000-7000-8000-000000000001"},
		"notify": false, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{"key": "Q", "name": "Q", "open_asks": 0, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"rank_order": "board_rank_alone", "gated_steps": []string{"spec"}, "proven_sessions": false}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.client.projects.Store("Q", id, raw)
	event := &heardReplayEvent{name: name, source: "dispatch", id: "rank:CAPTURE:" + intake.DispatchEventID(id), subject: subject,
		envelope: dispatchEnvelope(subject, id, raw), effects: []heardReplayEffect{{table: "admission_rank", key: map[string]any{"project": "CAPTURE"},
			field: []string{"unread", "reason"}, value: "A Dispatch update may have changed the rank setting of Q.", captured: captured}}}
	r.register(event)
	event.sequence = r.publish(subject, event.envelope)
	return event
}

func (r *heardReplayRig) issue(name string, id, seq int64) *heardReplayEvent {
	r.t.Helper()
	raw := busEvent{ID: id, Key: "CAPTURE-1", Type: "issue.updated", Seq: seq, At: time.Now(),
		Payload: map[string]any{"title": name, "status": "in_progress", "resolved_repo": "acme/widgets", "rank": "A"}}.raw()
	r.client.events.Store("CAPTURE-1", id, raw)
	subject := dispatchSubject("CAPTURE-1", "issue.updated")
	event := &heardReplayEvent{name: name, source: "dispatch", id: intake.DispatchEventID(id), subject: subject,
		envelope: dispatchEnvelope(subject, id, raw), effects: []heardReplayEffect{{table: "dispatch_issues", key: map[string]any{"key": "CAPTURE-1"},
			field: []string{"dispatch_seq"}, value: seq}}}
	r.register(event)
	event.sequence = r.publish(subject, event.envelope)
	return event
}

func (r *heardReplayRig) recordB() <-chan error {
	r.t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- store.Transact(store.ForConcurrentWorker(r.t.Context()), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
			for i, stands := range []phase.Phase{phase.Reviewing, phase.Merging} {
				key, number := "CAPTURE-"+strconv.Itoa(i+2), 101+i
				issue := record.Issue{Key: key, Tree: key, Project: "CAPTURE", Title: key, Phase: stands, Status: "in_progress",
					Rank: "A", Generation: 1, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
				if err := r.w.records.PutIssue(ctx, tx, issue); err != nil {
					return err
				}
				if err := openTreeTx(ctx, tx, "CAPTURE", key); err != nil {
					return err
				}
				if err := r.w.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "orbit/gadgets", Number: number,
					Branch: claim.IssueBranch(key), Base: "main", State: record.PullRequestOpen, HeadSHA: heardReplayHead,
					Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, Generation: -1}); err != nil {
					return err
				}
				if i == 0 {
					if err := r.w.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "review-claim"}); err != nil {
						return err
					}
					if err := r.w.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implement-claim"}); err != nil {
						return err
					}
				}
				if err := r.w.engine.ApplyRepositoryChange(ctx, tx, issue, intake.DispatchIssue{Key: key, ResolvedRepo: "orbit/gadgets",
					PreparedAgainst: "acme/widgets", RepositoryRead: &ghbranch.Repository{Name: ghrepo.MustParse("orbit/gadgets"), DefaultBranch: "main"}}); err != nil {
					return err
				}
			}
			return nil
		})
	}()
	return done
}

func (r *heardReplayRig) acknowledged(durable string, sequence uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s acknowledged through %d", durable, sequence), func() bool {
		info := r.server.consumer("legion-go-CAPTURE-" + durable)
		return info.AckFloor.Stream >= sequence && info.NumAckPending == 0 && info.NumPending == 0
	})
}

type heardReplayRefusal struct {
	w       *workflowRuntime
	entered chan struct{}
	allow   chan struct{}
	once    sync.Once
}

func (h *heardReplayRefusal) set(ctx context.Context, repositories []ghrepo.Repository) error {
	select {
	case <-h.allow:
		return h.w.consumers.SetRepositories(ctx, repositories)
	default:
		h.once.Do(func() { close(h.entered) })
		return fmt.Errorf("test: JetStream refused the GitHub filter update")
	}
}

func TestHeardReplayHeardFirst(t *testing.T) {
	t.Parallel()
	heardReplayRepository(t, "heard-first")
}

func TestHeardReplayRepositoryHeld(t *testing.T) {
	t.Parallel()
	heardReplayRepository(t, "repo-held")
}

func TestHeardReplayRepositoryRefused(t *testing.T) {
	t.Parallel()
	heardReplayRepository(t, "repo-refused")
}

func TestHeardReplayRepositoryRestart(t *testing.T) {
	t.Parallel()
	heardReplayRepository(t, "repo-restart")
}

func heardReplayRepository(t *testing.T, mode string) {
	t.Helper()
	r := newHeardReplayRig(t, 3)
	r.verifySeed()
	const durable = "legion-go-CAPTURE-github"
	const subject = "notifications.github.orbit.gadgets.>"
	durables := []string{durable, "legion-go-CAPTURE-dispatch"}
	initial := r.server.consumer(durable)
	if !slices.Contains(initial.Config.FilterSubjects, "notifications.github.acme.widgets.>") || slices.Contains(initial.Config.FilterSubjects, subject) {
		t.Fatalf("precondition: initial filters=%v, want A heard and B unheard", initial.Config.FilterSubjects)
	}
	var old []*heardReplayEvent
	if mode != "heard-first" {
		old = []*heardReplayEvent{r.review("old-review"), r.dequeue("old-dequeue")}
	}
	held := &eachHeldSubscription{calls: make(chan chan struct{})}
	refusal := &heardReplayRefusal{w: r.w, entered: make(chan struct{}), allow: make(chan struct{})}
	var heldCall chan struct{}
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			if heldCall != nil {
				close(heldCall)
			}
		})
	}
	t.Cleanup(func() {
		if heldCall == nil {
			select {
			case heldCall = <-held.calls:
			default:
			}
		}
		release()
	})
	switch mode {
	case "repo-held", "repo-restart":
		held.install(r.w)
	case "repo-refused":
		r.w.setRepositories = refusal.set
	}
	before := r.server.delivered()
	recorded := r.recordB()
	switch mode {
	case "heard-first":
		if err := testwait.Receive(t, "B's records committed and its filter updated", recorded); err != nil {
			t.Fatalf("precondition: record B: %v", err)
		}
		if err := r.w.updateRankProjects(testwait.Context(t), r.w.consumers.SetRankProjects, []string{"Q"}); err != nil {
			t.Fatalf("precondition: add Q to the Dispatch durable: %v", err)
		}
	case "repo-refused":
		testwait.Receive(t, "B's filter update refused", refusal.entered)
	default:
		heldCall = testwait.Receive(t, "B's filter update held", held.calls)
	}
	e1, e1b, e1c := r.review("E1"), r.checks("E1b", 101, 1), r.dequeue("E1c")
	a1, a2 := r.checks("A1", 86, 10), r.checks("A2", 86, 11)
	r.acknowledged("github", a2.sequence)
	lost := []*heardReplayEvent{e1, e1b, e1c}
	if mode != "heard-first" {
		info := r.server.consumer(durable)
		for _, event := range lost {
			if info.AckFloor.Stream <= event.sequence {
				t.Fatalf("precondition: %s ack floor=%d must be above %s=%d", durable, info.AckFloor.Stream, event.name, event.sequence)
			}
			if _, err := r.server.stream.GetMsg(testwait.Context(t), event.sequence); err != nil {
				t.Fatalf("precondition: %s is no longer in the stream: %v", event.name, err)
			}
		}
	}
	var start time.Time
	var e1d *heardReplayEvent
	exercised := mode == "heard-first"
	if mode == "repo-restart" {
		r.stop()
		r.w.setRepositories = func(context.Context, []ghrepo.Repository) error { return context.Canceled }
		release()
		if err := testwait.Receive(t, "the held update to end without reaching the stopped consumers", recorded); err != nil {
			t.Fatalf("precondition: record B: %v", err)
		}
		e1d = r.checks("E1d", 102, 13)
		delivered := r.server.consumer(durable).Delivered.Stream
		t.Logf("E1d start point: delivered=%d sequence=%d", delivered, e1d.sequence)
		if delivered >= e1d.sequence {
			t.Fatalf("precondition: delivered=%d before the boot must be below E1d=%d", delivered, e1d.sequence)
		}
		exercised = true
		r.w.setRepositories = nil
		start = r.boot()
	} else {
		e1d = r.checks("E1d", 102, 13)
		start = time.Now()
		delivered := r.server.consumer(durable).Delivered.Stream
		exercised = exercised || delivered < e1d.sequence
		t.Logf("E1d start point: delivered=%d sequence=%d exercised=%t", delivered, e1d.sequence, exercised)
		switch mode {
		case "repo-held":
			release()
		case "repo-refused":
			close(refusal.allow)
			if err := r.w.republishHeard(testwait.Context(t)); err != nil {
				t.Fatalf("precondition: the daemon's retry of the refused update: %v", err)
			}
		}
		if mode != "heard-first" {
			if err := testwait.Receive(t, "the recording's update to finish", recorded); err != nil {
				t.Fatalf("precondition: record B: %v", err)
			}
		}
	}
	testwait.Eventually(t, "B's added subject listed as its own entry in the accepted filter", func() bool {
		return slices.Contains(r.server.consumer(durable).Config.FilterSubjects, subject)
	})
	allApplied := heardReplayRead(t, start, 60*time.Second, "lost event effect values", func() bool {
		for _, event := range lost {
			if len(r.counter.applications(event.source, event.id)) == 0 || !r.effectValues(event) {
				return false
			}
		}
		return true
	})
	for _, event := range lost {
		applications := r.counter.applications(event.source, event.id)
		values := r.effectValues(event)
		t.Logf("%s at 60s: applications=%d effect_matches=%t", event.name, len(applications), values)
		if len(applications) != 1 || !values {
			t.Errorf("lost event %s: applications=%d effect_matches=%t at 60s, want one application with its value", event.name, len(applications), values)
		} else if late := applications[0].Committed.Sub(start); late > time.Minute {
			t.Errorf("lost event %s committed %s after the start point, want at most 60s", event.name, late)
		}
	}
	r.runQueueRead()
	var reviewDecision string
	var decisionWrites int
	if err := r.w.pool.QueryRow(testwait.Context(t), `select coalesce((select review_decision::text from pull_requests where repo='orbit/gadgets' and number=101),'null'),
		(select count(distinct w.xid) from heard_replay_writes w join heard_replay_applications a on a.xid=w.xid
			where w.table_name='pull_requests' and w.after_row @> '{"repo":"orbit/gadgets","number":101}'::jsonb
				and (w.before_row->'review_decision') is distinct from (w.after_row->'review_decision')
				and a.source=$1 and a.event_id=$2)`, e1.source, e1.id).Scan(&reviewDecision, &decisionWrites); err != nil {
		t.Errorf("read P1's review_decision beside E1's round decision: %v", err)
	}
	t.Logf("E1 beside table=pull_requests row=orbit/gadgets#101 field=review_decision value=%s writes=%d", reviewDecision, decisionWrites)
	e2 := r.checks("E2", 101, 20)
	t.Logf("E2 subject=%s kind=checks", e2.subject)
	if !heardReplayRead(t, start, 90*time.Second, "counts, E2 and replay completion", func() bool {
		return heardReplayBarrier(t, r.w.pool, r.server, durables) && len(r.counter.applications(e2.source, e2.id)) == 1 && r.effectValues(e2)
	}) {
		t.Error("E2 or the replay completion barrier was absent at the 90s read")
	}
	judged := exercised && allApplied
	t.Logf("E1d outcome: sequence=%d exercised=%t applications=%d effect_writes=%s judged=%t", e1d.sequence, exercised,
		len(r.counter.applications(e1d.source, e1d.id)), r.effectWriteCounts(e1d), judged)
	for _, event := range []*heardReplayEvent{e1, e1b, e1c, a1, a2, e2} {
		r.assertOnce(event)
	}
	if judged {
		r.assertOnce(e1d)
	} else if got := len(r.counter.applications(e1d.source, e1d.id)); got > 1 {
		t.Errorf("E1d handler applications=%d, want at most 1", got)
	}
	for _, event := range old {
		r.assertNever(event)
	}
	r.server.deliveredWindow("widening-to-first-read", before)
	first := r.snapshot()
	r.stop()
	before = r.server.delivered()
	second := r.boot()
	if !heardReplayRead(t, second, 90*time.Second, "second boot replay completion", func() bool {
		return heardReplayBarrier(t, r.w.pool, r.server, durables) && r.server.consuming(durables)
	}) {
		t.Error("the second boot did not reach the replay completion barrier with its consumers started")
	}
	if after := r.snapshot(); after != first {
		t.Errorf("counts or effect values changed after the second boot:\nfirst=%s\nsecond=%s", first, after)
	}
	r.server.deliveredWindow("second-boot-to-read", before)
}

func (r *heardReplayRig) runQueueRead() {
	r.t.Helper()
	runner := r.w.newOutbox(nil, nil, nil, nil, false)
	runner.readPullRequest, runner.applyMergeability, runner.mergeStateWait = r.w.readPullRequest, r.w.applyMergeability, r.w.mergeStateWait
	rows, err := runner.listDue(testwait.Context(r.t), "CAPTURE-3", []record.OutboxKind{record.OutboxKindMergeQueueRead}, time.Now())
	if err != nil {
		r.t.Errorf("list the merge-queue reads due: %v", err)
		return
	}
	for _, row := range rows {
		if err := runner.runRow(testwait.Context(r.t), row); err != nil {
			r.t.Errorf("run the merge-queue read of row %d against GitHub: %v", row.ID, err)
		}
	}
	r.t.Logf("merge-queue read lane ran %d row(s)", len(rows))
}

func (r *heardReplayRig) effectValues(event *heardReplayEvent) bool {
	r.t.Helper()
	for _, effect := range event.effects {
		key, _ := json.Marshal(effect.key)
		value, _ := json.Marshal(effect.value)
		var matches bool
		query := fmt.Sprintf(`select exists(select 1 from %s where to_jsonb(%s) @> $1::jsonb and to_jsonb(%s) #> $2::text[] = $3::jsonb)`,
			effect.table, effect.table, effect.table)
		args := []any{string(key), effect.field, string(value)}
		if effect.captured {
			query = `select exists(select 1 from heard_replay_writes w
				where w.table_name=$4 and w.after_row @> $1::jsonb and w.after_row #> $2::text[] = $3::jsonb
					and exists(select 1 from heard_replay_applications a where a.xid=w.xid and a.source=$5 and a.event_id=$6))`
			args = append(args, effect.table, event.source, event.id)
		}
		if err := r.w.pool.QueryRow(testwait.Context(r.t), query, args...).Scan(&matches); err != nil {
			r.t.Errorf("read %s's effect %s.%v: %v", event.name, effect.table, effect.field, err)
			return false
		}
		if !matches {
			return false
		}
	}
	return true
}

func (r *heardReplayRig) effectWrites(event *heardReplayEvent, effect heardReplayEffect) int {
	r.t.Helper()
	key, _ := json.Marshal(effect.key)
	value, _ := json.Marshal(effect.value)
	var writes int
	if err := r.w.pool.QueryRow(testwait.Context(r.t), `select count(distinct xid) from heard_replay_writes w
		where table_name=$1 and after_row @> $2::jsonb and after_row #> $3::text[] = $4::jsonb
		and (exists(select 1 from heard_replay_applications a where a.xid=w.xid and a.source=$5 and a.event_id=$6)
			or (not exists(select 1 from heard_replay_applications a where a.xid=w.xid)
				and (before_row #> $3::text[]) is distinct from (after_row #> $3::text[])
				and (select e.event_id from heard_replay_effects e
					where e.table_name=w.table_name and w.after_row @> e.row_key and e.field=$3
						and e.value=$4::jsonb and e.published_at<=w.written_at
					order by e.published_at desc limit 1)=$6))`,
		effect.table, string(key), effect.field, string(value), event.source, event.id).Scan(&writes); err != nil {
		r.t.Errorf("read %s's committed effect writes: %v", event.name, err)
	}
	return writes
}

func (r *heardReplayRig) effectWriteCounts(event *heardReplayEvent) string {
	counts := make([]string, 0, len(event.effects))
	for _, effect := range event.effects {
		counts = append(counts, fmt.Sprintf("%s.%s=%d", effect.table, strings.Join(effect.field, "."), r.effectWrites(event, effect)))
	}
	return strings.Join(counts, ",")
}

func (r *heardReplayRig) assertOnce(event *heardReplayEvent) {
	r.t.Helper()
	if got := len(r.counter.applications(event.source, event.id)); got != 1 {
		r.t.Errorf("%s handler applications=%d, want 1", event.name, got)
	}
	for _, effect := range event.effects {
		key, _ := json.Marshal(effect.key)
		writes := r.effectWrites(event, effect)
		r.t.Logf("%s effect table=%s row=%s field=%s writes=%d", event.name, effect.table, key, strings.Join(effect.field, "."), writes)
		if writes != 1 {
			r.t.Errorf("%s effect %s.%s writes=%d, want 1", event.name, effect.table, strings.Join(effect.field, "."), writes)
		}
	}
}

func (r *heardReplayRig) assertNever(event *heardReplayEvent) {
	r.t.Helper()
	var writes int
	if err := r.w.pool.QueryRow(testwait.Context(r.t), `select count(*) from heard_replay_writes w join heard_replay_applications a
		on a.xid=w.xid where a.source=$1 and a.event_id=$2`, event.source, event.id).Scan(&writes); err != nil {
		r.t.Errorf("read the writes of %s's hook transactions: %v", event.name, err)
	}
	applications := len(r.counter.applications(event.source, event.id))
	r.t.Logf("old event %s: applications=%d hook_writes=%d", event.name, applications, writes)
	if applications != 0 || writes != 0 {
		r.t.Errorf("old event %s applied %d times with %d writes, want 0 and 0", event.name, applications, writes)
	}
}

// Boot may invalidate rank and finish queue reads without applying an event again.
func (r *heardReplayRig) snapshot() string {
	r.t.Helper()
	var snapshot string
	if err := r.w.pool.QueryRow(testwait.Context(r.t), `select jsonb_build_object(
		'applications',(select coalesce(jsonb_agg(to_jsonb(a) order by source,event_id,xid),'[]') from heard_replay_applications a),
		'pulls',(select coalesce(jsonb_agg(to_jsonb(p) order by repo,number),'[]') from pull_requests p),
		'phases',(select coalesce(jsonb_agg(to_jsonb(p) order by issue,role),'[]') from phases p),
		'dispatch',(select coalesce(jsonb_agg(to_jsonb(d) order by key),'[]') from dispatch_issues d))::text`).Scan(&snapshot); err != nil {
		r.t.Errorf("read the counts and effect rows: %v", err)
	}
	return snapshot
}

func TestHeardReplayRankHeld(t *testing.T) {
	t.Parallel()
	r := newHeardReplayRig(t, 1)
	r.verifySeed()
	t.Log("E1d outcome: not applicable to rank-held")
	const durable = "legion-go-CAPTURE-dispatch"
	const subject = "notifications.dispatch.project.Q.project.updated"
	durables := []string{durable, "legion-go-CAPTURE-github"}
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce, enterOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	r.w.setRankProjects = func(ctx context.Context, projects []string) error {
		if slices.Contains(projects, "Q") {
			enterOnce.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return r.w.consumers.SetRankProjects(ctx, projects)
	}
	var current atomic.Int64
	current.Store(1)
	r.client.rank = func(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		seq := current.Load()
		t.Logf("rank read asked: project=%s returned=%v starting=%v holding=%v waiting=%v answered Q at %d", project, returned, starting, holding, waiting, seq)
		decision := fixtureRank(project, returned, starting, holding, waiting, nil)
		decision.ReadSet.Projects["Q"] = seq
		return dispatch.DeliveryRankAnswer{Decision: decision}, nil
	}
	if err := store.Transact(testwait.Context(t), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, seed := range []record.Issue{
			{Key: "CAPTURE-4", Tree: "CAPTURE-4", Project: "CAPTURE", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
				DefaultBranch: "main", Title: "rank waiter", Status: "todo", Phase: phase.Admitted, Generation: 1, HandedOver: true},
			{Key: "CAPTURE-5", Tree: "CAPTURE-5", Project: "CAPTURE", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
				DefaultBranch: "main", Title: "slot holder", Status: "in_progress", Phase: phase.Implementing, Generation: 1},
		} {
			if err := r.w.records.PutIssue(ctx, tx, seed); err != nil {
				return err
			}
			if err := openTreeTx(ctx, tx, "CAPTURE", seed.Key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("precondition: seed the rank line: %v", err)
	}
	holdSlot(t, r.w.pool, "CAPTURE-5")
	reconcile := func() {
		t.Helper()
		if err := store.Transact(testwait.Context(t), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := r.w.admission.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
			return err
		}); err != nil {
			t.Fatalf("precondition: run an admission pass: %v", err)
		}
	}
	reconcile()
	before := r.server.delivered()
	readerCtx, stopReader := context.WithCancel(store.ForConcurrentWorker(t.Context()))
	readerDone := make(chan struct{})
	go func() { defer close(readerDone); r.w.readDeliveryRank(readerCtx) }()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			stopReader()
			testwait.Receive(t, "the rank reader to stop", readerDone)
		})
	}
	t.Cleanup(stop)
	testwait.Receive(t, "the rank read's widening call for Q held before SetRankProjects", entered)
	current.Store(2)
	e1 := r.project("E1", 30001, 2, false)
	a1, a2 := r.issue("A1", 30002, 20001), r.issue("A2", 30003, 20002)
	r.acknowledged("dispatch", a2.sequence)
	info := r.server.consumer(durable)
	if info.AckFloor.Stream <= e1.sequence {
		t.Fatalf("precondition: %s ack floor=%d must be above E1=%d", durable, info.AckFloor.Stream, e1.sequence)
	}
	if _, err := r.server.stream.GetMsg(testwait.Context(t), e1.sequence); err != nil {
		t.Fatalf("precondition: E1 is no longer in the stream: %v", err)
	}
	start := time.Now()
	releaseOnce.Do(func() { close(release) })
	testwait.Eventually(t, "Q's subject listed as its own entry in the Dispatch durable's filter", func() bool {
		return slices.Contains(r.server.consumer(durable).Config.FilterSubjects, subject)
	})
	rankValue := func() (string, bool) {
		var unread, read string
		if err := r.w.pool.QueryRow(testwait.Context(t), `select coalesce(unread->>'reason',''), coalesce(decision->'read_set'->'projects'->>'Q','')
			from admission_rank where project='CAPTURE'`).Scan(&unread, &read); err != nil {
			t.Errorf("read the daemon project's rank record: %v", err)
			return "", false
		}
		seq, _ := strconv.ParseInt(read, 10, 64)
		return fmt.Sprintf("unread=%q decision_Q=%q", unread, read),
			unread == "A Dispatch update may have changed the rank setting of Q." || seq >= 2
	}
	matches := heardReplayRead(t, start, time.Minute, "E1's rank value", func() bool {
		_, matches := rankValue()
		return matches
	})
	value, recorded := rankValue()
	applications := r.counter.applications(e1.source, e1.id)
	t.Logf("E1 at 60s: applications=%d rank_record=%s effect_recorded=%t existing_read=readDeliveryRank", len(applications), value, recorded)
	if !matches || !recorded {
		t.Errorf("lost event E1: applications=%d effect_recorded=%t at 60s, want unread for Q or a decision reading Q at 2 or later",
			len(applications), recorded)
	}
	reconcile()
	covered := testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		var got bool
		if err := r.w.pool.QueryRow(testwait.Context(t), `select coalesce((decision->'read_set'->'projects'->>'Q')::bigint,0) >= 2 and unread is null
			from admission_rank where project='CAPTURE'`).Scan(&got); err != nil {
			t.Errorf("read the rank decision before E2: %v", err)
		}
		return got
	})
	t.Logf("rank decision reading Q at 2 or later before E2: %t", covered)
	if !covered {
		t.Error("the rank reader stored no decision reading Q at E1's sequence or later before E2")
	}
	stop()
	e2 := r.project("E2", 30004, 3, true)
	t.Logf("E2 subject=%s kind=project.updated", e2.subject)
	if !heardReplayRead(t, start, 90*time.Second, "rank counts, E2 and replay completion", func() bool {
		return heardReplayBarrier(t, r.w.pool, r.server, durables) && len(r.counter.applications(e2.source, e2.id)) == 1 && r.effectValues(e2)
	}) {
		t.Error("E2 or the replay completion barrier was absent at the 90s read")
	}
	for _, event := range []*heardReplayEvent{a1, a2, e2} {
		r.assertOnce(event)
	}
	if got := len(r.counter.applications(e1.source, e1.id)); got > 1 {
		t.Errorf("E1 handler applications=%d, want at most 1", got)
	}
	r.server.deliveredWindow("widening-to-first-read", before)
	first := r.snapshot()
	r.stop()
	before = r.server.delivered()
	second := r.boot()
	if !heardReplayRead(t, second, 90*time.Second, "second boot replay completion", func() bool {
		return heardReplayBarrier(t, r.w.pool, r.server, durables) && r.server.consuming(durables)
	}) {
		t.Error("the second boot did not reach the replay completion barrier with its consumers started")
	}
	if after := r.snapshot(); after != first {
		t.Errorf("counts or effect values changed after the second boot:\nfirst=%s\nsecond=%s", first, after)
	}
	r.server.deliveredWindow("second-boot-to-read", before)
}
