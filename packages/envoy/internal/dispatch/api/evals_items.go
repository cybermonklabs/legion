package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/evals/charts"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legion/seriescut"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/prodevents"
)

// GET /api/v1/projects/{key}/evals/{slug}/items: the rows behind an eval's numbers, every row in
// one shape whatever its kind (R7), so a page draws each row kind with one renderer and a client
// reads one type.
//
// A computed eval answers first the rows its numbers count, by its source (evalComputedItems):
// the issues a Legion eval counts, closed in the range, and before them the filings in it that
// legion-splitting counts (`issue`, from the stored filings and facts,
// legionfacts.FilingItemRows and legionfacts.ItemRows; an issue the range both filed and closed
// answers one row, its closed row, which states its filing too); the pull requests and deploy runs
// a delivery eval counts (`pull_request`, `deploy`, from the delivery reads the day rows are built
// with, delivery/measure_rows.go); the deploys and failures of the record a failure measure counts
// (`deploy`, `failure`, from production_events, as the failure rows count them,
// evals.FailureRecordIn), each with its relation to the measure's numbers; the runs a CI eval times
// (`run`) and, for pr-ci, each job's figures (`job`); and the open P0 issues with no owner
// (`issue`, delivery.ListUnownedP0). A delivery or CI row is answered where the project's day rows
// counted it (eval_day_members, evals.CountedIn), so the items are the rows the numbers fold, under
// the attribution the day rows made (evals' delivery_days.go, "Attribution"). Every eval then
// answers its readings measured in the instants the range names, [from, to) (evals.ItemsIn, a
// reading logged under a computed eval's slug among them, which its value never folds, R3), and
// last its day rows (evals.EvalDaysIn, `day`). `source` keeps the rows of the sources it names
// alone: computed, the rows of a computed eval's source; readings; days, the day rows.
//
// A row of the compare range carries range `compare`. The page runs across the row kinds in the
// order above, the compare range's rows after the window's, and a row kind's rows in its own
// order. Before a range's rows the answer holds, whatever its page, the readings each step line of
// the eval's current charts starts that range at (stepBeforeRows, dispatch://INFRA-2918, D20 (a)),
// each marked before_window.
//
// One answer, one snapshot (dispatch://INFRA-2916, point 6): every read an answer makes, the
// project and the eval, the settings the rows stand built under, the day rows, the items they
// counted and the delivery, CI, Legion and readings rows behind them, runs in one read-only
// repeatable-read transaction (evals.Store.BeginSnapshot, readEvalItems), so a refresher pass
// that commits a day's rows, members and figures while the answer reads is in the whole answer
// or in none of it, and a page's items never mix the rows before it with those after it.

// evalItemRow is one row of an items answer, the same fields for every row kind (R7): its key and
// kind, its columns (cols, whose names are the row kind's own), when it was measured, the source
// it was read from, the address a reader follows to see it, the links it carries (a reading's
// own, [] for every other row), the range it is of, and its optional marks for a reading before
// that range (before_window) or selected by the bucketed read (kept).
//
// MeasuredAt is when the row's value was measured, the moment its eval dates it by and so the
// moment that puts it in its range, never when a row was last written: a reading's own
// measured_at; a pull request's merge, the day its delivery measures count it on; a deploy run's
// and a CI run's start, which the deploy and CI measures count it by (delivery.ReadDeploys and
// ReadCIRows read runs by start); a Legion issue's close and a filing's filing; a day row's day; a
// job's figures the newest day of the day rows they fold; a failing job its latest failure, which
// measures.FailingJobs counts by completion; and an open P0 issue with no owner the read itself,
// since the count is of the present. A reading before its range is measured before it.
type evalItemRow struct {
	RowKey       string         `json:"row_key"`
	RowKind      string         `json:"row_kind"`
	Cols         map[string]any `json:"cols"`
	MeasuredAt   time.Time      `json:"measured_at"`
	Source       string         `json:"source"`
	Href         string         `json:"href"`
	Links        []evals.Link   `json:"links"`
	Range        string         `json:"range" enum:"window,compare"`
	BeforeWindow bool           `json:"before_window,omitempty"`
	Kept         []string       `json:"kept,omitempty" enum:"first,last,min,max,no_value,min_low,max_high"`
}

// evalItemsResponse carries a page of rows or the readings kept by a bounded read, with the
// window and compare range. For a bounded read, Limit and Offset are zero. MinN is the floor a
// read sorted by median ranked pr-ci's jobs by: the fewest timed results a job needs over the range
// to be ranked (slowestJobsFloor), so a page names the floor its list was ranked by; null for every
// other read, and for an eval with no job series, which ranks no job.
type evalItemsResponse struct {
	Items   []evalItemRow `json:"items"`
	Total   int           `json:"total"`
	Limit   int           `json:"limit"`
	Offset  int           `json:"offset"`
	Window  evalRange     `json:"window"`
	Compare *evalRange    `json:"compare"`
	MinN    *int          `json:"min_n"`
}

// The row kinds the items route answers beside a reading's own (its row_kind, the caller's).
const (
	evalRowIssue       = legionfacts.ItemRowKind
	evalRowPullRequest = "pull_request"
	evalRowDeploy      = "deploy"
	evalRowFailure     = "failure"
	evalRowRun         = "run"
	evalRowJob         = "job"
	evalRowDay         = "day"
)

// The sources `source` names, each a part of the rows: a computed eval's rows its source counts
// (evalComputedItems), the eval's readings, and its day rows.
const (
	evalSourceComputed = "computed"
	evalSourceReadings = "readings"
	evalSourceDays     = "days"
)

// The two orders `sort` names, each of which answers pr-ci's job rows alone: the slowest jobs
// with the series' min_n timed results by their median over the range, slowest first, and the
// jobs that failed in the 24 hours before the range's end (measures.FailingJobs), most failures
// first.
const (
	evalSortMedian   = "median"
	evalSortFailures = "failures"
)

// evalItemsRequest is one items read: what every eval read reads of its query (the window and
// compare range, the repositories and the page), the filters, the sources it keeps (sources, nil
// for every source), the order, and the bounded read's buckets and group (buckets, 0 for a paged
// read); and entering, which no query names: whether the read is a live preset view's, whose
// window's end moves with the present, and so also finds when the rows its window holds next move
// with it: the first row it leaves out past its end joining it, and its oldest reading leaving its
// start (readEvalItemsView, evalItemsAnswer.enters and leaves).
type evalItemsRequest struct {
	evalReadQuery
	series   string
	rowKind  string
	row      string
	sources  []string
	sort     string
	buckets  int
	group    string
	entering bool
}

// parseEvalItemsQuery reads the items route's query; a key the route does not take
// (undeclaredQueryKey), a malformed key and a source that is none of the three are 400
// INVALID_QUERY naming it.
func parseEvalItemsQuery(query url.Values) (evalItemsRequest, error) {
	read, err := parseEvalReadQuery(query, evalItemsQueryKeys)
	if err != nil {
		return evalItemsRequest{}, err
	}
	request := evalItemsRequest{
		evalReadQuery: read, series: query.Get("series"), rowKind: query.Get("row_kind"), row: query.Get("row"),
		sources: query["source"], sort: query.Get("sort"),
	}
	if buckets, present, valid := parseQueryInt(query, "buckets", 160, 2000); present {
		if !valid {
			return evalItemsRequest{}, invalidEvalQuery(fmt.Errorf("buckets must be one integer from 160 to 2000"))
		}
		for _, key := range []string{"limit", "offset", "sort"} {
			if query.Has(key) {
				return evalItemsRequest{}, invalidEvalQuery(fmt.Errorf("%s cannot be used with buckets", key))
			}
		}
		request.buckets, request.limit = buckets, 0
		request.group = charts.GroupCol
	}
	if query.Has("group") {
		switch group := query.Get("group"); group {
		case charts.GroupCol, charts.GroupRow, charts.GroupRowGroup:
			request.group = group
		default:
			return evalItemsRequest{}, invalidEvalQuery(fmt.Errorf("group %q must be col, row or row_group", evals.BoundedField(group)))
		}
	}
	for _, source := range request.sources {
		if source != evalSourceComputed && source != evalSourceReadings && source != evalSourceDays {
			return evalItemsRequest{}, invalidEvalQuery(fmt.Errorf("source %q is none of %s, %s and %s",
				evals.BoundedField(source), evalSourceComputed, evalSourceReadings, evalSourceDays))
		}
	}
	if request.sort != "" && request.sort != evalSortMedian && request.sort != evalSortFailures {
		return evalItemsRequest{}, invalidEvalQuery(fmt.Errorf("sort %q is neither %s nor %s", request.sort, evalSortMedian, evalSortFailures))
	}
	return request, nil
}

// reads is whether request keeps the rows of source: every source where it names none.
func (request evalItemsRequest) reads(source string) bool {
	return len(request.sources) == 0 || slices.Contains(request.sources, source)
}

// keeps is whether request keeps the rows of kind: the kind row_kind names, every kind where it
// names none, and pr-ci's job rows alone where it names a sort.
func (request evalItemsRequest) keeps(kind string) bool {
	if request.sort != "" {
		return kind == evalRowJob
	}
	return request.rowKind == "" || request.rowKind == kind
}

// pagesReadings is whether a paged read of request reads the eval's readings: where it keeps
// their source and names no sort, which answers pr-ci's job rows alone.
func (request evalItemsRequest) pagesReadings() bool {
	return request.sort == "" && request.reads(evalSourceReadings)
}

// readingSeries is the series request reads the readings of: the one it names, else every series
// of entry.
func (request evalItemsRequest) readingSeries(entry evals.Entry) []string {
	if request.series != "" {
		return []string{request.series}
	}
	series := make([]string, 0, len(entry.Series))
	for _, named := range entry.Series {
		series = append(series, named.Series)
	}
	return series
}

// evalItemsRange is one range an items read reads: its days, the instants it was asked for,
// [start, end), and its name in the answer (evals.RangeWindow, evals.RangeCompare). Its readings,
// paged or bounded, are those measured in its instants (instants), and its readings before it
// those measured before start (stepBeforeRows), so a reading is one of the two and never both,
// whether or not the range starts at a UTC midnight.
type evalItemsRange struct {
	days       evals.Range
	start, end time.Time
	label      string
}

// instants is the span of time the range was asked for, [start, end).
func (rng evalItemsRange) instants() evals.Range {
	return evals.Range{From: rng.start, To: rng.end}
}

// evalItemsRead is what a reader of one row kind reads for one range: the eval, the request and
// the range, the deploy repositories the rows stand recorded under (evals.DeployReposIn), the
// reads every range of the request shares (evalRequestReads), the reads the range's readers share
// (evalRangeReads), and tx, the answer's one snapshot, which every read of the answer reads in.
type evalItemsRead struct {
	project     string
	entry       evals.Entry
	request     evalItemsRequest
	repos       []string // stored spellings for filters; request.repos is the spelling the caller named
	rng         evalItemsRange
	deployRepos *evals.DeployRepos
	once        *evalRequestReads
	shared      *evalRangeReads
	tx          pgx.Tx
}

// evalRequestReads is the reads of an items request its readers keep for every range, each made
// once a request, since no range moves them: the rules of the deploy repositories its eval reads
// (repoRules), whose delivery and CI rows each is read under, and the record behind a failure
// measure (failureItemsOf), which each range filters.
type evalRequestReads struct {
	rules        []delivery.DeliverySettings
	rulesRead    bool
	failures     *evals.FailureRecord
	failuresRead bool
}

// evalRangeReads is the reads of one range its readers keep, each made once a range: the items
// each family's day rows of the range counted (counted), the eval's day rows of the range, which
// pr-ci's jobs and its day rows both read, and the record's rows behind a failure measure, which
// its deploys and its failures both read. failing is the pull-request checks runs pr-ci's failures
// list of the range was read from (failingJobRows), and failingEnters, where the request is
// entering, the first completion past the window's end of a run that list would read, zero where
// none is stored, both of which the items read answers beside its body for the window
// (evalItemsAnswer).
type evalRangeReads struct {
	counted       map[string]map[string]bool
	days          []evals.DayRow
	read          bool
	failures      []evals.FailureItem
	failuresRead  bool
	failing       []delivery.DeliveryRun
	failingEnters time.Time
}

// evalItemKind is one row kind a computed eval answers, and its reader: read answers the kind's
// rows whole, or source, set in its place, answers them a page at a time.
type evalItemKind struct {
	kind   string
	read   func(s *server, ctx context.Context, read evalItemsRead) ([]evalItemRow, error)
	source func(s *server, ctx context.Context, read evalItemsRead) (evalItemSource, error)
}

var (
	pullRequestItems    = evalItemKind{kind: evalRowPullRequest, read: (*server).pullRequestItemRows}
	deployItems         = evalItemKind{kind: evalRowDeploy, read: (*server).deployItemRows}
	legionItems         = evalItemKind{kind: evalRowIssue, source: (*server).legionItemSource}
	failureDeployItems  = evalItemKind{kind: evalRowDeploy, read: (*server).failureDeployItemRows}
	failureRecordItems  = evalItemKind{kind: evalRowFailure, read: (*server).failureItemRows}
	failureMeasureItems = []evalItemKind{failureDeployItems, failureRecordItems}
)

// evalComputedItems is the row kinds each computed eval answers beside its readings and its day
// rows, by the source it names: the rows its fold counts. A failure is a fact about its deploy
// (dispatch://INFRA-978, D7), so the three failure measures answer the deploys of the record they
// count and the failures on them.
var evalComputedItems = map[string][]evalItemKind{
	evals.SourceFoldDeployFrequency:  {deployItems},
	evals.SourceFoldDeployRunSuccess: {deployItems},
	evals.SourceFoldLeadTime:         {pullRequestItems},
	evals.SourceFoldReworkShare:      {pullRequestItems},
	evals.SourceFoldChangeFailRate:   failureMeasureItems,
	evals.SourceFoldRecovery:         failureMeasureItems,
	evals.SourceFoldReworkRate:       failureMeasureItems,
	evals.SourceFoldTiming:           {{kind: evalRowRun, read: (*server).runItemRows}, {kind: evalRowJob, read: (*server).jobItemRows}},
	evals.SourceListUnownedP0:        {{kind: evalRowIssue, read: (*server).unownedItemRows}},
	evals.SourceFoldWorkTime:         {legionItems},
	evals.SourceFoldPhaseTime:        {legionItems},
	evals.SourceFoldIdleTime:         {legionItems},
	evals.SourceFoldSlotWait:         {legionItems},
	evals.SourceFoldRework:           {legionItems},
	evals.SourceFoldSplitting:        {legionItems},
}

// evalItemSource is one row kind of one range as the page reads it: the rows from skip on, at
// most want of them (none when want is 0), and how many it holds in all.
type evalItemSource func(ctx context.Context, skip, want int) ([]evalItemRow, int, error)

// listedSource is rows, already read whole, as a source.
func listedSource(rows []evalItemRow) evalItemSource {
	return func(_ context.Context, skip, want int) ([]evalItemRow, int, error) {
		start := min(skip, len(rows))
		return rows[start:min(start+want, len(rows))], len(rows), nil
	}
}

// evalItemsPart is one part of an items answer, in the order the answer runs across them: a source
// the page reads (page), or, where page is nil, rows the answer holds whatever its page, outside
// its limit, its offset and its total (pinned): a range's readings before it (stepBeforeRows).
type evalItemsPart struct {
	page   evalItemSource
	pinned []evalItemRow
}

// listProjectEvalItems answers GET /api/v1/projects/{key}/evals/{slug}/items: one page of the rows
// behind the eval's numbers (readProjectEvalItems).
func (s *server) listProjectEvalItems(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	answer, err := s.readProjectEvalItems(r.Context(), r.URL.Query(), r.PathValue("key"), r.PathValue("slug"), false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer.body)
}

// evalItemsAnswer is one items read: the body of GET /api/v1/projects/{key}/evals/{slug}/items, the
// pull-request checks runs its window's failures list was read from, none where it read no such
// list, and, for an entering request, when the rows its window holds next move with a window
// ending later, each zero where none does: enters, when the first row the window leaves out past
// its end joins it, the first completion past the end of a run its failures list would read
// (failingJobRows), which the list counts from that moment on, or just past the first reading
// measured at or after the end of a read of readings, paged or bounded; and leaves, just past the
// moment such a read's oldest reading falls before the window's start (readingsMoves). The live
// hub's items view expires by those runs as the Pipeline's failing-jobs table does, and at the
// sooner of those moments (readEvalItemsView, failingJobsNextExpiry).
type evalItemsAnswer struct {
	body    evalItemsResponse
	failing []delivery.DeliveryRun
	enters  time.Time
	leaves  time.Time
}

// readProjectEvalItems is the body of GET /api/v1/projects/{key}/evals/{slug}/items for query: one
// page of the rows behind the eval's numbers over the window and the compare range, filtered by
// series, row_kind, row and repo, and for pr-ci's jobs ranked by sort (readEvalItems), after the
// query is read (parseEvalItemsQuery). 404 PROJECT_NOT_FOUND and EVAL_NOT_FOUND as the detail read
// answers them. The live hub's items view reads its body through this too, so the two answer one
// query alike; entering is the request's (evalItemsRequest), which moves no body, and the route's
// read is never entering.
func (s *server) readProjectEvalItems(ctx context.Context, query url.Values, project, slug string, entering bool) (evalItemsAnswer, error) {
	request, err := parseEvalItemsQuery(query)
	if err != nil {
		return evalItemsAnswer{}, err
	}
	request.entering = entering
	return s.readEvalItems(ctx, project, slug, request)
}

// readEvalItems is one items answer of slug's eval of project for request, read in one snapshot
// (evals.Store.BeginSnapshot): the project (404 PROJECT_NOT_FOUND where no row holds it), the eval
// (404 EVAL_NOT_FOUND), the settings the rows stand built under, and every source's page, in the
// order the page runs across them, with each range's readings before it first in the range; or,
// for a bounded read (buckets), each range's readings before it and the readings its time buckets
// keep, grouped by group (bucketedItems). The transaction holds ctx's connection mark, so a read of
// the pool made under it is refused (store.ErrNestedAcquire). A source's rows are built as it
// reads them: the readings' page and the Legion issues' repositories and titles are read for the
// rows the page holds of them, which the totals of the sources before them place, so no read can
// wait for the builds. It commits before the answer is encoded.
func (s *server) readEvalItems(ctx context.Context, project, slug string, request evalItemsRequest) (evalItemsAnswer, error) {
	evalID := evals.EvalID(project, slug)
	tx, err := s.registry().BeginSnapshot(ctx)
	if err != nil {
		return evalItemsAnswer{}, fmt.Errorf("begin the read of the items of eval %s: %w", evalID, err)
	}
	defer tx.Rollback(ctx)
	if _, err := s.loadProject(ctx, tx, project); err != nil {
		return evalItemsAnswer{}, err
	}
	entry, found, err := evals.EvalIn(ctx, tx, evalID)
	if err != nil {
		return evalItemsAnswer{}, err
	}
	if !found {
		return evalItemsAnswer{}, evalNotFound(project, slug)
	}
	answer := evalItemsResponse{
		Items: []evalItemRow{}, Limit: request.limit, Offset: request.offset,
		Window: newEvalRange(request.ranges.window), Compare: evalCompareRange(request.ranges.compare),
	}
	window := &evalRangeReads{}
	var readsReadings bool
	if request.buckets != 0 {
		if err := bucketedItems(ctx, tx, project, entry, request, &answer); err != nil {
			return evalItemsAnswer{}, err
		}
		readsReadings = request.reads(evalSourceReadings)
	} else {
		if err := s.pageEvalItems(ctx, tx, project, entry, request, window, &answer); err != nil {
			return evalItemsAnswer{}, err
		}
		if index := slices.IndexFunc(entry.Series, isJobSeries); index >= 0 && request.sort == evalSortMedian {
			floor := slowestJobsFloor(entry.Series[index])
			answer.MinN = &floor
		}
		readsReadings = request.pagesReadings()
	}
	enters, leaves := window.failingEnters, time.Time{}
	if readsReadings {
		joins, left, err := readingsMoves(ctx, tx, evalID, request.readingSeries(entry), request)
		if err != nil {
			return evalItemsAnswer{}, err
		}
		if !joins.IsZero() && (enters.IsZero() || joins.Before(enters)) {
			enters = joins
		}
		leaves = left
	}
	if err := tx.Commit(ctx); err != nil {
		return evalItemsAnswer{}, fmt.Errorf("end the read of the items of eval %s: %w", evalID, err)
	}
	return evalItemsAnswer{body: answer, failing: window.failing, enters: enters, leaves: leaves}, nil
}

func (s *server) pageEvalItems(ctx context.Context, tx pgx.Tx, project string, entry evals.Entry, request evalItemsRequest, window *evalRangeReads, answer *evalItemsResponse) error {
	parts, err := s.evalItemSources(ctx, tx, project, entry, request, window)
	if err != nil {
		return err
	}
	skip, want := request.offset, request.limit
	for _, part := range parts {
		if part.page == nil {
			answer.Items = append(answer.Items, part.pinned...)
			continue
		}
		rows, total, err := part.page(ctx, skip, want)
		if err != nil {
			return err
		}
		answer.Total += total
		skip = max(0, skip-total)
		rows = rows[:min(len(rows), want)]
		answer.Items, want = append(answer.Items, rows...), want-len(rows)
	}
	return nil
}

// bucketedReading appends the range and roles to the columns in evals.ReadingColumns.
type bucketedReading struct {
	evals.Reading
	Nth  int64
	Kept []string
}

// readingCols is the recursive CTE `cols (series, col)` of every col of each series of $2::text[]
// of eval $1's standing readings: one probe of eval_readings_series (eval_id, series, col,
// measured_at desc, id) where superseded_at is null for each col, and once a series' cols are done
// a row of its series with a null col, which each reader of it leaves out.
const readingCols = `cols (series, col) as (
			select s.series, (
				select r.col from eval_readings r
				where r.eval_id = $1 and r.series = s.series and r.superseded_at is null
				order by r.col limit 1)
			from unnest($2::text[]) as s(series)
			union all
			select c.series, (
				select r.col from eval_readings r
				where r.eval_id = $1 and r.series = c.series and r.superseded_at is null and r.col > c.col
				order by r.col limit 1)
			from cols c where c.col is not null
		)`

// readingsEntryQuery is the first measured_at at or after $3 of eval $1's standing readings of the
// series $2::text[], null where none is: each col's (readingCols), read through the same index
// from $3 on in measured order up to its first reading, one row a col.
const readingsEntryQuery = `
		with recursive ` + readingCols + `
		select min(first.measured_at) from cols c
		cross join lateral (
			select r.measured_at from eval_readings r
			where r.eval_id = $1 and r.series = c.series and r.col = c.col and r.superseded_at is null and r.measured_at >= $3
			order by r.measured_at
			limit 1
		) first
		where c.col is not null`

// bucketedReadingsIn reads both ranges in one statement. It probes the series index for each
// column (readingCols), then scans that column's standing readings within each range in time
// order. A reading's bucket is the number of its range's bucket starts at or before it: bucket k
// of n over a range of us microseconds starts ceil((k-1)*us/n) microseconds past the range's
// start, so that number is floor(offset*n/us)+1 to the microsecond, as width_bucket's numeric form
// answers it, with no numeric arithmetic a reading. M4 ranks the rows inside each time bucket and
// group with one sort, in time and ID order, of only the columns the ranks read, each column's
// series and col numbered as one line; where no two readings of a column share a time, the scan's
// order is already the sort's, which it checks in one pass. Over each whole span it takes each
// reading's place, the span's size and its lowest and highest value (for a band, also ci_low's
// lowest and ci_high's highest). A role goes to the reading that holds the span's value where no
// reading before it does, so minima, maxima, band edges and gaps go to the first reading in time
// and ID order in case of a tie. Each reading that holds one of the span's values, or no value, or
// is its first or last, can hold a role, and every reading before it that holds the same is such a
// reading too, so the readings before each are counted among those alone, in the order the span
// left them. min and max skip nulls and order float8 as a sort does, NaN above every number and -0
// equal to 0, so that reading is the one `order by value nulls last` (or `desc nulls last`) puts
// first after the same tie-break. Only the kept readings are read back by id, in the same statement.
func bucketedReadingsIn(ctx context.Context, q delivery.Querier, evalID string, series, bands []string, repos []string, ranges []evals.Range, request evalItemsRequest) ([][]bucketedReading, error) {
	answer := make([][]bucketedReading, len(ranges))
	if len(series) == 0 || len(ranges) == 0 {
		return answer, nil
	}
	starts, ends := make([]time.Time, len(ranges)), make([]time.Time, len(ranges))
	for i, rng := range ranges {
		starts[i], ends[i] = rng.From.UTC(), rng.To.UTC()
	}
	args := []any{evalID, series, starts, ends, request.buckets}
	filter := ""
	for _, named := range []struct{ column, value string }{{"row_kind", request.rowKind}, {"row_key", request.row}} {
		if named.value != "" {
			args = append(args, named.value)
			filter += ` and r.` + named.column + ` = $` + strconv.Itoa(len(args))
		}
	}
	if len(repos) != 0 {
		args = append(args, repos)
		filter += ` and r.attributes ->> 'repo' = any($` + strconv.Itoa(len(args)) + `)`
	}
	columns, partition := "r.id, r.measured_at, r.value", "nth, line, bucket"
	switch request.group {
	case charts.GroupRow:
		columns, partition = columns+", r.row_key as group_key", partition+", group_key"
	case charts.GroupRowGroup:
		columns, partition = columns+", r.attributes ->> 'row_group' as group_key", partition+", group_key"
	}
	var bandEdges, bandHolders, bandBefore, bandRoles string
	if len(bands) != 0 {
		args = append(args, bands)
		bandSeries := "$" + strconv.Itoa(len(args)) + "::text[]"
		columns += ", r.series, r.ci_low, r.ci_high"
		bandEdges = `,
				min(ci_low) over span as lowest_low,
				max(ci_high) over span as highest_high`
		bandHolders = ` or ci_low = lowest_low or ci_high = highest_high`
		bandBefore = `,
				count(*) filter (where ci_low = lowest_low) over earlier as lowest_lows_before,
				count(*) filter (where ci_high = highest_high) over earlier as highest_highs_before`
		bandRoles = `,
				case when series = any(` + bandSeries + `) and ci_low = lowest_low and lowest_lows_before = 0 then 'min_low' end,
				case when series = any(` + bandSeries + `) and ci_high = highest_high and highest_highs_before = 0 then 'max_high' end`
	}
	// The ranges' bucket starts are worked out once a range, outside the scan (offset 0), so no
	// reading's row builds them again.
	query := `
		with recursive ` + readingCols + `,
		bucketed as (
			select r.*, c.line, b.nth, width_bucket(r.measured_at, b.starts) as bucket
			from (select series, col, dense_rank() over (order by series, col) as line from cols where col is not null) c
			cross join (
				select u.start_at, u.end_at, u.nth, array(
					select u.start_at + ((k * span.us + $5::int - 1) / $5::int)::float8 * interval '1 microsecond'
					from generate_series(0::bigint, $5::int - 1) as k order by k) as starts
				from unnest($3::timestamptz[], $4::timestamptz[]) with ordinality as u(start_at, end_at, nth)
				cross join lateral (select (extract(epoch from u.end_at - u.start_at) * 1000000)::bigint as us) span
				offset 0
			) b
			cross join lateral (
				select ` + columns + ` from eval_readings r
				where r.eval_id = $1 and r.series = c.series and r.col = c.col and r.superseded_at is null
				  and r.measured_at >= b.start_at and r.measured_at < b.end_at` + filter + `
				order by r.measured_at
				offset 0
			) r
		), spans as (
			select r.*,
				row_number() over span as place,
				count(*) over span as span_size,
				min(value) over span as lowest,
				max(value) over span as highest` + bandEdges + `
			from bucketed r
			window span as (partition by ` + partition + ` order by measured_at, id rows between unbounded preceding and unbounded following)
		), ranked as (
			select r.*,
				count(*) filter (where value is null) over earlier as gaps_before,
				count(*) filter (where value = lowest) over earlier as lowests_before,
				count(*) filter (where value = highest) over earlier as highests_before` + bandBefore + `
			from spans r
			where place = 1 or place = span_size or value is null or value = lowest or value = highest` + bandHolders + `
			window earlier as (partition by ` + partition + ` order by measured_at, id rows between unbounded preceding and 1 preceding)
		), marked as (
			select id as kept_id, nth, array_remove(array[
				case when place = 1 then 'first' end,
				case when place = span_size then 'last' end,
				case when value = lowest and lowests_before = 0 then 'min' end,
				case when value = highest and highests_before = 0 then 'max' end,
				case when value is null and gaps_before = 0 then 'no_value' end` + bandRoles + `
			], null) as kept
			from ranked
		)
		select ` + evals.ReadingColumns + `, nth, kept from marked
		cross join lateral (select * from eval_readings r where r.id = kept_id offset 0) r
		where cardinality(kept) > 0
		order by nth, measured_at desc, id`
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the time buckets of %s: %w", evalID, err)
	}
	defer rows.Close()
	for rows.Next() {
		reading, err := pgx.RowToStructByPos[bucketedReading](rows)
		if err != nil {
			return nil, fmt.Errorf("read the time buckets of %s: %w", evalID, err)
		}
		reading.MeasuredAt, reading.RecordedAt = reading.MeasuredAt.UTC(), reading.RecordedAt.UTC()
		for i := range reading.Links {
			reading.Links[i].RecordedAt = reading.Links[i].RecordedAt.UTC()
		}
		i := reading.Nth - 1
		answer[i] = append(answer[i], reading)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the time buckets of %s: %w", evalID, err)
	}
	return answer, nil
}

// itemRanges holds the window first, followed by the compare range if requested.
func (request evalItemsRequest) itemRanges() []evalItemsRange {
	ranges := []evalItemsRange{{days: request.ranges.window, start: request.ranges.from, end: request.ranges.to, label: evals.RangeWindow}}
	if request.ranges.compare != nil {
		ranges = append(ranges, evalItemsRange{
			days: *request.ranges.compare, start: request.ranges.compareFrom, end: request.ranges.compareTo, label: evals.RangeCompare,
		})
	}
	return ranges
}

// bucketedItems answers only the readings, with no page or count query. The requested grouping
// applies to both the bucket and the before-window read, which share the answer's snapshot.
func bucketedItems(ctx context.Context, tx pgx.Tx, project string, entry evals.Entry, request evalItemsRequest, answer *evalItemsResponse) error {
	if !request.reads(evalSourceReadings) {
		return nil
	}
	repos, err := evals.StoredRepos(ctx, tx, []string{project}, request.repos)
	if err != nil {
		return err
	}
	evalID := entry.Definition.EvalID
	steps, bands, err := bucketedChartInfo(ctx, tx, evalID, request)
	if err != nil {
		return err
	}
	ranges := request.itemRanges()
	before, err := stepBeforeRows(ctx, tx, evalID, steps, request, repos, ranges)
	if err != nil {
		return err
	}
	instants := make([]evals.Range, len(ranges))
	for i, rng := range ranges {
		instants[i] = rng.instants()
	}
	kept, err := bucketedReadingsIn(ctx, tx, evalID, request.readingSeries(entry), bands, repos, instants, request)
	if err != nil {
		return err
	}
	for i, rng := range ranges {
		answer.Items = append(answer.Items, before[i]...)
		for _, reading := range kept[i] {
			row := readingItemRow(reading.Reading, rng.label)
			row.Kept = reading.Kept
			answer.Items = append(answer.Items, row)
		}
		answer.Total += len(kept[i])
	}
	return nil
}

// readingsMoves is, for an entering request (evalItemsRequest), when the readings of eval evalID's
// series its window holds next move with a window as long ending at a later present, each zero
// where none does, or where the request is not entering: joins, just past the first reading
// measured at or after the window's end, which such a window holds once its end passes it; and
// leaves, just past the moment the oldest reading measured in the window, [from, to), falls before
// such a window's start, its measured_at plus the window's length. A producer's clock may run a day
// ahead of the server's (evals.MeasuredAtLead), so a reading can stand past the end before the read
// began, and no write marks the view as the present moves a reading in or out of its window. Each
// is the first reading at or after a moment (readingsEntryQuery), whatever the read's row kind, row
// and repositories, so a view read again then finds what moved, or at worst nothing.
func readingsMoves(ctx context.Context, tx pgx.Tx, evalID string, series []string, request evalItemsRequest) (joins, leaves time.Time, err error) {
	if !request.entering || len(series) == 0 {
		return time.Time{}, time.Time{}, nil
	}
	from, to := request.ranges.from, request.ranges.to
	next, err := firstReadingFrom(ctx, tx, evalID, series, from)
	if err != nil || next == nil {
		return time.Time{}, time.Time{}, err
	}
	if next.Before(to) {
		// A window [now-length, now) holds a reading measured at m until now-length passes m.
		leaves = next.Add(to.Sub(from) + time.Nanosecond)
		if next, err = firstReadingFrom(ctx, tx, evalID, series, to); err != nil || next == nil {
			return time.Time{}, leaves, err
		}
	}
	// A range holds a reading measured before its end, so the reading joins just past its measure.
	return next.Add(time.Nanosecond), leaves, nil
}

// firstReadingFrom is the first measured_at at or after at of eval evalID's standing readings of
// series (readingsEntryQuery), nil where none is.
func firstReadingFrom(ctx context.Context, tx pgx.Tx, evalID string, series []string, at time.Time) (*time.Time, error) {
	var first *time.Time
	if err := tx.QueryRow(ctx, readingsEntryQuery, evalID, series, at.UTC()).Scan(&first); err != nil {
		return nil, fmt.Errorf("read the first reading of %s at or after %s: %w", evalID, at.Format(time.RFC3339Nano), err)
	}
	return first, nil
}

// bucketedChartInfo reads the current declaration once for the step anchors and band edges.
func bucketedChartInfo(ctx context.Context, tx pgx.Tx, evalID string, request evalItemsRequest) ([]charts.Step, []string, error) {
	var declared []byte
	if err := tx.QueryRow(ctx, `select charts from evals_current where eval_id = $1`, evalID).Scan(&declared); err != nil {
		return nil, nil, fmt.Errorf("read the charts of %s: %w", evalID, err)
	}
	steps, err := charts.Steps(declared)
	if err != nil {
		return nil, nil, fmt.Errorf("read the charts of %s: %w", evalID, err)
	}
	type axis struct{ Series string }
	var declarations []struct {
		Kind     string
		Y        axis
		YOptions []axis `json:"y_options"`
	}
	if err := json.Unmarshal(declared, &declarations); err != nil {
		return nil, nil, fmt.Errorf("read the band series of %s: %w", evalID, err)
	}
	var bands []string
	for _, chart := range declarations {
		if chart.Kind != "band" {
			continue
		}
		for _, axis := range append([]axis{chart.Y}, chart.YOptions...) {
			if axis.Series != "" && (request.series == "" || axis.Series == request.series) && !slices.Contains(bands, axis.Series) {
				bands = append(bands, axis.Series)
			}
		}
	}
	return selectItemSteps(steps, request), bands, nil
}

// evalItemSources is the parts of one items read in tx, the answer's snapshot, in the order its
// page runs across them: for the window and then the compare range, first the readings each of
// the eval's step lines starts the range at (stepBeforeRows), then the computed rows of each kind
// the eval's source answers (evalComputedItems), its readings and its day rows, each kept where
// row_kind names it or names none and where source names its source or names none. A request
// naming sort reads pr-ci's job rows alone. The window's readers share window, the caller's, which
// holds what they read once they have read it.
func (s *server) evalItemSources(ctx context.Context, tx pgx.Tx, project string, entry evals.Entry, request evalItemsRequest, window *evalRangeReads) ([]evalItemsPart, error) {
	repos, err := evals.StoredRepos(ctx, tx, []string{project}, request.repos)
	if err != nil {
		return nil, err
	}
	ranges := request.itemRanges()
	deployRepos, err := evals.DeployReposIn(ctx, tx)
	if err != nil {
		return nil, err
	}
	readings := request.pagesReadings()
	var before [][]evalItemRow
	if readings {
		steps, err := itemSteps(ctx, tx, entry.Definition.EvalID, request)
		if err != nil {
			return nil, err
		}
		if before, err = stepBeforeRows(ctx, tx, entry.Definition.EvalID, steps, request, repos, ranges); err != nil {
			return nil, err
		}
	}
	definition := entry.Definition
	var parts []evalItemsPart
	once := &evalRequestReads{}
	for at, rng := range ranges {
		shared := window
		if rng.label != evals.RangeWindow {
			shared = &evalRangeReads{}
		}
		read := evalItemsRead{project: project, entry: entry, request: request, repos: repos, rng: rng, deployRepos: deployRepos, once: once, shared: shared, tx: tx}
		if readings && len(before[at]) > 0 {
			parts = append(parts, evalItemsPart{pinned: before[at]})
		}
		if definition.Computed() && request.reads(evalSourceComputed) {
			for _, kind := range evalComputedItems[definition.Source] {
				if !request.keeps(kind.kind) {
					continue
				}
				if kind.source != nil {
					source, err := kind.source(s, ctx, read)
					if err != nil {
						return nil, err
					}
					parts = append(parts, evalItemsPart{page: source})
					continue
				}
				rows, err := kind.read(s, ctx, read)
				if err != nil {
					return nil, err
				}
				if request.row != "" {
					rows = slices.DeleteFunc(rows, func(row evalItemRow) bool { return row.RowKey != request.row })
				}
				parts = append(parts, evalItemsPart{page: listedSource(rows)})
			}
		}
		if request.sort != "" {
			continue
		}
		// A reading's row kind is the one its writer gave it, so row_kind keeps the readings of that
		// kind, as the store reads them. The range's readings are those measured in its instants, the
		// bounded read's, so the one before its start (stepBeforeRows) is never one of them.
		if readings {
			parts = append(parts, evalItemsPart{page: func(ctx context.Context, skip, want int) ([]evalItemRow, int, error) {
				page, err := evals.ItemsIn(ctx, tx, definition.EvalID, request.series, request.rowKind, request.row, repos, rng.instants(), want, skip)
				if err != nil {
					return nil, 0, err
				}
				rows := make([]evalItemRow, 0, len(page.Items))
				for _, reading := range page.Items {
					rows = append(rows, readingItemRow(reading, rng.label))
				}
				return rows, page.Total, nil
			}})
		}
		if request.keeps(evalRowDay) && request.reads(evalSourceDays) {
			days, err := s.evalDaysOf(ctx, read)
			if err != nil {
				return nil, err
			}
			rows := make([]evalItemRow, 0, len(days))
			for _, day := range days {
				row := dayItemRow(project, definition.Slug, day, rng.label)
				if request.row == "" || row.RowKey == request.row {
					rows = append(rows, row)
				}
			}
			parts = append(parts, evalItemsPart{page: listedSource(rows)})
		}
	}
	return parts, nil
}

// stepBeforeRows is, for each of ranges, the readings of evalID's step series that its step lines
// start the range at (evals.BeforeWindowIn): of steps, the series a `curve: "step"` chart of the
// eval's current charts draws over measured time that the read answers (itemSteps,
// bucketedChartInfo), the newest standing reading of each group of the series before the range's
// start, the `from` or `compare_from` the read names, a group being the series and its col, and
// further its row key or its row group where the chart draws a line a row or a row group
// (dispatch://INFRA-2918, D20 (a)). The paged read and the bounded read (bucketedItems) both read
// it, and both read the range's readings over its instants (evalItemsRange.instants), so a paged
// read and a bounded read of one range start its step lines at one reading, which is none of the
// range's readings, whether or not the range starts at a UTC midnight. Each is read through the
// filters the range's readings are (row kind, row and repositories), and answered as its range's
// row, marked before_window. A series no step chart draws has none.
func stepBeforeRows(ctx context.Context, tx pgx.Tx, evalID string, steps []charts.Step, request evalItemsRequest, repos []string, ranges []evalItemsRange) ([][]evalItemRow, error) {
	befores := make([]time.Time, len(ranges))
	for at, rng := range ranges {
		befores[at] = rng.start
	}
	readings, err := evals.BeforeWindowIn(ctx, tx, evalID, steps, request.rowKind, request.row, repos, befores)
	if err != nil {
		return nil, err
	}
	rows := make([][]evalItemRow, len(ranges))
	for at, rng := range ranges {
		for _, reading := range readings[at] {
			row := readingItemRow(reading, rng.label)
			row.BeforeWindow = true
			rows[at] = append(rows[at], row)
		}
	}
	return rows, nil
}

// itemSteps selects the step series of the current charts that this items read can answer.
func itemSteps(ctx context.Context, tx pgx.Tx, evalID string, request evalItemsRequest) ([]charts.Step, error) {
	drawn, err := evals.StepsIn(ctx, tx, []string{evalID})
	if err != nil {
		return nil, err
	}
	return selectItemSteps(drawn[evalID], request), nil
}

func selectItemSteps(steps []charts.Step, request evalItemsRequest) []charts.Step {
	if request.series != "" {
		steps = slices.DeleteFunc(steps, func(step charts.Step) bool { return step.Series != request.series })
	}
	if request.group != "" {
		for i := range steps {
			steps[i].Group = request.group
		}
	}
	return steps
}

// evalDaysOf is the eval's day rows of read's range (evals.EvalDaysIn, of the request's series
// and repositories, and of the deploy repositories recorded with the rows where the eval reads
// them), read once a range (evalRangeReads): the day-row source and pr-ci's job rows both read
// them.
func (s *server) evalDaysOf(ctx context.Context, read evalItemsRead) ([]evals.DayRow, error) {
	if !read.shared.read {
		days, err := evals.EvalDaysIn(ctx, read.tx, read.entry.Definition, read.deployRepos, read.request.series, read.repos, read.rng.days)
		if err != nil {
			return nil, err
		}
		read.shared.days, read.shared.read = days, true
	}
	return read.shared.days, nil
}

// repoRules is the rule of each deploy repository read's eval reads (evals.DeployRepoOf), as its
// rows stand built under it (evals.BuiltSettingsIn), its DeployRepo that repository, in their
// order: the rule the day builder counted that repository's rows by, whichever project's source
// reads it, so a project with no source of its own reads the rows its pull requests' issues count
// for it. An eval no deploy repository moves, and an events repository, whose posted deploys no
// rule judges, have none. They are read once a request (evalRequestReads), in one read of the
// settings and the recorded rules.
func (s *server) repoRules(ctx context.Context, read evalItemsRead) ([]delivery.DeliverySettings, error) {
	if read.once.rulesRead {
		return read.once.rules, nil
	}
	var repos []string
	for _, repo := range evals.DeployRepoOf(read.entry.Definition, read.deployRepos) {
		if repo != "" && !evals.IsEventsRepo(repo) {
			repos = append(repos, repo)
		}
	}
	built, err := evals.BuiltSettingsIn(ctx, read.tx, repos)
	if err != nil {
		return nil, err
	}
	var rules []delivery.DeliverySettings
	for i, rule := range built {
		if rule != nil {
			one := *rule
			one.DeployRepo = repos[i]
			rules = append(rules, one)
		}
	}
	read.once.rules, read.once.rulesRead = rules, true
	return rules, nil
}

// readingItemRow is a stored reading as an items row: its own row key and row kind, its columns
// the reading's every value, measured when it was, its own source and links, and as its address
// the first of its links, "" for a reading with none.
func readingItemRow(reading evals.Reading, label string) evalItemRow {
	href := ""
	if len(reading.Links) > 0 {
		href = reading.Links[0].Href
	}
	return evalItemRow{
		RowKey:  reading.RowKey,
		RowKind: reading.RowKind,
		Cols: map[string]any{
			"id": reading.ID, "series": reading.Series, "col": reading.Col, "value": reading.Value,
			"value_absent_reason": reading.ValueAbsentReason, "unit": reading.Unit, "n": reading.N, "n_unit": reading.NUnit,
			"ci_low": reading.CILow, "ci_high": reading.CIHigh, "ci_level": reading.CILevel, "attributes": reading.Attributes,
			"note": reading.Note, "replaces": reading.Replaces, "recorded_at": reading.RecordedAt, "recorded_by": reading.RecordedBy,
		},
		MeasuredAt: reading.MeasuredAt,
		Source:     reading.Source,
		Href:       href,
		Links:      reading.Links,
		Range:      label,
	}
}

// dayItemRow is a stored day row as an items row: keyed `<series>@<day>`, and `@<repo>` after
// that for a repository's row; its columns the row's repository, listing and build and its parts
// but its sample list and the write that stored its last value (last_recorded_at, last_reading);
// measured on its day, the day its parts are of; and as its address the items of that day of that
// series, of that repository for a repository's row.
func dayItemRow(project, slug string, day evals.DayRow, label string) evalItemRow {
	date := day.Day.Format(time.DateOnly)
	key := day.Series + "@" + date
	if day.Repo != "" {
		key += "@" + day.Repo
	}
	behind := url.Values{
		"from":   {date + "T00:00:00Z"},
		"to":     {day.Day.AddDate(0, 0, 1).Format(time.DateOnly) + "T00:00:00Z"},
		"series": {day.Series},
	}
	if day.Repo != "" {
		behind["repo"] = []string{day.Repo}
	}
	return evalItemRow{
		RowKey:  key,
		RowKind: evalRowDay,
		Cols: map[string]any{
			"series": day.Series, "repo": day.Repo, "day": date, "listed": day.Listed, "n": day.N, "sum": day.Sum,
			"num": day.Num, "den": day.Den, "max": day.Max, "last_value": day.LastValue, "last_at": day.LastAt,
			"counts": evals.NonNilCounts(day.Counts), "via_repository": day.ViaRepository, "built_by": day.BuiltBy,
		},
		MeasuredAt: day.Day,
		Source:     "eval_days",
		Href:       evalItemsPath(project, slug) + "?" + behind.Encode(),
		Links:      []evals.Link{},
		Range:      label,
	}
}

// evalItemsPath is the items route of one eval.
func evalItemsPath(project, slug string) string {
	return "/api/v1/projects/" + url.PathEscape(project) + "/evals/" + url.PathEscape(slug) + "/items"
}

// legionItemSource is the issues a Legion eval counts in the range: the issues of the project that
// closed in it (legionfacts.ReadClosedIn), and for legion-splitting the filings its sessions made
// in it (legionfacts.ReadFilingsIn), the filings first; a `filed:<class>` series reads the filings
// of that class alone, and any other series of legion-splitting the closed issues alone. A series'
// cut keeps the issues of that cut, by the stored root (seriescut.InCut), and row keeps the issue it
// names. An issue the range both filed and closed answers one row (R24), its closed row, which
// states its filing beside its facts (legionfacts.ItemRows), so its filing makes no row of its
// own and each number the rows stand behind still finds its issue once. The repository each issue
// resolves to now (legionfacts.ReadRepos, the repository the day rows cut by) is what a closed
// issue's row shows and what repo keeps the issues by, so a row never shows one repository while
// it is kept by another. Each row carries its issue's title and priority
// (legionfacts.WithIssues), and its facts as of the request (legionfacts.Row.At).
//
// The source answers a page at a time: the stored rows of the range are read whole, since every
// one of them is counted in the total, but the repositories are resolved (a walk of each issue's
// parent chain) and the titles read for the page's issues alone, and the page's rows alone are
// built, where a read of every page made all three over every issue of the range. A repo filter
// resolves every issue's repository, which the total then counts by.
func (s *server) legionItemSource(ctx context.Context, read evalItemsRead) (evalItemSource, error) {
	base, cut := seriescut.SplitCutSeries(read.request.series)
	class, filedSeries := strings.CutPrefix(base, metrics.FilingSeriesPrefix)
	splitting := read.entry.Definition.Slug == evals.SlugLegionSplitting
	var filings []legionfacts.Filing
	var closed []legionfacts.Row
	if splitting && (read.request.series == "" || filedSeries) {
		filed, err := legionfacts.ReadFilingsIn(ctx, read.tx, read.project, read.rng.days.From, read.rng.days.To)
		if err != nil {
			return nil, err
		}
		filings = slices.DeleteFunc(filed, func(filing legionfacts.Filing) bool {
			return (filedSeries && filing.Class != class) || !seriescut.InCut(cut, filing.Root == filing.Key) ||
				(read.request.row != "" && filing.Key != read.request.row)
		})
	}
	if !filedSeries {
		stored, err := legionfacts.ReadClosedIn(ctx, read.tx, read.project, read.rng.days.From, read.rng.days.To, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		closed = slices.DeleteFunc(stored, func(row legionfacts.Row) bool {
			return !seriescut.InCut(cut, row.Root) || (read.request.row != "" && row.Issue != read.request.row)
		})
	}
	// closedFilings is the filing of each issue the range both filed and closed, by issue: its
	// closed row states it, and the filings' rows leave it out. Only a read of every series of
	// legion-splitting reads both.
	var closedFilings map[string]legionfacts.Filing
	if len(filings) > 0 && len(closed) > 0 {
		closedFilings = make(map[string]legionfacts.Filing)
		closedIssues := make(map[string]bool, len(closed))
		for _, row := range closed {
			closedIssues[row.Issue] = true
		}
		filings = slices.DeleteFunc(filings, func(filing legionfacts.Filing) bool {
			if closedIssues[filing.Key] {
				closedFilings[filing.Key] = filing
			}
			return closedIssues[filing.Key]
		})
	}
	keysOf := func(filings []legionfacts.Filing, closed []legionfacts.Row) []string {
		keys := make([]string, 0, len(filings)+len(closed))
		for _, filing := range filings {
			keys = append(keys, filing.Key)
		}
		for _, row := range closed {
			keys = append(keys, row.Issue)
		}
		return keys
	}
	var repos map[string]string
	if len(read.repos) > 0 {
		resolved, err := issueReposIn(ctx, read.tx, read.project, keysOf(filings, closed))
		if err != nil {
			return nil, err
		}
		repos = resolved
		filings = slices.DeleteFunc(filings, func(filing legionfacts.Filing) bool { return !slices.Contains(read.repos, repos[filing.Key]) })
		closed = slices.DeleteFunc(closed, func(row legionfacts.Row) bool { return !slices.Contains(read.repos, repos[row.Issue]) })
	}
	total := len(filings) + len(closed)
	return func(ctx context.Context, skip, want int) ([]evalItemRow, int, error) {
		start := min(skip, total)
		end := start + min(want, total-start)
		pageFilings := filings[min(start, len(filings)):min(end, len(filings))]
		pageClosed := closed[max(start-len(filings), 0):max(end-len(filings), 0)]
		keys := keysOf(pageFilings, pageClosed)
		pageRepos := repos
		if pageRepos == nil {
			resolved, err := issueReposIn(ctx, read.tx, read.project, keys)
			if err != nil {
				return nil, 0, err
			}
			pageRepos = resolved
		}
		issues, err := legionfacts.ReadItemIssues(ctx, read.tx, keys)
		if err != nil {
			return nil, 0, err
		}
		items := append(legionfacts.FilingItemRows(pageFilings), legionfacts.ItemRows(pageClosed, pageRepos, closedFilings)...)
		rows := make([]evalItemRow, len(items))
		for index, item := range legionfacts.WithIssues(items, issues) {
			rows[index] = evalItemRow{
				RowKey: item.RowKey, RowKind: item.RowKind, Cols: item.Columns, MeasuredAt: item.MeasuredAt,
				Source: item.Source, Href: item.Href, Links: []evals.Link{}, Range: read.rng.label,
			}
		}
		return rows, total, nil
	}, nil
}

// issueReposIn is the repository each of keys, issues of project, resolves to now, read in tx: the
// one the day rows cut it by (legionfacts.ReadRepos), where legionfacts.DefaultRepo, which a row of
// an issue that owns no repository is stored under, stands for the project's published default
// repository (evals.PublishedDefaultIn), so the items read shows and filters that repository and a
// default move moves the cut and rewrites no row. An issue that resolves to none, or to the default
// while the project publishes none, has no entry.
func issueReposIn(ctx context.Context, tx pgx.Tx, project string, keys []string) (map[string]string, error) {
	repos, err := legionfacts.ReadRepos(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	published, err := evals.PublishedDefaultIn(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	for key, repo := range repos {
		if repo == legionfacts.DefaultRepo {
			if published == "" {
				delete(repos, key)
				continue
			}
			repos[key] = published
		}
	}
	return repos, nil
}

// unownedItemRows is unowned-p0's issues: the project's open P0 issues with no owner now
// (delivery.ListUnownedP0), the count its day rows record, answered in the window alone since
// the count is of the present; where the request names repositories, those of the issues that
// resolve to one of them (issueReposIn), which those repositories' rows count
// (evals.Store.WriteUnownedP0Day).
func (s *server) unownedItemRows(ctx context.Context, read evalItemsRead) ([]evalItemRow, error) {
	if read.rng.label != evals.RangeWindow {
		return nil, nil
	}
	issues, err := delivery.ListUnownedP0(ctx, read.tx, read.project)
	if err != nil {
		return nil, err
	}
	if len(read.repos) > 0 {
		keys := make([]string, len(issues))
		for index, issue := range issues {
			keys[index] = issue.Key
		}
		repos, err := issueReposIn(ctx, read.tx, read.project, keys)
		if err != nil {
			return nil, err
		}
		issues = slices.DeleteFunc(issues, func(issue delivery.UnownedIssue) bool { return !slices.Contains(read.repos, repos[issue.Key]) })
	}
	now := time.Now().UTC()
	rows := make([]evalItemRow, len(issues))
	for index, issue := range issues {
		rows[index] = evalItemRow{
			RowKey: issue.Key, RowKind: evalRowIssue, Cols: map[string]any{legionfacts.ColumnTitle: issue.Title},
			MeasuredAt: now, Source: "delivery.ListUnownedP0", Href: "/issues/" + issue.Key, Links: []evals.Link{},
			Range: read.rng.label,
		}
	}
	return rows, nil
}

// counted is the row keys of the items family's day rows of the project counted on the days of
// days, under the deploy repositories the eval's read reads (evals.DeployRepoOf), those of the
// repositories the request names where it names any. Those of the range's own days are read once
// a range (evalRangeReads), for every reader of the range that reads them.
func (s *server) counted(ctx context.Context, read evalItemsRead, family string, days evals.Range) (map[string]bool, error) {
	ranged := days == read.rng.days
	if keys, held := read.shared.counted[family]; ranged && held {
		return keys, nil
	}
	items, err := evals.CountedIn(ctx, read.tx, read.project, family, evals.DeployRepoOf(read.entry.Definition, read.deployRepos), read.repos, days)
	if err != nil {
		return nil, err
	}
	keys := make(map[string]bool, len(items))
	for _, item := range items {
		keys[item.RowKey] = true
	}
	if ranged {
		if read.shared.counted == nil {
			read.shared.counted = map[string]map[string]bool{}
		}
		read.shared.counted[family] = keys
	}
	return keys, nil
}

// pullRequestItemRows is the pull requests a delivery eval's day rows of the range counted: those
// merged in it (delivery.ListPullRequestsInWindow, as the day builder reads them), each with the
// first deploy that ships it among the deploy repositories the eval reads, each under its own rule
// (repoRules, the apply runs delivery.ReadApplyRows reads of the range, as delivery.ReadMergedRows
// reads them beside the same pull requests, and delivery.ContainingRun), none for an eval no
// deploy repository moves, and its four lead times, each built by its eval's day builder over the
// one pull request (measures.MergeToProductionDay and the rest), so a row's minutes are its part
// of that eval's day.
func (s *server) pullRequestItemRows(ctx context.Context, read evalItemsRead) ([]evalItemRow, error) {
	members, err := s.counted(ctx, read, evals.KindDelivery, read.rng.days)
	if err != nil {
		return nil, err
	}
	rules, err := s.repoRules(ctx, read)
	if err != nil {
		return nil, err
	}
	prs, err := delivery.ListPullRequestsInWindow(ctx, read.tx, read.rng.days.From, read.rng.days.To)
	if err != nil {
		return nil, err
	}
	shipping := map[string]*delivery.Apply{}
	for _, rule := range rules {
		applyRows, err := delivery.ReadApplyRows(ctx, read.tx, rule, read.rng.days.From)
		if err != nil {
			return nil, err
		}
		applies := delivery.ProductionApplies(applyRows.Runs, applyRows.Jobs, rule.Production()).Applies
		for _, pr := range prs {
			key := evals.PullRequestMember(pr.Repo, pr.Number)
			if apply := delivery.ContainingRun(pr, rule.DeployRepo, applies); apply != nil && (shipping[key] == nil || apply.CompletedAt.Before(shipping[key].CompletedAt)) {
				shipping[key] = apply
			}
		}
	}
	var rows []evalItemRow
	for _, pr := range prs {
		if pr.CreatedAt == nil || pr.MergedAt == nil || !members[evals.PullRequestMember(pr.Repo, pr.Number)] {
			continue
		}
		measured := measures.PROf(pr, shipping[evals.PullRequestMember(pr.Repo, pr.Number)])
		day, one := measures.Midnight(*pr.MergedAt), []measures.PR{measured}
		rows = append(rows, evalItemRow{
			RowKey:  measured.ID,
			RowKind: evalRowPullRequest,
			Cols: map[string]any{
				"repo": pr.Repo, "number": pr.Number, "title": pr.Title, "author": pr.Author, "issue": pr.IssueKey,
				"created_at": pr.CreatedAt, "merged_at": pr.MergedAt, "first_commit_at": pr.FirstCommitAt,
				"rework": pr.Rework, "deploy_run_id": measured.DeployRunID, "deployed_at": measured.DeployedAt,
				"merge_to_production_minutes":        sampleOf(measures.MergeToProductionDay(day, one)),
				"first_commit_to_production_minutes": sampleOf(measures.FirstCommitToProductionDay(day, one)),
				"open_to_production_minutes":         sampleOf(measures.OpenToProductionDay(day, one)),
				"open_to_merge_minutes":              sampleOf(measures.OpenToMergeDay(day, one)),
			},
			MeasuredAt: *pr.MergedAt,
			Source:     "delivery.ListPullRequestsInWindow",
			Href:       pr.URL,
			Links:      []evals.Link{},
			Range:      read.rng.label,
		})
	}
	return rows, nil
}

// sampleOf is the one value a day part built over one item holds, nil where the item added none.
func sampleOf(parts []measures.DayPart) *float64 {
	for _, part := range parts {
		if len(part.Samples) > 0 {
			return new(part.Samples[0])
		}
	}
	return nil
}

// deployItemRows is the deploy runs a delivery eval's day rows of the range counted: each deploy
// repository's deploy workflow runs on main started in it (repoRules, delivery.ReadDeploys under
// that repository's rule, as the day builder reads them), each with whether it reached production
// and how many pull requests it ships (delivery.Deploys.ShippedBy, the rule with_prs counts by,
// over delivery.ReadMergedRows' rows: the pull requests merged in the range, read once, and the
// repository's apply runs, delivery.ReadApplyRows).
func (s *server) deployItemRows(ctx context.Context, read evalItemsRead) ([]evalItemRow, error) {
	members, err := s.counted(ctx, read, evals.KindDelivery, read.rng.days)
	if err != nil {
		return nil, err
	}
	rules, err := s.repoRules(ctx, read)
	if err != nil || len(rules) == 0 {
		return nil, err
	}
	prs, err := delivery.ListPullRequestsInWindow(ctx, read.tx, read.rng.days.From, read.rng.days.To)
	if err != nil {
		return nil, err
	}
	var rows []evalItemRow
	for _, rule := range rules {
		deploys, err := delivery.ReadDeploys(ctx, read.tx, rule, read.rng.days.From, read.rng.days.To)
		if err != nil {
			return nil, err
		}
		applies, err := delivery.ReadApplyRows(ctx, read.tx, rule, read.rng.days.From)
		if err != nil {
			return nil, err
		}
		shipped := deploys.ShippedBy(delivery.MergedRows{PullRequests: prs, ApplyRuns: applies.Runs, ApplyJobs: applies.Jobs}, rule)
		reached := map[int64]bool{}
		for _, apply := range deploys.Applies {
			reached[apply.RunID] = true
		}
		for _, run := range deploys.Started.Runs {
			if !members[evals.RunMember(run.Repo, run.RunID)] {
				continue
			}
			rows = append(rows, runItemRow(run, evalRowDeploy, "delivery.ReadDeploys", read.rng.label, map[string]any{
				"reached_production": reached[run.RunID], "shipped_prs": len(shipped[run.RunID]),
			}))
		}
	}
	return rows, nil
}

// failureItemsOf is the rows of the record behind read's eval, a failure measure, on the range's
// days, as its day rows count them (evals.FailureRecord.Items over the record evals.FailureRecordIn
// reads once a request, evalRequestReads), kept once a range (evalRangeReads): its deploys and its
// failures both read them. Of a request naming repositories it keeps those counted through a
// deploy of one of them, the rows of those repositories' day rows.
func (s *server) failureItemsOf(ctx context.Context, read evalItemsRead) ([]evals.FailureItem, error) {
	if !read.once.failuresRead {
		record, err := evals.FailureRecordIn(ctx, read.tx, s.deps.Attributor, read.project, read.entry.Definition.Slug)
		if err != nil {
			return nil, err
		}
		read.once.failures, read.once.failuresRead = record, true
	}
	if !read.shared.failuresRead {
		items := read.once.failures.Items(read.rng.days)
		if len(read.repos) > 0 {
			items = slices.DeleteFunc(items, func(item evals.FailureItem) bool { return !slices.Contains(read.repos, item.Repo) })
		}
		read.shared.failures, read.shared.failuresRead = items, true
	}
	return read.shared.failures, nil
}

// failureDeployItemRows is the deploys of the record a failure measure's day rows of the range
// count (failureItemsOf), each with its relation to the measure.
func (s *server) failureDeployItemRows(ctx context.Context, read evalItemsRead) ([]evalItemRow, error) {
	return s.failureRowsOf(ctx, read, prodevents.KindDeploy)
}

// failureItemRows is the failures of the record a failure measure's day rows of the range count
// (failureItemsOf), each with its relation to the measure.
func (s *server) failureItemRows(ctx context.Context, read evalItemsRead) ([]evalItemRow, error) {
	return s.failureRowsOf(ctx, read, prodevents.KindFailure)
}

// failureRowsOf is the rows of kind (a deploy or a failure) of failureItemsOf, each as an items
// row: keyed by its id in the record, its columns its own and its relation, the repository of the
// deploy it is counted through, and a deploy's count of counted failures or a failure's minutes to
// restore; measured at the moment it counts on (evals.FailureItem.At), and addressed by its url.
func (s *server) failureRowsOf(ctx context.Context, read evalItemsRead, kind string) ([]evalItemRow, error) {
	items, err := s.failureItemsOf(ctx, read)
	if err != nil {
		return nil, err
	}
	var rows []evalItemRow
	for _, item := range items {
		event := item.Event
		if event.Kind != kind {
			continue
		}
		cols := map[string]any{
			"relation": item.Relation, "repo": item.Repo, "source": event.Source, "source_ref": event.SourceRef,
			"pull_requests": event.PullRequests, "note": event.Note,
		}
		rowKind := evalRowDeploy
		if kind == prodevents.KindDeploy {
			cols["status"], cols["started_at"], cols["finished_at"], cols["failures"] = event.Status, event.StartedAt, event.FinishedAt, item.Failures
		} else {
			rowKind = evalRowFailure
			cols["deploy_id"], cols["signal"], cols["detected_at"] = event.DeployID, event.Signal, event.DetectedAt
			cols["restored_at"], cols["restored_by_deploy"], cols["minutes"] = event.RestoredAt, event.RestoredByDeploy, item.Minutes
		}
		rows = append(rows, evalItemRow{
			RowKey: event.ID, RowKind: rowKind, Cols: cols, MeasuredAt: item.At, Source: "production_events",
			Href: event.URL, Links: []evals.Link{}, Range: read.rng.label,
		})
	}
	return rows, nil
}

// runItemRow is one run as an items row, keyed `<repo>/<run id>`, its columns the run's own and
// extra, measured when it started, which is what the deploy and CI measures count a run by, and
// addressed by its page on GitHub.
func runItemRow(run delivery.DeliveryRun, kind, source, label string, extra map[string]any) evalItemRow {
	cols := map[string]any{
		"repo": run.Repo, "run_id": run.RunID, "pr_number": run.PRNumber, "event": run.Event, "head_sha": run.HeadSHA,
		"started_at": run.StartedAt, "completed_at": run.CompletedAt, "conclusion": run.Conclusion,
	}
	maps.Copy(cols, extra)
	return evalItemRow{
		RowKey: run.Repo + "/" + strconv.FormatInt(run.RunID, 10), RowKind: kind, Cols: cols, MeasuredAt: run.StartedAt,
		Source: source, Href: run.URL, Links: []evals.Link{}, Range: label,
	}
}

// runItemRows is the runs a CI eval's day rows of the range counted: each deploy repository's
// (repoRules, delivery.ReadCIRows under that repository's rule, as the day builder reads them):
// pr-ci's pull-request checks runs, each with its wall time and outcome, and a deploy card's
// eval's push runs on main, each with the card's job's minutes and outcome; each built by its
// eval's day builder over the one run (measures.PRChecksDay, measures.DeployJobsDay), so a row's
// minutes are its part of that eval's day.
func (s *server) runItemRows(ctx context.Context, read evalItemsRead) ([]evalItemRow, error) {
	members, err := s.counted(ctx, read, evals.KindCI, read.rng.days)
	if err != nil {
		return nil, err
	}
	rules, err := s.repoRules(ctx, read)
	if err != nil {
		return nil, err
	}
	card, isCard := evals.CardOf(read.entry.Definition.Slug)
	var rows []evalItemRow
	for _, rule := range rules {
		cards := measures.DeployCards(rule)
		ci, err := delivery.ReadCIRows(ctx, read.tx, rule.DeployRepo, read.rng.days.From, read.rng.days.To, measures.DeployCardJobNames(cards))
		if err != nil {
			return nil, err
		}
		runs, jobs := ci.Checks.Runs, ci.Checks.Jobs
		cardIndex := -1
		if isCard {
			runs, jobs = ci.Deploys.Runs, ci.Deploys.Jobs
			cardIndex = slices.IndexFunc(cards, func(c measures.DeployJobCard) bool { return c.CardID == card })
		}
		for _, run := range runs {
			if !members[evals.RunMember(run.Repo, run.RunID)] {
				continue
			}
			day, one := measures.Midnight(run.StartedAt), []delivery.DeliveryRun{run}
			var parts []measures.DayPart
			extra := map[string]any{}
			if isCard {
				if cardIndex < 0 {
					continue
				}
				parts = measures.DeployJobsDay(day, one, jobs, cards)[card]
				extra["job"] = strings.Join(cards[cardIndex].JobNames, " or ")
			} else {
				parts = slices.DeleteFunc(measures.PRChecksDay(day, one, jobs), func(part measures.DayPart) bool {
					return part.Series != measures.SeriesMinutes
				})
				extra["jobs"] = len(jobs[run.RunID])
			}
			extra["minutes"], extra["outcome"] = sampleOf(parts), outcomeOf(parts)
			rows = append(rows, runItemRow(run, evalRowRun, "delivery.ReadCIRows", read.rng.label, extra))
		}
	}
	return rows, nil
}

// outcomeOf is the outcome a timing part built over one result counts, "" where it counts none (a
// result skipped, or still running).
func outcomeOf(parts []measures.DayPart) string {
	for _, part := range parts {
		for _, outcome := range []string{measures.CountSuccess, measures.CountFailure, measures.CountCancelled} {
			if part.Counts[outcome] > 0 {
				return outcome
			}
		}
	}
	return ""
}

// jobItemRows is pr-ci's jobs over the range: with sort failures, the jobs of each deploy
// repository that failed in the 24 hours before the range's end (failingJobRows, keyed by
// repository and name), most failures first; otherwise, keyed by the job's name, each job's
// figures, its unlisted `job:<name>` day rows of the range folded by measures.FoldTiming, by name,
// or with sort median the one ranking the Pipeline's slowest-jobs table shows the first
// measures.SlowestJobs of (measures.FoldSlowestJobs), with each job's cell over the range's days
// alone (measures.SlowestJobTotals): every job with the job series' min_n timed results over the
// range's days, and one at least (eval_series `job:*`, slowestJobsFloor, which the answer names in
// min_n), slowest first. A series filter names one job's series. An eval with no job series
// answers none. Each job links to its `job:<name>` day rows over the range as it was asked for
// (read.rng.start and end), which the items route reads as the same days: the range's whole days
// are a day longer where it starts inside one, and past the 84 days the route takes where it was
// 84 days long.
//
// The cells come from the eval's stored figures of the range where they hold them
// (evals.StoredJobsIn: a range of a length the Evals tab offers, of the project's own rows or of
// one repository, which the stored figures serve), the same cells folded ahead of the read
// (measures.JobCells), ranked by the same rule (measures.RankSlowestJobs); and from the day rows
// otherwise, and wherever a series filter names one job, so the first paint's slowest-jobs read
// reads no job row of the range with its samples (dispatch://INFRA-2918, T33).
func (s *server) jobItemRows(ctx context.Context, read evalItemsRead) ([]evalItemRow, error) {
	index := slices.IndexFunc(read.entry.Series, isJobSeries)
	if index < 0 {
		return nil, nil
	}
	if read.request.sort == evalSortFailures {
		return s.failingJobRows(ctx, read)
	}
	floor := slowestJobsFloor(read.entry.Series[index])
	var cells []measures.JobCell
	var newest map[string]time.Time
	stored, held := evals.StoredJobs{}, false
	if read.request.series == "" {
		var err error
		if stored, held, err = evals.StoredJobsIn(ctx, read.tx, read.entry, read.repos, read.rng.days); err != nil {
			return nil, err
		}
	}
	switch {
	case held && read.request.sort == evalSortMedian:
		cells, newest = measures.RankSlowestJobs(stored.Cells, floor), stored.Newest
	case held:
		cells, newest = stored.Cells, stored.Newest
	default:
		days, err := s.evalDaysOf(ctx, read)
		if err != nil {
			return nil, err
		}
		var parts []measures.DayPart
		newest = map[string]time.Time{}
		for _, day := range days {
			name, job := strings.CutPrefix(day.Series, measures.JobSeriesPrefix)
			if !job {
				continue
			}
			parts = append(parts, day.DayPart)
			if day.Day.After(newest[name]) {
				newest[name] = day.Day
			}
		}
		if read.request.sort == evalSortMedian {
			// The range's own days: its day rows are of no other.
			cells = measures.SlowestJobTotals(parts, evalRangeDays(read.rng.days), floor)
		} else {
			cells = measures.JobCells(parts)
		}
	}
	rows := make([]evalItemRow, len(cells))
	for position, job := range cells {
		behind := url.Values{
			"from": {read.rng.start.Format(time.RFC3339Nano)}, "to": {read.rng.end.Format(time.RFC3339Nano)},
			"series": {measures.JobSeriesPrefix + job.Name}, "row_kind": {evalRowDay},
		}
		if len(read.request.repos) > 0 {
			behind["repo"] = read.request.repos
		}
		rows[position] = evalItemRow{
			RowKey:  job.Name,
			RowKind: evalRowJob,
			Cols: map[string]any{
				"name": job.Name, "n": job.Cell.N, "median_minutes": job.Cell.MedianMinutes, "p90_minutes": job.Cell.P90Minutes,
				"success": job.Cell.Success, "failure": job.Cell.Failure, "cancelled": job.Cell.Cancelled,
				"success_rate": job.Cell.SuccessRate,
			},
			MeasuredAt: newest[job.Name],
			Source:     "measures.FoldTiming",
			Href:       evalItemsPath(read.project, read.entry.Definition.Slug) + "?" + behind.Encode(),
			Links:      []evals.Link{},
			Range:      read.rng.label,
		}
	}
	return rows, nil
}

// isJobSeries is whether series is pr-ci's job series (evals.SeriesJobs), whose min_n is the floor
// of its slowest jobs.
func isJobSeries(series evals.Series) bool {
	return series.Series == evals.SeriesJobs
}

// slowestJobsFloor is the fewest timed results a job needs over a range to be ranked among pr-ci's
// slowest (measures.FoldSlowestJobs), from jobs, the eval's job series: its min_n
// (evals.SlowestJobsMinN), and 1 where that is none, since a job with no timed result has no median
// to rank by. The Pipeline states its own floor so (deliveryPipelinePRChecks.SlowestMinResults).
func slowestJobsFloor(jobs evals.Series) int {
	return max(evals.SlowestJobsMinN(jobs.MinN), 1)
}

// failingJobRows is pr-ci's jobs that failed in the measures.FailingWindow before the range's end:
// of each deploy repository the eval reads (repoRules), of the pull-request checks runs started on
// the range's days, the runs measures.FailingJobs picks, those that completed in the FailingWindow
// up to the end (delivery.ReadPRChecksCompletedIn, which reads them by their completion and every
// job of each, rather than every run of the range with every job), those the project's CI day rows
// counted, through measures.FailingJobs under that repository's roll-up job. The day rows count a
// run on the day it started, so the items they counted are read on the days the runs read started
// on alone. A job belongs to its repository's workflow, so each repository's jobs are rows of their
// own, keyed `<repo>/<name>` (failingJobKey) and naming their repository, each with its failures,
// its results and its latest failed run, which it links to; most failures first. Of one repository
// they are the list the Pipeline route's failing-jobs table answers for an `at` at the range's end
// when the range starts on the first of the seven days that at shows; the Pipeline tallies the
// jobs of one name of every repository as one. The runs it counts, of every repository, are kept
// for the range (evalRangeReads.failing), so the live view of the list expires as each run's
// failures leave the 24 hours (failingJobsNextExpiry). An entering request's window also keeps the
// first completion past its end of a run the list would read (delivery.FirstPRChecksCompletionAfter,
// one probe of one row a repository; evalRangeReads.failingEnters): a live preset's end is the
// present, which takes that run in once it reaches the completion, with no change to mark the view
// then, since the run was stored before the read.
func (s *server) failingJobRows(ctx context.Context, read evalItemsRead) ([]evalItemRow, error) {
	end := read.rng.end
	span := read.rng.days
	rules, err := s.repoRules(ctx, read)
	if err != nil {
		return nil, err
	}
	type repoChecks struct {
		rule   delivery.DeliverySettings
		checks delivery.RunsWithJobs
	}
	var repos []repoChecks
	var enters time.Time
	first := span.To
	for _, rule := range rules {
		checks, err := delivery.ReadPRChecksCompletedIn(ctx, read.tx, rule.DeployRepo, span.From, span.To, end.Add(-measures.FailingWindow), end)
		if err != nil {
			return nil, err
		}
		if read.request.entering && read.rng.label == evals.RangeWindow {
			later, err := delivery.FirstPRChecksCompletionAfter(ctx, read.tx, rule.DeployRepo, span.From, span.To, end)
			if err != nil {
				return nil, fmt.Errorf("read the first completion of %s's pull-request checks runs past %s: %w", rule.DeployRepo, end.Format(time.RFC3339Nano), err)
			}
			if later != nil && (enters.IsZero() || later.Before(enters)) {
				enters = *later
			}
		}
		if len(checks.Runs) == 0 {
			continue
		}
		// The runs come oldest start first, so the first started on the first day any of them did.
		if day := measures.Midnight(checks.Runs[0].StartedAt); day.Before(first) {
			first = day
		}
		repos = append(repos, repoChecks{rule: rule, checks: checks})
	}
	if read.rng.label == evals.RangeWindow {
		read.shared.failingEnters = enters
	}
	if len(repos) == 0 {
		return nil, nil
	}
	members, err := s.counted(ctx, read, evals.KindCI, evals.Range{From: first, To: span.To})
	if err != nil {
		return nil, err
	}
	type repoJob struct {
		repo string
		job  measures.FailingJob
	}
	var failing []repoJob
	var counted []delivery.DeliveryRun
	for _, one := range repos {
		runs := slices.DeleteFunc(one.checks.Runs, func(run delivery.DeliveryRun) bool { return !members[evals.RunMember(run.Repo, run.RunID)] })
		counted = append(counted, runs...)
		for _, job := range measures.FailingJobs(runs, one.checks.Jobs, end, deref(one.rule.PRChecksRollupJobName)) {
			failing = append(failing, repoJob{repo: one.rule.DeployRepo, job: job})
		}
	}
	read.shared.failing = counted
	slices.SortStableFunc(failing, func(a, b repoJob) int { return b.job.Failures - a.job.Failures })
	var rows []evalItemRow
	for _, one := range failing {
		job := one.job
		if read.request.series != "" && read.request.series != measures.JobSeriesPrefix+job.Name {
			continue
		}
		rows = append(rows, evalItemRow{
			RowKey:  failingJobKey(one.repo, job.Name),
			RowKind: evalRowJob,
			Cols: map[string]any{
				"name": job.Name, "repo": one.repo, "failures": job.Failures, "results": job.Results,
				"last_failed_at": job.LastFailedAt, "last_run_url": job.LastRunURL,
			},
			MeasuredAt: job.LastFailedAt,
			Source:     "measures.FailingJobs",
			Href:       job.LastRunURL,
			Links:      []evals.Link{},
			Range:      read.rng.label,
		})
	}
	return rows, nil
}

// failingJobKey is the row key of a failing job of repo's workflow named name: `<repo>/<name>`, as
// a run row is `<repo>/<run id>`, since two repositories' workflows can name a job alike.
func failingJobKey(repo, name string) string {
	return repo + "/" + name
}
