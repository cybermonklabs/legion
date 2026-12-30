package api

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	listCorpusIssues           = 17646
	listCorpusProjects         = 6
	listCorpusPriorities       = 14
	listCorpusAdvancing        = 11225
	listCorpusLargest          = 2977
	listCorpusLargestOpen      = 1286
	listCorpusLargestOwn       = 2970
	listCorpusStated           = 899
	listCorpusLargestStated    = 366
	listCorpusParentedPercent  = 75
	listCorpusFanout           = 5
	listCorpusParentTree       = 10
	listCorpusLeafTree         = 6
	listCorpusRestatedTree     = 3
	listCorpusUnadvancedStated = 25

	listCorpusHeapPagesLeast   = 3300
	listCorpusHeapPagesMost    = 3750
	listCorpusToastPagesLeast  = 11000
	listCorpusToastedRowsLeast = 12000
	listCorpusRowBytesLeast    = 6500
	listCorpusSearchBytesLeast = 5800

	listCorpusCreatedBy = `{"kind":"user","id":"alice","act":{"session":"session-0f2a4c6e8b1d3f57","token_id":"agent-token-4c6e8b1d","scopes":["issues:write","comments:write"]},"origin":{"host":"work-host","cwd":"/work/legion/pkgs"},"proven":true}`
	listCorpusClaimedBy = `{"kind":"session","id":"session-0123456789abcdef","proven":true,"origin":{"host":"work-host-07","cwd":"/work/legion/packages/envoy","session_title":"holds it"},"service":"system:serviceaccount:legion-work:legion-runner"}`
)

var listCorpusIssueColumns = []string{
	"key", "project_key", "number", "title", "status", "parent_key", "created_by",
	"created_at", "updated_at", "closed_at", "rank", "last_seq",
	"labels", "priority", "claimed_by", "claimed_at",
}

var listCorpusTreeWeights = []int{1, 2, 1, 4, 2, 1, 8, 3, 2, 6}

func listCorpusTreeSizes(members, trees int) []int {
	total := 0
	for tree := range trees {
		total += listCorpusTreeWeights[tree%len(listCorpusTreeWeights)]
	}
	sizes := make([]int, trees)
	cut, reached := 0, 0
	for tree := range sizes {
		cut += listCorpusTreeWeights[tree%len(listCorpusTreeWeights)]
		upTo := members * cut / total
		sizes[tree] = upTo - reached
		reached = upTo
	}
	return sizes
}

var listCorpusStatuses = []struct {
	status    string
	thousands int
}{
	{"done", 350}, {"in_progress", 100}, {"todo", 170}, {"backlog", 150}, {"triage", 100},
	{"icebox", 80}, {"needs_review", 20}, {"testing", 20}, {"retro", 10},
}

type listCorpusCensus struct {
	heapPages        int64
	toastPages       int64
	issues           int
	primaryArtifacts int
	rowAvg           float64
	rowP50           int
	rowP90           int
	rowP99           int
	searchAvg        float64
	searchP50        int
	searchP90        int
	searchP99        int
	searchMax        int
	searchOver2000   int
	titleLexemesAvg  float64
	titleAvg         float64
	labelsAvg        float64
	createdByAvg     float64
	claimedByAvg     float64
}

func (c listCorpus) hold(t *testing.T) {
	t.Helper()
	cc := c.census
	if cc.issues != listCorpusIssues {
		t.Fatalf("the list corpus holds %d issues, want %d (%s)", cc.issues, listCorpusIssues, c.String())
	}
	if cc.primaryArtifacts != listCorpusIssues {
		t.Fatalf("the list corpus holds %d primary artifacts, want %d (%s)", cc.primaryArtifacts, listCorpusIssues, c.String())
	}
	if cc.heapPages < listCorpusHeapPagesLeast || cc.heapPages > listCorpusHeapPagesMost {
		t.Fatalf("the list corpus issues table holds %d heap pages, want %d..%d (production 3,512; %s)",
			cc.heapPages, listCorpusHeapPagesLeast, listCorpusHeapPagesMost, c.String())
	}
	if cc.toastPages < listCorpusToastPagesLeast {
		t.Fatalf("the list corpus issues table holds %d TOAST pages, want at least %d (%s)", cc.toastPages, listCorpusToastPagesLeast, c.String())
	}
	if cc.searchOver2000 < listCorpusToastedRowsLeast {
		t.Fatalf("the list corpus holds %d search vectors over 2,000 bytes, want at least %d (%s)", cc.searchOver2000, listCorpusToastedRowsLeast, c.String())
	}
	if cc.rowAvg < listCorpusRowBytesLeast {
		t.Fatalf("the list corpus average whole row is %.0f bytes, want at least %d (production 7,244; %s)", cc.rowAvg, listCorpusRowBytesLeast, c.String())
	}
	if cc.searchAvg < listCorpusSearchBytesLeast {
		t.Fatalf("the list corpus average search vector is %.0f bytes, want at least %d (production 6,418; %s)", cc.searchAvg, listCorpusSearchBytesLeast, c.String())
	}
}

type listCorpus struct {
	database   *store.Store
	priorities []string
	gone       string
	parents    []string
	start      time.Time
	done       int
	parented   int
	stating    int
	trees      int
	depth      int
	census     listCorpusCensus
}

func (c listCorpus) String() string {
	return fmt.Sprintf("corpus: %d issues over %d projects, %d done and %d with a parent; %d live priorities and 1 gone; "+
		"%d issues advancing a live priority, %d of them stating one of their own over %d trees at most %d levels deep; "+
		"%d under %s, the largest, %d of them open; %d primary artifacts; "+
		"issues %d heap pages and %d TOAST pages, whole row avg %.0f (p50 %d, p90 %d, p99 %d) B, "+
		"search avg %.0f (p50 %d, p90 %d, p99 %d, max %d; %d/%d > 2000 B), "+
		"title_lexemes %.0f, title %.0f, labels %.0f, created_by %.0f, claimed_by %.0f B",
		listCorpusIssues, listCorpusProjects, c.done, c.parented, listCorpusPriorities,
		listCorpusAdvancing, c.stating, c.trees, c.depth, listCorpusLargest, c.priorities[0], listCorpusLargestOpen,
		c.census.primaryArtifacts, c.census.heapPages, c.census.toastPages,
		c.census.rowAvg, c.census.rowP50, c.census.rowP90, c.census.rowP99,
		c.census.searchAvg, c.census.searchP50, c.census.searchP90, c.census.searchP99, c.census.searchMax,
		c.census.searchOver2000, c.census.issues,
		c.census.titleLexemesAvg, c.census.titleAvg, c.census.labelsAvg, c.census.createdByAvg, c.census.claimedByAvg)
}

func listCorpusStatus(place int, open bool) string {
	total := 0
	for _, share := range listCorpusStatuses {
		if !open || share.status != "done" {
			total += share.thousands
		}
	}
	drawn, reach := place*7919%total, 0
	for _, share := range listCorpusStatuses {
		if open && share.status == "done" {
			continue
		}
		reach += share.thousands
		if drawn < reach {
			return share.status
		}
	}
	panic("the status shares do not reach their total")
}

const listCorpusTemplate = "the priority issue list corpus of production's counts and widths (writeListCorpus)"

var listCorpusBuilt listCorpus

var listCorpusFilled = corpusFilled(listCorpusTemplate, writeListCorpus)

func seedListCorpus(t *testing.T) listCorpus {
	t.Helper()
	database := storetest.OpenFilled(t, listCorpusFilled)
	corpus := listCorpusBuilt
	corpus.database = database
	corpus.hold(t)
	return corpus
}

const listCorpusAnalyzedAfter = 1000

func writeListCorpus(t testing.TB, database *store.Store) error {
	t.Helper()
	probeBegan := time.Now()
	probeCalls := 0
	probe := func(kind, phase string) func() {
		probeCalls++
		call := probeCalls
		t.Logf("list corpus startup call=%d kind=%s phase=%q event=begin since_start=%s", call, kind, phase, time.Since(probeBegan))
		began := time.Now()
		return func() {
			t.Logf("list corpus startup call=%d kind=%s phase=%q event=end duration=%s since_start=%s", call, kind, phase, time.Since(began), time.Since(probeBegan))
		}
	}
	defer func() {
		t.Logf("list corpus startup event=return calls=%d duration=%s", probeCalls, time.Since(probeBegan))
	}()
	ctx := context.Background()
	phaseEnded := probe("helper", "hold counted relations")
	holdSpeedCorpusStill(t, database)
	phaseEnded()

	start := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	corpus := listCorpus{gone: "priority-gone", start: start}
	for index := range listCorpusPriorities {
		corpus.priorities = append(corpus.priorities, fmt.Sprintf("priority-%02d", index+1))
	}

	projects := make([]string, listCorpusProjects)
	numbers := make([]int, listCorpusProjects)
	for index := range projects {
		projects[index] = fmt.Sprintf("PRD%02d", index+1)
	}
	keys := make([]string, listCorpusIssues)
	for place := range keys {
		project := place % listCorpusProjects
		numbers[project]++
		keys[place] = seededIssueKey(projects[project], numbers[project])
	}
	var advancing, unadvanced []int
	for place := range listCorpusIssues {
		if (place+1)*listCorpusAdvancing/listCorpusIssues > place*listCorpusAdvancing/listCorpusIssues {
			advancing = append(advancing, place)
		} else {
			unadvanced = append(unadvanced, place)
		}
	}
	if len(advancing) != listCorpusAdvancing {
		return fmt.Errorf("the corpus spreads %d issues advancing a priority, want %d", len(advancing), listCorpusAdvancing)
	}

	parents := make(map[int]int, listCorpusIssues)
	members := make([][]int, listCorpusPriorities)
	rest := 0
	for order, place := range advancing {
		if (order+1)*listCorpusLargestOwn/listCorpusAdvancing > order*listCorpusLargestOwn/listCorpusAdvancing {
			members[0] = append(members[0], place)
			continue
		}
		other := 1 + rest%(listCorpusPriorities-1)
		members[other] = append(members[other], place)
		rest++
	}
	if len(members[0]) != listCorpusLargestOwn {
		return fmt.Errorf("priority-01 takes %d of the advancing places, want %d", len(members[0]), listCorpusLargestOwn)
	}
	doubled := listCorpusLargest - len(members[0])
	underLargest := make(map[int]bool, listCorpusLargest)
	for _, place := range members[0] {
		underLargest[place] = true
	}
	if doubled < 1 || doubled >= listCorpusPriorities {
		return fmt.Errorf("priority-01 holds %d issues of its own, so %d leaves of other priorities would bring it to %d", len(members[0]), doubled, listCorpusLargest)
	}
	otherRoots := listCorpusStated - listCorpusLargestStated - (listCorpusPriorities - 1)
	at := start.Add(-time.Hour)
	tuples := [][]any{}
	for priority, group := range members {
		roots := listCorpusLargestStated - doubled - 1
		if priority > 0 {
			roots = otherRoots / (listCorpusPriorities - 1)
			if priority-1 < otherRoots%(listCorpusPriorities-1) {
				roots++
			}
		}
		sizes := listCorpusTreeSizes(len(group), roots)
		if slices.Min(sizes) < 1 {
			return fmt.Errorf("%s's %d issues cannot be cut into %d trees of at least one issue", corpus.priorities[priority], len(group), roots)
		}
		stated, restated, first := false, false, 0
		for _, size := range sizes {
			heap := group[first : first+size]
			first += size
			root := keys[heap[0]]
			if corpus.trees%29 == 28 {
				other := corpus.priorities[(priority+1)%listCorpusPriorities]
				tuples = append(tuples, seededAdvancesTuple(root, other, at), retractedAdvancesTuple(root, other, at))
			}
			tuples = append(tuples, seededAdvancesTuple(root, corpus.priorities[priority], at))
			corpus.trees++
			corpus.stating++
			for position := 1; position < size; position++ {
				parents[heap[position]] = heap[(position-1)/listCorpusFanout]
				level := 0
				for above := position; above > 0; above = (above - 1) / listCorpusFanout {
					level++
				}
				corpus.depth = max(corpus.depth, level)
			}
			if priority == 0 && size >= listCorpusParentTree && len(corpus.parents) == 0 {
				corpus.parents = append(corpus.parents, root)
			}
			if priority >= 1 && priority <= doubled && !stated && size >= listCorpusLeafTree {
				leaf := heap[size-1]
				tuples = append(tuples, seededAdvancesTuple(keys[leaf], corpus.priorities[0], at))
				underLargest[leaf] = true
				corpus.stating++
				stated = true
			}
			if !restated && size >= listCorpusRestatedTree {
				tuples = append(tuples, seededAdvancesTuple(keys[heap[size-2]], corpus.priorities[priority], at))
				corpus.stating++
				restated = true
			}
		}
		if priority >= 1 && priority <= doubled && !stated {
			return fmt.Errorf("%s has no tree of %d issues to put a leaf stating %s in", corpus.priorities[priority], listCorpusLeafTree, corpus.priorities[0])
		}
	}
	if len(underLargest) != listCorpusLargest {
		return fmt.Errorf("%d issues are under %s, want %d", len(underLargest), corpus.priorities[0], listCorpusLargest)
	}
	if corpus.stating != listCorpusStated {
		return fmt.Errorf("%d issues state a relation of their own, want %d", corpus.stating, listCorpusStated)
	}
	largestPlaces := make([]int, 0, len(underLargest))
	for place := range underLargest {
		largestPlaces = append(largestPlaces, place)
	}
	slices.Sort(largestPlaces)
	openUnderLargest := make(map[int]bool, listCorpusLargestOpen)
	for index, place := range largestPlaces {
		if (index+1)*listCorpusLargestOpen/listCorpusLargest > index*listCorpusLargestOpen/listCorpusLargest {
			openUnderLargest[place] = true
		}
	}
	if len(openUnderLargest) != listCorpusLargestOpen {
		return fmt.Errorf("%d issues under %s are open, want %d", len(openUnderLargest), corpus.priorities[0], listCorpusLargestOpen)
	}

	children := listCorpusIssues*listCorpusParentedPercent/100 - (listCorpusAdvancing - corpus.trees)
	roots := len(unadvanced) - children
	if children < 1 || roots < 1 {
		return fmt.Errorf("the issues advancing none are %d, too few for %d of them to hang under the others", len(unadvanced), children)
	}
	for order := roots; order < len(unadvanced); order++ {
		parents[unadvanced[order]] = unadvanced[order-roots]
	}
	corpus.parents = append(corpus.parents, keys[unadvanced[0]])
	for order := range listCorpusUnadvancedStated {
		gone, retracted := keys[unadvanced[2*order*roots/(2*listCorpusUnadvancedStated)]], keys[unadvanced[(2*order+1)*roots/(2*listCorpusUnadvancedStated)]]
		live := corpus.priorities[order%listCorpusPriorities]
		tuples = append(tuples, seededAdvancesTuple(gone, corpus.gone, at),
			seededAdvancesTuple(retracted, live, at), retractedAdvancesTuple(retracted, live, at))
	}

	issues := make([][]any, 0, listCorpusIssues)
	clear(numbers)
	for place, key := range keys {
		project := place % listCorpusProjects
		numbers[project]++
		num := numbers[project]
		status := listCorpusStatus(place, openUnderLargest[place])
		if underLargest[place] && !openUnderLargest[place] {
			status = "done"
		}
		made := start.Add(time.Duration(place) * time.Minute)
		var parent *string
		if above, found := parents[place]; found {
			parent = &keys[above]
			corpus.parented++
		}
		var closed *time.Time
		if status == "done" {
			closing := made.Add(time.Hour)
			closed = &closing
			corpus.done++
		}
		labels := []string{}
		if num%5 == 0 {
			labels = []string{"Alpha"}
		} else if num%7 == 0 {
			labels = []string{"beta", "ALPHA"}
		}
		var priority *int16
		if num%4 != 3 {
			p := int16(num % 4)
			priority = &p
		}
		var claimedBy *string
		var claimedAt *time.Time
		if closed == nil && num%13 == 0 {
			cb := listCorpusClaimedBy
			ca := made
			claimedBy, claimedAt = &cb, &ca
		}
		title := fmt.Sprintf("Item %05d: align the schema and the query plans for the worker queues of lock rules, rank order and the priority list metrics", place)
		issues = append(issues, []any{
			key, projects[project], num, title, status, parent, listCorpusCreatedBy,
			made, made, closed, seededRank(place), 0,
			labels, priority, claimedBy, claimedAt,
		})
	}

	priorityRows := make([][]any, 0, listCorpusPriorities+1)
	for index, id := range corpus.priorities {
		priorityRows = append(priorityRows, seededPriorityNode(t, id, fmt.Sprintf("Priority %02d", index+1),
			"What this priority is for.", "alice", fmt.Sprintf("s%02d", index), at))
	}
	gone := seededPriorityNode(t, corpus.gone, "A priority that is gone", "What it was for.", "alice", "z99", at)
	gone[slices.Index(seededNodeColumns, "state")] = prioritystore.StateGone
	priorityRows = append(priorityRows, gone)

	projectRows := make([][]any, 0, listCorpusProjects)
	for index, key := range projects {
		projectRows = append(projectRows, seededProject(key, numbers[index], at))
	}

	var searchIndex string
	phaseEnded = probe("query_row", "read search index definition")
	if err := database.Pool.QueryRow(ctx, `select pg_get_indexdef('issues_search'::regclass)`).Scan(&searchIndex); err != nil {
		return fmt.Errorf("read the definition of issues_search: %w", err)
	}
	phaseEnded()
	for index, stmt := range []string{
		`create index list_corpus_search_written on issues ((search is null))`,
		`drop index issues_search`,
	} {
		phaseEnded = probe("exec", fmt.Sprintf("substitute search index statement %d", index+1))
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("stand an index of search in for issues_search while the issues are written: %w", err)
		}
		phaseEnded()
	}

	for index, stmt := range []string{
		`alter table issues disable trigger issues_priority_members_insert`,
		`alter table issues disable trigger issues_issue_resolved_insert`,
		`alter table priority_tuples disable trigger priority_tuples_priority_members`,
	} {
		phaseEnded = probe("exec", fmt.Sprintf("disable projection trigger statement %d", index+1))
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("pause the projections' triggers for bulk seed: %w", err)
		}
		phaseEnded()
	}
	phaseEnded = probe("copy_helper", "copy projects")
	copySeededRows(t, database, "projects", seededProjectColumns, projectRows)
	phaseEnded()
	phaseEnded = probe("copy_helper", "copy first 1000 issues")
	copySeededRows(t, database, "issues", listCorpusIssueColumns, issues[:listCorpusAnalyzedAfter])
	phaseEnded()
	phaseEnded = probe("exec", "analyze embeddings after first 1000 issues")
	if _, err := database.Pool.Exec(ctx, `analyze embeddings`); err != nil {
		return fmt.Errorf("analyze embeddings after the first %d issues: %w", listCorpusAnalyzedAfter, err)
	}
	phaseEnded()
	phaseEnded = probe("copy_helper", "copy remaining issues")
	copySeededRows(t, database, "issues", listCorpusIssueColumns, issues[listCorpusAnalyzedAfter:])
	phaseEnded()
	phaseEnded = probe("copy_helper", "copy priority nodes")
	copySeededRows(t, database, "priority_nodes", seededNodeColumns, priorityRows)
	phaseEnded()
	phaseEnded = probe("copy_helper", "copy priority tuples")
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, tuples)
	phaseEnded()
	for index, stmt := range []string{
		`alter table issues enable trigger issues_priority_members_insert`,
		`alter table issues enable trigger issues_issue_resolved_insert`,
		`alter table priority_tuples enable trigger priority_tuples_priority_members`,
	} {
		phaseEnded = probe("exec", fmt.Sprintf("enable projection trigger statement %d", index+1))
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("re-enable the projections' triggers after bulk seed: %w", err)
		}
		phaseEnded()
	}
	phaseEnded = probe("helper", "fill priority members fields and order")
	fillPriorityMembers(t, database)
	phaseEnded()
	phaseEnded = probe("helper", "fill issue resolved")
	fillIssueResolved(t, database)
	phaseEnded()

	phaseEnded = probe("transaction_helper", "write widths artifacts pins and blockers")
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		for index, statement := range []string{
			`with buckets(lo, hi, lexemes, positions) as (
				values
					(2400,  2765,   20, 30),
					(2765,  4000,   25, 34),
					(4000,  5000,   30, 40),
					(5000,  6000,   35, 43),
					(6000,  7000,   44, 48),
					(7000,  8000,   54, 57),
					(8000,  9000,   72, 69),
					(9000,  9300,   80, 73),
					(9300,  9600,  100, 96),
					(9600,  9900, 1788,  2),
					(9900,  9960, 3052,  2),
					(9960,  9990, 4738,  2),
					(9990, 10000, 8114,  2)
			), vectors as materialized (
				select b.lo, b.hi, (
					select string_agg(substr(md5('list-corpus lexeme/' || n), 1, 10) || ':' ||
						(select string_agg((n + (j - 1) * b.lexemes)::text, ',')
						 from generate_series(1, b.positions) j), ' ')
					from generate_series(1, b.lexemes) n
				)::tsvector as spec
				from buckets b
			), assigned as (
				select i.key,
				       ((('x' || substr(md5('list-corpus width/' || i.key), 1, 8))::bit(32)::bigint & 2147483647) % 10000) as slot
				from issues i
			)
			update issues i set
				search = i.search || setweight(v.spec, 'C')
			from assigned a
			join vectors v on a.slot >= v.lo and a.slot < v.hi
			where i.key = a.key`,
			searchIndex,
			`drop index list_corpus_search_written`,
			`insert into artifacts (id, project_key, issue_key, slug, name, kind, is_primary, created_by, created_at)
				select md5('list-corpus spec/' || key)::uuid, project_key, key, 'spec', 'spec.md', 'doc', true, created_by, created_at
				from issues`,
			`insert into user_issue_state (login, issue_key, pinned)
				select 'alice', key, number % 11 = 0 from issues where number % 11 in (0, 5)`,
			`insert into issue_links (issue_key, kind, target_key)
				select i.key, 'blocked_by', b.key from issues i
				join issues b on b.project_key = i.project_key and b.number = i.number - 1
				where i.number % 13 = 0`,
		} {
			statementEnded := probe("exec", fmt.Sprintf("widths artifacts pins and blockers statement %d bytes %d", index+1, len(statement)))
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
			statementEnded()
		}
		return nil
	}); err != nil {
		return fmt.Errorf("write the corpus's widths, artifacts, pins and blockers: %w", err)
	}
	phaseEnded()
	phaseEnded = probe("helper", "settle counted relations")
	settleSpeedCorpus(t, database)
	phaseEnded()

	live := 0
	phaseEnded = probe("query_row", "count live priorities")
	if err := database.Pool.QueryRow(ctx, `select count(*) from priority_nodes where state = 'live'`).Scan(&live); err != nil {
		return fmt.Errorf("count the corpus's live priorities: %w", err)
	}
	phaseEnded()
	if live != listCorpusPriorities {
		return fmt.Errorf("the corpus holds %d live priorities, want %d", live, listCorpusPriorities)
	}
	phaseEnded = probe("query_row", "read physical census")
	if err := database.Pool.QueryRow(ctx, `
		select
			c.relpages::bigint,
			coalesce(s.relpages, 0)::bigint,
			(select count(*) from issues)::int,
			(select count(*) from artifacts where is_primary)::int,
			(select avg(pg_column_size(i.*))::float8 from issues i),
			(select percentile_disc(0.5) within group (order by pg_column_size(i.*)) from issues i)::int,
			(select percentile_disc(0.9) within group (order by pg_column_size(i.*)) from issues i)::int,
			(select percentile_disc(0.99) within group (order by pg_column_size(i.*)) from issues i)::int,
			(select avg(pg_column_size(search))::float8 from issues),
			(select percentile_disc(0.5) within group (order by pg_column_size(search)) from issues)::int,
			(select percentile_disc(0.9) within group (order by pg_column_size(search)) from issues)::int,
			(select percentile_disc(0.99) within group (order by pg_column_size(search)) from issues)::int,
			(select max(pg_column_size(search)) from issues)::int,
			(select count(*) filter (where pg_column_size(search) > 2000) from issues)::int,
			(select avg(pg_column_size(title_lexemes))::float8 from issues),
			(select avg(pg_column_size(title))::float8 from issues),
			(select avg(pg_column_size(labels))::float8 from issues),
			(select avg(pg_column_size(created_by))::float8 from issues),
			(select avg(coalesce(pg_column_size(claimed_by), 0))::float8 from issues)
		from pg_class c left join pg_class s on s.oid = c.reltoastrelid
		where c.oid = 'issues'::regclass`).Scan(
		&corpus.census.heapPages, &corpus.census.toastPages,
		&corpus.census.issues, &corpus.census.primaryArtifacts,
		&corpus.census.rowAvg, &corpus.census.rowP50, &corpus.census.rowP90, &corpus.census.rowP99,
		&corpus.census.searchAvg, &corpus.census.searchP50, &corpus.census.searchP90, &corpus.census.searchP99,
		&corpus.census.searchMax, &corpus.census.searchOver2000,
		&corpus.census.titleLexemesAvg, &corpus.census.titleAvg, &corpus.census.labelsAvg,
		&corpus.census.createdByAvg, &corpus.census.claimedByAvg,
	); err != nil {
		return fmt.Errorf("read the list corpus census: %w", err)
	}
	phaseEnded()
	listCorpusBuilt = corpus
	return nil
}
