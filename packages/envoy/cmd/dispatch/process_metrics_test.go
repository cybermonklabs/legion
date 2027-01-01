package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMetricsShowTheServersRuns starts a real server whose command-bar planner runs (both models
// configured, the decision model a stand-in), leaves one run waiting for its person, and holds the
// first decision call of every run it works on. With four runs working (the planner's four run
// places), two queued behind them and one waiting, GET /metrics must show those counts, the four
// call slots the held calls take, and the process's goroutines, live heap, total memory, Go memory
// limit, start time and cache sizes. The server runs with no GOMEMLIMIT, so its Go memory limit is
// the one it sets itself: its share of its container's beside its agent (memorybudget.SplitOf).
func TestMetricsShowTheServersRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	decisions := newPlannerDecisions(t)
	goLimit := containerGoLimit(t)
	before := time.Now()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SigningKey: "process-metrics-test-key",
		Env: standInGroup("DISPATCH_COMMAND_BAR_MODEL_", "anthropic", map[string]string{
			"DISPATCH_TEST_MODEL_URL":            modeltest.New(t).URL,
			"DISPATCH_DECISION_MODEL":            "jev-latest",
			"DISPATCH_DECISION_MODEL_ENDPOINT":   decisions.url,
			"DISPATCH_DECISION_MODEL_TOKEN_FILE": writeFile(t, "decision-token", "process-metrics-bearer"),
			"SSL_CERT_FILE":                      decisions.roots,
		}),
	})
	t.Cleanup(decisions.release)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the server's output:\n%s", process.Output.String())
		}
	})
	process.waitHealthy(t)
	healthy := time.Now()

	key, _ := process.createIssue(t)
	// Without gzip: a short answer is written plain, and the list-answer cache keeps only an answer
	// in the encoding its request asked for (writeKeptListAnswer).
	plain := asUser(dispatchTestLogin)
	plain.Set("Accept-Encoding", "identity")
	if answer := process.send(t, http.MethodGet, "/api/v1/issues/"+key+"/comments", "", plain); answer.status != http.StatusOK {
		t.Fatalf("read the issue's comments: %s", answer)
	}
	decisions.answer([]string{"op:status"}, map[string]string{"status:" + key: "done"})
	waiting := startCommandBarRun(t, process, dispatchTestLogin, "close "+key, "process-metrics-waiting")
	testwait.Until(t, "the first run to wait for its person", func() (string, bool) {
		state := commandBarRunState(t, process, waiting)
		if state == "failed" || state == "done" || state == "stopped" {
			t.Fatalf("the run meant to wait for its person ended %s", state)
		}
		return state, state == "waiting"
	})

	decisions.hold()
	for i, login := range []string{dispatchTestLogin, dispatchTestLogin, dispatchTestLogin, "bob", "bob", "bob"} {
		startCommandBarRun(t, process, login, "close "+key, fmt.Sprintf("process-metrics-held-%d", i))
	}
	testwait.Until(t, "the planner to hold four decision calls", func() (int, bool) {
		held := decisions.heldNow()
		return held, held == 4
	})

	type runStates struct{ working, queued, waiting int64 }
	stored := func() runStates {
		var states runStates
		if err := database.Pool.QueryRow(t.Context(), `select
			count(*) filter (where state = 'working'), count(*) filter (where state = 'queued'),
			count(*) filter (where state = 'waiting') from going_runs`).Scan(&states.working, &states.queued, &states.waiting); err != nil {
			t.Fatalf("read the runs' states: %v", err)
		}
		return states
	}
	want := runStates{working: 4, queued: 2, waiting: 1}
	if got := stored(); got != want {
		t.Fatalf("the runs' states in the database are %+v, want %+v: the test did not set up the runs it reads", got, want)
	}

	// The held calls end at the planner's decision time (goingPlannerDecisionTime, 10 s), so the scrape
	// is read at once and again for a few seconds only, while the runs still stand as set up.
	var scrape metricsScrape
	for until := time.Now().Add(5 * time.Second); ; {
		scrape = readMetricsScrape(t, process)
		ready := scrape.has(`envoy_dispatch_going_runs{state="working"}`, 4) &&
			scrape.has(`envoy_dispatch_going_runs{state="queued"}`, 2) &&
			scrape.has(`envoy_dispatch_going_runs{state="waiting"}`, 1) &&
			scrape.has("envoy_dispatch_going_call_slots_in_use", 4)
		if ready || time.Now().After(until) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got := stored(); got != want || decisions.heldNow() != 4 {
		t.Fatalf("the runs moved while the scrape was read: states %+v, held calls %d", got, decisions.heldNow())
	}
	t.Logf("GET /metrics while the runs work:\n%s", scrape.lines("envoy_dispatch_going_", "envoy_dispatch_api_", "envoy_dispatch_live_heap_bytes", "envoy_dispatch_cache_bytes"))

	for series, value := range map[string]float64{
		`envoy_dispatch_going_runs{state="working"}`: 4,
		`envoy_dispatch_going_runs{state="queued"}`:  2,
		`envoy_dispatch_going_runs{state="waiting"}`: 1,
		"envoy_dispatch_going_call_slots_in_use":     4,
		"envoy_dispatch_api_memory_limit_bytes":      goLimit,
	} {
		scrape.require(t, series, func(got float64) bool { return got == value }, fmt.Sprintf("%v", value))
	}
	scrape.require(t, "envoy_dispatch_api_goroutines", func(got float64) bool { return got > 0 }, "more than 0")
	heap := scrape.require(t, "envoy_dispatch_live_heap_bytes", func(got float64) bool { return got > 0 }, "more than 0")
	scrape.require(t, "envoy_dispatch_api_memory_total_bytes", func(got float64) bool { return got >= heap && got > 0 }, "at least the live heap")
	scrape.require(t, "envoy_dispatch_api_start_time_seconds", func(got float64) bool {
		return got >= float64(before.Unix()) && got <= float64(healthy.Unix())
	}, fmt.Sprintf("between %d, before the process started, and %d, when it answered", before.Unix(), healthy.Unix()))
	for _, cache := range []string{"read", "display_tree", "github_conditional"} {
		scrape.require(t, `envoy_dispatch_cache_bytes{cache="`+cache+`"}`, func(got float64) bool { return got >= 0 }, "a size")
	}
	for _, cache := range []string{"list_answer", "comment_list"} {
		scrape.require(t, `envoy_dispatch_cache_bytes{cache="`+cache+`"}`, func(got float64) bool { return got > 0 }, "the bytes of the comment list read above")
	}
}

// plannerDecisions is a stand-in for the decision model (System One) on TLS, since the server
// takes only an https endpoint: it answers each decision from its script, or, once told to hold,
// keeps each request open until the server gives up on it or the test ends.
type plannerDecisions struct {
	url, roots string
	release    func()

	released chan struct{}
	mu       sync.Mutex
	yes      []string
	picks    map[string]string
	holding  bool
	held     int
}

func newPlannerDecisions(t *testing.T) *plannerDecisions {
	t.Helper()
	d := &plannerDecisions{released: make(chan struct{})}
	d.release = sync.OnceFunc(func() { close(d.released) })
	server := httptest.NewTLSServer(http.HandlerFunc(d.serve))
	t.Cleanup(server.Close)
	t.Cleanup(d.release)
	d.url = server.URL
	d.roots = filepath.Join(t.TempDir(), "decisions.pem")
	if err := os.WriteFile(d.roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatalf("write the stand-in's certificate: %v", err)
	}
	return d
}

func (d *plannerDecisions) answer(yes []string, picks map[string]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.yes, d.picks, d.holding = yes, picks, false
}

func (d *plannerDecisions) hold() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holding = true
}

func (d *plannerDecisions) heldNow() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.held
}

func (d *plannerDecisions) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/systemone" {
		http.NotFound(w, r)
		return
	}
	var asked struct {
		Questions map[string]agentloop.Question
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d.mu.Lock()
	if d.holding {
		d.held++
		d.mu.Unlock()
		select {
		case <-r.Context().Done():
		case <-d.released:
		}
		d.mu.Lock()
		d.held--
		d.mu.Unlock()
		http.Error(w, "the test released the call", http.StatusServiceUnavailable)
		return
	}
	yes, picks := d.yes, d.picks
	d.mu.Unlock()
	answers := make(map[string]agentloop.Decision, len(asked.Questions))
	for id, question := range asked.Questions {
		answer := agentloop.Decision{Type: question.Type, Confidence: 1}
		if question.Type == "noul" {
			if slices.Contains(yes, id) {
				answer.Noul = 1
			}
			answers[id] = answer
			continue
		}
		var options map[string]string
		_ = json.Unmarshal(question.Criteria, &options)
		answer.Choice = picks[id]
		for _, usual := range []string{"none", "unchanged", "nobody", "any", "open"} {
			if _, offered := options[usual]; offered && answer.Choice == "" {
				answer.Choice = usual
			}
		}
		if answer.Choice == "" && len(options) > 0 {
			answer.Choice = slices.Sorted(maps.Keys(options))[0]
		}
		answers[id] = answer
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-latest", "answers": answers,
		"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
}

func startCommandBarRun(t *testing.T, process *dispatchProcess, login, words, key string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"words": words, "line": "do"})
	if err != nil {
		t.Fatal(err)
	}
	answer := process.send(t, http.MethodPost, "/api/v2/going-runs", string(body), asKeyed(login, key))
	var run struct{ ID string }
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &run) != nil || run.ID == "" {
		t.Fatalf("start %s's command-bar run %q: %s", login, words, answer)
	}
	return run.ID
}

func commandBarRunState(t *testing.T, process *dispatchProcess, id string) string {
	t.Helper()
	var run struct{ State string }
	if err := json.Unmarshal(process.call(t, http.MethodGet, "/api/v2/going-runs/"+id, "", http.StatusOK), &run); err != nil {
		t.Fatalf("read command-bar run %s: %v", id, err)
	}
	return run.State
}

// containerGoLimit answers the Go memory limit a server with no GOMEMLIMIT must report here: its
// share of this container's own memory limit beside its agent, read the way the server reads it. Where the container has
// no limit, that is Go's own "no limit", and the check is weaker; the test says so.
func containerGoLimit(t *testing.T) float64 {
	t.Helper()
	contents, err := os.ReadFile("/sys/fs/cgroup/memory.max")
	container := int64(0)
	if err == nil {
		container, err = strconv.ParseInt(strings.TrimSpace(string(contents)), 10, 64)
	}
	if err != nil || container <= 0 {
		t.Logf("this container holds no memory limit (/sys/fs/cgroup/memory.max: %q, %v), so the Go limit checked is Go's own none", contents, err)
		return math.MaxInt64
	}
	limit := memorybudget.SplitOf(container).Server
	t.Logf("this container's memory limit is %d bytes, so the server's Go memory limit must be %d", container, limit)
	return float64(limit)
}

// metricsScrape is one GET /metrics: each sample line's value under its series, the name with its
// labels as the line writes them.
type metricsScrape struct {
	text    string
	samples map[string]string
}

func readMetricsScrape(t *testing.T, process *dispatchProcess) metricsScrape {
	t.Helper()
	text := string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK))
	scrape := metricsScrape{text: text, samples: map[string]string{}}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if at := strings.LastIndexByte(line, ' '); at > 0 {
			scrape.samples[line[:at]] = line[at+1:]
		}
	}
	return scrape
}

func (s metricsScrape) has(series string, want float64) bool {
	value, held := s.samples[series]
	got, err := strconv.ParseFloat(value, 64)
	return held && err == nil && got == want
}

// require fails the test unless the scrape holds series with a value that ok accepts, and answers
// that value.
func (s metricsScrape) require(t *testing.T, series string, ok func(float64) bool, want string) float64 {
	t.Helper()
	value, held := s.samples[series]
	if !held {
		t.Errorf("GET /metrics holds no %s", series)
		return 0
	}
	got, err := strconv.ParseFloat(value, 64)
	if err != nil || !ok(got) {
		t.Errorf("GET /metrics holds %s %s, want %s", series, value, want)
	}
	return got
}

func (s metricsScrape) lines(prefixes ...string) string {
	var kept []string
	for line := range strings.Lines(s.text) {
		for _, prefix := range prefixes {
			if strings.HasPrefix(line, prefix) {
				kept = append(kept, strings.TrimSuffix(line, "\n"))
				break
			}
		}
	}
	return strings.Join(kept, "\n")
}
