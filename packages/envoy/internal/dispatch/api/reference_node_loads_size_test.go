package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestReferenceNodeLoadsAtProductionSize uses the route's edge read to supply the exact IDs
// each loader takes. Only the loader statements are explained; the edge read never warms
// them by running them before the cold pass explains them.
func TestReferenceNodeLoadsAtProductionSize(t *testing.T) {
	b := openReadSize(t)
	rows, err := b.conn.Query(t.Context(), `
		with counts as materialized (
			select to_kind as kind, to_id as id, count(*) as edges
			from graph_edges where to_kind = any($1) group by to_kind, to_id
		), heavy as (
			select kind, id from counts order by edges desc, md5(kind || ':' || id), kind, id limit 20
		), sampled as (
			select kind, id from counts c
			where not exists (select 1 from heavy h where (h.kind, h.id) = (c.kind, c.id))
			order by md5(kind || ':' || id), kind, id limit 200
		)
		select kind, id from (
			select 0 as cohort, * from heavy union all select 1, * from sampled
		) s order by cohort, md5(kind || ':' || id), kind, id`, refs.VisibilityKinds())
	if err != nil {
		t.Fatalf("sample inbound reference subjects: %v", err)
	}
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[refs.Target])
	if err != nil || len(targets) == 0 {
		t.Fatalf("sample inbound reference subjects: %d nodes, %v", len(targets), err)
	}
	for _, target := range targets {
		query := refs.Query{Direction: "in", Kind: target.Kind, ID: target.ID}
		switch target.Kind {
		case "ask":
			query.ExcludeKinds = refs.AskBacklinkExclusions
		case "artifact", "comment", "message":
			query.ExcludeKinds = []string{"part_of"}
		}
		for _, reader := range readSizeReaders {
			capture := referenceLoadCapture{edgeQueryer: b.conn}
			if _, err := refs.Edges(t.Context(), &capture, reader.actor, query); err != nil {
				t.Fatalf("read inbound edges of %s %s as %s: %v", target.Kind, target.ID, reader.name, err)
			}
			subject := target.Kind + ":" + target.ID
			if !capture.batched {
				// The old dispatcher iterates a map. The head's batch is already ordered.
				slices.SortFunc(capture.loads, func(a, b benchtime.Statement) int {
					if order := cmp.Compare(a.SQL, b.SQL); order != 0 {
						return order
					}
					// Store nodes share SQL and bind the kind first.
					aKind, _ := a.Args[0].(string)
					bKind, _ := b.Args[0].(string)
					return cmp.Compare(aKind, bKind)
				})
			}
			for _, statement := range capture.loads {
				name := referenceLoaderName(t, statement)
				b.measure("references in", subject, reader.name, name, statement.SQL, statement.Args...)
			}
			if len(capture.loads) != 0 {
				b.loaderGroup(subject, reader.name, capture.batched, capture.loads)
			}
		}
	}
	b.finish()
}

// referenceLoadCapture delegates only the edge read. Each loader sees zero rows after it
// supplies its SQL and arguments, so neither its explain nor another loader's is pre-warmed.
// The same capture works with the old serial loaders and the batched dispatcher.
type referenceLoadCapture struct {
	edgeQueryer refs.Queryer
	loads       []benchtime.Statement
	batched     bool
}

func (c *referenceLoadCapture) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if c.edgeQueryer != nil {
		q := c.edgeQueryer
		c.edgeQueryer = nil
		return q.Query(ctx, sql, args...)
	}
	c.loads = append(c.loads, benchtime.Statement{SQL: sql, Args: dismissedScaleArgs(args)})
	return emptyLoadRows{}, nil
}

func (*referenceLoadCapture) QueryRow(context.Context, string, ...any) pgx.Row {
	panic("the inbound edge read and its loaders use Query")
}

func (c *referenceLoadCapture) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return c.SendBatch(ctx, batch)
}

func (c *referenceLoadCapture) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	c.batched = true
	for _, q := range batch.QueuedQueries {
		c.loads = append(c.loads, benchtime.Statement{SQL: q.SQL, Args: dismissedScaleArgs(q.Arguments)})
	}
	return emptyLoadBatch{Batch: batch}
}

type emptyLoadRows struct{ pgx.Rows }

func (emptyLoadRows) Close()     {}
func (emptyLoadRows) Next() bool { return false }
func (emptyLoadRows) Err() error { return nil }

type emptyLoadBatch struct {
	pgx.BatchResults
	Batch *pgx.Batch
}

func (emptyLoadBatch) Query() (pgx.Rows, error) { return emptyLoadRows{}, nil }

func (r emptyLoadBatch) Close() error {
	for _, q := range r.Batch.QueuedQueries {
		if q.Fn != nil {
			if err := q.Fn(r); err != nil {
				return err
			}
		}
	}
	return nil
}

// Loaders mark the kind they check, including the graph-store loader, which checks the row's
// own kind. The block loader has separate SQL for one and many IDs, so report them apart.
func referenceLoaderName(t *testing.T, statement benchtime.Statement) string {
	t.Helper()
	_, predicate, _ := strings.Cut(statement.SQL, refs.VisibilityMarker)
	kind, _, _ := strings.Cut(predicate, " */")
	switch kind {
	case "the row's own kind":
		return "loadStoreNodes"
	case "block":
		if _, one := statement.Args[0].(string); one {
			return "loadBlockNodes(one)"
		}
		return "loadBlockNodes(many)"
	case "ask_block":
		return "loadAskBlockNodes"
	case "comment_block":
		return "loadCommentBlockNodes"
	case "message_block":
		return "loadMessageBlockNodes"
	case "issue", "artifact", "ask", "comment", "message", "component":
		return "load" + strings.ToUpper(kind[:1]) + kind[1:] + "Nodes"
	default:
		t.Fatalf("unrecognized visibility kind %q in node loader: %s", kind, statement.SQL)
		return ""
	}
}

var readSizeReaders = []struct {
	name  string
	actor model.Actor
}{
	{"person", model.Actor{Kind: "user", ID: "seed@dispatch.invalid", Proven: true}},
	{"session", model.Actor{Kind: "session", ID: "seed-session-00001", Proven: true}},
	{"nobody", model.Actor{}},
}

const readSizeExplain = "explain (analyze, buffers, settings, format json) "

// readSize measures one pass per invocation. The cold pass starts on a restarted server;
// sampling and earlier calls can fill the cache, so each call also records its buffer reads.
type readSize struct {
	t               *testing.T
	conn            *pgx.Conn
	pass, out, head string
	measurements    []readSizeMeasurement
	groups          []readSizeGroup
}

type readSizeMeasurement struct {
	Head        string             `json:"head"`
	Pass        string             `json:"pass"`
	Route       string             `json:"route"`
	Statement   string             `json:"statement"`
	StatementID string             `json:"statement_id"`
	Subject     string             `json:"subject"`
	Reader      string             `json:"reader"`
	PlanMode    string             `json:"plan_mode"`
	Planning    float64            `json:"planning_ms"`
	Execution   float64            `json:"execution_ms"`
	Read        int64              `json:"shared_read"`
	Hit         int64              `json:"shared_hit"`
	TopNodes    []string           `json:"top_nodes,omitempty"`
	LoaderGroup *readSizeGroupTime `json:"loader_group,omitempty"`
}

type readSizeGroup struct {
	subject, reader string
	batched         bool
	loads           []benchtime.Statement
	customReading   int
}

type readSizeGroupTime struct {
	Batched   bool    `json:"batched"`
	ElapsedMS float64 `json:"elapsed_ms"`
}

func openReadSize(t *testing.T) *readSize {
	t.Helper()
	dsn := os.Getenv(benchtime.DatabaseURLEnv)
	if dsn == "" {
		t.Skip(benchtime.DatabaseURLEnv + " must name a seeded measurement database; CI leaves it unset")
	}
	b := &readSize{t: t, pass: cmp.Or(os.Getenv("DISPATCH_BENCH_PASS"), "warm"), out: os.Getenv("DISPATCH_BENCH_OUT"), head: cmp.Or(os.Getenv("DISPATCH_BENCH_HEAD"), "unknown")}
	if b.pass != "cold" && b.pass != "warm" {
		t.Fatalf("DISPATCH_BENCH_PASS = %q; want cold or warm", b.pass)
	}
	config, err := store.ConnConfig(dsn)
	if err != nil {
		t.Fatalf("read %s: %v", benchtime.DatabaseURLEnv, err)
	}
	// Use benchtime.Open's connection settings without drawing its unrelated search subjects.
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	config.RuntimeParams["jit"] = "off"
	config.RuntimeParams["default_transaction_read_only"] = "on"
	config.RuntimeParams["plan_cache_mode"] = "force_custom_plan"
	b.conn, err = pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect to the measurement database: %v", err)
	}
	t.Cleanup(func() { _ = b.conn.Close(context.Background()) })
	return b
}

func (b *readSize) measure(route, subject, reader, name, sql string, args ...any) {
	b.t.Helper()
	sum := sha256.Sum256([]byte(sql))
	m := readSizeMeasurement{Head: b.head, Pass: b.pass, Route: route, Statement: name, StatementID: fmt.Sprintf("%x", sum[:6]), Subject: subject, Reader: reader, PlanMode: "custom"}
	if b.pass == "warm" {
		for range 3 {
			if _, err := b.conn.Exec(b.t.Context(), sql, args...); err != nil {
				b.fail(m, "warm", err)
			}
		}
	}
	var raw []byte
	if err := b.conn.QueryRow(b.t.Context(), readSizeExplain+sql, args...).Scan(&raw); err != nil {
		b.fail(m, "explain", err)
	}
	b.keep(m, raw)
	if b.pass == "warm" {
		m.PlanMode = "generic"
		b.keep(m, b.explainGeneric(m, sql, args))
	}
}

func (b *readSize) explainGeneric(m readSizeMeasurement, sql string, args []any) []byte {
	b.t.Helper()
	ctx := b.t.Context()
	const prepared = "read_size"
	described, err := b.conn.Prepare(ctx, prepared, sql)
	if err != nil {
		b.fail(m, "prepare", err)
	}
	defer func() {
		if err := b.conn.Deallocate(ctx, prepared); err != nil {
			b.fail(m, "deallocate", err)
		}
	}()
	execute := "execute " + prepared + dismissedScaleLiterals(b.t, b.conn, m.Statement, described.ParamOIDs, args)
	tx, err := b.conn.Begin(ctx)
	if err != nil {
		b.fail(m, "begin", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		b.fail(m, "force generic plan", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, readSizeExplain+execute).Scan(&raw); err != nil {
		b.fail(m, "explain", err)
	}
	return raw
}

func (b *readSize) fail(m readSizeMeasurement, action string, err error) {
	b.t.Helper()
	b.t.Fatalf("%s %s (%s; %s, %s plan): %v", action, m.Statement, m.Subject, m.Reader, m.PlanMode, err)
}

type readSizePlan struct {
	Type     string         `json:"Node Type"`
	Relation string         `json:"Relation Name"`
	Index    string         `json:"Index Name"`
	Time     float64        `json:"Actual Total Time"`
	Loops    float64        `json:"Actual Loops"`
	Read     int64          `json:"Shared Read Blocks"`
	Hit      int64          `json:"Shared Hit Blocks"`
	Children []readSizePlan `json:"Plans"`
}

func (b *readSize) keep(m readSizeMeasurement, raw []byte) {
	b.t.Helper()
	var explained []struct {
		Plan          readSizePlan
		Planning      readSizePlan
		PlanningTime  *float64 `json:"Planning Time"`
		ExecutionTime *float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &explained); err != nil {
		b.fail(m, "decode plan of", err)
	}
	if len(explained) != 1 || explained[0].PlanningTime == nil || explained[0].ExecutionTime == nil {
		b.fail(m, "decode plan of", fmt.Errorf("want one analyzed plan with planning and execution times"))
	}
	plan := explained[0]
	m.Planning, m.Execution = *plan.PlanningTime, *plan.ExecutionTime
	m.Hit, m.Read = plan.Plan.Hit+plan.Planning.Hit, plan.Plan.Read+plan.Planning.Read
	if m.Planning+m.Execution > 60 {
		m.TopNodes = readSizeTopNodes(plan.Plan)
	}
	b.measurements = append(b.measurements, m)
}

func readSizeTopNodes(root readSizePlan) []string {
	type cost struct {
		name string
		ms   float64
	}
	var costs []cost
	var walk func(readSizePlan)
	walk = func(plan readSizePlan) {
		self := plan.Time * plan.Loops
		for _, child := range plan.Children {
			self -= child.Time * child.Loops
			walk(child)
		}
		name := plan.Type
		if target := cmp.Or(plan.Index, plan.Relation); target != "" {
			name += " on " + target
		}
		costs = append(costs, cost{name, max(0, self)})
	}
	walk(root)
	slices.SortStableFunc(costs, func(a, b cost) int { return cmp.Compare(b.ms, a.ms) })
	nodes := make([]string, 0, min(3, len(costs)))
	for _, cost := range costs[:cap(nodes)] {
		nodes = append(nodes, fmt.Sprintf("%s %.2f ms self", cost.name, cost.ms))
	}
	return nodes
}

func (b *readSize) loaderGroup(subject, reader string, batched bool, loads []benchtime.Statement) {
	// Attach the group time to its last custom explain. The generic explain, if present, follows it.
	index := len(b.measurements) - 1
	if b.pass == "warm" {
		index--
	}
	b.groups = append(b.groups, readSizeGroup{subject, reader, batched, loads, index})
}

func (b *readSize) replayLoaderGroup(group readSizeGroup) float64 {
	b.t.Helper()
	ctx := b.t.Context()
	var started time.Time
	if group.batched {
		var batch pgx.Batch
		for _, stmt := range group.loads {
			batch.Queue(stmt.SQL, stmt.Args...)
		}
		tx, err := b.conn.Begin(ctx)
		if err != nil {
			b.t.Fatalf("begin the loader replay: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		started = time.Now()
		if err := store.SendTxBatchInOneTrip(ctx, tx, &batch).Close(); err != nil {
			b.t.Fatalf("replay loaders for %s as %s: %v", group.subject, group.reader, err)
		}
	} else {
		started = time.Now()
		for _, stmt := range group.loads {
			if _, err := b.conn.Exec(ctx, stmt.SQL, stmt.Args...); err != nil {
				b.t.Fatalf("replay loaders for %s as %s: %v", group.subject, group.reader, err)
			}
		}
	}
	return float64(time.Since(started)) / float64(time.Millisecond)
}

func (b *readSize) finish() {
	b.t.Helper()
	if len(b.measurements) == 0 {
		b.t.Fatal("the benchmark did not measure any statements")
	}
	var report strings.Builder
	fmt.Fprintf(&report, "# %s\n\nHead: `%s`. Pass: %s. Times in ms (planning + execution).\n\n", b.t.Name(), b.head, b.pass)
	report.WriteString("| Statement | SQL ID | Pass | Plan mode | n | p50 | p95 | p99 | Max | Target (p95 ≤ 60, max ≤ 400) |\n| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | --- |\n")
	type key struct{ statement, id, mode string }
	byKey := map[key][]float64{}
	for _, m := range b.measurements {
		k := key{m.Statement, m.StatementID, m.PlanMode}
		byKey[k] = append(byKey[k], m.Planning+m.Execution)
	}
	keys := make([]key, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		return cmp.Or(cmp.Compare(a.statement, b.statement), cmp.Compare(a.id, b.id), cmp.Compare(a.mode, b.mode))
	})
	for _, k := range keys {
		times := byKey[k]
		slices.Sort(times)
		p95, highest := readSizePercentile(times, .95), times[len(times)-1]
		verdict := "meets"
		if p95 > 60 || highest > 400 {
			verdict = "misses"
		}
		fmt.Fprintf(&report, "| `%s` | `%s` | %s | %s | %d | %.3f | %.3f | %.3f | %.3f | %s |\n",
			k.statement, k.id, b.pass, k.mode, len(times), readSizePercentile(times, .50), p95, readSizePercentile(times, .99), highest, verdict)
	}
	if len(b.groups) > 0 {
		// Replay groups only after all statements have been explained, so the extra reads
		// cannot warm the cold statements. These are client times, not EXPLAIN times.
		times := make([]float64, 0, len(b.groups))
		for _, group := range b.groups {
			elapsed := b.replayLoaderGroup(group)
			times = append(times, elapsed)
			b.measurements[group.customReading].LoaderGroup = &readSizeGroupTime{Batched: group.batched, ElapsedMS: elapsed}
		}
		slices.Sort(times)
		fmt.Fprintf(&report, "\nNode loader group replay after the explains: n %d, p50 %.3f, p95 %.3f, p99 %.3f, max %.3f ms (client elapsed time).\n",
			len(times), readSizePercentile(times, .50), readSizePercentile(times, .95), readSizePercentile(times, .99), times[len(times)-1])
	}
	var readings strings.Builder
	encoder := json.NewEncoder(&readings)
	for _, m := range b.measurements {
		if err := encoder.Encode(m); err != nil {
			b.t.Fatalf("encode reading for %s: %v", m.Statement, err)
		}
	}
	b.t.Log("\n" + report.String())
	if b.out != "" {
		prefix := b.out + "-" + b.t.Name()
		for _, file := range []struct{ suffix, content string }{{".jsonl", readings.String()}, {".md", report.String()}} {
			if err := os.WriteFile(prefix+file.suffix, []byte(file.content), 0o644); err != nil {
				b.t.Fatalf("write %s: %v", prefix+file.suffix, err)
			}
		}
	}
}

func readSizePercentile(sorted []float64, fraction float64) float64 {
	return sorted[int(math.Ceil(fraction*float64(len(sorted))))-1]
}
