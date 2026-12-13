package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type identicalTraceMark struct{}
type identicalTraceKey struct{}
type identicalTraceStart struct {
	at        time.Time
	statement explaintest.Statement
}
type identicalMeasuredStatement struct {
	explaintest.Statement
	elapsed time.Duration
}
type identicalTracer struct {
	mu   sync.Mutex
	sent []identicalMeasuredStatement
}

func (r *identicalTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(identicalTraceMark{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, identicalTraceKey{}, identicalTraceStart{time.Now(), explaintest.Statement{SQL: data.SQL, Args: slices.Clone(data.Args)}})
}
func (r *identicalTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if span, ok := ctx.Value(identicalTraceKey{}).(identicalTraceStart); ok {
		r.mu.Lock()
		r.sent = append(r.sent, identicalMeasuredStatement{span.statement, time.Since(span.at)})
		r.mu.Unlock()
	}
}
func (r *identicalTracer) take() []identicalMeasuredStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := r.sent
	r.sent = nil
	return result
}

type identicalBatchStart struct{ last time.Time }

func (r *identicalTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	if ctx.Value(identicalTraceMark{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, identicalBatchStart{}, &identicalBatchStart{last: time.Now()})
}
func (r *identicalTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if batch, ok := ctx.Value(identicalBatchStart{}).(*identicalBatchStart); ok {
		now := time.Now()
		r.mu.Lock()
		r.sent = append(r.sent, identicalMeasuredStatement{explaintest.Statement{SQL: data.SQL, Args: slices.Clone(data.Args)}, now.Sub(batch.last)})
		r.mu.Unlock()
		batch.last = now
	}
}
func (r *identicalTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type identicalScan struct{ NodeType, Filter, IndexCond string }

func explainScanOf(raw []byte, relation string) (identicalScan, bool) {
	var document any
	if json.Unmarshal(raw, &document) != nil {
		return identicalScan{}, false
	}
	var visit func(any) (identicalScan, bool)
	visit = func(value any) (identicalScan, bool) {
		switch value := value.(type) {
		case []any:
			for _, child := range value {
				if scan, ok := visit(child); ok {
					return scan, true
				}
			}
		case map[string]any:
			if value["Relation Name"] == relation {
				scan := identicalScan{}
				scan.NodeType, _ = value["Node Type"].(string)
				scan.Filter, _ = value["Filter"].(string)
				scan.IndexCond, _ = value["Index Cond"].(string)
				return scan, true
			}
			if child, ok := value["Plan"]; ok {
				if scan, found := visit(child); found {
					return scan, true
				}
			}
			if children, ok := value["Plans"]; ok {
				return visit(children)
			}
		}
		return identicalScan{}, false
	}
	return visit(document)
}

func identicalForcedScanProblem(raw []byte, head bool) string {
	scan, ok := explainScanOf(raw, "document_block_versions")
	if !ok {
		return "no document_block_versions scan"
	}
	if scan.NodeType != "Seq Scan" || scan.IndexCond != "" {
		return "the key was used before the policy: " + scan.NodeType + " " + scan.IndexCond
	}
	operands := identicalConjunction(scan.Filter)
	if len(operands) < 2 {
		return "the policy and key are not a conjunction: " + scan.Filter
	}
	policy := "dispatch_artifact_visible"
	if head {
		policy = "rule_project"
	}
	if !strings.Contains(operands[0], policy) {
		return "the first operand is not the policy: " + scan.Filter
	}
	key := identicalUnwrap(operands[len(operands)-1])
	if !strings.HasPrefix(key, "v.artifact_id = ") || strings.Contains(key, " AND ") || strings.Contains(key, " OR ") {
		return "the last operand is not the document key: " + scan.Filter
	}
	return ""
}

func identicalUnwrap(expression string) string {
	expression = strings.TrimSpace(expression)
	for strings.HasPrefix(expression, "(") && strings.HasSuffix(expression, ")") {
		depth, quoted, whole := 0, false, true
		for index := 0; index < len(expression); index++ {
			char := expression[index]
			if char == '\'' {
				if quoted && index+1 < len(expression) && expression[index+1] == '\'' {
					index++
					continue
				}
				quoted = !quoted
				continue
			}
			if quoted {
				continue
			}
			if char == '(' {
				depth++
			}
			if char == ')' {
				depth--
				if depth == 0 && index != len(expression)-1 {
					whole = false
					break
				}
			}
		}
		if !whole {
			break
		}
		expression = strings.TrimSpace(expression[1 : len(expression)-1])
	}
	return expression
}

func identicalConjunction(expression string) []string {
	expression = identicalUnwrap(expression)
	var operands []string
	depth, start, quoted := 0, 0, false
	for index := 0; index < len(expression); index++ {
		char := expression[index]
		if char == '\'' {
			if quoted && index+1 < len(expression) && expression[index+1] == '\'' {
				index++
				continue
			}
			quoted = !quoted
			continue
		}
		if quoted {
			continue
		}
		if char == '(' {
			depth++
		}
		if char == ')' {
			depth--
		}
		if depth == 0 && strings.HasPrefix(expression[index:], " AND ") {
			operands = append(operands, strings.TrimSpace(expression[start:index]))
			index += 4
			start = index + 1
		}
	}
	return append(operands, strings.TrimSpace(expression[start:]))
}

func TestExplainScanOfReadsTheCapturedPlans(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name   string
		accept bool
	}{
		{"read_block_stand_forced_scan.base.json", true},
		{"read_block_stand_forced_scan_custom.base.json", true},
		{"read_block_stand_key_lookup.base.json", false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "identical_creates", fixture.name))
			if err != nil {
				t.Fatal(err)
			}
			if !json.Valid(raw) {
				t.Fatal("captured file is not one JSON value")
			}
			problem := identicalForcedScanProblem(raw, false)
			if (problem == "") != fixture.accept {
				t.Fatalf("accepted=%v: %s", problem == "", problem)
			}
			if fixture.accept {
				var plan any
				if err := json.Unmarshal(raw, &plan); err != nil {
					t.Fatal(err)
				}
				var reverse func(any)
				reverse = func(value any) {
					switch value := value.(type) {
					case []any:
						for _, v := range value {
							reverse(v)
						}
					case map[string]any:
						if value["Relation Name"] == "document_block_versions" {
							value["Filter"] = "((v.artifact_id = $1) AND dispatch_artifact_visible(v.artifact_id))"
						}
						for _, v := range value {
							reverse(v)
						}
					}
				}
				reverse(plan)
				wrong, err := json.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if identicalForcedScanProblem(wrong, false) == "" {
					t.Fatal("accepted the key-first negative control")
				}
			}
		})
	}
}

func TestIdenticalCreatesCallNoPolicyForEachRow(t *testing.T) {
	// The output compares wall times, so no other API test competes in this process.
	times := map[bool][]time.Duration{}
	statements := map[bool][]identicalMeasuredStatement{}
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprint(private), func(t *testing.T) {
			database := storetest.Open(t)
			tracer := &identicalTracer{}
			options := testServerOptions{store: database, system: database, tracer: tracer, duplicateBound: nearCopyVerdictBound(t)}
			handler, traced, deps, served := newRegisteredTestServer(t, options)
			copiedProjectExec(t, database.Pool, `insert into people (email, member_kind) values ('alice', 'full'), ('`+rlsMember+`', 'full'), ('`+rlsListed+`', 'restricted')
				on conflict (email) do update set member_kind = excluded.member_kind;
				insert into session_projects_filled default values`)
			createDuplicateTestProject(t, handler, "OPEN")
			createDuplicateTestProject(t, handler, "HIDE")
			if private {
				makeRLSPrivate(t, database, deps.Events, "HIDE")
			}
			var reading bool
			if err := database.Pool.QueryRow(t.Context(), `select dispatch_rule_project_reading()`).Scan(&reading); err != nil || !reading {
				t.Fatalf("copies are not read before creates: %v %v", reading, err)
			}
			const sweepSpec = "# Spec\n\nA passage the sweep reads.\n"
			var issue model.Issue
			documents := make([]string, 0, 182)
			for n := range 182 {
				// Exact preseedIssues payload from rls_session_actor_writes_test.go:428-446.
				request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": "OPEN", "title": fmt.Sprintf("The sweep's issue %d", n+1), "spec": sweepSpec, "force": true}, "alice")
				request = request.WithContext(context.WithValue(request.Context(), identicalTraceMark{}, true))
				tracer.take()
				started := time.Now()
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				times[private] = append(times[private], time.Since(started))
				issue = requireCreatedIssue(t, response)
				documents = append(documents, issue.PrimaryArtifactID)
				if n == 181 {
					statements[private] = tracer.take()
				}
			}
			awaitSettledDocuments(t, database)
			awaitBackgroundWrites(t, served)
			drainSearchItems(t, t.Context(), database)
			if len(documents) != 182 {
				t.Fatalf("created %d documents, want 182", len(documents))
			}
			counter := newRuleProjectCounter(t, database)
			viewer := model.Viewer{Person: "alice", Open: true, AnyPrivate: private, Sees: []string{"OPEN"}}
			request := storetest.Request(t, traced)
			ctx := store.WithViewer(t.Context(), viewer)
			tx, err := request.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			recorded := &explaintest.RecordedTx{Tx: tx}
			index, err := refs.ReadBlockIndex(ctx, recorded, issue.PrimaryArtifactID)
			if err != nil {
				t.Fatal(err)
			}
			stand := recorded.Holding(t, "left join document_block_versions")
			var keyword, blockUpsert explaintest.Statement
			for _, sent := range statements[private] {
				if sent.SQL == relatedKeywordExcludingQuery {
					keyword = sent.Statement
				}
				if strings.Contains(sent.SQL, "insert into document_blocks") {
					blockUpsert = sent.Statement
				}
			}
			if blockUpsert.SQL == "" {
				record, err := refs.ReadIndexedVersion(ctx, tx, issue.PrimaryArtifactID, 1)
				if err != nil {
					t.Fatal(err)
				}
				changedSpec := "# Spec\n\nA revised passage the sweep reads.\n"
				indexing, err := refs.PlanBlocks(ctx, tx, index, refs.BlockIndexMarkingRule, time.Now().UTC(), refs.VersionBlocks{
					ArtifactID: issue.PrimaryArtifactID, Record: record, Number: 2, At: time.Now().UTC(),
					Markdown: changedSpec, Blocks: []model.ArtifactBlock{{ID: "b1", Type: "paragraph", From: 0, To: len(changedSpec)}},
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, sent := range explaintest.BatchedBy(t, func(b pgx.Tx) error {
					return store.RunWrite(ctx, b, func(wb *store.WriteBatch) error { indexing.Queue(wb); return nil })
				}) {
					if strings.Contains(sent.SQL, "insert into document_blocks") {
						blockUpsert = sent
						break
					}
				}
			}
			if keyword.SQL == "" {
				t.Fatal("the actual create sent no relatedKeywordExcludingQuery")
			}
			if blockUpsert.SQL == "" {
				t.Fatal("the actual block-indexing path produced no document_blocks upsert")
			}
			for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
				identicalCountStatement(t, ctx, tx, counter, "relatedKeywordExcludingQuery", mode, keyword, false)
				identicalCountStatement(t, ctx, tx, counter, "document_blocks_upsert", mode, blockUpsert, false)
				identicalCountStatement(t, ctx, tx, counter, "readBlockStand", mode, stand, false)
				// Disabling indexes does not order scan qualifications; make the UUID key
				// expensive only in this rolled-back planner setup so the policy runs first.
				copiedProjectExec(t, tx, `savepoint identical_forced_scan`)
				copiedProjectExec(t, tx, `reset role`)
				copiedProjectExec(t, tx, `alter function pg_catalog.uuid_eq(uuid,uuid) cost 1000000`)
				copiedProjectExec(t, tx, `set local role dispatch_app`)
				for _, setting := range []string{"set local enable_indexscan=off", "set local enable_bitmapscan=off", "set local enable_indexonlyscan=off"} {
					copiedProjectExec(t, tx, setting)
				}
				var shape []byte
				if mode == "force_generic_plan" {
					// pgx's parameter sanitization must not consume GENERIC_PLAN's placeholders.
					results, err := tx.Conn().PgConn().Exec(ctx, "explain (generic_plan,format json,verbose,costs off) "+stand.SQL).ReadAll()
					if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
						t.Fatalf("explain the generic forced scan: %d results, %v", len(results), err)
					}
					shape = results[0].Rows[0][0]
				} else {
					if err := tx.QueryRow(ctx, "explain (format json,verbose,costs off) "+stand.SQL, stand.Args...).Scan(&shape); err != nil {
						t.Fatal(err)
					}
				}
				if problem := identicalForcedScanProblem(shape, true); problem != "" {
					t.Fatal(problem)
				}
				identicalCountStatement(t, ctx, tx, counter, "readBlockStand", mode+"_forced_scan", stand, false)
				copiedProjectExec(t, tx, `rollback to savepoint identical_forced_scan`)
				copiedProjectExec(t, tx, `release savepoint identical_forced_scan`)
			}
			var update []byte
			if err := database.Pool.QueryRow(t.Context(), `select update from doc_updates where artifact_id=$1::uuid order by version desc limit 1`, issue.PrimaryArtifactID).Scan(&update); err != nil {
				t.Fatal(err)
			}
			appendCtx := context.WithValue(ctx, identicalTraceMark{}, true)
			tracer.take()
			copiedProjectExec(t, tx, `savepoint append_capture`)
			_, stored, err := docs.NewPgVersioned(request).AppendRoomUpdatesTx(appendCtx, tx, issue.PrimaryArtifactID, nil, []docs.BrowserUpdate{{Update: update, ContentChanged: true, Observed: time.Now()}})
			if err != nil {
				t.Fatal(err)
			}
			if stored != 1 {
				t.Fatalf("actual append stored %d updates, want 1", stored)
			}
			appended := tracer.take()
			copiedProjectExec(t, tx, `rollback to savepoint append_capture`)
			found := map[string]bool{}
			for _, sent := range appended {
				for _, table := range []string{"doc_updates", "doc_settlements_pending"} {
					if strings.Contains(sent.SQL, "insert into "+table) {
						identicalCountStatement(t, ctx, tx, counter, table+"_batch", "force_custom_plan", sent.Statement, false)
						found[table] = true
					}
				}
			}
			if !found["doc_updates"] || !found["doc_settlements_pending"] {
				t.Fatalf("actual append did not send both required writes: %v", found)
			}
			if private {
				for _, control := range []struct {
					table, name string
					statement   explaintest.Statement
				}{{"document_block_versions", "readBlockStand", stand}, {"artifacts", "relatedKeywordExcludingQuery", keyword}} {
					copiedProjectExec(t, tx, `savepoint old_policy`)
					copiedProjectExec(t, tx, `set local role none`)
					copiedProjectExec(t, tx, "drop policy viewer_project on "+control.table)
					copiedProjectExec(t, tx, "drop policy viewer_project_gate on "+control.table)
					copiedProjectExec(t, tx, `set local role dispatch_app`)
					if control.table == "document_block_versions" {
						copiedProjectExec(t, tx, `set local enable_indexscan=off;set local enable_bitmapscan=off;set local enable_indexonlyscan=off`)
					}
					identicalCountStatement(t, ctx, tx, counter, control.name+"_base_control", "force_custom_plan", control.statement, true)
					copiedProjectExec(t, tx, `rollback to savepoint old_policy`)
				}
			}
		})
	}
	for _, n := range []int{1, 50, 100, 150, 182} {
		fmt.Printf("c-identical-creates: create=%d public_ms=%.3f private_ms=%.3f\n", n, float64(times[false][n-1])/float64(time.Millisecond), float64(times[true][n-1])/float64(time.Millisecond))
	}
	public := map[string]time.Duration{}
	private := map[string]time.Duration{}
	for _, s := range statements[false] {
		public[s.SQL] += s.elapsed
	}
	for _, s := range statements[true] {
		private[s.SQL] += s.elapsed
	}
	ordered := slices.SortedFunc(maps.Keys(private), func(a, b string) int {
		if private[a]-public[a] > private[b]-public[b] {
			return -1
		}
		return 1
	})
	for _, sql := range ordered[:min(5, len(ordered))] {
		name := strings.Join(strings.Fields(sql), " ")
		if len(name) > 80 {
			name = name[:80]
		}
		fmt.Printf("c-identical-creates: slowest=%s public_ms=%.3f private_ms=%.3f\n", name, float64(public[sql])/float64(time.Millisecond), float64(private[sql])/float64(time.Millisecond))
	}
}

func identicalCountStatement(t *testing.T, ctx context.Context, tx pgx.Tx, counter *ruleProjectCounter, name, mode string, statement explaintest.Statement, control bool) {
	t.Helper()
	copiedProjectExec(t, tx, `savepoint counted_statement`)
	if !control {
		var wasPrivate string
		if err := tx.QueryRow(ctx, `select current_setting('dispatch.viewer_private')`).Scan(&wasPrivate); err != nil {
			t.Fatal(err)
		}
		copiedProjectExec(t, tx, `savepoint compared_answer`)
		got := ruleProjectReadRows(t, tx, statement.SQL, statement.Args...)
		copiedProjectExec(t, tx, `rollback to savepoint compared_answer`)
		copiedProjectExec(t, tx, `select set_config('dispatch.viewer_private','false',true)`)
		want := ruleProjectReadRows(t, tx, statement.SQL, statement.Args...)
		copiedProjectExec(t, tx, `rollback to savepoint compared_answer`)
		copiedProjectExec(t, tx, `select set_config('dispatch.viewer_private',$1,true)`, wasPrivate)
		ruleProjectSameRows(t, want, got)
	}
	counter.reset(t)
	started := time.Now()
	planMode := mode
	if strings.Contains(mode, "forced_scan") {
		planMode = strings.TrimSuffix(mode, "_forced_scan")
	}
	plan := explaintest.ExplainBuffered(t, ctx, tx, statement, planMode, "json")
	elapsed := time.Since(started)
	counts := counter.counts(t)
	var calls int64
	for name, count := range counts {
		if name != "dispatch_viewer_projects" {
			calls += count
		}
	}
	if control {
		if calls == 0 {
			t.Fatal("restoring the base policy added no counted work")
		}
	} else {
		ruleProjectNoRowCalls(t, counts)
	}
	var root struct {
		Buffers int64 `json:"Shared Hit Blocks"`
		Reads   int64 `json:"Shared Read Blocks"`
	}
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("c-identical-creates: statement=%s plan=%s calls=%d ms=%.3f buffers=%d\n", name, mode, calls, float64(elapsed)/float64(time.Millisecond), root.Buffers+root.Reads)
	copiedProjectExec(t, tx, `rollback to savepoint counted_statement`)
}
