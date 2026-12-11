//go:build basebuild

package api

// The server, HTTP and sampling helpers used by the moved-store read-cost check.
// The release before and this head run as separate processes over one database; every
// measured request uses the same HTTP client and the same nearest-rank percentiles.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	readCostRuns       = 200
	readCostBootWait   = 15 * time.Minute
	readCostBootPoll   = 500 * time.Millisecond
	readCostStopWait   = 2 * time.Minute
	readCostOwedPoll   = 2 * time.Second
	readCostReader     = "reader@read-cost.example"
	readCostWriter     = "writer@read-cost.example"
	readCostSigningKey = "read-cost-signing-key"
	readCostAgentToken = "read-cost-agent-token"
)

var readCostFullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

type readCostServer struct {
	name    string
	commit  string
	port    int
	process *cmdtest.Process
	client  *http.Client
}

// startReadCostServer inherits no deployment settings or credentials from the test process.
// A setting unknown to the release before is ignored by that build.
func startReadCostServer(t *testing.T, client *http.Client, name, binary, commit, databaseURL, listener string) *readCostServer {
	t.Helper()
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	environment := map[string]string{
		"HOME":                                     home,
		"XDG_CONFIG_HOME":                          home,
		"XDG_DATA_HOME":                            home,
		"DATABASE_URL":                             databaseURL,
		"DISPATCH_AGENT_TOKEN":                     readCostAgentToken,
		"DISPATCH_IDENTITY":                        "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":         "1",
		"DISPATCH_LISTEN_HOST":                     "127.0.0.1",
		"DISPATCH_PORT":                            strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST":                        home,
		"DISPATCH_NATS_DISABLED":                   "1",
		"DISPATCH_SIGNING_KEY":                     readCostSigningKey,
		"DISPATCH_TEST_HOOKS":                      "1",
		"ENVOY_URL":                                listener,
		"DISPATCH_SEARCH_FILL":                     "off",
		"DISPATCH_TEST_EMBEDDER_OFF":               "1",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "24h",
	}
	cmd := exec.Command(binary)
	cmd.Dir = home
	for variable, value := range environment {
		cmd.Env = append(cmd.Env, variable+"="+value)
	}
	slices.Sort(cmd.Env)
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	server := &readCostServer{name: name, commit: commit, port: held.Port, process: cmdtest.Start(t, name, cmd), client: client}
	server.waitServing(t)
	return server
}

func (s *readCostServer) waitServing(t *testing.T) {
	t.Helper()
	started := time.Now()
	listening := `msg="dispatch: listening" addr=127.0.0.1:` + strconv.Itoa(s.port)
	exited := false
	served := testwait.Holds(readCostBootWait, readCostBootPoll, func() bool {
		select {
		case <-s.process.Exited:
			exited = true
			return true
		default:
		}
		if !strings.Contains(s.process.Output.String(), listening) {
			return false
		}
		response, err := s.client.Get(s.url("/healthz"))
		if err != nil {
			return false
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	switch {
	case exited:
		t.Fatalf("%s exited before it served:\n%s", s.name, readCostTail(s.process.Output.String()))
	case !served:
		t.Fatalf("%s did not serve within %s:\n%s", s.name, readCostBootWait, readCostTail(s.process.Output.String()))
	}
	t.Logf("%s serves at %s, %s after it started", s.name, s.url(""), time.Since(started).Round(time.Millisecond))
}

func (s *readCostServer) stop(t *testing.T) {
	t.Helper()
	s.process.Terminate(t)
	stopped := testwait.Holds(readCostStopWait, readCostBootPoll, func() bool {
		select {
		case <-s.process.Exited:
			return true
		default:
			return false
		}
	})
	if !stopped {
		t.Fatalf("%s was still running %s after SIGTERM:\n%s", s.name, readCostStopWait, readCostTail(s.process.Output.String()))
	}
	t.Logf("%s stopped", s.name)
}

// readCostListener accepts the test's deliveries without reaching a real listener.
func readCostListener(t *testing.T) string {
	t.Helper()
	var sends atomic.Int64
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/"); {
		case r.Method == http.MethodGet && lookup:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": session, "title": session, "capabilities": []string{"btw", "aside", "steer"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var send struct {
				TargetSession string `json:"target_session"`
			}
			_ = json.NewDecoder(r.Body).Decode(&send)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"event_id": "read-cost-" + strconv.FormatInt(sends.Add(1), 10), "recipient": send.TargetSession,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

// readCostDatabase is empty so that the baseline migrates it itself. Empty also disables JIT,
// as production's Cloud SQL does, and owns the database's teardown.
func readCostDatabase(t *testing.T) string {
	t.Helper()
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is unset: c-moved-read-cost boots both builds over a database it creates on that server", storetest.DatabaseURLEnv)
	}
	return storetest.Empty(t)
}

func holdReadCostJITOff(t *testing.T, check string, conn *pgx.Conn) {
	t.Helper()
	var jit string
	if err := conn.QueryRow(context.Background(), "show jit").Scan(&jit); err != nil {
		t.Fatalf("%s: show jit on the run's database: %v", check, err)
	}
	if jit != "off" {
		t.Fatalf("%s: a session on the run's database reads jit as %s, where production's Cloud SQL runs without JIT", check, jit)
	}
	t.Logf("%s: jit is off on the run's database, as production's Cloud SQL runs", check)
}

func readCostConnect(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}

func readCostVacuum(t *testing.T, conn *pgx.Conn, side string) {
	t.Helper()
	started := time.Now()
	if _, err := conn.Exec(context.Background(), `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum (analyze) before the %s is measured: %v", side, err)
	}
	t.Logf("vacuum (analyze) before the %s is measured took %s", side, time.Since(started).Round(time.Millisecond))
}

type readCostAnswer struct {
	status int
	body   []byte
	took   time.Duration
}

func (a readCostAnswer) String() string {
	body := strings.TrimSpace(string(a.body))
	if len(body) > 2_000 {
		body = body[:2_000] + "…"
	}
	return fmt.Sprintf("%d %s", a.status, body)
}

func readCostClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 8
	return &http.Client{Transport: transport, Timeout: 10 * time.Minute}
}

func (s *readCostServer) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(s.port) + path
}

func (s *readCostServer) send(method, path, login string, body any) (readCostAnswer, error) {
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return readCostAnswer{}, fmt.Errorf("encode the body of %s %s: %w", method, path, err)
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, s.url(path), payload)
	if err != nil {
		return readCostAnswer{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	if login == "" {
		request.Header.Set("Authorization", "Bearer "+readCostAgentToken)
	} else {
		request.Header.Set("X-Dispatch-User", login)
		request.Header.Set("Dispatch-Trees", "1")
	}
	started := time.Now()
	response, err := s.client.Do(request)
	if err != nil {
		return readCostAnswer{}, fmt.Errorf("%s %s on %s: %w", method, path, s.name, err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	took := time.Since(started)
	if err != nil {
		return readCostAnswer{}, fmt.Errorf("read the answer to %s %s on %s: %w", method, path, s.name, err)
	}
	return readCostAnswer{status: response.StatusCode, body: read, took: took}, nil
}

func (s *readCostServer) write(method, path, login string, body any, status int) (readCostAnswer, error) {
	answer, err := s.send(method, path, login, body)
	if err != nil {
		return answer, err
	}
	if answer.status != status {
		return answer, fmt.Errorf("%s %s on %s answered %s, want %d; the tail of its output:\n%s",
			method, path, s.name, answer, status, s.tailOnceLogged(method, path, answer.status))
	}
	return answer, nil
}

func (s *readCostServer) tailOnceLogged(method, path string, status int) string {
	escaped := path
	if parsed, err := url.Parse(path); err == nil {
		escaped = parsed.EscapedPath()
	}
	fields := []string{`msg="` + accesslog.Message + `" `, " method=" + method + " ", " path=" + escaped + " ", " status=" + strconv.Itoa(status) + " "}
	tail := ""
	testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool {
		tail = readCostTail(s.process.Output.String())
		for _, line := range strings.Split(tail, "\n") {
			if !slices.ContainsFunc(fields, func(field string) bool { return !strings.Contains(line, field) }) {
				return true
			}
		}
		return false
	})
	return tail
}

func (s *readCostServer) expect(t *testing.T, what, method, path, login string, body any, status int) readCostAnswer {
	t.Helper()
	answer, err := s.write(method, path, login, body, status)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return answer
}

func readCostTail(output string) string {
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-60):], "\n")
}

func createReadCostIssue(t *testing.T, s *readCostServer, project, title, spec, assignee string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true, "assignee": assignee}
	if spec != "" {
		body["spec"] = spec
	}
	answer := s.expect(t, "create the issue "+title, http.MethodPost, "/api/v1/issues", assignee, body, http.StatusCreated)
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(answer.body, &created); err != nil || created.Key == "" {
		t.Fatalf("read the issue %q back: %v: %s", title, err, answer)
	}
	return created.Key
}

type readCostOwedCount struct {
	name, sql string
}

var readCostHeadOwed = []readCostOwedCount{
	{"document_block_versions_owed", `(select count(*) from document_block_versions where version is null or store_owed_at is not null)`},
	{"comment_block_state_owed", `(select count(*) from comment_block_state where owed_at is not null)`},
	{"message_block_state_owed", `(select count(*) from message_block_state where owed_at is not null)`},
	{"ask_block_state_owed", `(select count(*) from ask_block_state where owed_at is not null)`},
	{"object_nodes_owed", `(select count(*) from block_index_event_cursors where object_nodes_owed_at is not null)`},
	{"block_index_cursor_behind", `(select case when exists (select 1 from block_index_event_cursors where build_commit = $1)
		and not exists (select 1 from block_index_event_cursors where build_commit = $1
		                and event_id < (select coalesce(max(id), 0) from events)) then 0 else 1 end)`},
}

func readCostGets(paths ...string) func(s *readCostServer) (time.Duration, error) {
	return func(s *readCostServer) (time.Duration, error) {
		var took time.Duration
		for _, path := range paths {
			answer, err := s.write(http.MethodGet, path, readCostReader, nil, http.StatusOK)
			if err != nil {
				return 0, err
			}
			took += answer.took
		}
		return took, nil
	}
}

type readCostReading struct {
	p50, p90, p95, p99 time.Duration
	runs               []time.Duration
	database, idle     *readCostDatabaseTime
}

func measureReadCost(t *testing.T, check string, statements *readCostStatements, s *readCostServer, read, on string,
	take func(*readCostServer) (time.Duration, error)) readCostReading {
	t.Helper()
	if _, err := take(s); err != nil {
		t.Fatalf("%s: the warm-up reading of %s on %s: %v", check, read, on, err)
	}
	runs := make([]time.Duration, 0, readCostRuns)
	database, idle := statements.measure(t, readCostRuns, func() {
		for range readCostRuns {
			took, err := take(s)
			if err != nil {
				t.Fatalf("%s: a reading of %s on %s: %v", check, read, on, err)
			}
			runs = append(runs, took)
		}
	})
	sorted := slices.Clone(runs)
	slices.Sort(sorted)
	reading := readCostReading{
		p50:      percentileOfDismissedScale(sorted, 0.50),
		p90:      percentileOfDismissedScale(sorted, 0.90),
		p95:      percentileOfDismissedScale(sorted, 0.95),
		p99:      percentileOfDismissedScale(sorted, 0.99),
		runs:     runs,
		database: database,
		idle:     idle,
	}
	t.Logf("%s: %s on %s: p50 %.1f ms, p90 %.1f ms, p95 %.1f ms, p99 %.1f ms over %d readings%s", check, read, on,
		msOf(reading.p50), msOf(reading.p90), msOf(reading.p95), msOf(reading.p99), readCostRuns, readCostDatabaseLine(database, idle))
	return reading
}

var readCostColumns = [...]string{"p50 ms", "p90 ms", "p95 ms", "p99 ms", "db ms/read", "idle db ms/read"}

type readCostCells [len(readCostColumns)]string

func (reading readCostReading) cells() readCostCells {
	return readCostCells{fmt.Sprintf("%.1f", msOf(reading.p50)), fmt.Sprintf("%.1f", msOf(reading.p90)), fmt.Sprintf("%.1f", msOf(reading.p95)),
		fmt.Sprintf("%.1f", msOf(reading.p99)), reading.database.readCell(), reading.idle.idleCell()}
}

func readCostHeads(sides ...string) []string {
	heads := make([]string, 0, len(readCostColumns)*len(sides))
	for _, column := range readCostColumns {
		for _, side := range sides {
			heads = append(heads, side+" "+column)
		}
	}
	return heads
}

func readCostTableCells(sides ...readCostCells) []string {
	cells := make([]string, 0, len(readCostColumns)*len(sides))
	for column := range readCostColumns {
		for _, side := range sides {
			cells = append(cells, side[column])
		}
	}
	return cells
}

func readCostMilliseconds(runs []time.Duration) []float64 {
	milliseconds := make([]float64, len(runs))
	for index, run := range runs {
		milliseconds[index] = float64(run.Microseconds()/100) / 10
	}
	return milliseconds
}
