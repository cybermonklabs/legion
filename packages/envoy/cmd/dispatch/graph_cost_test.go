//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testpool"
)

const (
	costWriteRuns             = 20
	costReadReadings          = 200
	costWarmUp                = 1
	writeCostRewriteRowBudget = 350 * time.Microsecond
	costSigningKey            = "graph-cost-signing-key"
	costLogin                 = dispatchTestLogin
	costGVisorNote            = "these are gVisor figures: this pod runs syscall-heavy work 2.2 to 3.8 times " +
		"slower than the same work outside it, on a Postgres shared with every other suite of the " +
		"pod, so compare the two arms of one run with each other and never a figure here with a " +
		"figure from another run"
)

type costArm struct {
	name        string
	head        bool
	server      *dispatchProcess
	databaseURL string
	pool        *pgxpool.Pool
}

func (a *costArm) ready(t *testing.T) {
	t.Helper()
}

func startCostArms(t *testing.T, envoyURL string) (*costArm, *costArm) {
	t.Helper()
	return startCostArmsWith(t, envoyURL, nil)
}

func startCostArmsWith(t *testing.T, envoyURL string, settings map[string]string) (*costArm, *costArm) {
	t.Helper()
	older := baseBuild(t)
	head := startCostArm(t, "this child", true, settings, dispatchOptions{
		SigningKey: costSigningKey,
		Env:        map[string]string{"ENVOY_URL": envoyURL},
	})
	base := startCostArm(t, "the base build", false, settings, dispatchOptions{
		Binary:     older,
		SigningKey: costSigningKey,
		Env:        map[string]string{"ENVOY_URL": envoyURL},
	})
	t.Logf("arm %q is this working copy's build, serving %s", head.name, costDatabaseName(head.databaseURL))
	t.Logf("arm %q is %s, serving %s", base.name, older, costDatabaseName(base.databaseURL))
	return head, base
}

func startCostArm(t *testing.T, name string, head bool, settings map[string]string, options dispatchOptions) *costArm {
	t.Helper()
	databaseURL := storetest.Empty(t)
	setCostDatabase(t, name, databaseURL, settings)
	pool, err := testpool.NewPool(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open %s's own connections: %v", name, err)
	}
	t.Cleanup(pool.Close)
	server := startDispatchProcessWith(t, databaseURL, options)
	server.waitHealthy(t)
	return &costArm{name: name, head: head, server: server, databaseURL: databaseURL, pool: pool}
}

func setCostDatabase(t *testing.T, name, databaseURL string, settings map[string]string) {
	t.Helper()
	if len(settings) == 0 {
		return
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("%s: connect to set its database's settings: %v", name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	database := pgx.Identifier{conn.Config().Database}.Sanitize()
	for setting, value := range settings {
		statement := "alter database " + database + " set " + pgx.Identifier{setting}.Sanitize() + " = '" + strings.ReplaceAll(value, "'", "''") + "'"
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %s: %v", name, statement, err)
		}
	}
}

func costDatabaseName(databaseURL string) string {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "a database whose URL does not parse"
	}
	return strings.TrimPrefix(parsed.Path, "/")
}

type costListener struct {
	URL       string
	accepting atomic.Bool
}

func (l *costListener) Accept(accepting bool) { l.accepting.Store(accepting) }

func costEnvoy(t *testing.T) *costListener {
	t.Helper()
	stub := &costListener{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case !stub.accepting.Load():
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			_, _ = fmt.Fprintf(w,
				`{"session_id":%q,"title":"the cost run's session","capabilities":["btw","aside","steer"]}`, session)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"cost-envelope","recipient":"cost"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	stub.URL = server.URL
	return stub
}

type costReading struct {
	operation, arm string
	shape          string
	runs           []time.Duration
}

func (r costReading) percentile(quantile float64) time.Duration {
	if len(r.runs) == 0 {
		return 0
	}
	sorted := slices.Clone(r.runs)
	slices.Sort(sorted)
	rank := int(math.Ceil(quantile * float64(len(sorted))))
	rank = max(rank, 1)
	rank = min(rank, len(sorted))
	return sorted[rank-1]
}

func (r costReading) p50() time.Duration { return r.percentile(0.50) }
func (r costReading) p99() time.Duration { return r.percentile(0.99) }

func (r costReading) printed() string {
	parts := make([]string, len(r.runs))
	for index, run := range r.runs {
		parts[index] = strconv.FormatFloat(costMilliseconds(run), 'f', 1, 64)
	}
	return strings.Join(parts, " ")
}

func costMilliseconds(taken time.Duration) float64 {
	return float64(taken.Microseconds()) / 1000
}

func costInterleaved(
	t *testing.T, operation, shape string, runs int, arms []*costArm,
	take func(arm *costArm, run int) time.Duration,
) map[*costArm]costReading {
	t.Helper()
	readings := map[*costArm]costReading{}
	for _, arm := range arms {
		readings[arm] = costReading{operation: operation, arm: arm.name, shape: shape, runs: make([]time.Duration, 0, runs)}
		for warm := range costWarmUp {
			take(arm, -1-warm)
		}
	}
	for run := range runs {
		order := slices.Clone(arms)
		if run%2 == 1 {
			slices.Reverse(order)
		}
		for _, arm := range order {
			reading := readings[arm]
			reading.runs = append(reading.runs, take(arm, run))
			readings[arm] = reading
		}
	}
	return readings
}

func (a *costArm) timed(t *testing.T, method, path, body string, want int) (time.Duration, httpAnswer) {
	t.Helper()
	taken, answer := a.timedAnswer(t, method, path, body)
	if answer.status != want {
		t.Fatalf("%s: %s %s: status %d, want %d: %s", a.name, method, path, answer.status, want, answer.body)
	}
	return taken, answer
}

func (a *costArm) timedAnswer(t *testing.T, method, path, body string) (time.Duration, httpAnswer) {
	t.Helper()
	start := time.Now()
	answer, err := a.server.trySend(method, path, body, asUser(costLogin))
	taken := time.Since(start)
	if err != nil {
		t.Fatalf("%s: %s %s: %v", a.name, method, path, err)
	}
	return taken, answer
}

func (a *costArm) count(t *testing.T, statement string, args ...any) int64 {
	t.Helper()
	var counted int64
	if err := a.pool.QueryRow(context.Background(), statement, args...).Scan(&counted); err != nil {
		t.Fatalf("%s: %s: %v", a.name, statement, err)
	}
	return counted
}

func (p *dispatchProcess) documentUpload(t *testing.T, issue, name, content, login string) string {
	t.Helper()
	upload := map[string]any{"name": name, "content": content}
	answer := p.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/"+url.PathEscape(name)+"/text", "", asUser(login))
	switch answer.status {
	case http.StatusNotFound:
	case http.StatusOK:
		var document struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(answer.body, &document); err != nil || document.Token == "" {
			t.Fatalf("read the token of %s's document %s: %v: %s", issue, name, err, answer)
		}
		upload["precondition"] = map[string]string{"document": document.Token}
	default:
		t.Fatalf("read %s's document %s: %s", issue, name, answer)
	}
	body, err := json.Marshal(upload)
	if err != nil {
		t.Fatalf("encode the upload of %s: %v", name, err)
	}
	return string(body)
}

func costTableOf(t *testing.T, readings []costReading) {
	t.Helper()
	t.Log("reading\tshape\tarm\tp50 ms\tp95 ms\tp99 ms\truns")
	for _, reading := range readings {
		t.Logf("%s\t%s\t%s\t%.1f\t%.1f\t%.1f\t%d",
			reading.operation, costShapeName(reading.shape), reading.arm, costMilliseconds(reading.p50()),
			costMilliseconds(reading.percentile(0.95)), costMilliseconds(reading.p99()), len(reading.runs))
	}
	t.Log("every reading, in the order it was taken, in milliseconds:")
	for _, reading := range readings {
		t.Logf("%s\t%s\t%s\t%s", reading.operation, costShapeName(reading.shape), reading.arm, reading.printed())
	}
}

func costShapeName(shape string) string {
	if shape == "" {
		return "-"
	}
	return shape
}

func costBlockIndexDrained(t *testing.T, arm *costArm, within time.Duration) {
	t.Helper()
	owedRead := `select count(*) from document_block_versions where version is null`
	if arm.head {
		owedRead = `select (select count(*) from document_block_versions where version is null or store_owed_at is not null)
			+ (select case when exists (select 1 from block_index_event_cursors)
			               and not exists (select 1 from block_index_event_cursors
			                               where event_id < (select coalesce(max(id), 0) from events))
			          then 0 else 1 end)`
	}
	deadline := time.Now().Add(within)
	for {
		owed := arm.count(t, owedRead)
		if owed == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d document(s) were still owed a block index after %s:\n%s",
				arm.name, owed, within, arm.server.Output.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

const costLeaseWait = 5 * time.Minute

func costHoldBlockIndex(t *testing.T, arm *costArm) func() {
	t.Helper()
	return holdBlockIndexLease(t, arm.pool, arm.name, costLeaseWait, arm.server.Output.String)
}

func costRunBackfill(t *testing.T, arm *costArm) {
	t.Helper()
	if !arm.head {
		return
	}
	runBackfill(t, arm.databaseURL)
	costBlockIndexDrained(t, arm, 30*time.Minute)
	nameless := arm.count(t, `
		select (select count(*) from comments where node_kind is null)
		     + (select count(*) from document_blocks where node_kind is null)
		     + (select count(*) from block_refs where node_kind is null)`)
	if nameless != 0 {
		t.Fatalf("%s: %d projection row(s) name no node after the backfill, so no reading below is of the tuple arm",
			arm.name, nameless)
	}
}

func (a *costArm) analyze(t *testing.T) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(context.Background(), a.pool, "analyze"); err != nil {
		t.Fatalf("%s: analyze the corpus: %v", a.name, err)
	}
}

func (a *costArm) vacuumAnalyze(t *testing.T) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(context.Background(), a.pool, "vacuum (analyze)"); err != nil {
		t.Fatalf("%s: vacuum and analyze the corpus: %v", a.name, err)
	}
}

func legionPlanted422() {
	x := 422
	x = x // planted 422
	_ = x
}
