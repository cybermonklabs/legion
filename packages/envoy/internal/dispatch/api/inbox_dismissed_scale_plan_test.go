package api

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/explaintest"
)

type dismissedScaleExplained struct {
	operation string
	half      string
	sql       string
	index     string
	relation  string
	noSortOn  string
	onceOver  string
}

type dismissedScaleCount struct {
	rows    float64
	buffers float64
}

func (c *dismissedScaleCount) add(work speedWork) {
	c.rows += work.rows
	c.buffers += work.buffers
}

func (c dismissedScaleCount) String() string {
	return fmt.Sprintf("%.0f rows and %.0f buffer accesses", c.rows, c.buffers)
}

type dismissedScaleWork struct {
	custom     dismissedScaleCount
	generic    dismissedScaleCount
	statements int
	effects    int64
}

type dismissedScaleSent struct {
	sql  string
	args []any
	rows int64
	err  error
}

type dismissedScaleTrace struct {
	mu   sync.Mutex
	sent []*dismissedScaleSent
}

type dismissedScaleTraced struct{}

type dismissedScaleSentKey struct{}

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

const (
	dismissedScaleRead   = "read"
	dismissedScaleEffect = "effect"
)

var (
	dismissedScaleComment  = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)
	dismissedScaleChanging = regexp.MustCompile(`(?is)\b(insert\s+into|update\s+\S+\s+set|delete\s+from|merge\s+into)\b`)
	dismissedScaleLocking  = regexp.MustCompile(`(?is)\bfor\s+(no\s+key\s+update|update|key\s+share|share)\b|\bpg_(try_)?advisory_x?act_lock|\bpg_(try_)?advisory_lock|\bpg_notify\b|\bnextval\s*\(|\bowner_lock\s*\(`)
)

func dismissedScaleKind(sql string) (string, bool) {
	text := strings.TrimSpace(dismissedScaleComment.ReplaceAllString(sql, " "))
	first := strings.ToLower(strings.Fields(text + " ")[0])
	switch first {
	case "begin", "commit", "rollback", "set", "savepoint", "release":
		return dismissedScaleEffect, true
	case "insert", "update", "delete", "merge", "copy", "notify":
		return dismissedScaleEffect, true
	case "select", "with", "values":
		if dismissedScaleChanging.MatchString(text) || dismissedScaleLocking.MatchString(text) {
			return dismissedScaleEffect, true
		}
		return dismissedScaleRead, true
	}
	return "", false
}

func explainDismissedScale(
	t *testing.T, shape *dismissedScaleShape, operation string, sent []dismissedScaleSent, hold bool,
) dismissedScaleWork {
	t.Helper()
	ctx := context.Background()
	connection, err := shape.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	named := map[string]dismissedScaleExplained{}
	for _, explained := range dismissedScaleStatements() {
		if explained.operation == operation {
			named[explained.sql] = explained
		}
	}
	found := map[string]bool{}
	work := dismissedScaleWork{statements: len(sent)}
	for index, statement := range sent {
		name := fmt.Sprintf("%s / statement %d @ %s", operation, index+1, shape.name)
		explained, isNamed := named[statement.sql]
		if isNamed {
			found[statement.sql] = true
			name = operation + " / " + explained.half + " @ " + shape.name
		}
		if statement.err != nil {
			t.Fatalf("%s failed in the route: %v\n%s", name, statement.err, statement.sql)
		}
		kind, known := dismissedScaleKind(statement.sql)
		if !known {
			t.Fatalf("%s is a statement this row can neither count as a read nor as a change, so its cost would go uncounted:\n%s", name, statement.sql)
		}
		if kind == dismissedScaleEffect {
			work.effects += statement.rows
			t.Logf("%s, not a read: %d rows changed or locked: %s", name, statement.rows, dismissedScaleFirstLine(statement.sql))
			continue
		}
		custom, plan := countDismissedScale(t, connection.Conn(), name, statement.sql, statement.args, false)
		generic, genericPlan := countDismissedScale(t, connection.Conn(), name+", generic plan", statement.sql, statement.args, true)
		for _, counted := range []speedWork{custom, generic} {
			if int64(counted.answered) != statement.rows {
				t.Fatalf("%s answered %.0f rows counted and %d rows in the route: the count did not read what the route read, so nothing was measured\n%s",
					counted.name, counted.answered, statement.rows, statement.sql)
			}
		}
		work.custom.add(custom)
		work.generic.add(generic)
		text := explainDismissedScaleText(t, connection.Conn(), name, statement.sql, statement.args)
		t.Logf("%s; under the generic plan %.0f rows and %.0f buffer accesses (%s):\n%s",
			custom, generic.rows, generic.buffers, dismissedScalePlanNodes(t, genericPlan), text)
		if !hold || !isNamed {
			continue
		}
		if explained.relation != "" && explaintest.SeqScansRelation(t, plan, explained.relation) {
			t.Errorf("%s scans %s:\n%s", name, explained.relation, text)
		}
		readsIndex := planReadsIndex(t, plan, explained.index)
		if !readsIndex && explained.sql == inboxReadReplyThreads {
			readsIndex = planReadsIndex(t, plan, "user_threads_unread")
		}
		if !readsIndex {
			t.Errorf("%s does not read the expected index for %s:\n%s", name, explained.index, text)
		}
		if explained.onceOver != "" {
			if loops := planLoopsOver(t, plan, explained.onceOver); loops > 1 {
				t.Errorf("%s reads %s %.0f times over, want once: the Inbox's own reads take the person's marks as one set rather than one read a root, which is what stops them growing with the pile:\n%s",
					name, explained.onceOver, loops, text)
			}
		}
		for _, key := range planSortKeys(t, plan) {
			if explained.noSortOn == "" {
				t.Errorf("%s sorts on %s, which its index already answers in:\n%s", name, key, text)
				continue
			}
			if strings.Contains(key, explained.noSortOn) {
				t.Errorf("%s sorts on %s, which %s already answers in:\n%s", name, key, explained.index, text)
			}
		}
	}
	for _, explained := range dismissedScaleStatements() {
		if explained.operation == operation && !found[explained.sql] {
			t.Errorf("%s / %s @ %s: the request did not send the statement the test names, so its plan is held to nothing", operation, explained.half, shape.name)
		}
	}
	return work
}

func dismissedScalePlanNodes(t *testing.T, planJSON json.RawMessage) string {
	t.Helper()
	var top analyzedNode
	if err := json.Unmarshal(planJSON, &top); err != nil {
		t.Fatalf("decode a plan: %v", err)
	}
	names := []string{}
	for _, node := range top.everyNode() {
		names = append(names, node.name())
	}
	return strings.Join(names, " > ")
}

func dismissedScaleFirstLine(sql string) string {
	for _, line := range strings.Split(sql, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

func planLoopsOver(t *testing.T, planJSON json.RawMessage, relation string) float64 {
	t.Helper()
	var node struct {
		Relation string            `json:"Relation Name"`
		Loops    float64           `json:"Actual Loops"`
		Plans    []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	most := float64(0)
	if node.Relation == relation {
		most = node.Loops
	}
	for _, child := range node.Plans {
		if loops := planLoopsOver(t, child, relation); loops > most {
			most = loops
		}
	}
	return most
}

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

const dismissedScaleCounts = 3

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

func explainDismissedScaleText(t *testing.T, connection *pgx.Conn, name, statement string, args []any) string {
	t.Helper()
	ctx := context.Background()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the explain of %s: %v", name, err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, "explain (analyze, buffers) "+statement, args...)
	if err != nil {
		t.Fatalf("explain %s as text: %v", name, err)
	}
	defer rows.Close()
	lines := []string{}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan a plan line of %s: %v", name, err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain %s as text: %v", name, err)
	}
	return strings.Join(lines, "\n")
}

func dismissedScaleStatements() []dismissedScaleExplained {
	return []dismissedScaleExplained{
		{"state=inbox", "reply", myRepliesInboxPageQuery, "user_threads_inbox", "user_threads", "", ""},
		{"state=inbox", "agent", myAgentInboxRowsQuery,
			"messages_direct_roots", "", "dismissed_at", "user_agent_thread_dismissed"},
		{"unread count", "reply count", myRepliesCountQuery, "user_threads_unread_covering", "user_threads", "", ""},
		{"unread count", "reply page", myRepliesPageQuery, "user_threads_unread_covering", "user_threads", "", ""},
		{"unread count", "agent page and total", myAgentCountedRowsQuery,
			"messages_direct_roots", "", "dismissed_at", "user_agent_thread_dismissed"},
		{"dismissed page 1", "reply page", myRepliesDismissedPageQuery,
			"user_threads_dismissed_covering", "user_threads", "", ""},
		{"dismissed page 1", "agent page", myAgentDismissedRowsQuery,
			"user_agent_thread_dismissed_login_dismissed_at", "user_agent_thread_dismissed", "dismissed_at", ""},
		{"dismissed page 50,000 deep", "reply page", myRepliesDismissedFromQuery,
			"user_threads_dismissed_covering", "user_threads", "", ""},
		{"dismissed page 50,000 deep", "agent page", myAgentDismissedFromQuery,
			"user_agent_thread_dismissed_login_dismissed_at", "user_agent_thread_dismissed", "dismissed_at", ""},
		{"120-thread dismiss", "reply rows", inboxDismissNamedThreads,
			"user_threads_pkey", "user_threads", "replied_at", ""},
		{"mark all read", "reply rows", inboxReadReplyThreads, "user_threads_unread_covering", "user_threads", "replied_at", ""},
		{"mark all read", "agent rows", inboxReadAgentThreads, "messages_direct_roots", "", "dismissed_at", "user_agent_thread_dismissed"},
	}
}

const dismissedScaleControlAgentCount = `
	with recursive` + unreadDirectRepliesCTE + `,
	one_off_replies as (
		select dt.root_id, dt.session_id, dt.id as reply_id, dt.created_at, dt.author
		from direct_thread dt
		where dt.author->>'kind' = 'session'
		  and not exists (
			select 1 from message_deliveries d
			where d.message_id = dt.root_id and d.accepted_as = 'user_turn'
		  )
	),
	dismissed_roots as (
		select d.message_id as root_id, d.dismissed_at
		from user_agent_thread_dismissed d
		where d.login = $1
		order by d.dismissed_at desc, d.message_id desc
	),
	roots as (
		select dr.root_id, newest.session_id, newest.replied_at, dr.dismissed_at
		from dismissed_roots dr
		join lateral (
			select o.session_id, max(o.created_at) as replied_at
			from one_off_replies o
			where o.root_id = dr.root_id
			group by o.session_id
		) newest on true
		where dr.dismissed_at >= newest.replied_at
	)
	select count(*) from roots`

func dismissedScaleNegativeControl(
	t *testing.T, shape *dismissedScaleShape, page, baseline dismissedScaleCount, held dismissedScaleHeld,
) {
	t.Helper()
	ctx := context.Background()
	connection, err := shape.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the negative control: %v", err)
	}
	defer connection.Release()
	control, _ := countDismissedScale(t, connection.Conn(),
		"negative control (the per-root Agent count over the recursive thread query) @ "+shape.name,
		dismissedScaleControlAgentCount, []any{dismissedScaleLogin, dismissedScaleLogin, nil}, false)
	with := page
	with.add(control)
	rows, buffers := with.rows/baseline.rows, with.buffers/baseline.buffers
	t.Logf("%s; the first Dismissed page with it is %s, %.2fx the rows and %.2fx the buffer accesses of the page at %s (%s), held to %s",
		control, with, rows, buffers, held.baselineShape, baseline, held.bound())
	if !dismissedScaleOver(rows, held.rows) && !dismissedScaleOver(buffers, held.buffers) {
		t.Errorf("the control's page is %.2fx the rows and %.2fx the buffer accesses of its baseline, inside its bound (%s): the counts cannot tell the shape it replaced from the one it holds, so the bounds above prove nothing",
			rows, buffers, held.bound())
	}
}
