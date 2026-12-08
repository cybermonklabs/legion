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

// How the corpus a priority's issue list is measured and compared over is built
// (TestAPriorityListAnswersWithinItsBoundOnEveryPlan, TestAPriorityListAnswersAsTheMergeBaseAnswers,
// TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheFill,
// TestNoListingRequestReadsMoreOnTheGenericPlan, TestNoListingShapeReadsMoreThanMainsText).
// It is a file of its own for the reason priority_speed_seed_test.go is: none of it is a reading.
//
// The corpus holds production's counts and row widths: 17,646 issues, 14 live priorities, 11,225
// issues that advance one, and 1,286 open issues under the largest, of the 2,977 issues under it,
// with a primary spec artifact per issue and production's column widths (whole row avg ~7,244 B,
// search tsvector avg ~6,418 B with ~72% over 2,000 B TOASTed out of line, title ~128 B,
// title_lexemes ~177 B, labels ~22 B, created_by ~270 B, claimed_by ~12 B, and ~3,512 heap pages
// after the update pass). Every row is written deterministically: an issue's project, status,
// parent, relations and search-vector bucket follow from its place or key, so every run builds
// the same database.
//
//   - Issue n (from 0) is in project PRD0(n % 6 + 1), was made n minutes after the corpus's start,
//     and stands in the status its place draws from production's shares (listCorpusStatuses),
//     each done issue closed an hour after it was made. Of the 2,977 issues under priority-01, an
//     even spread in place order of 1,286 is open and draws from the open statuses' shares alone,
//     and the other 1,691 are done.
//   - The issues that advance a priority are an even spread of 11,225 places. Priority-01 takes an
//     even spread of 2,970 of them, and the k-th of the rest belongs to priority k % 13 + 2, so
//     each other priority holds ~635. 899 issues state an `advances` relation of their own
//     (listCorpusStated), 366 of them to priority-01 (listCorpusLargestStated). Each priority's
//     issues, in order, are cut into trees whose sizes repeat listCorpusTreeWeights: 358 trees for
//     priority-01 and 40 for each other priority, and the root of a tree states its priority.
//     A tree is a heap of fan-out 5: each issue hangs under the one at (position-1)/5, so the
//     trees reach three levels down and the issues below a root inherit.
//   - In the first tree of at least 3 issues of each priority the issue before the last restates
//     the priority it inherits, a relation that an issue above carries (14 relations), which
//     `own=true` leaves out.
//   - One leaf, the last issue of the first tree of at least 6 issues of each of priority-02 to
//     priority-08, states priority-01 beside the priority it inherits: that brings priority-01 to
//     2,977 issues and to 366 relations.
//   - The root of every 29th tree first asserts and then retracts the next priority, which it
//     therefore does not advance, as 31 of production's seeds do.
//   - Of the 6,421 issues that advance none, as many hang under another of them as bring the
//     corpus to production's 75% with a parent. 25 of their roots state a relation to a priority
//     that is gone, and 25 others assert and retract one to a live priority, so all of them and
//     the issues below them still advance none.
//   - Every fifth issue of a project carries the label Alpha and every seventh beta and ALPHA, an
//     issue's priority is its number % 4 (3 being none), alice pins every eleventh issue and
//     holds an unpinned row on every eleventh but five, every thirteenth issue is blocked by the
//     one before it, and every issue holds a primary doc artifact: so the comparison's filters and
//     joins each have something to cut and attach.
const (
	listCorpusIssues     = 17646
	listCorpusProjects   = 6
	listCorpusPriorities = 14
	listCorpusAdvancing  = 11225
	listCorpusLargest    = 2977
	// listCorpusLargestOpen is how many of the listCorpusLargest issues under priority-01 are
	// open, and listCorpusLargestOwn how many of the advancing places it takes as its own: the
	// leaves of seven other priorities that state it bring it to listCorpusLargest.
	listCorpusLargestOpen = 1286
	listCorpusLargestOwn  = 2970
	// listCorpusStated is how many issues state an `advances` relation of their own, each to one
	// live priority (production's 899), and listCorpusLargestStated how many of those relations
	// name priority-01: the roots of its 358 trees, its one restating leaf and the leaves of seven
	// other priorities.
	listCorpusStated        = 899
	listCorpusLargestStated = 366
	// listCorpusParentedPercent is the share of the corpus's issues that have a parent.
	listCorpusParentedPercent = 75
	// listCorpusFanout is how many issues hang under each issue of a tree: the issue at position p
	// of a tree (0 is the root) hangs under the one at (p-1)/listCorpusFanout. listCorpusParentTree
	// is the size of the smallest tree whose root the comparison filters by, and
	// listCorpusLeafTree the smallest whose last issue states priority-01 beside the priority it
	// inherits.
	listCorpusFanout       = 5
	listCorpusParentTree   = 10
	listCorpusLeafTree     = 6
	listCorpusRestatedTree = 3
	// listCorpusUnadvancedStated is how many roots of the issues advancing none state a relation
	// to the gone priority, and as many again assert and retract one to a live priority.
	listCorpusUnadvancedStated = 25

	// Width and page bounds held by listCorpus.hold: production holds 3,512 heap pages for
	// 17,646 issues, ~12,766 of 17,646 search vectors over 2,000 bytes (TOASTed out of line), whole
	// row avg 7,244 bytes and search avg 6,418 bytes.
	listCorpusHeapPagesLeast   = 3300
	listCorpusHeapPagesMost    = 3750
	listCorpusToastPagesLeast  = 11000
	listCorpusToastedRowsLeast = 12000
	listCorpusRowBytesLeast    = 6500
	listCorpusSearchBytesLeast = 5800

	// Production-width actors for created_by (~270 B) and claimed_by (~12 B avg across all rows).
	listCorpusCreatedBy = `{"kind":"user","id":"alice","act":{"session":"session-0f2a4c6e8b1d3f57","token_id":"agent-token-4c6e8b1d","scopes":["issues:write","comments:write"]},"origin":{"host":"work-host","cwd":"/work/legion/pkgs"},"proven":true}`
	listCorpusClaimedBy = `{"kind":"session","id":"session-0123456789abcdef","proven":true,"origin":{"host":"work-host-07","cwd":"/work/legion/packages/envoy","session_title":"holds it"},"service":"system:serviceaccount:legion-work:legion-runner"}`
)

// listCorpusIssueColumns extends seededIssueColumns with labels, priority, claimed_by and
// claimed_at so COPY writes every non-search column once and the follow-up UPDATE rewrites only
// the wide-search rows, landing the heap right near production's 3,512 pages.
var listCorpusIssueColumns = []string{
	"key", "project_key", "number", "title", "status", "parent_key", "created_by",
	"created_at", "updated_at", "closed_at", "rank", "last_seq",
	"labels", "priority", "claimed_by", "claimed_at",
}

// listCorpusTreeWeights are the relative sizes of a priority's trees, repeated in order.
var listCorpusTreeWeights = []int{1, 2, 1, 4, 2, 1, 8, 3, 2, 6}

// listCorpusTreeSizes cuts members issues into trees trees by the weights of
// listCorpusTreeWeights, each tree taking the share of members its weight is of the whole.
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

// listCorpusStatuses are production's shares of the statuses, in thousandths: an issue's place
// times a prime, modulo 1,000, picks the first status whose running total it is below.
var listCorpusStatuses = []struct {
	status    string
	thousands int
}{
	{"done", 350}, {"in_progress", 100}, {"todo", 170}, {"backlog", 150}, {"triage", 100},
	{"icebox", 80}, {"needs_review", 20}, {"testing", 20}, {"retro", 10},
}

// listCorpusCensus holds the physical table and column-width figures read back from the settled
// corpus, so every test reports and holds them against production's shape.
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

// listCorpus is the corpus as the listing tests address it: its database, the live priorities with
// the largest first, the gone one, the parents the comparison filters by, the moments its issues
// were made at, and the counts and widths its first line reports.
type listCorpus struct {
	database   *store.Store
	priorities []string
	gone       string
	// parents are the root of priority-01's first tree of at least listCorpusParentTree issues and
	// the first root of the issues advancing none, each with issues below it.
	parents []string
	// start is the moment the corpus's first issue was made; issue n was made n minutes later.
	start    time.Time
	done     int
	parented int
	stating  int
	trees    int
	depth    int
	census   listCorpusCensus
}

// String is the corpus's own report, which each test prints as its first line.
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

// listCorpusStatus is the status the issue at place stands in: open alone draws from the open
// statuses' shares only.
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

// listCorpusTemplate starts from the migrated schema and builds the base corpus once per binary.
// Its metadata is published before OpenBuilt returns any clone.
func listCorpusTemplate(t *testing.T) storetest.Built {
	t.Helper()
	return storetest.Built{
		Key: "the priority issue list corpus of production's counts and widths (buildListCorpus)",
		Build: func(ctx context.Context, databaseURL string) error {
			database, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the list corpus template: %w", err)
			}
			defer database.Pool.Close()
			return buildListCorpus(t, database)
		},
	}
}

// listCorpusBuilt is the base template's metadata and census, written once by its build.
var listCorpusBuilt listCorpus

// seedListCorpus returns a fresh database clone holding the corpus, settled and held to its counts
// and physical widths.
func seedListCorpus(t *testing.T) listCorpus {
	t.Helper()
	database := storetest.OpenBuilt(t, listCorpusTemplate(t))
	corpus := listCorpusBuilt
	corpus.database = database
	corpus.hold(t)
	return corpus
}

// seedAttachedListCorpus clones completed component attachments as well as the base corpus.
// A mutating caller gets a private full clone, not the database its read-only siblings share.
func seedAttachedListCorpus(t *testing.T) listCorpus {
	t.Helper()
	base := listCorpusTemplate(t)
	database := storetest.OpenBuilt(t, storetest.Built{
		Key:  "the priority issue list corpus with component attachments (attachListCorpusComponents)",
		From: &base,
		Build: func(ctx context.Context, databaseURL string) error {
			attached, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the attached list corpus template: %w", err)
			}
			defer attached.Pool.Close()
			corpus := listCorpusBuilt
			corpus.database = attached
			attachListCorpusComponents(t, corpus)
			return nil
		},
	})
	corpus := listCorpusBuilt
	corpus.database = database
	corpus.hold(t)
	return corpus
}

// buildListCorpus writes only fixture rows into an already-migrated store.
func buildListCorpus(t *testing.T, database *store.Store) error {
	t.Helper()
	ctx := context.Background()
	began := time.Now()
	phaseStarted := began
	logPhase := func(phase string) {
		t.Logf("the list corpus's build: %s took %s", phase, time.Since(phaseStarted).Round(time.Millisecond))
		phaseStarted = time.Now()
	}
	// The migrated template disables these options; the corpus keeps the table and TOAST
	// defaults that its width and page census measures.
	if _, err := database.Pool.Exec(ctx, `alter table embeddings reset (autovacuum_enabled, toast.autovacuum_enabled)`); err != nil {
		return fmt.Errorf("restore the corpus's embeddings autovacuum options: %w", err)
	}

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
	// Priority-01's relations are its roots, its one restating leaf and the leaves of the others
	// that state it; the other priorities share the rest of the relations in equal numbers, their
	// roots and one restating leaf each.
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
		// Production's title averages 128 B and its title_lexemes (issues_search's trigger) 177 B: a
		// title of 15 lexemes, which the English configuration's stop words pad to 126 characters.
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

	logPhase("the autovacuum options and deterministic source rows")

	// Keep title/search generation, constraints, indexes and production coverage computation.
	// Only the row wrappers replaced by bulk writes and the projections rebuilt by the fills
	// are paused. Their catalog changes and every source write roll back together on failure.
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin the list corpus's source writes: %w", err)
	}
	defer tx.Rollback(ctx)
	triggers := []struct{ table, name string }{
		{"issues", "issues_embeddings_enqueue"},
		{"issues", "issues_search_term_queue"},
		{"issues", "issues_search_items_queue"},
		{"issues", "search_coverage_issues_rows"},
		{"issues", "issues_priority_members_insert"},
		{"issues", "issues_issue_resolved_insert"},
		{"issues", "issues_priority_members_insert_exclusive"},
		{"issues", "issues_issue_resolved_insert_exclusive"},
		{"priority_tuples", "priority_tuples_priority_members"},
		{"priority_tuples", "priority_tuples_priority_members_exclusive"},
	}
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, "alter table public."+trigger.table+" disable trigger "+trigger.name); err != nil {
			return fmt.Errorf("pause %s for the list corpus's source writes: %w", trigger.name, err)
		}
	}
	for _, copied := range []struct {
		table   string
		columns []string
		rows    [][]any
	}{
		{"projects", seededProjectColumns, projectRows},
		{"issues", listCorpusIssueColumns, issues},
		{"priority_nodes", seededNodeColumns, priorityRows},
		{"priority_tuples", seededTupleColumns, tuples},
	} {
		landed, err := tx.CopyFrom(ctx, pgx.Identifier{copied.table}, copied.columns, pgx.CopyFromRows(copied.rows))
		if err != nil {
			return fmt.Errorf("copy %d rows into %s: %w", len(copied.rows), copied.table, err)
		}
		if landed != int64(len(copied.rows)) {
			return fmt.Errorf("%d of %d rows landed in %s", landed, len(copied.rows), copied.table)
		}
	}
	// No primary artifact exists yet, so the issue's embedding text is its title. Leave every
	// other insertion default and both embeddings coverage triggers in place: the transition
	// trigger refreshes every issue with its real embedding xmin and emits its coverage delta.
	for _, statement := range []string{
		`insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
			select 'issue', i.key, issue_embedding_text(i.title, null),
			       encode(sha256(convert_to(issue_embedding_text(i.title, null), 'UTF8')), 'hex'), i.project_key
			from issues i`,
		`insert into search_term_queue (kind, issue_key, old_search)
			select 'issue', key, null from issues order by created_at`,
		`insert into search_items_queue (kind, item_id)
			select 'issue', key from issues order by created_at`,
		`select pg_notify('dispatch_embeddings', '')`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("write the list corpus's embeddings and initial queues: %w", err)
		}
	}
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, "alter table public."+trigger.table+" enable trigger "+trigger.name); err != nil {
			return fmt.Errorf("re-enable %s after the list corpus's source writes: %w", trigger.name, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the list corpus's source writes: %w", err)
	}
	logPhase("the source transaction, embeddings, coverage and initial queues")
	fillPriorityMembers(t, database)
	fillIssueResolved(t, database)
	logPhase("the membership, membership-fields and resolved fills")

	// Populate search tsvectors matching production's spread (avg 6,418 B, p50 3,136, p90 13,238,
	// p99 61,292, max 162,532; ~72.35% > 2,000 B TOASTed out of line). The bottom 24% keep the
	// ~300 B vector issues_search built on COPY; updating the upper 76% leaves their first COPY
	// versions dead, landing issues right near production's 3,512 heap pages with TOAST pages once
	// vacuumed and analyzed. Also seed one primary doc artifact per issue so spec resolution
	// exercises artifacts_one_primary as production does.
	widthTx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin the list corpus's width writes: %w", err)
	}
	defer widthTx.Rollback(ctx)
	for _, trigger := range []string{"issues_search_term_queue", "issues_search_items_queue"} {
		if _, err := widthTx.Exec(ctx, "alter table public.issues disable trigger "+trigger); err != nil {
			return fmt.Errorf("pause %s for the list corpus's width writes: %w", trigger, err)
		}
	}
	if _, err := widthTx.Exec(ctx, `with buckets(lo, hi, lexemes, positions) as (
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
		), assigned as materialized (
			-- Keep the narrow vector before UPDATE for the term queue's subtraction.
			select i.key, i.search as old_search,
			       ((('x' || substr(md5('list-corpus width/' || i.key), 1, 8))::bit(32)::bigint & 2147483647) % 10000) as slot
			from issues i
		), widened as (
			update issues i set
				search = i.search || setweight(v.spec, 'C')
			from assigned a
			join vectors v on a.slot >= v.lo and a.slot < v.hi
			where i.key = a.key
			returning i.key, a.old_search
		), terms as (
			insert into search_term_queue (kind, issue_key, old_search)
			select 'issue', key, coalesce(old_search, ''::tsvector) from widened
		)
		insert into search_items_queue (kind, item_id)
		select 'issue', key from widened`); err != nil {
		return fmt.Errorf("write the list corpus's widths and their queue rows: %w", err)
	}
	for _, trigger := range []string{"issues_search_term_queue", "issues_search_items_queue"} {
		if _, err := widthTx.Exec(ctx, "alter table public.issues enable trigger "+trigger); err != nil {
			return fmt.Errorf("re-enable %s after the list corpus's width writes: %w", trigger, err)
		}
	}
	if err := widthTx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the list corpus's width writes: %w", err)
	}
	logPhase("the width transaction and its queues")
	for _, statement := range []string{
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
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("write the corpus's artifacts, pins and blockers: %w", err)
		}
	}
	logPhase("the artifacts, pins and blockers")
	settleSpeedCorpus(t, database)
	logPhase("the settle")

	// COPY's row count cannot check that the gone priority's state landed as gone.
	live := 0
	if err := database.Pool.QueryRow(ctx, `select count(*) from priority_nodes where state = 'live'`).Scan(&live); err != nil {
		return fmt.Errorf("count the corpus's live priorities: %w", err)
	}
	if live != listCorpusPriorities {
		return fmt.Errorf("the corpus holds %d live priorities, want %d", live, listCorpusPriorities)
	}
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
	listCorpusBuilt = corpus
	logPhase("the census")
	t.Logf("the list corpus's complete build took %s", time.Since(began).Round(time.Millisecond))
	return nil
}
