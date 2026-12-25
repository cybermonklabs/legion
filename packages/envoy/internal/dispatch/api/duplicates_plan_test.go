package api

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// nearCopyPlanProject is the project of the plan corpus (seedNearCopyPlanCorpus) the gate scores a
// create of.
const nearCopyPlanProject = "GATE"

// nearCopyPlanWord is word k, 0 to 59, of the plan corpus's vocabulary: a word of letters that the
// english configuration keeps as it is written, so each is a lexeme of its own.
func nearCopyPlanWord(k int) string { return fmt.Sprintf("wq%c%cx", 'a'+k%26, 'a'+k/26) }

// nearCopyPlanWordSQL is nearCopyPlanWord in SQL, of the integer expression k.
func nearCopyPlanWordSQL(k string) string {
	return "('wq' || chr(97 + (" + k + ") % 26) || chr(97 + (" + k + ") / 26) || 'x')"
}

// seedNearCopyPlanCorpus writes the corpus whose plans the gate's test reads, shaped as the seed
// whose generic plan read all of search_items (duplicateScorePlanSetting): one project, GATE, holds
// most of the open issues, 3,000 of the 3,600, and 60 more projects hold 10 each, so Postgres
// prices a project it is not told of at a sixty-first of the issues, about 59, where GATE holds
// 3,000. Each issue has a spec, and each of its title and spec holds two words of a vocabulary of
// 60, so each word is in about 300 of GATE's 6,000 rows of search_items, a share the picker keeps.
// Each spec carries filler words of its own besides, which set how wide a row of search_items is
// and so how many rows a page holds: the gate's 40 keep a row about a kilobyte and a half wide and
// inline, so a read of the whole table costs its pages, as on the seed. The statistics are read
// once the corpus is in search_items, with autovacuum off on its tables, so every plan the test
// reads is priced on the same ones.
func seedNearCopyPlanCorpus(t *testing.T, database *store.Store, filler int) {
	t.Helper()
	for _, table := range []string{"projects", "issues", "artifacts", "artifact_versions", "search_items"} {
		seedExec(t, database, "hold "+table+"'s statistics still",
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)")
	}
	word := nearCopyPlanWordSQL
	for _, step := range []struct{ what, statement string }{
		{"the projects", `insert into projects (key, name, default_assignee)
			select 'GATE', 'Gate', 'alice' union all select 'OTH' || n, 'Other ' || n, 'alice' from generate_series(1, 60) n`},
		{"the issues", `insert into issues (key, project_key, number, title, status, created_by, rank)
			select p.key || '-' || n, p.key, n, 'Survey ' || n || ' of ' || ` + word("n % 60") + ` || ' and ' || ` + word("(n / 60) % 60") + `,
			       'todo', '{"kind":"user","id":"alice"}', 'G' || lpad(n::text, 6, '0')
			  from (select key, case when key = 'GATE' then 3000 else 10 end as size
			          from projects where key = 'GATE' or key like 'OTH%') p
			 cross join lateral generate_series(1, p.size) n`},
		{"their specs", `insert into artifacts (project_key, issue_key, slug, name, kind, is_primary, created_by)
			select i.project_key, i.key, 'spec-' || lower(i.key), 'Spec ' || i.key || '.md', 'doc', true, '{"kind":"user","id":"alice"}'
			  from issues i where i.project_key = 'GATE' or i.project_key like 'OTH%'`},
		{"the specs' text", `insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, 'Notes on ' || ` + word("i.number * 7 % 60") + ` || ' and ' || ` + word("(i.number * 11 + 3) % 60") + ` || '. ' ||
			       (select string_agg('h' || substr(md5(i.key || ':' || f), 1, 10), ' ') from generate_series(1, ` + strconv.Itoa(filler) + `) f) || chr(10), '[]'
			  from artifacts a join issues i on i.key = a.issue_key where a.slug like 'spec-%'`},
	} {
		seedExec(t, database, step.what, step.statement)
	}
	drainThenAnalyze(t, context.Background(), database, "analyze")
}

// reportedPlans keeps the plans auto_explain reports of statement as notices on the connections
// it is the notice handler of. A plan it cannot read is kept as a fault, which take fails the test
// on, since a notice handler runs inside pgx's read of the connection.
type reportedPlans struct {
	statement string
	mu        sync.Mutex
	plans     []json.RawMessage
	faults    []string
}

// notice keeps the plan of a notice that reports p's statement: `duration: <ms> ms  plan:` and,
// under auto_explain.log_format = json, one object holding the statement's text and its plan.
func (p *reportedPlans) notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
	_, plan, found := strings.Cut(notice.Message, " plan:\n")
	if !strings.HasPrefix(notice.Message, "duration: ") || !found {
		return
	}
	var explained struct {
		Text string          `json:"Query Text"`
		Plan json.RawMessage `json:"Plan"`
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := json.Unmarshal([]byte(plan), &explained); err != nil {
		p.faults = append(p.faults, fmt.Sprintf("read the plan of a notice (%v): %.200s", err, notice.Message))
		return
	}
	if explained.Text == p.statement {
		p.plans = append(p.plans, explained.Plan)
	}
}

// take answers the plans reported since the last take.
func (p *reportedPlans) take(t *testing.T) []json.RawMessage {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.faults) > 0 {
		t.Fatalf("auto_explain sent plans the test could not read: %q", p.faults)
	}
	plans := p.plans
	p.plans = nil
	return plans
}

// explainedStore is database reopened on one connection that reports the plan of each statement it
// runs to plans (reportedPlans), as Postgres ran it, with settings set on it after auto_explain's
// own, so reading a plan adds no run and changes no plan choice.
func explainedStore(t *testing.T, ctx context.Context, database *store.Store, plans *reportedPlans, settings ...string) *store.Store {
	t.Helper()
	explaining := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.OnNotice = plans.notice
	})
	conn, err := explaining.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection the plans are read on: %v", err)
	}
	defer conn.Release()
	for _, statement := range append([]string{
		"load 'auto_explain'",
		"set auto_explain.log_min_duration = 0",
		"set auto_explain.log_analyze = on",
		"set auto_explain.log_timing = off",
		"set auto_explain.log_format = json",
		"set auto_explain.log_level = notice",
	}, settings...) {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s on the connection the plans are read on: %v", statement, err)
		}
	}
	return explaining
}

// requireSearchItemsReadByWordProbes holds plan, a plan of a statement that reads search_items for
// a set of terms, to what the plan for the statement's values does on a project of many rows: it
// reads search_items only by probes of search_items_search, and reads none of its rows any other
// way. The generic plan, which knows neither how many terms there are nor the project, reads them
// another way: it drives from the project's rows, or the project's issues, and tests `@@` on each
// as a join filter, or reads the table whole.
func requireSearchItemsReadByWordProbes(t testing.TB, what string, plan json.RawMessage) {
	t.Helper()
	probes := 0
	var others []string
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation != "search_items" || read.Node.Type == "Bitmap Heap Scan" {
			continue
		}
		if read.Node.Type == "Bitmap Index Scan" && read.Node.Index == searchBM25CountIndex {
			probes++
			continue
		}
		others = append(others, read.Node.String())
	}
	if probes == 0 || len(others) > 0 {
		t.Errorf("%s reads search_items by %d probes of %s and %d other reads %v, want its rows read by those probes alone:\n%s",
			what, probes, searchBM25CountIndex, len(others), others, explaintest.Outline(t, plan))
	}
}

// TestTheNearCopyGateScoresWithThePlanForItsValuesOnEveryRun runs the near-copy gate's read as a
// create runs it (readDuplicateCandidates) on one connection of the server's own pool, on a
// corpus where a plan that does not probe the word index reads the whole of search_items
// (seedNearCopyPlanCorpus), and holds the scoring statement's plan on every run to reading
// search_items by its probes alone (requireSearchItemsReadByWordProbes). The plans are the ones
// Postgres ran, which auto_explain reports on the connection, so the reading adds no run and
// changes no plan choice.
//
// The pool prepares every statement it sends, and Postgres may run a prepared statement's sixth
// and later runs under the generic plan it keeps: so the first connection runs the gate seven
// times as the server's pool does, and the second keeps generic plans whatever they cost
// (plan_cache_mode = force_generic_plan), as a connection that has taken one does. The probe
// tests the project on each probed row (probed), so the generic plan, which knows neither the
// project nor how many terms were picked, probes too. The control is the statement planned where
// no bitmap scan may run, which reads search_items another way: it must fail the check, or the
// check could not tell a run that probes from one that does not.
func TestTheNearCopyGateScoresWithThePlanForItsValuesOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, deps := newTestServer(t, testServerOptions{})
	seedNearCopyPlanCorpus(t, database, 40)
	title := nearCopyPlanWord(0) + " " + nearCopyPlanWord(1)
	spec := nearCopyPlanWord(2) + " " + nearCopyPlanWord(3) + "."

	// The scoring statement's arguments, as the gate builds them for this create.
	tx, err := database.Pool.BeginTx(ctx, relatedTermReadOptions)
	if err != nil {
		t.Fatalf("begin the read of the terms: %v", err)
	}
	served := directServer(deps)
	picked, err := served.pickRelatedTerms(ctx, tx, nearCopyPlanProject, duplicateGateText(title, spec), title, relatedExclusion{},
		model.Actor{}, everyProjectViewer, priceUnheldTerms)
	if err != nil {
		t.Fatalf("pick the create's terms: %v", err)
	}
	keyLexemes, err := duplicateKeyLexemes(ctx, tx, nearCopyPlanProject)
	if err != nil {
		t.Fatalf("read the project's key lexemes: %v", err)
	}
	_ = tx.Rollback(ctx)
	lexemes, weights := nearCopyScoreTerms(picked, keyLexemes)
	if len(lexemes) < duplicateMinTerms || picked.TextLexemes <= duplicateMinTerms {
		t.Fatalf("the create picks %v of %d lexemes, so the gate would not run the scoring statement", lexemes, picked.TextLexemes)
	}
	arguments := []any{nearCopyPlanProject, lexemes, weights, []string{}, nearCopyDecimal(duplicateNudgeScore), title,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(everyProjectViewer)}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the corpus's plans: %v", err)
	}
	var raw []byte
	if err := connection.QueryRow(ctx, "explain (format json) "+duplicateScoreQuery, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the scoring statement with its values: %v", err)
	}
	requireSearchItemsReadByWordProbes(t, "the corpus's plan for the values", explaintest.OnePlan(t, raw))
	unprobed, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's read: %v", err)
	}
	if _, err := unprobed.Exec(ctx, "set local enable_bitmapscan = off"); err != nil {
		t.Fatalf("turn bitmap scans off for the control: %v", err)
	}
	if err := unprobed.QueryRow(ctx, "explain (format json) "+duplicateScoreQuery, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the scoring statement with bitmap scans off: %v", err)
	}
	_ = unprobed.Rollback(ctx)
	connection.Release()
	control := explaintest.OnePlan(t, raw)
	explaintest.RequireControlFails(t, "the scoring statement planned with bitmap scans off", "the control",
		"a run that probes the word index from one that reads search_items another way", control, func(tb testing.TB) {
			requireSearchItemsReadByWordProbes(tb, "the plan with bitmap scans off", control)
		})

	for _, held := range []struct {
		name     string
		settings []string
		runs     int
	}{
		{"a connection as the server's pool keeps it", nil, 7},
		{"a connection whose cached plans are generic", []string{"set plan_cache_mode = force_generic_plan"}, 2},
	} {
		t.Run(held.name, func(t *testing.T) {
			plans := &reportedPlans{statement: duplicateScoreQuery}
			heldDeps := deps
			heldDeps.Store = explainedStore(t, ctx, database, plans, held.settings...)
			gate := directServer(heldDeps)
			for run := 1; run <= held.runs; run++ {
				if _, err := gate.readDuplicateCandidates(ctx, model.Actor{}, everyProjectViewer, nearCopyPlanProject, title, spec,
					nil, time.Minute, duplicateNudgeScore); err != nil {
					t.Fatalf("run %d of the gate's read: %v", run, err)
				}
				reported := plans.take(t)
				if len(reported) != 1 {
					t.Fatalf("run %d reported %d plans of the scoring statement, want the one it ran", run, len(reported))
				}
				requireSearchItemsReadByWordProbes(t, fmt.Sprintf("%s, run %d of the scoring statement", held.name, run), reported[0])
			}
		})
	}
}

// lexemeCutPattern matches a plan's cut of a row's lexemes to the pick's (relatedTermPickedOf) and
// the vector of the pick's lexemes it cuts them by: the values written into the plan, a constant
// vector, or one made from a parameter.
var lexemeCutPattern = regexp.MustCompile(`ts_delete\(([^,]*),`)

// requireLexemeCutsReadTheirValues holds plan, a VERBOSE plan of relatedTermSetSQL, to what the
// plan for its values does: each cut of a row's lexemes to the pick's (relatedTermPickedOf), in
// the expressions its nodes compute and test, cuts them by the pick's lexemes written into the
// plan, a vector Postgres made once as it planned. The generic plan reads them as the parameter
// $1 and makes that vector again for each cut of each row.
func requireLexemeCutsReadTheirValues(t testing.TB, what string, plan json.RawMessage) {
	t.Helper()
	var cuts, parameters []string
	for _, node := range explaintest.Nodes(t, plan) {
		for _, expression := range append([]string{node.Filter, node.JoinFilter}, node.Output...) {
			for _, cut := range lexemeCutPattern.FindAllStringSubmatch(expression, -1) {
				cuts = append(cuts, cut[0])
				if strings.Contains(cut[1], "$") {
					parameters = append(parameters, node.String()+": "+cut[0])
				}
			}
		}
	}
	if len(cuts) == 0 || len(parameters) > 0 {
		t.Errorf("%s cuts a row's lexemes to the pick's %d times, %d of them by a parameter %v, want each by the values written into the plan:\n%s",
			what, len(cuts), len(parameters), parameters, explaintest.Outline(t, plan))
	}
}

// TestThePicksSetStatementRunsThePlanForItsValuesOnEveryRun runs a pick as a create's gate and
// check run it (pickRelatedTerms on the server's pool) seven times on one connection, over a queue
// that names each of the plan corpus's rows of GATE (seedNearCopyPlanCorpus), which search_items
// also holds, so the set statement (relatedTermSetSQL) reads each one as live and as replaced. It
// holds the set statement's plan on every run to what the plan for its values does
// (requireLexemeCutsReadTheirValues), read with VERBOSE, which prints the expressions each node
// computes. The pool prepares every statement it sends, and Postgres may run a prepared
// statement's sixth and later runs under the generic plan it keeps, which it takes where arrays as
// long as this queue's make each plan for the values cost more than the generic plan's estimate.
// The control is that generic plan, which a connection that keeps generic plans (plan_cache_mode
// = force_generic_plan) runs: it must fail the check, or the check could not tell a run planned
// for its values from one that is not.
func TestThePicksSetStatementRunsThePlanForItsValuesOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, deps := newTestServer(t, testServerOptions{})
	seedNearCopyPlanCorpus(t, database, 40)
	seedExec(t, database, "queue the project's rows again",
		`insert into search_items_queue (kind, item_id) select kind, id from search_items where project_key = $1`, nearCopyPlanProject)
	words := make([]string, 0, 12)
	for k := range 12 {
		words = append(words, nearCopyPlanWord(k))
	}
	title, text := strings.Join(words[:2], " "), strings.Join(words, " ")

	// picks runs the pick runs times on a connection that holds settings, and answers the VERBOSE
	// plan of the set statement each run reported.
	picks := func(t *testing.T, runs int, settings ...string) []json.RawMessage {
		t.Helper()
		plans := &reportedPlans{statement: relatedTermSetSQL}
		heldDeps := deps
		heldDeps.Store = explainedStore(t, ctx, database, plans, append([]string{"set auto_explain.log_verbose = on"}, settings...)...)
		served := directServer(heldDeps)
		ran := make([]json.RawMessage, 0, runs)
		for run := 1; run <= runs; run++ {
			if _, err := served.pickRelatedTerms(ctx, heldDeps.Store.Pool, nearCopyPlanProject, text, title, relatedExclusion{},
				model.Actor{}, everyProjectViewer, priceUnheldTerms); err != nil {
				t.Fatalf("run %d of the pick: %v", run, err)
			}
			reported := plans.take(t)
			if len(reported) != 1 {
				t.Fatalf("run %d reported %d plans of the set statement, want the one it ran", run, len(reported))
			}
			ran = append(ran, reported[0])
		}
		return ran
	}
	generic := picks(t, 1, "set plan_cache_mode = force_generic_plan")[0]
	explaintest.RequireControlFails(t, "the set statement's generic plan on this corpus", "the control",
		"a run planned for its values from one under the generic plan", generic, func(tb testing.TB) {
			requireLexemeCutsReadTheirValues(tb, "the generic plan", generic)
		})
	for run, plan := range picks(t, 7) {
		requireLexemeCutsReadTheirValues(t, fmt.Sprintf("run %d of the set statement on a connection as the server's pool keeps it", run+1), plan)
	}
}
