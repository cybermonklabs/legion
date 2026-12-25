package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReferencesReadLoadsItsFarEndsInOneRoundTrip(t *testing.T) {
	t.Parallel()
	const (
		source  = "dispatch://RLOAD/artifact/source-md"
		inbound = "dispatch://RLOAD-1"
	)
	allKinds := []string{"artifact", "ask", "block", "comment", "comment_block", "issue", "message", "message_block"}
	for _, test := range []struct {
		name, version, direction, address string
		n, total                          int
		far                               []string
		inboundIssue                      bool
	}{
		{"v1 inbound small", "v1", "to", inbound, 1, 8, allKinds, true},
		{"v1 inbound large", "v1", "to", inbound, 50, 400, allKinds, true},
		{"v2 inbound small", "v2", "to", inbound, 1, 8, allKinds, true},
		{"v2 inbound large", "v2", "to", inbound, 50, 400, allKinds, true},
		{"outbound document", "v1", "from", source, 1, 2, []string{"block", "issue", "message"}, false},
		{"outbound document block", "v1", "from", source + "#b-b1", 1, 2, []string{"issue", "message"}, false},
		{"over 64 KiB of comment ids", "v1", "to", inbound, 2000, 2000, []string{"comment"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := storetest.Open(t)
			seedReferenceNodeLoads(t, database, test.n, test.inboundIssue, test.n == 2000)
			rig := newReadWireRig(t, database, 1, testServerOptions{})
			target := "/api/" + test.version + "/references?kind=mentions&" + test.direction + "=" + url.QueryEscape(test.address)
			for _, pass := range []string{"first connection", "after discard", "warm"} {
				if pass == "after discard" {
					resetReferenceReadConnection(t, rig)
				}
				response, trips := rig.request(t, target, false)
				if response.Code != http.StatusOK {
					t.Fatalf("%s %s: status=%d body=%s", pass, target, response.Code, response.Body.String())
				}
				answer := decodeBody[struct {
					Edges []model.GraphEdge `json:"edges"`
					Total int               `json:"total"`
				}](t, response)
				count := len(answer.Edges)
				if test.version == "v2" {
					count = answer.Total
				}
				if count != test.total {
					t.Errorf("%s: response has %d edges, want %d", pass, count, test.total)
				}
				requireReferenceFarBatch(t, pass, trips, test.far, test.inboundIssue, test.n == 2000)
			}
		})
	}
}

func resetReferenceReadConnection(t *testing.T, rig readWireRig) {
	t.Helper()
	conn := rig.acquire(t)
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), "discard all"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Conn().DeallocateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// requireReferenceFarBatch keeps prepare-only and close-only exchanges in the count. Edge reads
// prepare on first use, but between the edge read and the next stage no second exchange may run.
func requireReferenceFarBatch(t *testing.T, pass string, trips []storetest.RoundTrip, want []string, inbound, large bool) {
	t.Helper()
	var stages []string
	edge, far, after := -1, -1, len(trips)
	for i, trip := range trips {
		if trip.Kind == storetest.RoundTripStartup {
			continue
		}
		var runs []string
		for _, statement := range trip.Statements {
			switch {
			case statement.SQL == access.VisibleProjectsSQL:
				// The sight gate's read of the caller's viewer, before the handler (holdToSight).
				runs = append(runs, "viewer")
			case strings.Contains(statement.SQL, "as e (kind, other_kind, other_id,"):
				edge = i
				runs = append(runs, "edges")
			case i > edge && edge >= 0 && referenceNodeLoadKind(statement.SQL) != "":
				if far == -1 {
					far = i
				}
				runs = append(runs, referenceNodeLoadKind(statement.SQL))
				if large && (statement.Rows != 2000 || !strings.Contains(statement.SQL, "c.id::text = any($1)")) {
					t.Errorf("the large comment loader read %d rows: %s", statement.Rows, statement.SQL)
				} else if large {
					ids, ok := statement.Text(0)
					if !ok || len(ids) <= 64<<10 {
						t.Errorf("the large comment loader bound only %d bytes of ids", len(ids))
					}
				}
			case strings.Contains(statement.SQL, "r.excerpt_text"):
				runs = append(runs, "excerpts")
				after = i
			case statement.SQL == "rollback":
				// The end of the list read's own transaction (inReferencesListRead), the exchange
				// after its last stage, the stored excerpts on an inbound read.
				runs = append(runs, "rollback")
				after = min(after, i)
			case referenceNodeLoadKind(statement.SQL) != "":
				runs = append(runs, "root "+referenceNodeLoadKind(statement.SQL))
			case statementBoundName(statement.SQL) != "":
				runs = append(runs, statementBoundName(statement.SQL))
			default:
				runs = append(runs, strings.TrimSpace(statement.SQL))
			}
		}
		if len(runs) != 0 {
			stages = append(stages, strings.Join(runs, ","))
		}
	}
	t.Logf("%s: %d exchanges including prepare-only, close-only and startup; executing stages %v", pass, len(trips), stages)
	if edge < 0 || far < 0 || far >= after {
		t.Fatalf("missing edge or far-end stage: edge=%d far=%d next=%d", edge, far, after)
	}
	kinds := make([]string, 0, len(trips[far].Statements))
	for _, statement := range trips[far].Statements {
		kinds = append(kinds, referenceNodeLoadKind(statement.SQL))
	}
	if far != edge+1 || !slices.Equal(kinds, want) {
		t.Errorf("edge exchange %d, far-end exchange %d = %v, want the next exchange of %v", edge, far, kinds, want)
	}
	for i := far + 1; i < after; i++ {
		// The unchanged stored-excerpts stage may prepare after the far-end batch.
		trip := trips[i]
		if len(trip.Statements) != 0 || len(trip.Prepared) == 0 || trip.Closes != 0 ||
			!slices.ContainsFunc(trip.Prepared, func(sql string) bool { return strings.Contains(sql, "r.excerpt_text") }) {
			t.Errorf("unexpected exchange %d after far-end batch: kind=%s statements=%d prepares=%d closes=%d", i, trip.Kind, len(trip.Statements), len(trip.Prepared), trip.Closes)
		}
	}
	// The sight gate reads the caller's viewer before the handler. The list read runs in a
	// transaction of its own whose first statement sets jit off (inReferencesListRead), so its
	// begin, that setting and its rollback are exchanges of their own.
	edgeStage := "store.SaveStatementTimeout,store.StatementTimeoutConfig,edges,store.RestoreStatementTimeout"
	wantStages := []string{"viewer", "root issue", "begin", "set local jit = off", edgeStage, strings.Join(want, ","), "excerpts", "rollback"}
	if inbound && !slices.Equal(stages, wantStages) {
		t.Errorf("inbound executing stages = %v, want %v", stages, wantStages)
	}
	if inbound && pass == "warm" && len(trips) != len(wantStages) {
		t.Errorf("warm inbound read took %d exchanges, want exactly %d", len(trips), len(wantStages))
	}
}

func referenceNodeLoadKind(sql string) string {
	sql = strings.TrimSpace(strings.TrimPrefix(sql, refs.ClosureTag))
	for _, kind := range []struct{ prefix, name string }{
		{"select a.id::text, a.ref_key", "artifact"},
		{"select k.id::text", "ask"},
		{"select d.node_id, d.block_id, d.excerpt", "block"},
		{"select c.id::text", "comment"},
		{"select i.key, i.project_key, i.title", "issue"},
		{"select m.id::text", "message"},
	} {
		if strings.HasPrefix(sql, kind.prefix) {
			return kind.name
		}
	}
	if strings.HasPrefix(sql, "select b.node_id, b.block_id, b.excerpt") {
		for _, kind := range []string{"comment", "message"} {
			if strings.Contains(sql, "from "+kind+"_blocks b") {
				return kind + "_block"
			}
		}
	}
	return ""
}

func seedReferenceNodeLoads(t *testing.T, database *store.Store, n int, inbound, large bool) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('RLOAD', 'Reference loads', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('RLOAD-1', 'RLOAD', 1, 'Target', '{"kind":"user","id":"alice"}', 'U'),
		       ('RLOAD-2', 'RLOAD', 2, 'Owner', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
		t.Fatal(err)
	}
	const comments = `insert into comments (issue_key, author, body)
		select 'RLOAD-2', '{"kind":"user","id":"alice"}', 'A comment' from generate_series(1, $1::int) returning id`
	if large {
		if _, err := database.Pool.Exec(ctx, `with seeded as (`+comments+`)
			insert into refs (from_kind, from_id, to_kind, to_id)
			select 'comment', id::text, 'issue', 'RLOAD-1' from seeded`, n); err != nil {
			t.Fatal(err)
		}
		return
	}
	const posts = `
		with cs as (` + comments + `), ms as (
			insert into messages (issue_key, author, body)
			select 'RLOAD-2', '{"kind":"user","id":"alice"}', 'A message' from generate_series(1, $1::int) returning id
		), ks as (
			insert into asks (issue_key, author, question)
			select 'RLOAD-2', '{"kind":"user","id":"alice"}', 'A question?' from generate_series(1, $1::int) returning id
		), cb as (
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select id, 'b1', 'comment/' || id || '#b1', 0, 'paragraph', 'sum', 'A comment block', 1, now() from cs returning node_id
		), mb as (
			insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			select id, 'b1', 'message/' || id || '#b1', 0, 'paragraph', 'sum', 'A message block', now(), now() from ms returning node_id
		), doc as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'RLOAD', case when i = 1 then 'source-md' else 'source-' || i end, 'Source', 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, $1::int) i returning id, ref_key
		), b as (
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b1', ref_key || '#b1', 'paragraph', 'sum', 'A document block', 1, now() from doc returning artifact_id, node_id, block_id
		), src as (
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'RLOAD-' || (i+2), 'RLOAD', i+2, 'Source issue', '{"kind":"user","id":"alice"}', 'W'
			from generate_series(1, $1::int) i returning key
		)
	`
	if inbound {
		if _, err := database.Pool.Exec(ctx, posts+`
			insert into refs (from_kind, from_id, to_kind, to_id)
			select kind, id, 'issue', 'RLOAD-1' from (
				select 'artifact' as kind, id::text from doc union all select 'block', node_id from b
				union all select 'comment', id::text from cs union all select 'message', id::text from ms
				union all select 'ask', id::text from ks union all select 'issue', key from src
				union all select 'comment_block', node_id from cb union all select 'message_block', node_id from mb
			) source`, n); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := database.Pool.Exec(ctx, posts+`, texts as (
		insert into document_block_texts (artifact_id, block_id, version, text)
		select artifact_id, block_id, 1, 'A document block' from b
	)
	insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
	select artifact_id, block_id, node_id, targets.kind, targets.id, 'mentions', 1
	from b cross join (select 'issue' as kind, 'RLOAD-1' as id union all select 'message', id::text from ms) targets`, n); err != nil {
		t.Fatal(err)
	}
}

func TestTheClosureKeepsItsBoundForEachNodeLoad(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedReferenceNodeLoads(t, database, 1, true, true)
	if _, err := database.Pool.Exec(ctx, `
		with seeded as (insert into messages (issue_key, author, body)
		values ('RLOAD-2', '{"kind":"user","id":"alice"}', 'A message') returning id)
		insert into refs (from_kind, from_id, to_kind, to_id) select 'message', id::text, 'issue', 'RLOAD-1' from seeded;
		create function closure_load_body(body text) returns text language plpgsql volatile as $$
		begin
			if current_setting('statement_timeout') = '500ms' then perform pg_sleep(1); end if;
			return body;
		end $$;
		alter table comments rename to seeded_comments;
		create view comments as select id, issue_key, artifact_id, closure_load_body(body) as body,
			author, created_at, edited_at, deleted_at, deleted_by, reply_to, replies_to_block, ask_id, anchor, written_version
			from seeded_comments;
		alter table messages rename to seeded_messages;
		create view messages as select id, issue_key, closure_load_body(body) as body, author, created_at, edited_at,
			deleted_at, deleted_by, in_reply_to, replies_to_block from seeded_messages`); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Now())
	trace := &closureLoadClock{fake: fake}
	rig := newReadWireRig(t, database, 1, testServerOptions{clock: fake, tracer: trace, referencesBound: referencesClosureBound})
	response, trips := rig.request(t, "/api/v1/issues/RLOAD-1/references", false)
	if response.Code != http.StatusServiceUnavailable || decodeBody[apiErrorBody](t, response).Code != "REFERENCES_TIMEOUT" {
		t.Errorf("closure answered %d %s, want 503 REFERENCES_TIMEOUT", response.Code, response.Body.String())
	}
	var loads, budgets []string
	var previous storetest.SentStatement
	for _, trip := range trips {
		for _, statement := range trip.Statements {
			kind := referenceNodeLoadKind(statement.SQL)
			if strings.HasPrefix(statement.SQL, refs.ClosureTag) && kind != "" {
				if len(trip.Statements) != 1 || !strings.Contains(previous.SQL, "set_config('statement_timeout'") {
					t.Errorf("%s loader did not execute alone, immediately after its budget", kind)
				}
				budget, _ := previous.Text(0)
				loads = append(loads, kind)
				budgets = append(budgets, budget)
				if budget == "500ms" && statement.Code != "57014" {
					t.Errorf("%s under the remaining budget answered SQLSTATE %q, want 57014", kind, statement.Code)
				}
			}
			previous = statement
		}
	}
	slices.Sort(loads)
	if !slices.Equal(loads, []string{"comment", "message"}) || !slices.Equal(budgets, []string{"2000ms", "500ms"}) {
		t.Errorf("closure loaded %v with budgets %v, want two loaders with 2000ms then 500ms", loads, budgets)
	}
}

// The first load uses 1.5 s of the closure's clock. Either load would fit on its own: the
// other load needs 1 s, but PostgreSQL now gives it only the 500 ms left after the first load.
type closureLoadClock struct{ fake *clocktest.Fake }
type closureLoadClockKey struct{}

func (*closureLoadClock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, refs.ClosureTag) && referenceNodeLoadKind(data.SQL) != "" {
		return context.WithValue(ctx, closureLoadClockKey{}, true)
	}
	return ctx
}

func (c *closureLoadClock) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err == nil && ctx.Value(closureLoadClockKey{}) != nil {
		c.fake.Advance(1500 * time.Millisecond)
	}
}
