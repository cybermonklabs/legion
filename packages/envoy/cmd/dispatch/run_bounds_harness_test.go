//go:build memory && testhooks

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/pprof/profile"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	runBoundsPlaces     = 4
	runBoundsQuorumWait = 5 * time.Second
	runBoundsMarker     = "marker"
	runBoundsEventPage  = 200
)

var runBoundsPeople = []string{"alice", "bob", "carol", "dave"}

var runBoundsYes = []string{"op:priority", "described", "relies", "others"}

var runBoundsKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[0-9]+\b`)

type runModel struct {
	url, certFile, tokenFile string

	mu     sync.Mutex
	delay  time.Duration
	first  time.Duration
	quorum int
	held   []chan struct{}
	rounds []int
	holds  map[string]*modelHold

	calls   atomic.Int64
	refusal atomic.Pointer[string]

	// arrived has a value once a held decision arrives (heldFor), so that a driver waiting on its
	// ticker acts on the hold at once.
	arrived chan struct{}
}

type modelHold struct {
	arrived, released chan struct{}
	taken             bool
	once              sync.Once
}

func (h *modelHold) release() { h.once.Do(func() { close(h.released) }) }

func (m *runModel) holdFirst(token string) *modelHold {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.holds == nil {
		m.holds = map[string]*modelHold{}
	}
	hold := &modelHold{arrived: make(chan struct{}), released: make(chan struct{})}
	m.holds[token] = hold
	return hold
}

func (m *runModel) forget(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if hold := m.holds[token]; hold != nil {
		hold.release()
		delete(m.holds, token)
	}
}

func (m *runModel) heldFor(words string) *modelHold {
	m.mu.Lock()
	defer m.mu.Unlock()
	for token, hold := range m.holds {
		if !hold.taken && strings.Contains(words, token) {
			hold.taken = true
			close(hold.arrived)
			select {
			case m.arrived <- struct{}{}:
			default:
			}
			return hold
		}
	}
	return nil
}

func (m *runModel) releaseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, hold := range m.holds {
		hold.release()
	}
}

func newRunModel(t *testing.T) *runModel {
	t.Helper()
	m := &runModel{arrived: make(chan struct{}, 1)}
	server := httptest.NewTLSServer(http.HandlerFunc(m.serve))
	t.Cleanup(server.Close)
	t.Cleanup(m.releaseAll)
	m.url = server.URL
	dir := t.TempDir()
	m.certFile = filepath.Join(dir, "decision-model.pem")
	if err := os.WriteFile(m.certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	m.tokenFile = filepath.Join(dir, "decision-token")
	if err := os.WriteFile(m.tokenFile, []byte("run-bounds-bearer"), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *runModel) set(delay time.Duration, quorum int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delay, m.quorum, m.rounds = delay, quorum, nil
}

func (m *runModel) setFirst(first time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.first = first
}

func (m *runModel) heldRounds() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rounds)
}

func (m *runModel) releaseLocked() {
	m.rounds = append(m.rounds, len(m.held))
	for _, release := range m.held {
		close(release)
	}
	m.held = nil
}

func (m *runModel) wait(ctx context.Context, first bool) {
	m.mu.Lock()
	delay, quorum := m.delay, m.quorum
	if first && m.first > 0 {
		delay = m.first
	}
	m.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
	if quorum <= 1 {
		return
	}
	release := make(chan struct{})
	m.mu.Lock()
	m.held = append(m.held, release)
	if len(m.held) >= quorum {
		m.releaseLocked()
	}
	m.mu.Unlock()
	timer := time.NewTimer(runBoundsQuorumWait)
	defer timer.Stop()
	select {
	case <-release:
	case <-ctx.Done():
	case <-timer.C:
		m.mu.Lock()
		if slices.Contains(m.held, release) {
			m.releaseLocked()
		}
		m.mu.Unlock()
	}
}

func (m *runModel) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/systemone" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		if r.Header.Get("Authorization") != "" || r.ContentLength > 0 {
			refusal := fmt.Sprintf("a %s that asks no decision sent a token or a body", r.Method)
			m.refusal.CompareAndSwap(nil, &refusal)
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var asked struct {
		State     json.RawMessage
		Questions map[string]agentloop.Question
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		refusal := "decode a decision: " + err.Error()
		m.refusal.CompareAndSwap(nil, &refusal)
		http.Error(w, refusal, http.StatusBadRequest)
		return
	}
	m.calls.Add(1)
	var words struct {
		Request string `json:"request"`
	}
	if json.Unmarshal(asked.State, &words) == nil {
		if hold := m.heldFor(words.Request); hold != nil {
			select {
			case <-hold.released:
			case <-r.Context().Done():
			}
		}
	}
	_, first := asked.Questions["described"]
	m.wait(r.Context(), first)
	answers, err := runBoundsAnswers(asked.State, asked.Questions)
	if err != nil {
		refusal := err.Error()
		m.refusal.CompareAndSwap(nil, &refusal)
		http.Error(w, refusal, http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"model": runBoundsDecisionModel, "answers": answers,
		"usage": map[string]int{"input_tokens": 100, "output_tokens": 10}})
}

const runBoundsDecisionModel = "jev-latest"

func runBoundsAnswers(state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	var asked struct {
		Request string `json:"request"`
	}
	if err := json.Unmarshal(state, &asked); err != nil {
		return nil, fmt.Errorf("read a decision's state: %w", err)
	}
	named := runBoundsKey.FindAllString(asked.Request, -1)
	answers := make(map[string]agentloop.Decision, len(questions))
	for id, question := range questions {
		answer := agentloop.Decision{Type: question.Type, Confidence: 1}
		if question.Type == "noul" {
			if slices.Contains(runBoundsYes, id) || slices.Contains(named, id) {
				answer.Noul = 1
			}
			answers[id] = answer
			continue
		}
		var options map[string]string
		if err := json.Unmarshal(question.Criteria, &options); err != nil || len(options) == 0 {
			return nil, fmt.Errorf("read the options of %s: %v (%s)", id, err, question.Criteria)
		}
		if _, offered := options["1"]; offered && strings.HasPrefix(id, "priority:") {
			answer.Choice = "1"
		}
		for _, usual := range []string{"none", "unchanged", "nobody", "any", "open"} {
			if _, offered := options[usual]; offered && answer.Choice == "" {
				answer.Choice = usual
			}
		}
		if answer.Choice == "" {
			answer.Choice = slices.Sorted(maps.Keys(options))[0]
		}
		answers[id] = answer
	}
	return answers, nil
}

type runSeed struct {
	issues                  int
	targets, spec, comments int
	roster                  int
	events                  int
}

type runServer struct {
	*memoryServer
	memory        *memoryHarness
	model         *runModel
	words         *modeltest.Model
	writerDelay   time.Duration
	writerInstant atomic.Bool
	seed          runSeed
	profiler      string
	targets       []createdIssue
	queued        atomic.Int64
	edits         map[string]int
}

func startRunServer(t *testing.T, seed runSeed, env ...string) *runServer {
	t.Helper()
	s := prepareRunServer(t, seed)
	s.launch(t, env...)
	return s
}

func prepareRunServer(t *testing.T, seed runSeed) *runServer {
	t.Helper()
	memory := newMemoryHarness(t)
	seedRunRows(t, memory, seed)
	return &runServer{memory: memory, model: newRunModel(t), seed: seed, edits: map[string]int{}}
}

func (s *runServer) launch(t *testing.T, env ...string) {
	t.Helper()
	reply := modeltest.Reply{Text: `{"issues":[{"title":"Unused"}]}`}
	slow := reply
	slow.Delay = s.writerDelay
	words := modeltest.New(t,
		modeltest.Rule{Match: func(modeltest.Request) bool { return s.writerDelay == 0 || s.writerInstant.Load() }, Reply: reply},
		modeltest.Rule{Reply: slow})
	s.words = words
	s.memory.env = append([]string{
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_PPROF_PORT=0",
		"DISPATCH_TEST_MODEL_URL=" + words.URL,
		"DISPATCH_COMMAND_BAR_MODEL_KIND=anthropic",
		"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT=stand-in-command-bar",
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE=100000000",
		"DISPATCH_DECISION_MODEL=" + runBoundsDecisionModel,
		"DISPATCH_DECISION_MODEL_ENDPOINT=" + s.model.url,
		"DISPATCH_DECISION_MODEL_TOKEN_FILE=" + s.model.tokenFile,
		"SSL_CERT_FILE=" + s.model.certFile,
		runBoundsRoomsEnv + "=1",
	}, env...)
	server := s.memory.start(t)
	s.memoryServer = server
	testwait.Eventually(t, "the server's line naming its profiler's address, or its exit", func() bool {
		select {
		case <-server.exited:
			return true
		default:
		}
		addr, listening := pprofListeningAddress(dispatchlog.ServerLines(server.output.String()))
		if listening {
			s.profiler = addr
		}
		return listening
	})
	if s.profiler == "" {
		t.Fatalf("the server logged no line naming its profiler's address:\n%s", server.outputTail())
	}
	if !strings.Contains(server.output.String(), "decides with a measured decision model") {
		t.Fatalf("the server does not decide with the fake decision model, so its planner does not run:\n%s", server.outputTail())
	}
	s.targets = make([]createdIssue, s.seed.targets)
	failures := make([]error, s.seed.targets)
	ctx, name := testwait.Context(t), t.Name()
	var creating sync.WaitGroup
	for index := range s.seed.targets {
		creating.Go(func() { s.targets[index], failures[index] = s.createTarget(ctx, name, index) })
	}
	creating.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	s.settle(t)
}

// createTarget creates target index, its spec settled, with its comments and events. The server
// creates the targets of a launch at once, as it creates the issues of people who file them at
// once, so that the launch waits out each spec's settlement once and not once per target.
func (s *runServer) createTarget(ctx context.Context, testName string, index int) (createdIssue, error) {
	issue, err := s.tryCreateIssue(fmt.Sprintf("Harbour target %d", index), s.spec())
	if err != nil {
		return createdIssue{}, err
	}
	if err := s.memory.tryWaitForSettled(ctx, testName, issue.PrimaryArtifactID); err != nil {
		return createdIssue{}, err
	}
	pool := s.memory.database.Pool
	if _, err := pool.Exec(ctx, `insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"bob"}', 'Remark ' || n || ' on the harbour hull.', now() - ($2 - n) * interval '1 second'
		from generate_series(1, $2) n`, issue.Key, s.seed.comments); err != nil {
		return createdIssue{}, fmt.Errorf("seed the comments of %s: %w", issue.Key, err)
	}
	if s.seed.events == 0 {
		return issue, nil
	}
	if _, err := pool.Exec(ctx, `with added as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, top.seq + n, first.type, first.actor, first.payload, false
			from (select type, actor, payload from events where issue_key = $1 order by seq limit 1) first,
				(select max(seq) seq from events where issue_key = $1) top, generate_series(1, $2) n
			returning id
		)
		insert into event_delivery_state (id, published_at) select id, now() from added`, issue.Key, s.seed.events); err != nil {
		return createdIssue{}, fmt.Errorf("seed the events of %s: %w", issue.Key, err)
	}
	if _, err := pool.Exec(ctx, `update issues set last_seq = (select max(seq) from events where issue_key = $1) where key = $1`, issue.Key); err != nil {
		return createdIssue{}, fmt.Errorf("move the event sequence of %s past its seeded events: %w", issue.Key, err)
	}
	return issue, nil
}

func (s *runServer) readEvents(key string) (int, error) {
	answer, err := s.trySend(http.MethodGet, "/api/v2/issues/"+key+"/events?limit="+strconv.Itoa(runBoundsEventPage), "", nil,
		http.Header{"X-Dispatch-User": {"alice"}})
	if err != nil {
		return 0, err
	}
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &page) != nil {
		return 0, fmt.Errorf("read the events of %s: status %d body %.300s", key, answer.status, answer.body)
	}
	return len(page.Items), nil
}

func (s *runServer) spec() string {
	return runBoundsMarker + "0 " + runBoundsProse(s.seed.spec)
}

func seedRunRows(t *testing.T, memory *memoryHarness, seed runSeed) {
	t.Helper()
	ctx := t.Context()
	pool := memory.database.Pool
	if err := seedExec(ctx, pool, `insert into people (email, member_kind) select unnest($1::text[]), 'full' on conflict (email) do nothing`,
		runBoundsPeople); err != nil {
		t.Fatalf("seed the runs' people: %v", err)
	}
	if err := seedExec(ctx, pool, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'MEM-' || n, 'MEM', n, 'Repaint the harbour hull, part ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(100000, 100000 + $1 - 1) n`, seed.issues); err != nil {
		t.Fatalf("seed %d issues: %v", seed.issues, err)
	}
	more := seed.roster - len(runBoundsPeople)
	for from := 1; from <= more; from += runBoundsRosterBatch {
		to := min(more, from+runBoundsRosterBatch-1)
		if err := seedExec(ctx, pool, `insert into people (email, name, member_kind)
			select 'roster-' || n || '@example.com', 'Roster Person ' || n, 'full' from generate_series($1::int, $2::int) n`, from, to); err != nil {
			t.Fatalf("seed people %d to %d of %d more: %v", from, to, more, err)
		}
	}
}

const runBoundsRosterBatch = 200_000

func seedExec(ctx context.Context, pool *store.Pool, statement string, args ...any) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func runBoundsProse(length int) string {
	var b strings.Builder
	paragraph := strings.Repeat("The harbour crew repaints the hull and checks every plate. ", 17) + "\n\n"
	for b.Len() < length {
		b.WriteString(paragraph)
	}
	return b.String()[:length]
}

func (s *runServer) settle(t *testing.T) {
	t.Helper()
	if _, err := s.memory.database.DrainSearchItemsQueue(testwait.Context(t), dispatchversions.HeadForm); err != nil {
		t.Fatalf("index the queued search items: %v", err)
	}
	s.indexOwed(t)
	testwait.Until(t, "the database to owe the server nothing", func() (owedBeforeStart, bool) {
		owed := s.memory.readOwed(t)
		return owed, owed == owedBeforeStart{}
	})
}

// indexOwed writes the block index the database owes, with the code and the lease of the server's
// own block-index pass (docs.Service.ReconcileBlockIndex under docs.BlockIndexLease and
// docs.ObjectNodesLease), so that settle does not wait out the half minute (docs.
// BlockIndexReconcileInterval) to the server's next pass. The harness writes it in this process as
// drainBeforeStart writes it before a server starts and as settle indexes the search items. It
// settles no document: while a settlement is owed, or a pass finds a document's stored text ahead
// of its latest version, it leaves the rest to the server's pass, which settle then waits for.
func (s *runServer) indexOwed(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the server to settle the documents owed a settlement", func() (owedBeforeStart, bool) {
		owed := s.memory.readOwed(t)
		return owed, owed.settlements == 0
	})
	if owed := s.memory.readOwed(t); owed.documents+owed.items+owed.itemBlocks+owed.texts == 0 {
		return
	}
	release, err := s.holdPassLeases()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}()
	service := docs.New(docs.Deps{
		Store: s.memory.database, Events: events.NewBroker(), Origins: text.NewOrigins(s.base),
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
		IssueSettleBudget:     testwait.UntilGiveUp(t),
	})
	defer service.Shutdown(context.Background())
	reading := testwait.ReadingContext(t)
	var cursors docs.BlockIndexCursors
	for {
		tick, err := service.ReconcileBlockIndex(reading, cursors, nil)
		if err != nil {
			t.Logf("write the block index the server's pass would write: %v; the server's own pass writes it", err)
			return
		}
		cursors = tick.Cursor
		if tick.OwedDocuments+tick.OwedItems+tick.OwedItemBlocks+tick.OwedTexts == 0 ||
			tick.Documents+tick.Items+tick.ItemBlocks+tick.Texts == 0 {
			return
		}
	}
}

func (s *runServer) queue(login, key string) error {
	_, err := s.queueRun(login, runBoundsWords(key), "")
	return err
}

func runBoundsWords(key string) string {
	return "set " + key + " and the issues about the harbour hull to P1"
}

func (s *runServer) queueRun(login, words, continues string) (string, error) {
	return s.queueLine(login, "do", words, continues)
}

func (s *runServer) queueLine(login, line, words, continues string) (string, error) {
	asked := map[string]string{"words": words, "level": "deep", "line": line}
	if continues != "" {
		asked["continues"] = continues
	}
	body, err := json.Marshal(asked)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 8)
	_, _ = rand.Read(nonce)
	answer, err := s.trySend(http.MethodPost, "/api/v2/going-runs", "application/json", bytes.NewReader(body),
		http.Header{"X-Dispatch-User": {login}, "Idempotency-Key": {"run-bounds-" + hex.EncodeToString(nonce)}})
	if err != nil {
		return "", err
	}
	var started struct {
		ID string `json:"id"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &started) != nil || started.ID == "" {
		return "", fmt.Errorf("queue a run of %s: status %d body %.300s", login, answer.status, answer.body)
	}
	s.queued.Add(1)
	return started.ID, nil
}

type runStates map[string]map[string]int

func (s *runServer) states(ctx context.Context) (runStates, error) {
	rows, err := s.memory.database.Pool.Query(ctx, `select author_login, state, count(*) from going_runs group by 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := runStates{}
	for rows.Next() {
		var login, state string
		var count int
		if err := rows.Scan(&login, &state, &count); err != nil {
			return nil, err
		}
		if states[login] == nil {
			states[login] = map[string]int{}
		}
		states[login][state] = count
	}
	return states, rows.Err()
}

func (r runStates) total(state string) int {
	total := 0
	for _, of := range r {
		total += of[state]
	}
	return total
}

func (s *runServer) badEnd(ctx context.Context, states runStates) error {
	if bad := states.total("failed") + states.total("stopped"); bad != 0 {
		return fmt.Errorf("%d runs ended badly: %s", bad, s.failures(ctx))
	}
	if done := states.total("done"); done != 0 {
		var reply string
		_ = s.memory.database.Pool.QueryRow(ctx, `select coalesce(string_agg(distinct data->>'text', ' / '), '')
			from going_run_events where name = 'reply'`).Scan(&reply)
		return fmt.Errorf("%d runs ended done without a plan, replying %q", done, reply)
	}
	return nil
}

func (s *runServer) failures(ctx context.Context) string {
	rows, err := s.memory.database.Pool.Query(ctx, `select state, coalesce(stop_reason, ''), count(*) from going_runs
		where state in ('failed', 'stopped') group by 1, 2 order by 3 desc limit 5`)
	if err != nil {
		return "read the runs that ended badly: " + err.Error()
	}
	defer rows.Close()
	var told []string
	for rows.Next() {
		var state, reason string
		var count int
		if err := rows.Scan(&state, &reason, &count); err != nil {
			return err.Error()
		}
		told = append(told, fmt.Sprintf("%d %s (%s)", count, state, reason))
	}
	return strings.Join(told, "; ")
}

func (s *runServer) feed(ctx context.Context, ahead, done int, stop <-chan struct{}) (int, error) {
	next := 0
	start, err := s.states(ctx)
	if err != nil {
		return 0, err
	}
	startWaiting := start.total("waiting")
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		states, err := s.states(ctx)
		if err != nil {
			return 0, err
		}
		planned := states.total("waiting") - startWaiting
		if err := s.badEnd(ctx, states); err != nil {
			return planned, err
		}
		if refusal := s.model.refusal.Load(); refusal != nil {
			return planned, fmt.Errorf("the fake decision model refused a call: %s", *refusal)
		}
		if done > 0 && planned >= done {
			return planned, nil
		}
		left := done - planned - states.total("queued") - states.total("working")
		for _, login := range runBoundsPeople {
			for states[login]["queued"]+states[login]["working"] < ahead && (done <= 0 || left > 0) {
				if err := s.queue(login, s.targets[next%len(s.targets)].Key); err != nil {
					return planned, err
				}
				next++
				left--
				if states[login] == nil {
					states[login] = map[string]int{}
				}
				states[login]["queued"]++
			}
		}
		select {
		case <-stop:
			return planned, nil
		case <-ctx.Done():
			return planned, fmt.Errorf("the runs did not plan in time: %d of %d planned", planned, done)
		case <-ticker.C:
		}
	}
}

func (s *runServer) round(t *testing.T, during func(stop <-chan struct{})) error {
	t.Helper()
	ctx := testwait.Context(t)
	before, err := s.states(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ended := func(states runStates) int {
		return states.total("waiting") + states.total("done") + states.total("failed") + states.total("stopped")
	}
	for index, login := range runBoundsPeople {
		if err := s.queue(login, s.targets[index%len(s.targets)].Key); err != nil {
			t.Fatal(err)
		}
	}
	stop := make(chan struct{})
	var beside sync.WaitGroup
	if during != nil {
		beside.Go(func() { during(stop) })
	}
	last := testwait.Until(t, fmt.Sprintf("the %d runs of the round to end", len(runBoundsPeople)), func() (runStates, bool) {
		states, err := s.states(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return states, ended(states)-ended(before) == len(runBoundsPeople)
	})
	close(stop)
	beside.Wait()
	return s.badEnd(ctx, last)
}

func (s *runServer) edit(target createdIssue) error {
	n := s.edits[target.Key]
	answer, err := s.tryEdit(target.PrimaryArtifactID, map[string]any{"op": "replace",
		"find": fmt.Sprintf("%s%d", runBoundsMarker, n), "with": fmt.Sprintf("%s%d", runBoundsMarker, n+1)})
	if err != nil {
		return err
	}
	if answer.status != http.StatusOK {
		return fmt.Errorf("edit the spec of %s: status %d body %.300s", target.Key, answer.status, answer.body)
	}
	s.edits[target.Key] = n + 1
	return nil
}

func (s *runServer) vars() (docs.RoomFigures, error) {
	var rooms docs.RoomFigures
	err := s.profilerVar("dispatch_rooms", &rooms)
	return rooms, err
}

func (s *runServer) profilerVar(name string, into any) error {
	answer, err := http.Get("http://" + s.profiler + "/debug/vars")
	if err != nil {
		return err
	}
	defer func() { _ = answer.Body.Close() }()
	var vars map[string]json.RawMessage
	if err := json.NewDecoder(answer.Body).Decode(&vars); err != nil || vars[name] == nil {
		return fmt.Errorf("GET /debug/vars on the profiler = %d (%v), want %s", answer.StatusCode, err, name)
	}
	return json.Unmarshal(vars[name], into)
}

func (s *runServer) untilQueuesRan(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the server to run the finalizers and cleanups its collection queued", func() (runtimeQueues, bool) {
		var queues runtimeQueues
		if err := s.profilerVar(runBoundsQueuesVar, &queues); err != nil {
			t.Fatal(err)
		}
		return queues, queues.ran()
	})
}

var runBoundsRooms = regexp.MustCompile(`github\.com/reearth/ygo|internal/dispatch/docs\.[^ ]*[Rr]oom`)

type heapProfile struct {
	total, rooms int64
	roomsTop     string
}

func (s *runServer) readHeapProfile(collect bool) (*profile.Profile, int, error) {
	address := "http://" + s.profiler + "/debug/pprof/heap"
	if collect {
		address += "?gc=1"
	}
	answer, err := http.Get(address)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(answer.Body)
		return nil, 0, fmt.Errorf("GET %s: %d %.300s", address, answer.StatusCode, body)
	}
	read, err := profile.Parse(answer.Body)
	if err != nil {
		return nil, 0, fmt.Errorf("parse the heap profile: %w", err)
	}
	index := slices.IndexFunc(read.SampleType, func(v *profile.ValueType) bool { return v.Type == "inuse_space" })
	if index < 0 {
		return nil, 0, errors.New("the heap profile has no inuse_space")
	}
	return read, index, nil
}

func (s *runServer) heapSites(t *testing.T) map[string]int64 {
	t.Helper()
	read, index, err := s.readHeapProfile(true)
	if err != nil {
		t.Fatal(err)
	}
	sites := map[string]int64{}
	for _, sample := range read.Sample {
		sites[allocationSite(sample)] += sample.Value[index]
	}
	return sites
}

func allocationSite(sample *profile.Sample) string {
	for _, location := range sample.Location {
		for _, line := range location.Line {
			if line.Function != nil && strings.HasPrefix(line.Function.Name, "github.com/sjawhar/envoy/") {
				return line.Function.Name
			}
		}
	}
	return "(outside this repository)"
}

func heapGrowth(before, after map[string]int64, most int) string {
	grown := map[string]int64{}
	for site, bytes := range after {
		grown[site] = bytes - before[site]
	}
	for site, bytes := range before {
		if _, kept := after[site]; !kept {
			grown[site] = -bytes
		}
	}
	sites := slices.SortedFunc(maps.Keys(grown), func(a, b string) int { return cmp.Compare(grown[b], grown[a]) })
	var told []string
	for _, site := range sites[:min(most, len(sites))] {
		told = append(told, fmt.Sprintf("%s %+d KiB", site, grown[site]>>10))
	}
	return strings.Join(told, "; ")
}

func (s *runServer) profileHeap(collect bool) (heapProfile, error) {
	read, index, err := s.readHeapProfile(collect)
	if err != nil {
		return heapProfile{}, err
	}
	return heapRooms(read, index), nil
}

func heapRooms(read *profile.Profile, index int) heapProfile {
	var heap heapProfile
	byRoom := map[string]int64{}
	rooms := map[*profile.Function]bool{}
	for _, sample := range read.Sample {
		value := sample.Value[index]
		heap.total += value
		for _, location := range sample.Location {
			matched := ""
			for _, line := range location.Line {
				if line.Function == nil {
					continue
				}
				room, known := rooms[line.Function]
				if !known {
					room = runBoundsRooms.MatchString(line.Function.Name)
					rooms[line.Function] = room
				}
				if room {
					matched = line.Function.Name
					break
				}
			}
			if matched != "" {
				heap.rooms += value
				byRoom[matched] += value
				break
			}
		}
	}
	names := slices.SortedFunc(maps.Keys(byRoom), func(a, b string) int { return int(byRoom[b] - byRoom[a]) })
	var top []string
	for _, name := range names[:min(3, len(names))] {
		top = append(top, fmt.Sprintf("%s %d MiB", name, byRoom[name]>>20))
	}
	heap.roomsTop = strings.Join(top, ", ")
	return heap
}

type runRest struct {
	outside, live, rooms int64
	took                 string
}

func (s *runServer) rest(t *testing.T) runRest {
	t.Helper()
	began := time.Now()
	testwait.Until(t, "the document rooms to close", func() (string, bool) {
		figures, err := s.vars()
		if err != nil {
			t.Fatal(err)
		}
		if figures.ResidentRooms > 0 {
			if err := s.closeUnusedRooms(); err != nil {
				t.Fatal(err)
			}
			if figures, err = s.vars(); err != nil {
				t.Fatal(err)
			}
		}
		return fmt.Sprintf("%d rooms resident", figures.ResidentRooms), figures.ResidentRooms == 0
	})
	closed := time.Now()
	s.settle(t)
	settled := time.Now()
	http.DefaultClient.CloseIdleConnections()
	least := runRest{outside: math.MaxInt64}
	var waiting, collecting, profiling time.Duration
	for collection := range 3 {
		if collection > 0 {
			at := time.Now()
			s.untilQueuesRan(t)
			waiting += time.Since(at)
		}
		at := time.Now()
		collected, _, _, err := s.tryCollect()
		if err != nil {
			t.Fatal(err)
		}
		collecting += time.Since(at)
		at = time.Now()
		heap, err := s.profileHeap(false)
		if err != nil {
			t.Fatal(err)
		}
		profiling += time.Since(at)
		if outside := collected.live - heap.rooms; outside < least.outside {
			least = runRest{outside: outside, live: collected.live, rooms: heap.rooms}
		}
	}
	least.took = fmt.Sprintf("rooms closed %.1f, settled %.1f, 3 collections %.1f, 3 heap profiles %.1f, finalizer and cleanup queues %.1f",
		closed.Sub(began).Seconds(), settled.Sub(closed).Seconds(), collecting.Seconds(), profiling.Seconds(), waiting.Seconds())
	return least
}

// closeUnusedRooms runs one pass of the server's closer of unused document rooms (closeRoomsOnAsk):
// the pass the server's idle timer runs once a room nothing uses has been unused for its idle
// minute, asked for now so that rest does not wait out that minute and the timer's half-minute pass.
// A room a socket still uses, or one kept after an edit (keptAfterEdit), stays open as it would.
func (s *runServer) closeUnusedRooms() error {
	answer, err := s.trySend(http.MethodPost, runBoundsRoomsPath, "", nil, http.Header{})
	if err != nil {
		return err
	}
	if answer.status != http.StatusNoContent {
		return fmt.Errorf("POST %s = %d, want %d: %.300s", runBoundsRoomsPath, answer.status, http.StatusNoContent, answer.body)
	}
	return nil
}

func (s *runServer) liveHeap(t *testing.T) int64 {
	t.Helper()
	http.DefaultClient.CloseIdleConnections()
	least := int64(math.MaxInt64)
	for range 3 {
		collected, _, _, err := s.tryCollect()
		if err != nil {
			t.Fatal(err)
		}
		least = min(least, collected.live)
		testwait.Pause(200 * time.Millisecond)
	}
	return least
}

func p99(times []time.Duration) time.Duration {
	if len(times) == 0 {
		return 0
	}
	sorted := slices.Clone(times)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[max(0, int(math.Ceil(0.99*float64(len(sorted))))-1)]
}

type leakLine struct {
	goroutines, agentCalls int
	live                   int64
	verdict                string
}

const agentStarted = "dispatch: the agent process started"

func (s *runServer) agentPID(t *testing.T) (pid, started int) {
	t.Helper()
	pids := testwait.Until(t, "the server's line naming its agent process", func() ([]int, bool) {
		pids := s.agentPIDs()
		return pids, len(pids) > 0
	})
	return pids[len(pids)-1], len(pids)
}

func (s *runServer) agentPIDs() []int {
	var pids []int
	for _, line := range dispatchlog.ServerLines(s.output.String()) {
		if named, ok := line.Field("pid"); ok && line.Message == agentStarted {
			if pid, err := strconv.Atoi(named); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}

func (s *runServer) signalLeaks(t *testing.T, process string) leakLine {
	t.Helper()
	http.DefaultClient.CloseIdleConnections()
	pid := s.command.Process.Pid
	if process == runBoundsAgent {
		pid, _ = s.agentPID(t)
	}
	asked := s.output.Len()
	if err := syscall.Kill(pid, syscall.SIGUSR2); err != nil {
		t.Fatalf("signal the %s's goleak hook: %v", process, err)
	}
	return leakLineOf(t, process, testwait.Until(t, "the "+process+"'s goleak line", func() (string, bool) {
		output := s.outputFrom(asked)
		return output, leakLinePattern(process).MatchString(output)
	}))
}

func leakLinePattern(process string) *regexp.Regexp {
	return regexp.MustCompile(`run bounds test: ` + process + ` goroutines (\d+) agent calls (\d+) live (\d+) goleak ([^\n]*)\n`)
}

func leakLineOf(t *testing.T, process, output string) leakLine {
	t.Helper()
	found := leakLinePattern(process).FindStringSubmatch(output)
	if found == nil {
		t.Fatalf("no leak line of the %s in %q", process, output)
	}
	read := leakLine{verdict: found[4]}
	for at, into := range []any{&read.goroutines, &read.agentCalls, &read.live} {
		if _, err := fmt.Sscan(found[1+at], into); err != nil {
			t.Fatal(err)
		}
	}
	return read
}
