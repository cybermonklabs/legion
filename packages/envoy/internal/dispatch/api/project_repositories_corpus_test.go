//go:build !race

package api

// project_repositories_corpus_test.go holds the read of GET
// /api/v2/access/projects/{key}/repositories (refs.ProjectRepositories) to main's answers and to
// its bound over the priorities read's corpus of production's counts (seedPrioritiesReadCorpus),
// which holds no repository, pull request or link of its own, with those written over it
// (seedProjectRepositoriesCorpus). It carries `//go:build !race` for the reason the corpus's file
// gives.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// mainProjectRepositoriesQuery is main's statement of the read (refs' projectRepositoriesQuery at
// c508a7cd), over the rule's terms as they stand: the walk of each issue's chain and the joins of
// each pull request table to issues, which the equality test holds both forms of the read to.
var mainProjectRepositoriesQuery = `
	with recursive subjects as (select key from issues where project_key = $1), ` + refs.IssueRepoTerms + `
	select i.key, lower(` + refs.IssueRepoResolved + `), ` + refs.IssueRepoTooDeep + `
	from issues i ` + refs.IssueRepoJoin + `
	where i.project_key = $1
	union all
	select '', lower(h.repo), false
	from pull_request_heads h join issues i on i.key = h.issue_key
	where i.project_key = $1
	union all
	select '', lower(d.repo), false
	from delivery_pull_requests d join issues i on i.key = d.issue_key
	where i.project_key = $1
	union all
	select '', lower(link.part[1] || '/' || link.part[2]), false
	from issue_external_links l
		join issues i on i.key = l.issue_key
		cross join lateral (select regexp_match(l.url, '` + refs.PullRequestURLPattern + `') as part) link
	where i.project_key = $1 and link.part is not null and link.part[2] not in ('.', '..')`

// mainProjectRepositories is main's answer to the read of project's repositories (refs'
// ProjectRepositories at c508a7cd): the repositories of mainProjectRepositoriesQuery's rows, each
// once, sorted byte by byte, and its refusal of an issue whose walk ran out of depth.
func mainProjectRepositories(ctx context.Context, q store.Queryer, project string) ([]string, error) {
	rows, err := q.Query(ctx, mainProjectRepositoriesQuery, project)
	if err != nil {
		return nil, fmt.Errorf("read the repositories of %s: %w", project, err)
	}
	repositories := []string{}
	var key string
	var resolved *string
	var tooDeep bool
	_, err = pgx.ForEachRow(rows, []any{&key, &resolved, &tooDeep}, func() error {
		if tooDeep {
			return fmt.Errorf("resolve the repository of %s: its parent chain is deeper than %d links or loops", key, refs.IssueDepthCap)
		}
		if resolved != nil {
			repositories = append(repositories, *resolved)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the repositories of %s: %w", project, err)
	}
	slices.Sort(repositories)
	return slices.Compact(repositories), nil
}

// What seedProjectRepositoriesCorpus writes over the corpus. About as many pull requests as
// Legion's repository has numbered (#9993 at c508a7cd): head rows of 10,000, nine in ten
// attributed to an issue; 8,000 merged pull requests, nine in ten attributed; and 12,000 links, of
// which three in twelve name no pull request a read takes (an issue's URL, another host, the
// repository `..`). Each names an issue spread over every project by a fixed step through the
// issues in key order, so the largest project holds about its share of them. Every ninth issue by
// its key's digest names a repository of its own, written in mixed case, which the issues below
// it inherit; every other project of the corpus's list, and one that holds no issue, has a
// default; and projectRepositoriesCorpusChain holds one chain one link past the depth cap.
const (
	projectRepositoriesCorpusHeads  = 10000
	projectRepositoriesCorpusMerged = 8000
	projectRepositoriesCorpusLinks  = 12000
	projectRepositoriesCorpusChain  = "PRDZ"
)

// projectRepositoriesCorpusSources are the prefixes of the repositories each kind of row
// seedProjectRepositoriesCorpus writes answers: an issue's own, a project's default, a head row's,
// a merged pull request's and a link's.
var projectRepositoriesCorpusSources = []string{"own-", "default/", "acme/heads-", "acme/merged-", "acme/linked-"}

// seedProjectRepositoriesCorpus is a clone of the priorities read's corpus with the repositories,
// pull requests and links above written over it, the fill of issue_resolved run over every issue
// (fillIssueResolved), as a deployment's boot runs it, and the tables the read reads vacuumed and
// analyzed, as settleSpeedCorpus settles the corpus, so the read plans over their statistics and
// reads its indexes alone.
func seedProjectRepositoriesCorpus(t *testing.T) readCorpus {
	t.Helper()
	corpus := seedPrioritiesReadCorpus(t)
	t.Log(corpus.census)
	corpus.census.hold(t)
	requireReadCorpusJITOff(t, corpus.database, "the read of a project's repositories")
	ctx := context.Background()
	var defaults []string
	for index, project := range readCorpusProjects {
		if index%2 == 0 {
			defaults = append(defaults, project)
		}
	}
	defaults = append(defaults, readCorpusEmptyProjects[0])
	numbered := `numbered as (select key, row_number() over (order by key) - 1 as n from issues)`
	statements := []struct {
		what string
		sql  string
		args []any
	}{
		{"name a repository on every ninth issue", `
			update issues set repo = 'Own-' || get_byte(decode(md5(key), 'hex'), 1) % 5 || '/Repo-' || get_byte(decode(md5(key), 'hex'), 2) % 11
			where get_byte(decode(md5(key), 'hex'), 0) % 9 = 0`, nil},
		{"give every other project a default", `update projects set default_repo = 'default/' || lower(key) where key = any($1)`, []any{defaults}},
		{"write the chain past the cap", `insert into projects (key, name, default_assignee) values ($1, $1 || ' project', 'alice')`, []any{projectRepositoriesCorpusChain}},
		{"write the chain past the cap", `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			select $1 || '-' || n, $1, n, 'Chain ' || n,
			       case when n = 1 then null else $1 || '-' || (n - 1) end,
			       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			from generate_series(1, $2::int) n
			order by n`, []any{projectRepositoriesCorpusChain, refs.IssueDepthCap + 2}},
		{"write the head rows", `
			with ` + numbered + `
			insert into pull_request_heads (repo, number, head_sha, state, issue_key)
			select case when g % 10 = 0 then 'Nobody/Heads' else 'Acme/Heads-' || g % 41 end, g,
			       md5('head ' || g) || substr(md5('sha ' || g), 1, 8),
			       (array['open', 'closed', 'merged'])[1 + g % 3],
			       case when g % 10 = 0 then null else numbered.key end
			from generate_series(1, $1::int) g
			join numbered on numbered.n = (g * 7919) % (select count(*) from issues)`, []any{projectRepositoriesCorpusHeads}},
		{"write the merged pull requests", `
			with ` + numbered + `
			insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key)
			select case when g % 10 = 3 then 'Nobody/Merged' else 'Acme/Merged-' || g % 43 end, g,
			       'Merged ' || g, 'https://example.test/pull/' || g, 'alice', now() - make_interval(hours => g),
			       case when g % 10 = 3 then null else numbered.key end
			from generate_series(1, $1::int) g
			join numbered on numbered.n = (g * 7927) % (select count(*) from issues)`, []any{projectRepositoriesCorpusMerged}},
		{"write the links", `
			with ` + numbered + `
			insert into issue_external_links (issue_key, url, kind)
			select numbered.key,
			       case g % 12
			           when 0 then 'https://github.com/acme/issue-only/issues/' || g
			           when 1 then 'https://example.com/acme/elsewhere/pull/' || g
			           when 2 then 'https://github.com/acme/../pull/' || g
			           else 'https://GitHub.com/Acme/Linked-' || g % 47 || '/pull/' || g
			       end,
			       'url'
			from generate_series(1, $1::int) g
			join numbered on numbered.n = (g * 7933) % (select count(*) from issues)`, []any{projectRepositoriesCorpusLinks}},
	}
	for _, statement := range statements {
		if _, err := corpus.database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.what, err)
		}
	}
	fillIssueResolved(t, corpus.database)
	if _, err := corpus.database.Pool.Exec(ctx, `vacuum (analyze) issues, issue_resolved, projects, pull_request_heads, delivery_pull_requests, issue_external_links`); err != nil {
		t.Fatalf("vacuum and analyze the tables the read reads: %v", err)
	}
	return corpus
}

// sentBatches is a transaction that keeps each statement of every batch sent through it, with the
// arguments it bound, and sends the batch on: the read answers as it would, and the test reads the
// plan of the statement it sent.
type sentBatches struct {
	pgx.Tx
	sent []explaintest.Statement
}

func (s *sentBatches) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		s.sent = append(s.sent, explaintest.Statement{SQL: queued.SQL, Args: queued.Arguments})
	}
	return s.Tx.SendBatch(ctx, batch)
}

// readProjectRepositoriesAsTheRoute is refs.ProjectRepositories of project in filled's form, read
// in a read-only repeatable-read transaction as its route reads it, with the statements it sent:
// its bound's setting, then its statement.
func readProjectRepositoriesAsTheRoute(t *testing.T, database *store.Store, project string, filled bool) ([]string, []explaintest.Statement, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the read of %s's repositories: %v", project, err)
	}
	defer tx.Rollback(ctx)
	sent := &sentBatches{Tx: tx}
	repositories, err := refs.ProjectRepositories(ctx, sent, project, filled)
	return repositories, sent.sent, err
}

// The read answers as main's walk answers on the corpus, in both of its forms, for every project
// the corpus holds and for a key no project has: the same repositories, or the same refusal for
// the chain past the cap. The comparison counts only where the corpus answers from every kind of
// row it wrote, so it fails where the seed writes nothing the read reads.
func TestTheProjectRepositoriesReadAnswersAsMainsWalkOnTheCorpus(t *testing.T) {
	t.Parallel()
	corpus := seedProjectRepositoriesCorpus(t)
	ctx := context.Background()
	projects := readCorpusProjectKeys(t, corpus.database)
	answered := map[string]int{}
	refused := 0
	for _, project := range append(projects, "NOT-HELD") {
		want, wantErr := mainProjectRepositories(ctx, corpus.database.Pool, project)
		if wantErr != nil {
			refused++
		}
		for _, repository := range want {
			for _, source := range projectRepositoriesCorpusSources {
				if strings.HasPrefix(repository, source) {
					answered[source]++
				}
			}
		}
		for _, form := range []struct {
			name   string
			filled bool
		}{{"from issue_resolved", true}, {"by the walk", false}} {
			got, _, err := readProjectRepositoriesAsTheRoute(t, corpus.database, project, form.filled)
			if fmt.Sprint(err) != fmt.Sprint(wantErr) || !slices.Equal(got, want) {
				t.Errorf("%s's repositories %s are %q, %v; main's walk answers %q, %v", project, form.name, got, err, want, wantErr)
			}
		}
	}
	t.Logf("%d projects compared; repositories answered by source %v; %d refused", len(projects)+1, answered, refused)
	for _, source := range projectRepositoriesCorpusSources {
		if answered[source] == 0 {
			t.Errorf("no project answers a repository from %q, so the comparison does not reach the rows that write it", source)
		}
	}
	if refused != 1 {
		t.Errorf("main's walk refuses %d projects, want 1, %s, whose chain runs past the cap", refused, projectRepositoriesCorpusChain)
	}
}

// projectRepositoriesColdPageCharge is a page read cold, the 0.687 ms a page Cloud SQL took in
// production (comment_list_rows.go).
const projectRepositoriesColdPageCharge = 687 * time.Microsecond

// The read a filled deployment makes, from issue_resolved, stays within its own bound
// (refs.ProjectRepositoriesBound), which keeps its route's transaction within the 5 s every
// transaction of the server keeps, with every page it touches charged as a cold read: for every
// project of the corpus, with its values and under the generic plan a cached statement settles on.
// It reads every table by an index condition, issues by the project and each other table by the
// project's keys, so its pages follow the project's own rows and not the tables' sizes, which a
// read of a table with no index condition would follow: the largest project, 7,621 issues and some
// 12,000 pull request and link rows, read 254 pages (0.17 s), and a project ten times it would read
// about 2,500 (1.7 s), well within the bound. Main's statement, over the same rows, touched 24,006
// pages for the largest project, 16.5 s.
func TestTheProjectRepositoriesReadStaysWithinItsBoundColdOnTheCorpus(t *testing.T) {
	t.Parallel()
	corpus := seedProjectRepositoriesCorpus(t)
	ctx := context.Background()
	connection, err := corpus.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection for the generic plan: %v", err)
	}
	defer connection.Release()
	for _, project := range append(slices.Clone(readCorpusProjects), readCorpusEmptyProjects...) {
		_, sent, err := readProjectRepositoriesAsTheRoute(t, corpus.database, project, true)
		if err != nil || len(sent) != 2 {
			t.Fatalf("read %s's repositories: %v, sending %d statements; want its bound's setting and its statement", project, err, len(sent))
		}
		statement := sent[1]
		types, literals := statementLiterals(t, connection, statement.SQL, statement.Args)
		plans := []struct {
			name string
			plan []byte
		}{
			{"with its values", explaintest.AnalyzedPlanUnder(t, ctx, corpus.database.Pool, statement.SQL, nil, statement.Args...)},
			{"under the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, "project_repositories", statement.SQL, types, literals)},
		}
		for _, read := range plans {
			root := explaintest.Nodes(t, read.plan)[0]
			pages := root.SharedHitBlocks + root.SharedReadBlocks
			charge := time.Duration(pages) * projectRepositoriesColdPageCharge
			t.Logf("MEASURE the read of %s's repositories %s touched %.0f pages, %v charged cold", project, read.name, pages, charge)
			if project == readCorpusProjects[0] && read.name == "with its values" {
				var scans []string
				for _, node := range explaintest.Nodes(t, read.plan) {
					if node.Relation != "" {
						scans = append(scans, fmt.Sprintf("%s: %.0f pages, %.0f heap fetches", node, node.SharedHitBlocks+node.SharedReadBlocks, node.HeapFetches))
					}
				}
				t.Logf("MEASURE plan of the read of %s's repositories:\n%s\n%s", project, explaintest.Outline(t, read.plan), strings.Join(scans, "\n"))
			}
			if charge > refs.ProjectRepositoriesBound {
				t.Errorf("the read of %s's repositories %s costs %v cold (%.0f pages), want at most its bound %v:\n%s", project, read.name, charge, pages, refs.ProjectRepositoriesBound, explaintest.Outline(t, read.plan))
			}
			for _, table := range []string{"issues", "issue_resolved", "pull_request_heads", "delivery_pull_requests", "issue_external_links"} {
				if unkeyed := explaintest.ScansWithoutIndexCondOf(t, read.plan, table); len(unkeyed) > 0 {
					t.Errorf("the read of %s's repositories %s reads %s with no index condition (%s), so its pages follow that table's size:\n%s", project, read.name, table, strings.Join(unkeyed, ", "), explaintest.Outline(t, read.plan))
				}
			}
		}
	}
}

// readCorpusProjectKeys is every project database holds, in key order.
func readCorpusProjectKeys(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select key from projects order by key`)
	if err != nil {
		t.Fatalf("list the corpus's projects: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the corpus's projects: %v", err)
	}
	return keys
}
