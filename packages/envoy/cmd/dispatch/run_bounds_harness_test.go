//go:build memory && testhooks

package main

// run_bounds_harness_test.go holds the server, the fake models and the seed of checks c21, c26 and
// c29 of INFRA-1588's verification (version 85), which bound what the command bar's planner costs
// the Dispatch server whose agent process runs it (internal/dispatch/goingagent, started by
// agent_supervisor.go): 4 run places a server (goingagent.RunSlots), at most 3 of them one
// person's (goingrun's workingPerPerson).
//
// Each run the tests queue is a Deep run whose words name one issue and describe others ("set
// MEM-2 and the issues about the harbour hull to P1"), and the fake decision model answers its
// typed decisions so that the planner reads what a run of the bar reads through the server's
// read routes, which the agent asks over its socket (AgentListener.serveRead): the projects, the
// roster (/api/v1/people), the named issue, the project's labels, the project's issue listing (up
// to 5,000 issues in pages of 200), a search for the issues closest to the words, and the named
// issue's spec and newest comments. It plans one change, a new priority for the named issue, and
// waits for its person.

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
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// runBoundsPlaces is the run places of one server (goingagent.RunSlots).
	runBoundsPlaces = 4
	// runBoundsQuorumWait is the longest the fake model holds a decision for the others of its
	// round: under the 10 s a decision of the planner may take (goingPlannerDecisionTime).
	runBoundsQuorumWait = 5 * time.Second
	// runBoundsMarker is the word each target's spec starts with; the n-th edit of a spec replaces
	// marker<n> with marker<n+1>.
	runBoundsMarker = "marker"
	// runBoundsEventPage is the most events one read of an issue's events pages (the API's
	// maxEventPage).
	runBoundsEventPage = 200
)

// runBoundsPeople are the people whose runs the tests queue. A person works at most 3 runs at
// once, so the 4 places take at least 2 of them; the checks name at least 3.
var runBoundsPeople = []string{"alice", "bob", "carol", "dave"}

// runBoundsYes are the yes-or-no decisions the fake model answers yes, beside each issue key the
// run's words name: the run changes a priority, describes issues beside the one it names (so the
// planner lists the project and searches it), relies on the named issue's spec and comments (so
// it reads them), and asks for more than the issues it names.
var runBoundsYes = []string{"op:priority", "described", "relies", "others"}

var runBoundsKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[0-9]+\b`)

// runModel is the fake decision model the server's planner calls over https (the decision
// endpoint must be https), with each call held for delay, or until quorum calls wait together.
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
}

// modelHold holds the first decision of the run whose words carry its token: arrived closes
// when that decision comes, and the decision is answered once the test releases the hold, or
// once the server gives up on it.
type modelHold struct {
	arrived, released chan struct{}
	taken             bool
	once              sync.Once
}

func (h *modelHold) release() { h.once.Do(func() { close(h.released) }) }

// holdFirst holds the first decision of the run whose words carry token.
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

// forget releases the hold of token and forgets it.
func (m *runModel) forget(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if hold := m.holds[token]; hold != nil {
		hold.release()
		delete(m.holds, token)
	}
}

// heldFor is the hold whose token words carry, the first time a decision carries it.
func (m *runModel) heldFor(words string) *modelHold {
	m.mu.Lock()
	defer m.mu.Unlock()
	for token, hold := range m.holds {
		if !hold.taken && strings.Contains(words, token) {
			hold.taken = true
			close(hold.arrived)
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
	m := &runModel{}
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

// set makes each later decision wait delay, then wait for quorum decisions to wait together (at
// most runBoundsQuorumWait), and forgets the rounds held so far.
func (m *runModel) set(delay time.Duration, quorum int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delay, m.quorum, m.rounds = delay, quorum, nil
}

// setFirst makes each later first decision of a run, the one that asks what the run's words
// describe, wait first in place of delay.
func (m *runModel) setFirst(first time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.first = first
}

// heldRounds is how many decisions each round the quorum released held together.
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

// runBoundsAnswers answers yes to runBoundsYes and to each key the run's words name, a priority
// of 1 for each priority, and to every other choice the option that leaves things as they are
// (none, unchanged, nobody, any, open), or else the first option by name.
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

// runSeed is what the server holds beside the memory harness's project MEM and its issue.
type runSeed struct {
	// issues is the issues of MEM beyond the targets, which each run lists and searches.
	issues int
	// targets is the issues each run names, round robin, each with a spec of spec bytes (the
	// marker first) and comments comments.
	targets, spec, comments int
	// roster is the rows of people: runBoundsPeople, and as many more as make it up.
	roster int
	// events is the events of each target beyond those its creation wrote: copies of its first.
	events int
}

// runServer is a Dispatch server started from this test binary (memoryHarness), its planner
// deciding with the fake model and writing with the command bar's stand-in model, and what it
// holds for the runs.
type runServer struct {
	*memoryServer
	memory *memoryHarness
	model  *runModel
	// words is the command bar's stand-in model, which answers after writerDelay, or at once
	// while writerInstant holds.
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

// prepareRunServer seeds the database of a server it has not started yet.
func prepareRunServer(t *testing.T, seed runSeed) *runServer {
	t.Helper()
	memory := newMemoryHarness(t)
	seedRunRows(t, memory, seed)
	return &runServer{memory: memory, model: newRunModel(t), seed: seed, edits: map[string]int{}}
}

// launch starts the server and gives it its targets.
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
	for index := range s.seed.targets {
		issue := server.createIssue(t, fmt.Sprintf("Harbour target %d", index), s.spec())
		s.memory.waitForSettled(t, issue.PrimaryArtifactID)
		s.targets = append(s.targets, issue)
		if _, err := s.memory.database.Pool.Exec(t.Context(), `insert into comments (issue_key, author, body, created_at)
			select $1, '{"kind":"user","id":"bob"}', 'Remark ' || n || ' on the harbour hull.', now() - ($2 - n) * interval '1 second'
			from generate_series(1, $2) n`, issue.Key, s.seed.comments); err != nil {
			t.Fatalf("seed the comments of %s: %v", issue.Key, err)
		}
		if s.seed.events > 0 {
			s.seedEvents(t, issue.Key)
		}
	}
	s.settle(t)
}

// seedEvents gives the issue s.seed.events more events, copies of its first, and moves its
// sequence past them, so a write after them takes the next number.
func (s *runServer) seedEvents(t *testing.T, key string) {
	t.Helper()
	pool := s.memory.database.Pool
	if _, err := pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select $1, top.seq + n, first.type, first.actor, first.payload, false, now()
		from (select type, actor, payload from events where issue_key = $1 order by seq limit 1) first,
			(select max(seq) seq from events where issue_key = $1) top, generate_series(1, $2) n`, key, s.seed.events); err != nil {
		t.Fatalf("seed the events of %s: %v", key, err)
	}
	if _, err := pool.Exec(t.Context(), `update issues set last_seq = (select max(seq) from events where issue_key = $1) where key = $1`, key); err != nil {
		t.Fatalf("move the event sequence of %s past its seeded events: %v", key, err)
	}
}

// readEvents reads the newest page of the issue's events, as the person who filed it, and
// answers how many events the page holds.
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

// spec is the markdown of each target's spec.
func (s *runServer) spec() string {
	return runBoundsMarker + "0 " + runBoundsProse(s.seed.spec)
}

// seedRunRows writes the roster and the issues of MEM before the server starts. The issues take
// numbers from 100000, past every number the server gives a new issue of MEM here.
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
	// The roster goes in batches, so a roster of millions (c26's negative control) stays within the
	// statement timeout of the server's role.
	more := seed.roster - len(runBoundsPeople)
	for from := 1; from <= more; from += runBoundsRosterBatch {
		to := min(more, from+runBoundsRosterBatch-1)
		if err := seedExec(ctx, pool, `insert into people (email, name, member_kind)
			select 'roster-' || n || '@example.com', 'Roster Person ' || n, 'full' from generate_series($1::int, $2::int) n`, from, to); err != nil {
			t.Fatalf("seed people %d to %d of %d more: %v", from, to, more, err)
		}
	}
}

// runBoundsRosterBatch is the most people one statement of seedRunRows inserts.
const runBoundsRosterBatch = 200_000

// seedExec runs one statement of the seed in a transaction of its own with the role's
// statement_timeout off: the seed is no step the tests measure, and on a loaded pod 6,000 issues
// and their triggers can take longer than that timeout.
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

// runBoundsProse is plain prose of length bytes, in paragraphs of about a kilobyte, which a JSON
// answer carries unescaped.
func runBoundsProse(length int) string {
	var b strings.Builder
	paragraph := strings.Repeat("The harbour crew repaints the hull and checks every plate. ", 17) + "\n\n"
	for b.Len() < length {
		b.WriteString(paragraph)
	}
	return b.String()[:length]
}

// settle waits for the server's search to index every item queued so far and for the database
// to owe the server nothing: no block index, no grammar, no settlement.
func (s *runServer) settle(t *testing.T) {
	t.Helper()
	if _, err := s.memory.database.DrainSearchItemsQueue(testwait.Context(t), dispatchversions.HeadForm); err != nil {
		t.Fatalf("index the queued search items: %v", err)
	}
	testwait.Until(t, "the database to owe the server nothing", func() (owedBeforeStart, bool) {
		owed := s.memory.readOwed(t)
		return owed, owed == owedBeforeStart{}
	})
}

// queue queues a Deep run of login's naming key.
func (s *runServer) queue(login, key string) error {
	_, err := s.queueRun(login, runBoundsWords(key), "")
	return err
}

// runBoundsWords are the words of a run that names key.
func runBoundsWords(key string) string {
	return "set " + key + " and the issues about the harbour hull to P1"
}

// queueRun queues a Deep run of login's with words, following up the run continues names where
// it names one, and answers the run's ID.
func (s *runServer) queueRun(login, words, continues string) (string, error) {
	return s.queueLine(login, "do", words, continues)
}

// queueLine is queueRun for a run on line: do, or ask.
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

// runStates is how many runs are in each state, for each person.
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

// badEnd says how many runs failed or stopped, and why, or ended done: each run of these tests
// ends with a plan that waits for its person. It answers nil where none did.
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

// failures is why each run that failed or stopped ended so, the first few of them.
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

// feed keeps the run places of the server full until stop is closed, or until done more runs
// have planned where done is positive, each person holding at most ahead runs queued or working.
// It answers how many runs planned, and stops at the first run that ends without a plan, or at
// the first call the fake model refuses.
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

// round queues one run of each person, each naming its own target, runs during beside them, and
// waits for all of them to end. It answers why any of them ended without a plan.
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

// edit makes the next edit of target's spec: marker<n> becomes marker<n+1>.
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

// vars is the server's room figures, as its profiler's /debug/vars serves them.
func (s *runServer) vars() (docs.RoomFigures, error) {
	answer, err := http.Get("http://" + s.profiler + "/debug/vars")
	if err != nil {
		return docs.RoomFigures{}, err
	}
	defer func() { _ = answer.Body.Close() }()
	var vars struct {
		Rooms *docs.RoomFigures `json:"dispatch_rooms"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&vars); err != nil || vars.Rooms == nil {
		return docs.RoomFigures{}, fmt.Errorf("GET /debug/vars on the profiler = %d (%v), want dispatch_rooms", answer.StatusCode, err)
	}
	return *vars.Rooms, nil
}

// runBoundsRooms matches a frame of the document rooms, which dispatch://INFRA-179 bounds and
// c26 leaves out: ygo's code and the docs package's room code.
var runBoundsRooms = regexp.MustCompile(`github\.com/reearth/ygo|internal/dispatch/docs\.[^ ]*[Rr]oom`)

// heapProfile is what one heap profile of the server says of the live heap as of its latest
// collection: all of it, and the part whose samples hold a frame of the rooms.
type heapProfile struct {
	total, rooms int64
	roomsTop     string
}

// readHeapProfile reads the server's heap profile and the index of its inuse_space values; with
// collect it asks for a collection first (gc=1), so the profile is of the heap as of now.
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

// heapSites is the server's live heap after a collection by the function of this repository
// nearest each sample's allocation.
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

// heapGrowth is the sites whose live heap grew most from before to after, the largest first.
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

// profileHeap reads the server's heap profile; with collect it asks for a collection first
// (gc=1), so the profile is of the heap as of now.
func (s *runServer) profileHeap(collect bool) (heapProfile, error) {
	read, index, err := s.readHeapProfile(collect)
	if err != nil {
		return heapProfile{}, err
	}
	var heap heapProfile
	byRoom := map[string]int64{}
	for _, sample := range read.Sample {
		value := sample.Value[index]
		heap.total += value
		for _, location := range sample.Location {
			matched := ""
			for _, line := range location.Line {
				if line.Function != nil && runBoundsRooms.MatchString(line.Function.Name) {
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
	return heap, nil
}

// runRest is the server's live heap at rest outside the rooms, and the whole of it.
type runRest struct {
	outside, live, rooms int64
}

// rest waits for the rooms to close and the database to owe the server nothing, then reads the
// server's live heap: of three collections 200 ms apart it keeps the one that found the least
// outside the rooms, so a request in flight at one of them is not counted.
func (s *runServer) rest(t *testing.T) runRest {
	t.Helper()
	testwait.Until(t, "the document rooms to close", func() (string, bool) {
		figures, err := s.vars()
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d rooms resident", figures.ResidentRooms), figures.ResidentRooms == 0
	})
	s.settle(t)
	http.DefaultClient.CloseIdleConnections()
	least := runRest{outside: math.MaxInt64}
	for range 3 {
		collected, _, _, err := s.tryCollect()
		if err != nil {
			t.Fatal(err)
		}
		heap, err := s.profileHeap(false)
		if err != nil {
			t.Fatal(err)
		}
		if outside := collected.live - heap.rooms; outside < least.outside {
			least = runRest{outside: outside, live: collected.live, rooms: heap.rooms}
		}
		testwait.Pause(200 * time.Millisecond)
	}
	return least
}

// liveHeap is the least live heap of three collections 200 ms apart.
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

// p99 is the 99th percentile of times: the time that 99% of them are at most.
func p99(times []time.Duration) time.Duration {
	if len(times) == 0 {
		return 0
	}
	sorted := slices.Clone(times)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[max(0, int(math.Ceil(0.99*float64(len(sorted))))-1)]
}

// leakLine is what one line of a goleak hook says (runBoundsLeakLine).
type leakLine struct {
	goroutines, agentCalls int
	live                   int64
	verdict                string
}

// agentStarted is the message the server logs each time it starts its agent process.
const agentStarted = "dispatch: the agent process started"

// agentPID is the process the server started as its agent last, and how many it has started.
func (s *runServer) agentPID(t *testing.T) (pid, started int) {
	t.Helper()
	pids := testwait.Until(t, "the server's line naming its agent process", func() ([]int, bool) {
		pids := s.agentPIDs()
		return pids, len(pids) > 0
	})
	return pids[len(pids)-1], len(pids)
}

// agentPIDs is each process the server started as its agent, in the order it started them.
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

// signalLeaks asks the goleak hook (runBoundsLeaksEnv) of the server, or of the agent process it
// started last, for its line and answers it. It first closes this test's idle connections to the
// server, so the server's goroutine that waits on one is not read as a goroutine a run left.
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

// leakLineOf reads the first of process's leak lines in output.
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
