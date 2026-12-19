package api

import (
	"context"
	"encoding/json"
	"fmt"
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
// Each spec carries 40 words of its own besides, which keeps a row of search_items about a kilobyte
// and a half wide and inline, so a read of the whole table costs its pages, as on the seed. The
// statistics are read once the corpus is in search_items, with autovacuum off on its tables, so
// every plan the test reads is priced on the same ones.
func seedNearCopyPlanCorpus(t *testing.T, database *store.Store) {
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
			       (select string_agg('h' || substr(md5(i.key || ':' || f), 1, 10), ' ') from generate_series(1, 40) f) || chr(10), '[]'
			  from artifacts a join issues i on i.key = a.issue_key where a.slug like 'spec-%'`},
	} {
		seedExec(t, database, step.what, step.statement)
	}
	drainThenAnalyze(t, context.Background(), database, "analyze")
}

// nearCopyScorePlans keeps the plans auto_explain reports of duplicateScoreQuery as notices on
// the connections it is the notice handler of. A plan it cannot read is kept as a fault, which
// take fails the test on, since a notice handler runs inside pgx's read of the connection.
type nearCopyScorePlans struct {
	mu     sync.Mutex
	plans  []json.RawMessage
	faults []string
}

// notice keeps the plan of a notice that reports duplicateScoreQuery: `duration: <ms> ms  plan:`
// and, under auto_explain.log_format = json, one object holding the statement's text and its plan.
func (p *nearCopyScorePlans) notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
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
	if explained.Text == duplicateScoreQuery {
		p.plans = append(p.plans, explained.Plan)
	}
}

// take answers the plans reported since the last take.
func (p *nearCopyScorePlans) take(t *testing.T) []json.RawMessage {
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

// requireScoringReadsTheWordIndex holds plan, a plan of duplicateScoreQuery, to what the plan for
// the statement's values does on a project of many open issues: it reads search_items by a probe
// of search_items_search for each picked term, and reads none of its rows any other way. The
// generic plan, which knows neither how many terms were picked nor how many open issues the
// project holds, reads them another way: it drives from the project's issues and reads each one's
// row by its key, testing `@@` on it as a join filter, or reads the table whole.
func requireScoringReadsTheWordIndex(t testing.TB, what string, plan json.RawMessage) {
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
// corpus where the scoring statement's plan for its values and its generic plan read search_items
// differently (seedNearCopyPlanCorpus), and holds the scoring statement's plan on every run to
// what the plan for its values does (requireScoringReadsTheWordIndex). The plans are the ones
// Postgres ran, which auto_explain reports on the connection, so the reading adds no run and
// changes no plan choice.
//
// The pool prepares every statement it sends, and Postgres may run a prepared statement's sixth
// and later runs under the generic plan it keeps: so the first connection runs the gate seven
// times as the server's pool does. Whether Postgres takes that generic plan depends on its price
// against the plans for the values, so the second connection keeps generic plans whatever they
// cost (plan_cache_mode = force_generic_plan), as a connection that has taken one does. The
// control is the generic plan itself, explained on this corpus: it must fail the check, or the
// check could not tell a run planned for its values from one that is not.
func TestTheNearCopyGateScoresWithThePlanForItsValuesOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, deps := newTestServer(t, testServerOptions{})
	seedNearCopyPlanCorpus(t, database)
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
	arguments := []any{nearCopyPlanProject, lexemes, weights, []string{}, duplicateNudgeScore, title,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(everyProjectViewer)}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for the corpus's plans: %v", err)
	}
	var raw []byte
	if err := connection.QueryRow(ctx, "explain (format json) "+duplicateScoreQuery, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the scoring statement with its values: %v", err)
	}
	valued := explaintest.OnePlan(t, raw)
	requireScoringReadsTheWordIndex(t, "the corpus's plan for the values", valued)
	types, literals := statementLiterals(t, connection, duplicateScoreQuery, arguments)
	generic := explaintest.GenericPlan(t, ctx, connection, "near_copy_score_generic", duplicateScoreQuery, types, literals)
	connection.Release()
	explaintest.RequireControlFails(t, "the scoring statement's generic plan on this corpus", "the control",
		"a run planned for its values from one under the generic plan", generic, func(tb testing.TB) {
			requireScoringReadsTheWordIndex(tb, "the generic plan", generic)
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
			plans := &nearCopyScorePlans{}
			explaining := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
				config.ConnConfig.OnNotice = plans.notice
			})
			conn, err := explaining.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the connection the plans are read on: %v", err)
			}
			for _, statement := range append([]string{
				"load 'auto_explain'",
				"set auto_explain.log_min_duration = 0",
				"set auto_explain.log_analyze = on",
				"set auto_explain.log_timing = off",
				"set auto_explain.log_format = json",
				"set auto_explain.log_level = notice",
			}, held.settings...) {
				if _, err := conn.Exec(ctx, statement); err != nil {
					conn.Release()
					t.Fatalf("%s on the connection the plans are read on: %v", statement, err)
				}
			}
			conn.Release()
			heldDeps := deps
			heldDeps.Store = explaining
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
				requireScoringReadsTheWordIndex(t, fmt.Sprintf("%s, run %d of the scoring statement", held.name, run), reported[0])
			}
		})
	}
}
