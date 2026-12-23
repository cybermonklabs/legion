package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// dismissedScaleSent is one statement a request sent, as the server's connection sent it: its
// text, its arguments, and the rows its command tag reported (rows answered for a read, changed or
// locked for anything else).
type dismissedScaleSent struct {
	sql  string
	args []any
	rows int64
	err  error
}

// dismissedScaleTrace records the statements a shape's server sends on a request marked
// dismissedScaleTraced, and nothing else its pool runs: the test's own seeding and counting, and
// the server's background work, carry no mark. It sees what the routes send whatever path they
// send it by - a statement on its own, a transaction's begin and commit, each statement of a batch
// (pgx.BatchTracer) and a copy (pgx.CopyFromTracer) - so a statement no test names is still
// counted. It is installed on every connection of the shape's server (testServerOptions.tracer,
// storetest.Traced).
type dismissedScaleTrace struct {
	mu   sync.Mutex
	sent []*dismissedScaleSent
}

type dismissedScaleTraced struct{}

type dismissedScaleSentKey struct{}

// take answers every statement recorded since the last take, in the order each was sent.
func (d *dismissedScaleTrace) take() []dismissedScaleSent {
	d.mu.Lock()
	defer d.mu.Unlock()
	taken := make([]dismissedScaleSent, 0, len(d.sent))
	for _, sent := range d.sent {
		taken = append(taken, *sent)
	}
	d.sent = nil
	return taken
}

func (d *dismissedScaleTrace) start(ctx context.Context, sql string, args []any) context.Context {
	if ctx.Value(dismissedScaleTraced{}) == nil {
		return ctx
	}
	sent := &dismissedScaleSent{sql: sql, args: dismissedScaleArgs(args)}
	d.mu.Lock()
	d.sent = append(d.sent, sent)
	d.mu.Unlock()
	return context.WithValue(ctx, dismissedScaleSentKey{}, sent)
}

func (d *dismissedScaleTrace) end(ctx context.Context, tag pgconn.CommandTag, err error) {
	sent, ok := ctx.Value(dismissedScaleSentKey{}).(*dismissedScaleSent)
	if !ok {
		return
	}
	d.mu.Lock()
	sent.rows, sent.err = tag.RowsAffected(), err
	d.mu.Unlock()
}

func (d *dismissedScaleTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return d.start(ctx, data.SQL, data.Args)
}

func (d *dismissedScaleTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	d.end(ctx, data.CommandTag, data.Err)
}

func (d *dismissedScaleTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (d *dismissedScaleTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	d.end(d.start(ctx, data.SQL, data.Args), data.CommandTag, data.Err)
}

func (d *dismissedScaleTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (d *dismissedScaleTrace) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return d.start(ctx, "copy "+data.TableName.Sanitize()+" from stdin", nil)
}

func (d *dismissedScaleTrace) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	d.end(ctx, data.CommandTag, data.Err)
}

// dismissedScaleArgs is a statement's arguments without the pgx options a Query or Exec may lead
// them with (a query exec mode, result formats), which pgx reads and does not send.
func dismissedScaleArgs(args []any) []any {
	for len(args) > 0 {
		switch args[0].(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			args = args[1:]
			continue
		}
		break
	}
	return args
}

// countDismissedScale counts one statement's work under one of its two plans (speedWork) on one
// connection, as countSpeedPage counts a page of the listing (api/priority_speed_test.go): once to
// warm the connection, whose first run of a statement can read catalog pages a second does not,
// then dismissedScaleCounts times to be counted. Each run is inside a transaction it rolls back.
// The generic plan is the one plan_cache_mode = force_generic_plan makes a prepared statement run
// from its first execution, the plan a connection's later runs may get (speedCustomPlans); its
// arguments are written as literals (dismissedScaleLiterals), since an EXECUTE under EXPLAIN takes
// no bound parameter.
//
// Each number is the least of the counts. A count can differ from the one before it by a few
// accesses, where an earlier run left a page in another state: a read of every row the person
// holds, under the generic plan, counted 3,520 and then 3,530 accesses (2026-11-22). Such a
// statement is printed with every count. A plan that changed between counts, or that has no
// node, is one this read could not see into, so the test stops on either rather than hold an
// operation to its bound. It answers the counted plan too, which the plan checks read.
func countDismissedScale(
	t *testing.T, connection *pgx.Conn, name, statement string, args []any, generic bool,
) (speedWork, json.RawMessage) {
	t.Helper()
	ctx := context.Background()
	explain, bound := "explain (analyze, buffers, format json) "+statement, args
	if generic {
		if _, err := connection.Exec(ctx, "set plan_cache_mode = force_generic_plan"); err != nil {
			t.Fatalf("force the generic plan for %s: %v", name, err)
		}
		described, err := connection.Prepare(ctx, "dismissed_scale", statement)
		if err != nil {
			t.Fatalf("prepare %s: %v", name, err)
		}
		defer func() {
			if err := connection.Deallocate(ctx, "dismissed_scale"); err != nil {
				t.Errorf("deallocate after counting %s: %v", name, err)
			}
			if _, err := connection.Exec(ctx, "reset plan_cache_mode"); err != nil {
				t.Errorf("reset plan_cache_mode after counting %s: %v", name, err)
			}
		}()
		explain = "explain (analyze, buffers, format json) execute dismissed_scale" +
			dismissedScaleLiterals(t, connection, name, described.ParamOIDs, args)
		bound = nil
	}
	count := func() (speedWork, json.RawMessage) {
		tx, err := connection.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the count of %s: %v", name, err)
		}
		defer tx.Rollback(ctx)
		var raw []byte
		if err := tx.QueryRow(ctx, explain, bound...).Scan(&raw); err != nil {
			t.Fatalf("explain %s: %v", name, err)
		}
		var plans []struct {
			Plan analyzedNode `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("read the plan of %s: %d plans, %v", name, len(plans), err)
		}
		top := plans[0].Plan
		work := speedWork{name: name, answered: top.Rows * max(top.Loops, 1), buffers: top.SharedHitBlocks + top.SharedReadBlocks}
		for _, node := range top.everyNode() {
			work.nodes++
			if node.NodeType == "Recursive Union" {
				work.walks++
			}
			work.rows += node.Loops * (node.Rows + node.RemovedByFilter + node.RemovedByJoin + node.RemovedByRecheck)
		}
		return work, explaintest.OnePlan(t, raw)
	}
	count()
	least, plan := count()
	counts := []string{fmt.Sprintf("%.0f rows and %.0f buffer accesses", least.rows, least.buffers)}
	differ := false
	for range dismissedScaleCounts - 1 {
		next, _ := count()
		if next.nodes != least.nodes || next.walks != least.walks || next.answered != least.answered {
			t.Fatalf("%s ran %d plan nodes answering %.0f rows, then %d answering %.0f: its plan changed between counts, so nothing was measured",
				name, least.nodes, least.answered, next.nodes, next.answered)
		}
		counts = append(counts, fmt.Sprintf("%.0f rows and %.0f buffer accesses", next.rows, next.buffers))
		differ = differ || next.rows != least.rows || next.buffers != least.buffers
		least.rows, least.buffers = min(least.rows, next.rows), min(least.buffers, next.buffers)
	}
	if differ {
		t.Logf("%s counted %s; the least of each is held", name, strings.Join(counts, ", then "))
	}
	if least.nodes == 0 {
		t.Fatalf("%s counted no plan node: the plan was not read, so nothing was measured", name)
	}
	return least, plan
}

// dismissedScaleCounts is how many times each statement is counted after its warm-up run.
const dismissedScaleCounts = 3

// dismissedScaleLiterals writes a statement's arguments as the literals an EXECUTE names: each
// value encoded as text by the connection's own types for the parameter type Postgres described,
// quoted, and cast to that type, so any value a route binds is written as it was sent.
func dismissedScaleLiterals(t *testing.T, connection *pgx.Conn, name string, oids []uint32, args []any) string {
	t.Helper()
	if len(oids) != len(args) {
		t.Fatalf("%s takes %d parameters and was sent %d arguments", name, len(oids), len(args))
	}
	if len(args) == 0 {
		return ""
	}
	types := connection.TypeMap()
	literals := make([]string, 0, len(args))
	for index, argument := range args {
		// Encode answers nil for a NULL and appends to the buffer it is given for anything else,
		// so a non-nil empty buffer keeps an empty string apart from a NULL.
		encoded, err := types.Encode(oids[index], pgx.TextFormatCode, argument, make([]byte, 0, 64))
		if err != nil {
			t.Fatalf("write argument %d of %s (%T) as text: %v", index+1, name, argument, err)
		}
		typeName := "unknown"
		if known, ok := types.TypeForOID(oids[index]); ok {
			typeName = known.Name
		} else {
			t.Fatalf("argument %d of %s has a type (oid %d) this connection does not know", index+1, name, oids[index])
		}
		if encoded == nil {
			literals = append(literals, "null::"+typeName)
			continue
		}
		literals = append(literals, "'"+strings.ReplaceAll(string(encoded), "'", "''")+"'::"+typeName)
	}
	return "(" + strings.Join(literals, ", ") + ")"
}
