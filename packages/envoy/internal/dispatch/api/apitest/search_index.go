//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type PlanNode struct {
	NodeType    string     `json:"Node Type"`
	Alias       string     `json:"Alias,omitempty"`
	Relation    string     `json:"Relation Name,omitempty"`
	IndexName   string     `json:"Index Name,omitempty"`
	IndexCond   string     `json:"Index Cond,omitempty"`
	RecheckCond string     `json:"Recheck Cond,omitempty"`
	Filter      string     `json:"Filter,omitempty"`
	JoinFilter  string     `json:"Join Filter,omitempty"`
	JoinType    string     `json:"Join Type,omitempty"`
	SubplanName string     `json:"Subplan Name,omitempty"`
	Plans       []PlanNode `json:"Plans,omitempty"`
}

func StatementLiterals(t *testing.T, connection *pgxpool.Conn, statement string, arguments []any) (types, literals []string) {
	t.Helper()
	ctx := context.Background()
	types = StatementTypes(t, connection, statement)
	if len(types) != len(arguments) {
		t.Fatalf("the statement takes %d parameters and %d arguments were given", len(types), len(arguments))
	}
	if len(types) == 0 {
		return types, nil
	}
	var query strings.Builder
	query.WriteString("select array[")
	for index, typeName := range types {
		if index > 0 {
			query.WriteByte(',')
		}
		fmt.Fprintf(&query, "quote_nullable(($%d::%s)::text)", index+1, typeName)
	}
	query.WriteByte(']')
	if err := connection.QueryRow(ctx, query.String(), arguments...).Scan(&literals); err != nil {
		t.Fatalf("quote the statement's parameters as %v: %v", types, err)
	}
	for index, name := range types {
		literals[index] += "::" + name
	}
	return types, literals
}

func StatementTypes(t *testing.T, connection *pgxpool.Conn, statement string) []string {
	t.Helper()
	ctx := context.Background()
	description, err := connection.Conn().PgConn().Prepare(ctx, "", statement, nil)
	if err != nil {
		t.Fatalf("describe the statement's parameters: %v", err)
	}
	var types []string
	if err := connection.QueryRow(ctx, `
		select array(select format_type(oid, null)
		from unnest($1::oid[]) with ordinality as parameters(oid, n) order by n)`, description.ParamOIDs).Scan(&types); err != nil {
		t.Fatalf("name the statement's parameter types: %v", err)
	}
	return types
}

type PlanIndexCatalog struct {
	Database *store.Store
	Read     map[string][3]string
}

func (c *PlanIndexCatalog) Of(t *testing.T, index string) (table, method string) {
	t.Helper()
	known := c.index(t, index)
	return known[0], known[1]
}

func (c *PlanIndexCatalog) Predicate(t *testing.T, index string) string {
	t.Helper()
	return c.index(t, index)[2]
}

func (c *PlanIndexCatalog) index(t *testing.T, index string) [3]string {
	t.Helper()
	if known, ok := c.Read[index]; ok {
		return known
	}
	var known [3]string
	if err := c.Database.Pool.QueryRow(context.Background(), `
		select i.indrelid::regclass::text, am.amname::text, coalesce(pg_get_expr(i.indpred, i.indrelid), '')
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
		 where i.indexrelid = $1::regclass`, index).Scan(&known[0], &known[1], &known[2]); err != nil {
		t.Fatalf("read the table, access method and predicate of the index %s: %v", index, err)
	}
	c.Read[index] = known
	return known
}

type SearchPlanTree struct {
	Nodes    []explaintest.Node
	Children [][]int
	Plan     json.RawMessage
}

func NewSearchPlanTree(t testing.TB, plan json.RawMessage) SearchPlanTree {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	return SearchPlanTree{Nodes: nodes, Children: explaintest.Children(nodes), Plan: plan}
}

func (tree SearchPlanTree) RelationOf(t *testing.T, at int, catalog *PlanIndexCatalog) string {
	t.Helper()
	node := tree.Nodes[at]
	if ComparesTexts(node) {
		return "embeddings"
	}
	if node.Relation == "" && node.Index != "" {
		table, _ := catalog.Of(t, node.Index)
		return table
	}
	return node.Relation
}

func (tree SearchPlanTree) UnderRelation(t *testing.T, at int, relation string, catalog *PlanIndexCatalog) bool {
	t.Helper()
	return tree.Above(at, func(above int) bool { return tree.RelationOf(t, above, catalog) == relation })
}

func (tree SearchPlanTree) Above(at int, holds func(above int) bool) bool {
	for above := tree.Nodes[at].Parent; above >= 0; above = tree.Nodes[above].Parent {
		if holds(above) {
			return true
		}
	}
	return false
}

func (tree SearchPlanTree) PhysicalScanOf(t *testing.T, at int, relation string, catalog *PlanIndexCatalog) bool {
	t.Helper()
	return tree.RelationOf(t, at, catalog) == relation &&
		(tree.Nodes[at].Type != "Bitmap Index Scan" || !tree.UnderRelation(t, at, relation, catalog))
}

func (tree SearchPlanTree) kindsArms() ([]int, bool) {
	cte := -1
	for _, name := range []string{"CTE kinds", "CTE ranked_legs", "CTE legs"} {
		if cte = slices.IndexFunc(tree.Nodes, func(node explaintest.Node) bool { return node.SubplanName == name }); cte >= 0 {
			break
		}
	}
	if cte < 0 {
		return nil, false
	}
	for queue := []int{cte}; len(queue) > 0; queue = queue[1:] {
		if tree.Nodes[queue[0]].Type == "Append" {
			return tree.Children[queue[0]], true
		}
		queue = append(queue, tree.Children[queue[0]]...)
	}
	return nil, false
}

const (
	SearchTextsNearest = "search_texts_nearest"
	SearchTextsCopied  = "search_texts_copied"
)

// ComparesTexts tells whether node calls a function that compares the texts of a kind with the query, by their
// full vectors or by their copies.
func ComparesTexts(node explaintest.Node) bool {
	return node.FunctionName == SearchTextsNearest || node.FunctionName == SearchTextsCopied
}

var embeddingsKind = regexp.MustCompile(`(?:kind = |^(?:public\.)?(?:` + SearchTextsNearest + `|` + SearchTextsCopied + `)\(.*?)'([a-z_]+)'`)

func (tree SearchPlanTree) MeaningArms(t *testing.T, catalog *PlanIndexCatalog) (map[string][]int, bool) {
	t.Helper()
	arms, found := tree.kindsArms()
	if !found {
		return nil, false
	}
	meaning := map[string][]int{}
	for _, arm := range arms {
		nodes := tree.throughCTEs(arm)
		for _, at := range nodes {
			relation := tree.RelationOf(t, at, catalog)
			if relation != "embeddings" && relation != "meaning_vectors" && !WalkTwinPartition.MatchString(relation) {
				continue
			}
			node := tree.Nodes[at]
			tested := node.FunctionCall + node.IndexCond + " " + node.RecheckCond + " " + node.Filter
			if node.Index != "" {
				tested += " " + catalog.Predicate(t, node.Index)
			}
			if kind := embeddingsKind.FindStringSubmatch(tested); kind != nil {
				meaning[kind[1]] = nodes
				break
			}
		}
	}
	return meaning, true
}

func (tree SearchPlanTree) throughCTEs(root int) []int {
	var nodes []int
	held := map[int]bool{}
	for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
		subtree := explaintest.Subtree(tree.Nodes, queue[0])
		for _, at := range subtree {
			if !held[at] {
				held[at] = true
				nodes = append(nodes, at)
			}
		}
		for _, at := range subtree {
			name := tree.Nodes[at].CTE
			if name == "" {
				continue
			}
			defined := func(node explaintest.Node) bool { return node.SubplanName == "CTE "+name }
			if slices.ContainsFunc(subtree, func(at int) bool { return defined(tree.Nodes[at]) }) {
				continue
			}
			if cte := slices.IndexFunc(tree.Nodes, defined); cte >= 0 && !held[cte] {
				queue = append(queue, cte)
			}
		}
	}
	return nodes
}

const NearCopyPlanProject = "GATE"

func NearCopyPlanWord(k int) string { return fmt.Sprintf("wq%c%cx", 'a'+k%26, 'a'+k/26) }

func nearCopyPlanWordSQL(k string) string {
	return "('wq' || chr(97 + (" + k + ") % 26) || chr(97 + (" + k + ") / 26) || 'x')"
}

// SeedNearCopyPlanCorpus leaves empty what the triggers it turns off fill: the embeddings, the search
// coverage and the question revisions among them. A plan test that reads one of those tables has to
// fill it itself. Five of the triggers go with store/kepttriggers/drop.sql; the migration that drops
// them takes them out of the list here.
func SeedNearCopyPlanCorpus(t *testing.T, database *store.Store, issues int) {
	t.Helper()
	for _, table := range []string{"projects", "issues", "artifacts", "artifact_versions", "search_items"} {
		SeedExec(t, database, "hold "+table+"'s statistics still",
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)")
	}
	unread := []struct{ table, on, triggers string }{
		{"issues", "enable", "issues_embeddings_enqueue issues_issue_resolved_insert search_coverage_issues_rows meaning_vectors_issue_insert"},
		{"artifacts", "enable always", "artifacts_scope_marks"},
		{"artifacts", "enable", "artifacts_question_revisions_inserted search_coverage_artifacts_rows meaning_vectors_artifact_insert"},
		{"artifact_versions", "enable", "artifact_versions_issue_embeddings_enqueue artifact_versions_question_revisions_written search_coverage_artifact_versions_rows"},
	}
	turn := func(on bool) {
		for _, group := range unread {
			way := "disable"
			if on {
				way = group.on
			}
			for _, trigger := range strings.Fields(group.triggers) {
				SeedExec(t, database, way+" "+trigger, "alter table "+group.table+" "+way+" trigger "+trigger)
			}
		}
	}
	turn(false)
	word := nearCopyPlanWordSQL
	for _, step := range []struct{ what, statement string }{
		{"the projects", `insert into projects (key, name, default_assignee)
			select 'GATE', 'Gate', 'alice' union all select 'OTH' || n, 'Other ' || n, 'alice' from generate_series(1, 60) n`},
		{"the issues", `insert into issues (key, project_key, number, title, status, created_by, rank)
			select p.key || '-' || n, p.key, n, 'Survey ' || n || ' of ' || ` + word("n % 60") + ` || ' and ' || ` + word("(n / 60) % 60") + `,
			       'todo', '{"kind":"user","id":"alice"}', 'G' || lpad(n::text, 6, '0')
			  from (select key, case key when 'GATE' then ` + strconv.Itoa(issues) + ` when 'OTH1' then 30 else 10 end as size
			          from projects where key = 'GATE' or key like 'OTH%') p
			 cross join lateral generate_series(1, p.size) n`},
		{"their specs", `insert into artifacts (project_key, issue_key, slug, name, kind, is_primary, created_by)
			select i.project_key, i.key, 'spec-' || lower(i.key), 'Spec ' || i.key || '.md', 'doc', true, '{"kind":"user","id":"alice"}'
			  from issues i where i.project_key = 'GATE' or i.project_key like 'OTH%'`},
		{"the specs' text", `insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, 'Notes on ' || ` + word("i.number * 7 % 60") + ` || ' and ' || ` + word("(i.number * 11 + 3) % 60") + ` || '. ' ||
			       (select string_agg('h' || substr(md5(i.key || ':' || f), 1, 10), ' ') from generate_series(1, 16) f) || chr(10), '[]'
			  from artifacts a join issues i on i.key = a.issue_key where a.slug like 'spec-%'`},
		{"the queue with each item's first row alone", `delete from search_items_queue where id not in (select min(id) from search_items_queue group by kind, item_id)`},
	} {
		SeedExec(t, database, step.what, step.statement)
	}
	turn(true)
	DrainThenAnalyze(t, context.Background(), database, "analyze")
}

// ReportedPlans keeps the plans that auto_explain reports for the statement Sent, or for every
// statement where Sent is nil.
type ReportedPlans struct {
	Sent       SentText
	mu         sync.Mutex
	statements []ReportedStatement
	faults     []string
}

type ReportedStatement struct {
	Text string          `json:"Query Text"`
	Plan json.RawMessage `json:"Plan"`
}

var StatementParameter = regexp.MustCompile(`\$[0-9]+`)

// SentText is a statement's text between its parameters: the simple protocol sends each value in
// its parameter's place.
type SentText []string

func SentAs(statement string) SentText { return StatementParameter.Split(statement, -1) }

// Is reports whether text is the statement, with each parameter's value in its place.
func (s SentText) Is(text string) bool {
	rest, found := strings.CutPrefix(text, s[0])
	if !found || len(s) == 1 {
		return found && rest == ""
	}
	for _, part := range s[1 : len(s)-1] {
		if _, rest, found = strings.Cut(rest, part); !found {
			return false
		}
	}
	return strings.HasSuffix(rest, s[len(s)-1])
}

func (p *ReportedPlans) Notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
	_, plan, found := strings.Cut(notice.Message, " plan:\n")
	if !strings.HasPrefix(notice.Message, "duration: ") || !found {
		return
	}
	var explained ReportedStatement
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := json.Unmarshal([]byte(plan), &explained); err != nil {
		p.faults = append(p.faults, fmt.Sprintf("read the plan of a notice (%v): %.200s", err, notice.Message))
		return
	}
	if p.Sent == nil || p.Sent.Is(explained.Text) {
		p.statements = append(p.statements, explained)
	}
}

func (p *ReportedPlans) Take(t *testing.T) []json.RawMessage {
	t.Helper()
	var plans []json.RawMessage
	for _, statement := range p.TakeStatements(t) {
		plans = append(plans, statement.Plan)
	}
	return plans
}

func (p *ReportedPlans) TakeStatements(t *testing.T) []ReportedStatement {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.faults) > 0 {
		t.Fatalf("auto_explain sent plans the test could not read: %q", p.faults)
	}
	statements := p.statements
	p.statements = nil
	return statements
}

var autoExplainSettings = []string{
	"auto_explain.log_min_duration = 0",
	"auto_explain.log_analyze = on",
	"auto_explain.log_timing = off",
	"auto_explain.log_format = json",
	"auto_explain.log_level = notice",
}

// ExplainedSessions opens a second pool on database's database whose every session sends notice the
// plan of each statement that it runs, those of its triggers and functions included.
func ExplainedSessions(t *testing.T, database *store.Store, notice pgconn.NoticeHandler) *store.Store {
	t.Helper()
	name := pgx.Identifier{database.Pool.Config().ConnConfig.Database}.Sanitize()
	for _, setting := range append([]string{
		"session_preload_libraries = 'auto_explain'",
		"auto_explain.log_nested_statements = on",
	}, autoExplainSettings...) {
		SeedExec(t, database, setting, "alter database "+name+" set "+setting)
	}
	return storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.OnNotice = notice })
}

func ExplainedStore(t *testing.T, ctx context.Context, database *store.Store, notice pgconn.NoticeHandler, settings ...string) *store.Store {
	t.Helper()
	return ExplainedStoreOf(t, database, 1, notice, settings...)
}

// ExplainedStoreOf is database on a pool of at most connections connections, which send notice the plan of
// each statement that they run.
func ExplainedStoreOf(t *testing.T, database *store.Store, connections int32, notice pgconn.NoticeHandler, settings ...string) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = connections, 0, 0
		config.ConnConfig.OnNotice = notice
		afterConnect := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if afterConnect != nil {
				if err := afterConnect(ctx, conn); err != nil {
					return err
				}
			}
			statements := []string{"load 'auto_explain'"}
			for _, setting := range autoExplainSettings {
				statements = append(statements, "set "+setting)
			}
			for _, statement := range append(statements, settings...) {
				if _, err := conn.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s on the connection the plans are read on: %w", statement, err)
				}
			}
			return nil
		}
	})
}

func RequireSearchItemsReadByWordProbes(t testing.TB, what string, plan json.RawMessage) {
	t.Helper()
	probes := 0
	var others []string
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation != "search_items" || read.Node.Type == "Bitmap Heap Scan" {
			continue
		}
		if read.Node.Type == "Bitmap Index Scan" && read.Node.Index == searchkit.SearchBM25CountIndexForTest {
			probes++
			continue
		}
		if read.Node.Alias == "status_item" && read.Node.Type == "Index Scan" && read.Node.Index == "search_items_pkey" {
			continue
		}
		others = append(others, read.Node.String())
	}
	if probes == 0 || len(others) > 0 {
		t.Errorf("%s reads search_items by %d probes of %s and %d other reads %v, want its rows read by those probes alone:\n%s",
			what, probes, searchkit.SearchBM25CountIndexForTest, len(others), others, explaintest.Outline(t, plan))
	}
}

func FillMeaningVectors(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill
		set kind = '', id = '', done = false, paused = false, requires_backup = false, backup_ref = null`); err != nil {
		t.Fatalf("start the fill of meaning_vectors from the first row of embeddings: %v", err)
	}
	for {
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatalf("fill meaning_vectors: %v", err)
		}
		if batch.Done {
			return
		}
	}
}

func MarkMeaningVectorsFillDone(t testing.TB, database *store.Store) {
	t.Helper()
	SeedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
}

var WalkTwinPartition = regexp.MustCompile(`^meaning_vectors_p_([a-z0-9_]+)$`)

// WithEmbeddingsGraphsBuiltAfter drops the HNSW indexes of embeddings, runs write and builds them again in one pass,
// which costs a large write less than each row's insert into them.
func WithEmbeddingsGraphsBuiltAfter(t testing.TB, ctx context.Context, database *store.Store, write func()) {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select c.relname, pg_get_indexdef(c.oid)
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		 where i.indrelid = 'embeddings'::regclass and a.amname = 'hnsw'
		 order by c.relname`)
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var index [2]string
		return index, row.Scan(&index[0], &index[1])
	})
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	if len(indexes) == 0 {
		t.Fatal("embeddings has no HNSW index to build after the write")
	}
	for _, index := range indexes {
		if _, err := database.Pool.Exec(ctx, "drop index "+pgx.Identifier{index[0]}.Sanitize()); err != nil {
			t.Fatalf("drop %s: %v", index[0], err)
		}
	}
	write()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the build of the HNSW indexes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{"set local maintenance_work_mem = '1GB'", "set local max_parallel_maintenance_workers = 0", "set local statement_timeout = 0"} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, index := range indexes {
		if _, err := tx.Exec(ctx, index[1]); err != nil {
			t.Fatalf("build %s again: %v", index[0], err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the build of the HNSW indexes: %v", err)
	}
}
