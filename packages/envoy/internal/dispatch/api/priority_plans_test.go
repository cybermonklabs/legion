package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const planRuns = 10

const planBuffersRatio = 2

// TestPrioritiesReadKeepsItsPlans runs the priorities read, the whole body and the summary, ten
// times on one held connection of the server's own pool, through the server's own read
// (readPriorities), and holds every statement of every run to at most planBuffersRatio times the
// shared buffers, hit plus read, that the same statement touches on a second connection set to
// plan_cache_mode = force_custom_plan. It holds every run's answer, as the route encodes it, to be
// the second connection's byte for byte.
//
// The plans are the ones the two connections ran, read from the notices auto_explain sends on
// them (explainedStatements), so the reading adds no run of a statement and changes no plan
// choice: the held connection's plan cache is the one a deployment's connections build. auto_explain
// is loaded into each connection's session (LOAD), which the test database's superuser may do,
// and reports each statement's top plan node, whose buffer counts cover the nodes below it.
//
// A run that reports a statement the baseline did not, misses one, or reports from another
// connection fails, so a run that read nothing cannot pass, and each run's counts are printed.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds shared-buffer counts of its own statements to a ratio, and the shared buffers and their caching are the whole Postgres server's, which the package's parallel tests use at the same time; it runs alone, as it did on main.
func TestPrioritiesReadKeepsItsPlans(t *testing.T) {
	corpus := seedSpeedCorpus(t)
	database := corpus.server.deps.Store

	baselinePlans := &explainedStatements{}
	baselineStore, baselineBackend := explainingConnection(t, database, baselinePlans,
		"set plan_cache_mode = force_custom_plan")
	heldPlans := &explainedStatements{}
	heldStore, heldBackend := explainingConnection(t, database, heldPlans)

	baselineDeps, heldDeps := corpus.server.deps, corpus.server.deps
	baselineDeps.Store, heldDeps.Store = baselineStore, heldStore
	baselineServer, heldServer := directServer(baselineDeps), directServer(heldDeps)
	requirePriorityMembersRead(t, baselineServer, true, true, "the speed corpus, the baseline's connection")
	requirePriorityMembersRead(t, heldServer, true, true, "the speed corpus, the held connection")

	reads := []struct {
		name    string
		summary bool
	}{
		{"the whole priorities body", false},
		{"the priorities summary", true},
	}
	baselines := make([]priorityPlanRun, len(reads))
	for index, read := range reads {
		baseline := readPriorityPlans(t, baselineServer, baselinePlans, baselineBackend, read.summary)
		total := 0.0
		for _, statement := range baseline.statements {
			total += statement.buffers
		}
		if len(baseline.statements) == 0 || total == 0 {
			t.Fatalf("%s under force_custom_plan reported %d statements touching %.0f shared buffers: auto_explain reported no plan, so nothing would be held",
				read.name, len(baseline.statements), total)
		}
		baselines[index] = baseline
		t.Logf("%s answers %d bytes, sha256 %x; under force_custom_plan its %d statements touch %s shared buffers",
			read.name, len(baseline.body), sha256.Sum256(baseline.body), len(baseline.statements), baseline.counts())
		for number, statement := range baseline.statements {
			t.Logf("  statement %d of %s: %.70s…", number+1, read.name, strings.Join(strings.Fields(statement.text), " "))
		}
	}

	for run := 1; run <= planRuns; run++ {
		for index, read := range reads {
			baseline := baselines[index]
			held := readPriorityPlans(t, heldServer, heldPlans, heldBackend, read.summary)
			ordered, unmatched := held.inOrderOf(baseline)
			if len(unmatched) > 0 || len(held.statements) != len(baseline.statements) {
				t.Errorf("run %d of %s reported %d statements, want the %d the baseline reported; %d of them are not the baseline's: %q",
					run, read.name, len(held.statements), len(baseline.statements), len(unmatched), unmatched)
				continue
			}
			t.Logf("run %2d of %s: %s shared buffers, against %s under force_custom_plan",
				run, read.name, ordered.counts(), baseline.counts())
			for number, statement := range ordered.statements {
				allowed := planBuffersRatio * baseline.statements[number].buffers
				if statement.buffers > allowed {
					t.Errorf("run %d of %s: statement %d (%.60s…) touched %.0f shared buffers, %.1fx the %.0f it touches under force_custom_plan, want at most %dx (%.0f)",
						run, read.name, number+1, strings.Join(strings.Fields(statement.text), " "), statement.buffers,
						statement.buffers/baseline.statements[number].buffers, baseline.statements[number].buffers, planBuffersRatio, allowed)
				}
			}
			if !bytes.Equal(held.body, baseline.body) {
				t.Errorf("run %d of %s answered %d bytes, sha256 %x, want the baseline's %d bytes, sha256 %x, byte for byte",
					run, read.name, len(held.body), sha256.Sum256(held.body), len(baseline.body), sha256.Sum256(baseline.body))
			}
		}
	}
}

type priorityPlanRun struct {
	body       []byte
	statements []explainedStatement
}

func (r priorityPlanRun) counts() string {
	counts := make([]string, len(r.statements))
	for index, statement := range r.statements {
		counts[index] = fmt.Sprintf("%.0f", statement.buffers)
	}
	return "[" + strings.Join(counts, " ") + "]"
}

func (r priorityPlanRun) inOrderOf(baseline priorityPlanRun) (priorityPlanRun, []string) {
	ordered := priorityPlanRun{body: r.body, statements: make([]explainedStatement, len(baseline.statements))}
	matched := make([]bool, len(baseline.statements))
	var unmatched []string
	for _, statement := range r.statements {
		found := false
		for index, wanted := range baseline.statements {
			if !matched[index] && wanted.text == statement.text {
				ordered.statements[index], matched[index], found = statement, true, true
				break
			}
		}
		if !found {
			unmatched = append(unmatched, fmt.Sprintf("%.60s…", strings.Join(strings.Fields(statement.text), " ")))
		}
	}
	return ordered, unmatched
}

func readPriorityPlans(t *testing.T, served *server, plans *explainedStatements, backend uint32, summary bool) priorityPlanRun {
	t.Helper()
	plans.take(t)
	body, _, err := served.readPriorities(context.Background(), []string{}, summary)
	if err != nil {
		t.Fatalf("read the priorities (summary %t): %v", summary, err)
	}
	response := httptest.NewRecorder()
	WriteJSON(response, http.StatusOK, body)
	run := priorityPlanRun{body: response.Body.Bytes(), statements: plans.take(t)}
	for _, statement := range run.statements {
		if statement.backend != backend {
			t.Fatalf("a plan of the read came from server process %d, want the held connection's %d", statement.backend, backend)
		}
	}
	return run
}

type explainedStatements struct {
	mu         sync.Mutex
	statements []explainedStatement
	faults     []string
}

type explainedStatement struct {
	backend uint32
	text    string
	buffers float64
	temp    float64
}

func (e *explainedStatements) notice(connection *pgconn.PgConn, notice *pgconn.Notice) {
	_, plan, found := strings.Cut(notice.Message, " plan:\n")
	if !strings.HasPrefix(notice.Message, "duration: ") || !found {
		return
	}
	var explained struct {
		Text string       `json:"Query Text"`
		Plan analyzedNode `json:"Plan"`
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := json.Unmarshal([]byte(plan), &explained); err != nil {
		e.faults = append(e.faults, fmt.Sprintf("read the plan of a notice (%v): %.200s", err, notice.Message))
		return
	}
	e.statements = append(e.statements, explainedStatement{
		backend: connection.PID(),
		text:    explained.Text,
		buffers: explained.Plan.SharedHitBlocks + explained.Plan.SharedReadBlocks,
		temp:    explained.Plan.TempReadBlocks + explained.Plan.TempWriteBlocks,
	})
}

func (e *explainedStatements) take(t *testing.T) []explainedStatement {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.faults) > 0 {
		t.Fatalf("auto_explain sent plans the test could not read: %q", e.faults)
	}
	statements := e.statements
	e.statements = nil
	return statements
}

func explainingConnection(t *testing.T, database *store.Store, plans *explainedStatements, settings ...string) (*store.Store, uint32) {
	t.Helper()
	ctx := context.Background()
	explaining := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.OnNotice = plans.notice
	})
	connection, err := explaining.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection the plans are read on: %v", err)
	}
	defer connection.Release()
	for _, statement := range append([]string{
		"load 'auto_explain'",
		"set auto_explain.log_min_duration = 0",
		"set auto_explain.log_analyze = on",
		"set auto_explain.log_buffers = on",
		"set auto_explain.log_format = json",
		"set auto_explain.log_level = notice",
	}, settings...) {
		if _, err := connection.Exec(ctx, statement); err != nil {
			t.Fatalf("%s on the connection the plans are read on: %v", statement, err)
		}
	}
	return explaining, connection.Conn().PgConn().PID()
}
