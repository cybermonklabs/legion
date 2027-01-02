package storetest

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
)

const (
	// MergeSourcesProject is the project of each issue that SeedMergeSources stores.
	MergeSourcesProject = "MERGE"
	// MergeSourcesChain is the number of a stored pull request that three others merged through, one
	// through the next, whose issues are MERGE-302, MERGE-303 and MERGE-304.
	MergeSourcesChain = 301

	mergeSourcesRepository   = "acme/widgets"
	mergeSourcesRepositoryID = 31
	unrelatedMergesFrom      = 100000
)

type mergeSourcePull struct {
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repository_id"`
	Number       int    `json:"number"`
	Issue        string `json:"issue"`
	Head         string `json:"head"`
	Merge        string `json:"merge"`
	Base         string `json:"base"`
	State        string `json:"state"`
	Attributed   bool   `json:"attributed"`
}

func (p mergeSourcePull) with(change func(*mergeSourcePull)) mergeSourcePull {
	change(&p)
	return p
}

func mergeSourceIssue(number int) string { return MergeSourcesProject + "-" + strconv.Itoa(number) }

func landedPull(number int) mergeSourcePull {
	return mergeSourcePull{
		Repo: mergeSourcesRepository, RepositoryID: mergeSourcesRepositoryID, Number: number, Issue: mergeSourceIssue(number),
		Head: "head-" + strconv.Itoa(number), Merge: "landed-" + strconv.Itoa(number), Base: "main", State: "merged", Attributed: true,
	}
}

func pullMergedThrough(number, joiner int) mergeSourcePull {
	return landedPull(number).with(func(p *mergeSourcePull) { p.Merge = "head-" + strconv.Itoa(joiner) })
}

type mergeSourceCase struct {
	name      string
	pulls     []mergeSourcePull
	delivered map[int][]int
}

func mergeSourceCases() []mergeSourceCase {
	chainOfNine := mergeSourceCase{
		name:      "a chain of nine, of which the walk takes eight steps",
		pulls:     []mergeSourcePull{landedPull(901)},
		delivered: map[int][]int{901: {902, 903, 904, 905, 906, 907, 908, 909}},
	}
	for number := 902; number <= 910; number++ {
		chainOfNine.pulls = append(chainOfNine.pulls, pullMergedThrough(number, number-1))
	}
	return []mergeSourceCase{
		{name: "a pull request that nothing merged through", pulls: []mergeSourcePull{landedPull(101)}},
		{
			name:      "one source",
			pulls:     []mergeSourcePull{landedPull(201), pullMergedThrough(202, 201)},
			delivered: map[int][]int{201: {202}},
		},
		{
			name:      "a chain of three, which delivers at its end alone",
			pulls:     []mergeSourcePull{landedPull(MergeSourcesChain), pullMergedThrough(302, 301), pullMergedThrough(303, 302), pullMergedThrough(304, 303)},
			delivered: map[int][]int{MergeSourcesChain: {302, 303, 304}},
		},
		{
			name: "two pull requests with one head, of which the lower number takes the source",
			pulls: []mergeSourcePull{
				landedPull(401), landedPull(402).with(func(p *mergeSourcePull) { p.Head = "head-401" }), pullMergedThrough(403, 401),
			},
			delivered: map[int][]int{401: {403}},
		},
		{
			name: "a source that closed without a merge",
			pulls: []mergeSourcePull{
				landedPull(501), pullMergedThrough(502, 501).with(func(p *mergeSourcePull) { p.State = "closed" }),
			},
		},
		{
			name: "a source of another base",
			pulls: []mergeSourcePull{
				landedPull(601), pullMergedThrough(602, 601).with(func(p *mergeSourcePull) { p.Base = "release" }),
			},
		},
		{
			name: "pull requests without a repository id",
			pulls: []mergeSourcePull{
				landedPull(701), pullMergedThrough(702, 701).with(func(p *mergeSourcePull) { p.RepositoryID = 0 }),
				landedPull(703).with(func(p *mergeSourcePull) { p.RepositoryID = 0 }),
				pullMergedThrough(704, 703).with(func(p *mergeSourcePull) { p.RepositoryID = 0 }),
			},
		},
		{
			name: "a source of the landed pull request's own issue",
			pulls: []mergeSourcePull{
				landedPull(801), pullMergedThrough(802, 801).with(func(p *mergeSourcePull) { p.Issue = mergeSourceIssue(801) }),
			},
		},
		chainOfNine,
		{
			name: "a source under another name of the repository with its id",
			pulls: []mergeSourcePull{
				landedPull(1001), pullMergedThrough(1002, 1001).with(func(p *mergeSourcePull) { p.Repo = "acme/renamed" }),
			},
		},
		{
			name: "a source under another spelling of the repository's name",
			pulls: []mergeSourcePull{
				landedPull(1101), pullMergedThrough(1102, 1101).with(func(p *mergeSourcePull) { p.Repo = "Acme/Widgets" }),
			},
			delivered: map[int][]int{1101: {1102}},
		},
		{
			name: "a source whose attribution is not complete",
			pulls: []mergeSourcePull{
				landedPull(1201), pullMergedThrough(1202, 1201).with(func(p *mergeSourcePull) { p.Attributed = false }),
			},
		},
		{
			name: "a pull request without a head beside a merge without a commit",
			pulls: []mergeSourcePull{
				landedPull(1301).with(func(p *mergeSourcePull) { p.Head = "" }),
				landedPull(1302).with(func(p *mergeSourcePull) { p.Merge = "" }),
			},
		},
		{
			name:  "two pull requests that each merged as the other's head",
			pulls: []mergeSourcePull{pullMergedThrough(1401, 1402), pullMergedThrough(1402, 1401)},
		},
	}
}

// MergeSources is what each pull request that SeedMergeSources stored delivered by its merge.
type MergeSources struct{ cases []mergeSourceCase }

// SeedMergeSources stores pull requests of one repository that merged through others, in each shape that
// decides which of them a merge delivers, each on an issue of its own unless the shape says otherwise. It
// fails t where store.AttributedPullRequestMergeTargetJoin, asked of every pull request, answers anything
// but what Require then wants of a read that starts at the landed one.
func SeedMergeSources(t testing.TB, pool *store.Pool) MergeSources {
	t.Helper()
	sources := MergeSources{cases: mergeSourceCases()}
	var pulls []mergeSourcePull
	for _, each := range sources.cases {
		pulls = append(pulls, each.pulls...)
	}
	if _, err := pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ($1, 'Merges', 'alice')`, MergeSourcesProject); err != nil {
		t.Fatalf("store the project of the merges: %v", err)
	}
	for _, sql := range []string{
		`insert into issues (key, project_key, number, title, created_by, rank)
			select '` + MergeSourcesProject + `-' || p.number, '` + MergeSourcesProject + `', p.number, 'A merge', '{"kind":"user","id":"alice"}', 'V'
			from jsonb_to_recordset($1::jsonb) as p(number int)`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key,
				attribution_complete, attribution_source, pull_repository_id, pull_request_id)
			select p.repo, p.number, p.head, 'work-' || p.number, p.base, p.state, p.merge, p.issue,
				p.attributed, 'branch', nullif(p.repository_id, 0), 3100000 + p.number
			from jsonb_to_recordset($1::jsonb) as p(repo text, repository_id bigint, number int, issue text, head text, merge text,
				base text, state text, attributed boolean)`,
	} {
		if _, err := pool.Exec(t.Context(), sql, pulls); err != nil {
			t.Fatalf("store the merges: %v\n%s", err, sql)
		}
	}
	rows, err := pool.Query(t.Context(), `select landed.number, h.issue_key from pull_request_heads h `+store.AttributedPullRequestMergeTargetJoin+`
		where landed.issue_key <> h.issue_key order by landed.number, h.issue_key`)
	if err != nil {
		t.Fatalf("walk forward from each pull request: %v", err)
	}
	walked := map[int][]string{}
	var number int
	var issue string
	if _, err := pgx.ForEachRow(rows, []any{&number, &issue}, func() error {
		walked[number] = append(walked[number], issue)
		return nil
	}); err != nil {
		t.Fatalf("walk forward from each pull request: %v", err)
	}
	sources.Require(t, "the forward walk from every pull request", walked)
	return sources
}

// Require fails t for each stored pull request whose issues in got, by its number and in the order of
// their keys, are not the ones that its merge delivered.
func (s MergeSources) Require(t testing.TB, reader string, got map[int][]string) {
	t.Helper()
	left := maps.Clone(got)
	for _, each := range s.cases {
		for _, pull := range each.pulls {
			var want []string
			for _, number := range each.delivered[pull.Number] {
				want = append(want, mergeSourceIssue(number))
			}
			if !slices.Equal(got[pull.Number], want) {
				t.Errorf("%s: %s answers %v for #%d, want %v", each.name, reader, got[pull.Number], pull.Number, want)
			}
			delete(left, pull.Number)
		}
	}
	if len(left) > 0 {
		t.Errorf("%s answers %v for pull requests that were not stored", reader, left)
	}
}

// SeedUnrelatedMerges stores count more merged pull requests of the repository and base of
// SeedMergeSources, each on an issue of its own and none merged through another, and gives the planner
// the statistics of what is then stored. Each issue but the first blocks the one before it, because a
// read of the blockers that a merge delivered could otherwise skip them all by their links.
func SeedUnrelatedMerges(t testing.TB, pool *store.Pool, count int) {
	t.Helper()
	if err := WithoutStatementTimeout(t.Context(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
			select '`+MergeSourcesProject+`-' || $1::int + n, '`+MergeSourcesProject+`', $1::int + n, 'Another merge', '{"kind":"user","id":"alice"}', 'V'
			from generate_series(1, $2::int) n`, unrelatedMergesFrom, count); err != nil {
			return fmt.Errorf("store the issues: %w", err)
		}
		if _, err := tx.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key,
				attribution_complete, attribution_source, pull_repository_id, pull_request_id)
			select $3::text, $1::int + n, md5('head ' || n), 'work-' || n, 'main', 'merged', md5('merge ' || n), '`+MergeSourcesProject+`-' || $1::int + n,
				true, 'branch', $4::bigint, 3100000 + $1::int + n
			from generate_series(1, $2::int) n`, unrelatedMergesFrom, count, mergeSourcesRepository, mergeSourcesRepositoryID); err != nil {
			return fmt.Errorf("store the pull requests: %w", err)
		}
		if _, err := tx.Exec(t.Context(), `insert into issue_links (issue_key, kind, target_key)
			select '`+MergeSourcesProject+`-' || $1::int + n, 'blocked_by', '`+MergeSourcesProject+`-' || $1::int + n + 1
			from generate_series(1, $2::int - 1) n`, unrelatedMergesFrom, count); err != nil {
			return fmt.Errorf("store the links between the issues: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("store %d unrelated merges: %v", count, err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), pool, `analyze issues, issue_links, pull_request_heads`); err != nil {
		t.Fatal(err)
	}
}
