package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// issueListContinuationRefused answers the refusals of a list request's continuation keys that
// come before any page of the list is read, in the order of dispatch://INFRA-7641/spec ("The
// order of the refusals"), and reports whether it answered one. The decoder's refusals of a
// malformed value come before it, and on GET /api/v2/projects/{key}/issues so does the route's
// 404; a first page with continuation=true and a later page with page_token both pass through it.
// A changed_after read keeps a cursor of its own, changed_through, and takes neither
// continuation=true nor page_token: 400 INVALID_QUERY. A query that holds the key offset, whatever
// its value, offset=0 among them, beside page_token or beside continuation=true: 400
// PAGE_TOKEN_OFFSET, since a continued list's place is its token's. Whether offset was sent is the
// decoder's record of the query to say (v2QueryValues): the decoded offset is 0 for offset=0 and
// for no offset alike. Any sort reads a continued list: its first page keeps the list in that
// order, and the filter digest binds it.
func issueListContinuationRefused(w http.ResponseWriter, r *http.Request, filters issueFiltersV2) bool {
	if !filters.Continuation && filters.PageToken == nil {
		return false
	}
	if filters.ChangedAfter != nil {
		writeError(w, r, apicode.InvalidQuery,
			`changed_after reads a cursor of its own and takes neither continuation nor page_token: read the next page from the page's changed_through, which its Link rel="next" names`)
		return true
	}
	if _, sent := v2QueryValues(r)["offset"]; sent {
		writeError(w, r, apicode.PageTokenOffset,
			"a continued list's place is its page_token's, so it takes no offset: send continuation=true or page_token without offset, or page by offset without either")
		return true
	}
	return false
}

// issueContinuationRow is what a continuation's row binds beside its kept keys
// (dispatch://INFRA-7641/spec, "The continuation"): its random 128-bit id, the caller's key owner
// (requestKeyLogin, as a keyed write records it), the route its first page was read on and that
// route's project path, and the digest of the list's filters (continuation.FilterDigest).
type issueContinuationRow struct {
	id      uuid.UUID
	owner   string
	route   string
	path    string
	filters string
}

// newIssueContinuationRow is the row a first page of r keeps its list under: an id of 128 bits
// from crypto/rand, owner, r's route pattern (r.Pattern: GET /api/v2/issues or
// GET /api/v2/projects/{key}/issues, the two the table's route check takes), the project key of
// the second route and "" on the first, and the digest of r's query as the decoder accepted it.
func newIssueContinuationRow(r *http.Request, owner string) issueContinuationRow {
	var id uuid.UUID
	// crypto/rand's Read fills id whole and never fails.
	_, _ = rand.Read(id[:])
	return issueContinuationRow{
		id: id, owner: owner, route: r.Pattern, path: r.PathValue("key"),
		filters: continuation.FilterDigest(v2QueryValues(r)),
	}
}

// arguments are the row's parameters of a key statement, the last five it binds
// (issueContinuationWrite): the id, as text the statement casts to uuid, the owner, the route, the
// path and the filters.
func (row issueContinuationRow) arguments() []any {
	return []any{row.id.String(), row.owner, row.route, row.path, row.filters}
}

// continuedFirstPage is what the transaction of a first page with continuation=true read and
// kept: the page's items, the list's total (the count of its kept keys), and the expires_at of the
// continuation it kept, nil where the page holds the whole list and it kept none.
type continuedFirstPage struct {
	items   []issueListItemV2
	total   int
	expires *time.Time
}

// answerContinuedIssueListV2 answers a first page with continuation=true of read's list, owner the
// caller's key owner (dispatch://INFRA-7641/spec, "The first page" and "The first page's
// statements"). The roster, an input of the list as its filters are, is read once, before the
// transaction opens, where route_status filters the list: Dispatch calls the listener before a
// transaction opens, never inside one (packages/envoy/AGENTS.md). ref= and the viewer are already
// resolved, by the route's handler. Every statement of the page then runs in one REPEATABLE READ
// transaction (readContinuedFirstPage), so the page and the kept keys read one snapshot and agree,
// and the transaction commits before the status and the body are written: a commit that fails
// answers its error, with no Link. After the commit its items take their route reach: under
// route_status the roster's, else read as the same page without continuation reads it after its
// page (enrichIssueListV2). Where the transaction kept a continuation, the answer adds
// (Header().Add, so a Link value another layer set stays beside it) Link: <the next target>;
// rel="next", whose token names the continuation, the place after the page's last item and the
// row's expires_at.
func (s *server) answerContinuedIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, owner string) {
	ctx := r.Context()
	var roster routeRoster
	if read.routeStatus != "" {
		var ok bool
		if roster, ok = s.resolveRosterForListing(w, r, read.routeStatus); !ok {
			return
		}
	}
	row := newIssueContinuationRow(r, owner)
	var page continuedFirstPage
	err := pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var err error
		page, err = readContinuedFirstPage(ctx, tx, read, roster, row)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items := page.items
	if read.routeStatus == "" {
		var ok bool
		if items, ok = s.enrichIssueListV2(w, r, items); !ok {
			return
		}
	} else {
		for i := range items {
			items[i].IssueRouteReach = roster.reach(items[i].Route)
		}
	}
	if page.expires != nil {
		token := continuation.Token{ID: row.id, Place: uint32(len(items)), Expires: *page.expires}
		w.Header().Add("Link", continuation.NextLink(r.URL.EscapedPath(), v2QueryValues(r), token.Encode()))
	}
	WriteJSON(w, http.StatusOK, newIssueListPageV2(items, page.total, read.page))
}

// The transaction-local settings around a first page's key statement (keyStatementSettings), each
// written with set_config(name, value, true), the transaction-local function form of SET LOCAL, so
// no session state is ever bound. Each statement that sets first reads the values it replaces in a
// materialized term and keeps each in a placeholder setting of its own (dispatch.restore_<name>),
// which its restore puts back right after the key statement, before keepIssueList or
// readPageSummaries runs: the restore goes in the key statement's batch (sendKeyStatement), so it
// cannot take the earlier values as parameters.
//
// issueKeyStatementPinsStatement turns enable_seqscan, enable_bitmapscan and enable_sort off (the
// plan pins) for the index form. With them Postgres reads issues_list_order or
// issues_project_list_order by an index-only scan with no sort however many of the heap's pages
// are not all-visible; without them, where many are not, it plans a sequential scan and an
// external sort of the whole list, which is slower (dispatch://INFRA-7641/spec, "The key statement
// reads through the list-order indexes, under plan pins").
//
// issueKeyStatementPlannerStatement sets work_mem to issueKeyStatementWorkMem and
// random_page_cost to issueKeyStatementRandomPageCost for every other key statement of the plain
// list, and the planner chooses its plan. work_mem holds the largest sort of a list's matches
// measured at ten times (15,031 kB, the 160,597 issues a window keeps) and the hash of the stored
// keys of every issue, which at the default 4 MB is tested row by row instead. random_page_cost
// states that a read of an issue's row by an index costs about what a sequential read does, as
// it does when issues is in memory: under it the planner walks the list-order index for a filter
// that keeps most of the list, and scans and sorts the matches of one that keeps few.
const (
	issueKeyStatementPinsStatement = `with before as materialized (
		select current_setting('enable_seqscan') as seqscan,
		       current_setting('enable_bitmapscan') as bitmapscan,
		       current_setting('enable_sort') as sort
	)
	select set_config('dispatch.restore_enable_seqscan', b.seqscan, true),
	       set_config('dispatch.restore_enable_bitmapscan', b.bitmapscan, true),
	       set_config('dispatch.restore_enable_sort', b.sort, true),
	       set_config('enable_seqscan', 'off', true),
	       set_config('enable_bitmapscan', 'off', true),
	       set_config('enable_sort', 'off', true)
	from before b`

	issueKeyStatementPinsRestoreStatement = `select set_config('enable_seqscan', current_setting('dispatch.restore_enable_seqscan'), true),
	       set_config('enable_bitmapscan', current_setting('dispatch.restore_enable_bitmapscan'), true),
	       set_config('enable_sort', current_setting('dispatch.restore_enable_sort'), true)`

	issueKeyStatementWorkMem        = "64MB"
	issueKeyStatementRandomPageCost = "1.1"

	issueKeyStatementPlannerStatement = `with before as materialized (
		select current_setting('work_mem') as work_mem,
		       current_setting('random_page_cost') as random_page_cost
	)
	select set_config('dispatch.restore_work_mem', b.work_mem, true),
	       set_config('dispatch.restore_random_page_cost', b.random_page_cost, true),
	       set_config('work_mem', '` + issueKeyStatementWorkMem + `', true),
	       set_config('random_page_cost', '` + issueKeyStatementRandomPageCost + `', true)
	from before b`

	issueKeyStatementPlannerRestoreStatement = `select set_config('work_mem', current_setting('dispatch.restore_work_mem'), true),
	       set_config('random_page_cost', current_setting('dispatch.restore_random_page_cost'), true)`
)

// issueContinuationAsyncCommitStatement is the first statement of a first page's transaction with
// continuation=true: synchronous_commit off for that transaction alone, so its COMMIT returns
// without waiting for its WAL to reach the disk, a wait that the about 0.9 MB of key rows of the
// largest list's first page makes long on a slow disk. The transaction writes nothing but the
// continuation's rows in issue_continuations and issue_continuation_keys: the caller's resolution
// (a DPoP proof, a token's last_used_at) runs before it begins. A crash can then lose only
// continuations committed within three times wal_writer_delay before it (PostgreSQL's
// "Asynchronous Commit"), and their readers' next page is refused as for a row that is gone, so
// they start again from a first page.
const issueContinuationAsyncCommitStatement = `select set_config('synchronous_commit', 'off', true)`

// keyStatementSettings answers the statements that set and restore the settings read's key
// statement (or its routes form under route_status) runs under, "" for none: the plan pins around
// the index form, which reads the list-order index alone, and the planner's settings around any
// other key statement of the plain list (issueKeyStatementPlannerStatement), filtered, stored or a
// routes form. Under ancestor= or key= the key statement starts from the tree or the named keys and
// sorts that small set, so it takes neither.
func keyStatementSettings(read v2IssueListRead) (set, restore string) {
	switch {
	case read.filters.Ancestor || read.filters.Key:
		return "", ""
	case read.index:
		return issueKeyStatementPinsStatement, issueKeyStatementPinsRestoreStatement
	default:
		return issueKeyStatementPlannerStatement, issueKeyStatementPlannerRestoreStatement
	}
}

// sendKeyStatement sends read's key statement, text with arguments, on tx in one batch with the
// statements around it: the transaction's synchronous_commit off
// (issueContinuationAsyncCommitStatement), the settings it runs under (keyStatementSettings), the
// key statement, whose results scan reads, and the settings' restore, so the first page reaches
// its key statement's answer one round trip after its BEGIN rather than one for each statement.
func sendKeyStatement(ctx context.Context, tx pgx.Tx, read v2IssueListRead, text string, arguments []any, scan func(pgx.BatchResults) error) error {
	set, restore := keyStatementSettings(read)
	batch := &pgx.Batch{}
	batch.Queue(issueContinuationAsyncCommitStatement)
	if set != "" {
		batch.Queue(set)
	}
	batch.Queue(text, arguments...)
	if restore != "" {
		batch.Queue(restore)
	}
	results := tx.SendBatch(ctx, batch)
	if err := readKeyStatementBatch(results, set != "", scan, restore != ""); err != nil {
		_ = results.Close()
		return err
	}
	return results.Close()
}

// readKeyStatementBatch reads sendKeyStatement's results in the order it queued them.
func readKeyStatementBatch(results pgx.BatchResults, set bool, scan func(pgx.BatchResults) error, restore bool) error {
	if _, err := results.Exec(); err != nil {
		return err
	}
	if set {
		if _, err := results.Exec(); err != nil {
			return err
		}
	}
	if err := scan(results); err != nil {
		return err
	}
	if restore {
		if _, err := results.Exec(); err != nil {
			return err
		}
	}
	return nil
}

// readContinuedFirstPage reads, on tx, the first page of read's list, reading the list once, and,
// only where more keys stand than the page takes, keeps the list as row's continuation
// (dispatch://INFRA-7641/spec, "The first page's statements"). It never runs the page statement of
// the same list without continuation=true. Its first statements, in the key statement's batch
// (sendKeyStatement), turn synchronous_commit off for the transaction
// (issueContinuationAsyncCommitStatement) and keep the list: without route_status by the key
// statement itself (keepContinuedList), and with route_status through the roster read before the
// transaction (keepRouteStatusList). Its last statement reads the page's items by their keys
// (readPageSummaries), which the page answers in the kept order (inKeptOrder); a page that holds
// no key reads none.
func readContinuedFirstPage(ctx context.Context, tx pgx.Tx, read v2IssueListRead, roster routeRoster, row issueContinuationRow) (continuedFirstPage, error) {
	var page continuedFirstPage
	var pageKeys []string
	var err error
	if read.routeStatus == "" {
		page, pageKeys, err = keepContinuedList(ctx, tx, read, row)
	} else {
		page, pageKeys, err = keepRouteStatusList(ctx, tx, read, roster, row)
	}
	if err != nil {
		return continuedFirstPage{}, err
	}
	if len(pageKeys) == 0 {
		return page, nil
	}
	summaries, err := readPageSummaries(ctx, tx, read.viewer, read.moved, pageKeys, v2OrderStatus)
	if err != nil {
		return continuedFirstPage{}, err
	}
	items, ok := inKeptOrder(summaries, pageKeys)
	if !ok {
		return continuedFirstPage{}, errFirstPageKeysUnread
	}
	page.items = items
	return page, nil
}

// keepContinuedList runs, on tx, the key statement of read's list without route_status with the
// statements around it (sendKeyStatement): continuedText(false), the index form
// issuePlainIndexContinuedV2Query where read.index holds, the stored form
// issueStoredContinuedV2Query where read.stored does, the windowed form
// issueWindowedContinuedV2Query where read.windowed does, else issueContinuedListingV2Query. The
// statement filters and orders the keys of the whole list into one array, reads no summary, keeps
// the list as row's continuation where its count is above the page's limit, and answers the count,
// the page's keys and the continuation's expires_at, nil where it kept none.
func keepContinuedList(ctx context.Context, tx pgx.Tx, read v2IssueListRead, row issueContinuationRow) (continuedFirstPage, []string, error) {
	var arguments []any
	if read.index {
		arguments = read.indexContinuedArguments(row)
	} else {
		arguments = append(append(read.arguments(true, 0, 0), read.page.Limit), row.arguments()...)
	}
	var page continuedFirstPage
	var pageKeys []string
	if err := sendKeyStatement(ctx, tx, read, read.continuedText(false), arguments, func(results pgx.BatchResults) error {
		return results.QueryRow().Scan(&page.total, &pageKeys, &page.expires)
	}); err != nil {
		return continuedFirstPage{}, nil, err
	}
	return page, pageKeys, nil
}

// keepRouteStatusList keeps, on tx, the list of read's route_status filter. The key statement's
// routes form, continuedText(true), runs with the statements around it (sendKeyStatement), answers
// the candidates' keys and routes in the list's order and writes nothing; roster, read before the
// transaction, keeps the keys whose route stands in route_status (keptRouteCandidates); and where
// more of them stand than the page takes, they go as one array to the statement that keeps them
// as row's continuation (issueRouteStatusContinuedV2Query). It answers the count of kept keys, the
// page's keys and the continuation's expires_at, nil where it kept none.
func keepRouteStatusList(ctx context.Context, tx pgx.Tx, read v2IssueListRead, roster routeRoster, row issueContinuationRow) (continuedFirstPage, []string, error) {
	var candidates []v2IssueRouteCandidate
	if err := sendKeyStatement(ctx, tx, read, read.continuedText(true), read.arguments(true, 0, 0), func(results pgx.BatchResults) error {
		rows, err := results.Query()
		if err != nil {
			return err
		}
		candidates, err = collectIssueRouteCandidatesV2(rows, false)
		return err
	}); err != nil {
		return continuedFirstPage{}, nil, err
	}
	kept := routeCandidateKeys(keptRouteCandidates(candidates, roster, read.routeStatus, 0))
	page := continuedFirstPage{total: len(kept)}
	pageKeys := pageOf(kept, read.page).Items
	if len(kept) > len(pageKeys) {
		var err error
		if page.expires, err = keepIssueList(ctx, tx, v2IssueListBuiltByKey[v2IssueListTextKey{continued: true, keptKeys: true}],
			append([]any{kept, read.viewer}, row.arguments()...)); err != nil {
			return continuedFirstPage{}, nil, err
		}
	}
	return page, pageKeys, nil
}

// errFirstPageKeysUnread is readContinuedFirstPage's answer where its read by key answers fewer
// issues than the page's keys. Both statements read one snapshot under the same access clause, so
// it does not happen; the first page answers it as the server's failure rather than a short page.
var errFirstPageKeysUnread = errors.New("the first page's read by key answered fewer issues than its key statement kept")

// keepIssueList runs the statement that keeps a route_status read's kept keys, text with
// arguments, which writes a continuation's row and its key rows in one statement
// (issueContinuationWrite), and answers the row's expires_at.
func keepIssueList(ctx context.Context, tx pgx.Tx, text string, arguments []any) (*time.Time, error) {
	var expires time.Time
	if err := tx.QueryRow(ctx, text, arguments...).Scan(&expires); err != nil {
		return nil, err
	}
	return &expires, nil
}

// continuedText is the builder's key statement of read's filters in read's order, pinned or not,
// in the index form where !routes && read.index (issuePlainIndexContinuedV2Query), in the stored
// form where !routes && read.stored (issueStoredContinuedV2Query), in the windowed form where
// !routes && read.windowed (issueWindowedContinuedV2Query), or in the form of the filter terms they
// need (read.terms), or its routes form (issueContinuedListingV2Query).
func (read v2IssueListRead) continuedText(routes bool) string {
	switch {
	case !routes && read.index:
		return v2IssueListBuiltByKey[v2IssueListTextKey{filters: read.filters, order: read.order, continued: true, index: true}]
	case !routes && read.stored:
		return v2IssueListBuiltByKey[v2IssueListTextKey{filters: read.filters, order: read.order, continued: true, stored: true}]
	case !routes && read.windowed:
		return v2IssueListBuiltByKey[v2IssueListTextKey{filters: read.filters, order: read.order, continued: true, windowed: true}]
	}
	return v2IssueListBuiltByKey[v2IssueListTextKey{filters: read.filters, order: read.order, pinned: read.pinned, routes: routes, continued: true, terms: read.terms}]
}

// issueContinuedColumns are the columns of an issue a key statement takes from the list's filtered
// issues: the key and the project it keeps, and the columns of every order (v2Order.terms).
const issueContinuedColumns = `i.key, i.project_key, i.status, i.rank, i.created_at`

// issuePlainIndexContinuedV2Query writes the index form of a first page's key statement for a plain
// list whose only filters are projects ($1) and statuses ($2), pinned by nobody and with no
// route_status, in order: `filtered` reads `issues i` under issuePlainIndexFiltersV2(oneProject),
// the same where clause as issuePlainIndexListingV2Query. In the status order, either way, the
// columns it reads are all held by issues_list_order and issues_project_list_order, so the plan
// reads them by an index-only scan, forwards or backwards, with no sort. In the one board order
// across every project issues_rank_list_order holds them too; over one project it reads
// issues_project_rank_order in that order, and each issue's row for its status. It then gathers
// the ordered keys into `listed` and writes the continuation row and its three-level key chunks
// through issueContinuedKeyWrite.
//
// Parameters: $1 projects text[], $2 statuses text[], $3 viewer jsonb, $4 page limit int, then the
// row's id, owner, route, path and filters (issueContinuationRow.arguments).
func issuePlainIndexContinuedV2Query(oneProject bool, order v2Order) string {
	param := nextParameters(3)
	limit := param()
	return `with ` + issueContinuedFiltered("issues i", "", issueContinuedColumns, issuePlainIndexFiltersV2(oneProject)) + `, ` +
		issueContinuedKeyWrite(param, limit, order, false)
}

// issueStoredContinuedV2Query writes the key statement of a first page with continuation=true of
// the plain list whose priority= or advances= the same list read without continuation=true reads
// from the stored membership (v2IssueListRead.stored): `filtered` reads `issues i` under the
// stored texts' terms (issueChainFilterTermsV2Stored) and arms (issuePlainStoredFilterArmsV2),
// over one project where oneProject, as issuePlainListingV2Query's stored keys read it, so it keeps
// the issues that list answers and walks no parent chain; then the keys' write
// (issueContinuedKeyWrite).
//
// Parameters: $1 to $19 as issuePlainFiltersV2 binds them, then the page's limit and the row's id,
// owner, route, path and filters (issueContinuationRow.arguments).
func issueStoredContinuedV2Query(oneProject bool, order v2Order) string {
	param := nextParameters(issueListFiltersV2WithAccessParameters)
	limit := param()
	return `with recursive ` + issueChainFilterTermsV2Stored + `, ` +
		issueContinuedFiltered("issues i", "", issueContinuedColumns, `where `+issuePlainProjectFilterV2(oneProject)+`
		  and `+issuePlainStoredFilterArmsV2) + `, ` +
		issueContinuedKeyWrite(param, limit, order, true)
}

// issueContinuedListingV2Query writes the key statement of a first page with continuation=true
// for f, a set of the list's own filters other than changed_after, pinned or not, in the form of
// the filter terms terms names, or with routes its routes form (dispatch://INFRA-7641/spec, "The
// first page's statements"), in order. It holds only the terms of the list's text that the form
// needs: no order (v2Order.terms) reads a priority or advances term, so a form without them holds
// none and binds their parameters by type alone (issuePriorityTypeGuard, issueAdvancesTypeGuard),
// and no pinned join without pinned. Over the plain list, `filtered` reads the issues table itself
// under the arms the form needs (issueContinuedPlainTerms, issueContinuedPlainFilters, using
// issuePlainOneProjectFilterV2 when f.ProjectScan is true so one-project generic plans can read
// issues_project_list_order); under ancestor= or key= it reads the set the paged text starts from
// (issueFilteredStartTerms), through that text's filter chain where the form holds a filter's terms
// (issueFilteredMatchTerms) and by the row-local filters alone where it holds none, with no parent
// chain. Every form reads the reader's access clause, and none reads the move a summary would
// (moved, $14), so each holds $14 to its type alone (issueMovedTypeGuard).
//
// The routes form answers the key and the route of each issue of the list, in order, and writes
// nothing: a route_status read's roster chooses the kept keys in Go. With both filters' terms under
// ancestor= or key=, it is that set's routes text. The key statement aggregates the filtered keys
// once in order into `listed` (reading no summary), keeps them as the continuation where their
// count is above the page's limit through three levels of array slices (issueContinuedKeyWrite,
// issueContinuationWrite), with the projects of its keys collected in the same pass where
// projectsInPass and by `exists` elsewhere, and answers the count, the keys of the page (the first
// limit places) and the continuation's expires_at, null where it kept none.
//
// Parameters: $1 to $19 as issueFilteredListingV2Query's; then in order the anchor text (if
// f.Ancestor), the keys text[] (if f.Key) and the login text (if pinned), as the paged text binds
// them; then, in the key statement alone, the page's limit and the row's id, owner, route, path
// and filters (issueContinuationRow.arguments).
func issueContinuedListingV2Query(f v2IssueFilterSet, pinned bool, terms v2IssueFilterTerms, routes bool, order v2Order, projectsInPass bool) string {
	param, anchorParam, keyParam, pinnedJoin := issueFilteredParameters(f, pinned)
	columns := issueContinuedColumns
	if routes {
		columns = issueFilteredRouteColumns
	}
	var with string
	switch {
	case !f.hasFilter():
		with = issueContinuedPlainTerms(terms) + issueContinuedFiltered("issues i", pinnedJoin, columns, issueContinuedPlainFilters(f.ProjectScan, terms))
	case terms.Priority || terms.Advances:
		startTerms, chainTerm := issueFilteredStartTerms(f, anchorParam, keyParam, "$19", true)
		with = startTerms + `, ` + issueFilteredMatchTerms("candidates i", pinnedJoin, chainTerm, true, columns, "", terms.Priority, terms.Advances)
	default:
		startTerms, _ := issueFilteredStartTerms(f, anchorParam, keyParam, "$19", false)
		with = startTerms + `, ` + issueContinuedFiltered("candidates i", pinnedJoin, columns,
			`where `+issueFilteredRowFilter(true)+issuePriorityTypeGuard+issueAdvancesTypeGuard)
	}
	if routes {
		return issueFilteredRoutesText(with, order)
	}
	limit := param()
	return `with recursive ` + with + `, ` + issueContinuedKeyWrite(param, limit, order, projectsInPass)
}

// issueWindowedContinuedV2Query writes the key statement of a first page with continuation=true
// of the plain list, unpinned, whose only filters beyond project= and status= are time windows
// (v2IssueListRead.windowed): issueContinuedListingV2Query's form without the priority and
// advances terms, whose continuation row keeps its projects by `exists`
// (issueContinuationFilteredProjects). A window that keeps most of the list is read by a walk of
// the list-order index that reads each issue's row, where the `exists` stops at each project's
// first match and the same pass's distinct aggregate sorts the project of every kept issue. A
// window that keeps few issues pays more for the `exists`, which reads past each project's issues
// outside it, but its key statement measured at ten times stayed below 190 ms where the dense one
// is the list's slowest (dispatch://INFRA-7641/spec, R2).
func issueWindowedContinuedV2Query(oneProject bool, order v2Order) string {
	return issueContinuedListingV2Query(v2IssueFilterSet{ProjectScan: oneProject}, false, v2IssueFilterTerms{}, false, order, false)
}

// issueContinuedPlainTerms are the terms of the priority and advances filters that a key
// statement of the plain list holds in the form terms, each followed by ", ", each with the
// reader's test of an issue ($19, issueSeenV2) as the plain list's own text reads them
// (issueAdvancesFilterTermsV2, issuePriorityFilterTermsV2WithAccess): the advances filter's
// relations (issueAdvancesStatedTerms) and, under own, the climb its own= arm reads
// (issueAdvancesOriginatingTerms), else the descent its other arm reads (issueAdvancingTerms); and
// the priority filter's descent (issuePriorityFilterTermsV2WithAccess). The form without either
// holds none.
func issueContinuedPlainTerms(terms v2IssueFilterTerms) string {
	seen := issueSeenV2("$19")
	with := ""
	if terms.Advances {
		with += issueAdvancesStatedTerms(advancesLiveNow, seen) + `, `
		if terms.Own {
			with += issueAdvancesOriginatingTerms(seen, "advances_originating") + `, `
		} else {
			with += issueAdvancingTerms(false, seen, "advancing") + `, `
		}
	}
	if terms.Priority {
		with += issuePriorityFilterTermsV2WithAccess + `, priority_unset as materialized (
		select c.key from issues c
		where $8::boolean and c.priority is null and ` + seen("c") + `
		  and not exists (select 1 from priority_inherited p where p.key = c.key)
	), `
	}
	return with
}

// issueContinuedPlainFilters is the where clause of a key statement of the plain list in the form
// terms, over `issues i`: the arms one row decides alone with the reader's access
// (issueFilteredRowFilterOver, using issuePlainOneProjectFilterV2 when oneProject is true), the
// priority filter's arm (issueListPriorityFilter) where the form holds its terms, and the advances
// filter's arm with the one disjunct the request's own= value reads
// (issueListAdvancesOriginatingFilter under own, issueListAdvancingFilter otherwise) where it holds
// theirs. Each is the arm the list's own text reads (issueListFilterTerms), so the key statement
// keeps the rows the list keeps for every request that chooses the form (v2IssueFilterTermsOf). A
// filter whose terms the form leaves out holds its parameters to their types alone.
func issueContinuedPlainFilters(oneProject bool, terms v2IssueFilterTerms) string {
	filters := `where ` + issueFilteredRowFilterOver(oneProject, true)
	if terms.Priority {
		filters += "\n\t\t  and " + `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from priority_inherited where priority = any($7::smallint[]))
		       or ($8::boolean and i.priority is null and i.key in (select key from priority_unset)))`
	} else {
		filters += issuePriorityTypeGuard
	}
	switch {
	case terms.Own:
		filters += "\n\t\t  and (" + issueListAdvancesUnfiltered + "\n\t\t       or " + issueListAdvancesOriginatingFilter + ")"
	case terms.Advances:
		filters += "\n\t\t  and (" + issueListAdvancesUnfiltered + "\n\t\t       or " + issueListAdvancingFilter + ")"
	default:
		filters += issueAdvancesTypeGuard
	}
	return filters
}

// issueContinuedFiltered is a key statement's term `filtered`: columns of each issue of from, the
// issues table or a set the text starts from (aliased i), joined to the reader's pinned rows by
// pinnedJoin, that the where clause filters keeps. It is `not materialized` so Postgres inlines it
// into `listed` (reading issues_list_order or issues_project_list_order in order without a
// temporary tuplestore) and, in the index form, into `continuation`'s `exists` over `projects`
// (stopping at one issue per project). A key statement attaches no summary value to its rows, so
// it needs no read of the matched issues back by their addresses as the list's page does
// (issueListFiltered).
func issueContinuedFiltered(from, pinnedJoin, columns, filters string) string {
	return `filtered as not materialized (
		select ` + columns + `
		from ` + from + pinnedJoin + `
		` + filters + `
	)`
}

// issueContinuationFilteredProjects computes the sorted projects array of the index form's
// `continuation` row from the `projects` table via `exists` over `filtered`, which reads each
// project's issues by the index alone and stops at the first.
const issueContinuationFilteredProjects = `array(select p.key from projects p where exists (select 1 from filtered i where i.project_key = p.key) order by p.key)`

// issueContinuedKeyWrite writes the `listed` term, the continuation and chunk inserts
// (issueContinuationWrite), and the final answer of a key statement: `listed` aggregates the keys
// of `filtered` once in order, `continuation` keeps them where their count is above limit, and the
// final select answers the total cardinality, the first limit keys of `listed`, and the
// continuation's expires_at (null where no row was written). With projectsInPass, `listed` also
// aggregates the projects of the keys, each once, in the same pass: an `exists` over a filtered
// form tests the filter again for each project, and reads every issue of a project none of whose
// issues match. The index form keeps the `exists` (issueContinuationFilteredProjects), whose test
// the index answers at each project's first issue. The same pass's distinct sorts the project of
// every kept issue, so it compares them as bytes (collate "C"): under en_US.UTF8, production's
// collation, a distinct of 160,597 project keys took about 55 ms, and about 15 ms as bytes.
// Project keys are upper-case letters and digits, which sort alike either way.
func issueContinuedKeyWrite(param func() string, limit string, order v2Order, projectsInPass bool) string {
	projects, inPass := issueContinuationFilteredProjects, ""
	if projectsInPass {
		projects = "l.projects"
		inPass = `,
		       coalesce(array_agg(distinct i.project_key collate "C" order by i.project_key collate "C"), '{}'::text[]) as projects`
	}
	return `listed as materialized (
		select coalesce(array_agg(i.key order by ` + order.terms() + `), '{}'::text[]) as keys` + inPass + `
		from filtered i
	), ` + issueContinuationWrite(param, limit, projects) + `
	select cardinality(l.keys),
	       coalesce(l.keys[1:` + limit + `], '{}'::text[]),
	       (select c.expires_at from continuation c)
	from listed l
`
}

// issueRouteStatusContinuedV2Query writes the statement that keeps the kept keys of a first page
// with continuation=true and route_status, for every set of filters, where more of them stand than
// the page takes: the roster chose the kept keys in Go, so they come as one array, in their order,
// `kept` reads each one's project by its key under the reader's access clause, `listed` gathers
// those kept keys in order into one array, and issueContinuationWrite writes the continuation row
// and its three-level key chunks. It answers the row's expires_at.
//
// Parameters: $1 the kept keys text[]; $2 the viewer jsonb (access.VisibilityArgument); then the
// row's id, owner, route, path and filters (issueContinuationRow.arguments).
func issueRouteStatusContinuedV2Query() string {
	return `with kept as materialized (
		select k.key, i.project_key, k.place
		from unnest($1::text[]) with ordinality as k(key, place)
		join issues i on i.key = k.key
		where ` + access.ProjectClause("i.project_key", "$2") + `
	), listed as materialized (
		select coalesce(array_agg(k.key order by k.place), '{}'::text[]) as keys
		from kept k
	), ` + issueContinuationWrite(nextParameters(2), "", `array(select distinct k.project_key from kept k order by k.project_key)`) + `
	select c.expires_at from continuation c
`
}

// issueContinuationWrite writes the terms of a statement that keep its materialized `listed` array
// of ordered keys (dispatch://INFRA-7641/spec, "The tables"). `continuation` inserts the
// issue_continuations row, binding the next five parameters param names (the row's id, owner,
// route, path and filters), with projects computed by the SQL expression projects, total the
// cardinality of `listed.keys`, created_at the transaction's now() and expires_at that now() plus
// continuation.Life, both on the database's clock, and answers its id and expires_at. Where more,
// a parameter, is given, the row is written only where cardinality(l.keys) is above it (the page's
// limit), and with no row no key row is written.
//
// The chunk rows (`chunks`) are cut from `listed.keys` in three levels of array slices — 80 times
// continuation.ChunkSize (20,000), then 10 times continuation.ChunkSize (2,500), then
// continuation.ChunkSize (250) — so chunk n holds places 250n to 250n+249. A slice of the largest
// list's array copies the array, so taking each chunk as a direct slice of `listed.keys` costs more
// than slicing in three levels, where no slice is taken of the whole array more than once a level.
func issueContinuationWrite(param func() string, more, projects string) string {
	const (
		chunkSize    = continuation.ChunkSize
		midSize      = 10 * chunkSize
		topSize      = 80 * chunkSize
		midPerTop    = topSize / midSize
		chunksPerMid = midSize / chunkSize
	)
	id, owner, route, path, filters := param(), param(), param(), param(), param()
	where := ""
	if more != "" {
		where = "\n\t\twhere cardinality(l.keys) > " + more
	}
	return fmt.Sprintf(`continuation as (
		insert into issue_continuations (id, owner, route, path, filters, projects, total, created_at, expires_at)
		select %[1]s::uuid, %[2]s::text, %[3]s::text, %[4]s::text, %[5]s::text,
		       %[6]s,
		       cardinality(l.keys),
		       now(), now() + interval '%[7]d seconds'
		from listed l%[8]s
		returning id, expires_at
	), lvl1 as materialized (
		select c.id, a.i1, l.keys[a.i1 * %[9]d + 1 : (a.i1 + 1) * %[9]d] as k1
		from continuation c
		cross join listed l
		cross join generate_series(0, (cardinality(l.keys) - 1) / %[9]d) as a(i1)
	), lvl2 as materialized (
		select lvl1.id, lvl1.i1 * %[10]d + b.i2 as g2, lvl1.k1[b.i2 * %[11]d + 1 : (b.i2 + 1) * %[11]d] as k2
		from lvl1
		cross join generate_series(0, %[12]d) as b(i2)
		where b.i2 * %[11]d < cardinality(lvl1.k1)
	), chunks as (
		insert into issue_continuation_keys (continuation_id, chunk, keys)
		select lvl2.id, lvl2.g2 * %[13]d + g.i3, lvl2.k2[g.i3 * %[14]d + 1 : (g.i3 + 1) * %[14]d]
		from lvl2
		cross join generate_series(0, %[15]d) as g(i3)
		where g.i3 * %[14]d < cardinality(lvl2.k2)
	)`, id, owner, route, path, filters, projects, int64(continuation.Life/time.Second), where,
		topSize, midPerTop, midSize, midPerTop-1, chunksPerMid, chunkSize, chunksPerMid-1)
}

// The messages of a later page's refusals, each saying what the reader does next. A list that is
// gone for the reader, or that the token does not name, is read again from its first page.
const (
	pageTokenInvalidMessage = `page_token names no part of a list this route answered: follow the Link rel="next" the page before it answered as it is, or read the list again from its first page with continuation=true`
	pageTokenExpiredMessage = "this continued list expired 15 minutes after its first page: read the list again from its first page with continuation=true"
	pageTokenLostMessage    = "this continued list keeps an issue you may no longer read: read the list again from its first page with continuation=true"
	pageTokenCallerMessage  = "page_token names a list another caller read: read the list from its first page with continuation=true yourself"
	pageTokenFiltersMessage = `page_token names a list read with other filters or options: send the query of the Link rel="next" the page before it answered as it is, or read the list with these filters from its first page with continuation=true`
)

// issueContinuationHeader is what continuation.HeaderStatement reads of the continuation a later
// page's token names: the database's now(), and the row's owner, route, path, filter digest, kept
// projects, total and expires_at, each nil, and projects empty, where no row has the token's id.
type issueContinuationHeader struct {
	now       time.Time
	owner     *string
	route     *string
	path      *string
	filters   *string
	projects  []string
	total     *int
	expiresAt *time.Time
}

// readIssueContinuationHeader reads, through q, the row of the continuation id in one statement
// with the database's clock (continuation.HeaderStatement), which answers now() where no row has
// the id too, so a later page judges every expiry on the clock its first page's row was written on.
func readIssueContinuationHeader(ctx context.Context, q queryer, id uuid.UUID) (issueContinuationHeader, error) {
	var header issueContinuationHeader
	err := q.QueryRow(ctx, continuation.HeaderStatement, id.String()).Scan(
		&header.now, &header.owner, &header.route, &header.path, &header.filters, &header.projects, &header.total, &header.expiresAt)
	return header, err
}

// refusal is the code and the message of the first check of a later page that token, the row
// header read of it, and r, sent by owner whose viewer is viewer, break, in the order of
// dispatch://INFRA-7641/spec ("The order of the refusals"), and false where they break none. The
// token's own expiry is judged first, so a token whose row the sweep has deleted, and a forged one
// with a past expiry, answer that the list expired; then that the token names a row; then the
// row's own expiry; then its owner, before any other field of the row is compared, so a caller that
// holds another caller's token learns nothing of that list, its total included, by changing the
// place; then that the row is the token's and the request's: its expires_at the token's, its route
// and project path the request's, and the token's place inside the list, above 0 (the first page's)
// and below its total; then its filters, the digest of the request's query; and last that the
// caller may still read each project the list keeps, which access.ProjectClause decides by an
// issue's project alone, so no page counts or links past an issue the caller may no longer read.
func (header issueContinuationHeader) refusal(r *http.Request, token continuation.Token, owner string, viewer model.Viewer) (code apicode.Code, message string, refused bool) {
	switch {
	case !token.Expires.After(header.now):
		return apicode.PageTokenExpired, pageTokenExpiredMessage, true
	case header.owner == nil:
		return apicode.PageTokenInvalid, pageTokenInvalidMessage, true
	case !header.expiresAt.After(header.now):
		return apicode.PageTokenExpired, pageTokenExpiredMessage, true
	case *header.owner != owner:
		return apicode.PageTokenCaller, pageTokenCallerMessage, true
	case !header.expiresAt.Equal(token.Expires) || *header.route != r.Pattern || *header.path != r.PathValue("key") ||
		token.Place == 0 || int64(token.Place) >= int64(*header.total):
		return apicode.PageTokenInvalid, pageTokenInvalidMessage, true
	case *header.filters != continuation.FilterDigest(v2QueryValues(r)):
		return apicode.PageTokenFilters, pageTokenFiltersMessage, true
	case !viewer.All && slices.ContainsFunc(header.projects, func(project string) bool { return !slices.Contains(viewer.Sees, project) }):
		return apicode.PageTokenExpired, pageTokenLostMessage, true
	}
	return
}

// answerLaterIssueListV2 answers a later page of a continued list, the request whose page_token
// filters names, owner the caller's key owner and viewer what the caller may see now
// (dispatch://INFRA-7641/spec, "A later page" and "A later page's reads"). The decoder's refusals,
// the project route's 404 and the refusals both pages share (issueListContinuationRefused) came
// before it. It refuses a token that does not decode, reads the row the token names with the
// database's clock (readIssueContinuationHeader), and refuses by that row in the spec's order
// (issueContinuationHeader.refusal). It then reads the page's keys from at most two key rows
// (readKeptKeys), and those issues by key under the caller's access clause (readPageSummaries),
// whose key-set text orders them by today's issueListOrder, which a writer may have changed since
// the first page, so it answers them in the kept order (inKeptOrder): each issue as it stands, with
// no filter of the list run again, and its route reach of now with no route_status filter
// (enrichIssueListV2). A key the read does not answer is an issue the caller may no longer read,
// since production deletes no issue, and key rows that are gone are rows the sweep deleted once
// the list expired: either answers 410 PAGE_TOKEN_EXPIRED for the whole page. total is the row's,
// offset the token's place and limit the request's, and while the list goes on after the page the
// answer adds (Header().Add, beside a Link value another layer set) Link: <the next target>;
// rel="next", whose token names the place after the page's last item and the row's expires_at. A
// refused request writes nothing and answers no member of the list. continuation=true beside
// page_token changes nothing, since the digest and the link leave it out.
func (s *server) answerLaterIssueListV2(w http.ResponseWriter, r *http.Request, viewer model.Viewer, filters issueFiltersV2, owner string) {
	token, err := continuation.DecodeToken(*filters.PageToken)
	if err != nil {
		writeError(w, r, apicode.PageTokenInvalid, pageTokenInvalidMessage)
		return
	}
	ctx := r.Context()
	pool := s.deps.Store.Pool
	header, err := readIssueContinuationHeader(ctx, pool, token.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if code, message, refused := header.refusal(r, token, owner, viewer); refused {
		writeError(w, r, code, message)
		return
	}
	place, total := int(token.Place), *header.total
	keys, err := readKeptKeys(ctx, pool, token.ID, place, filters.Limit, min(place+filters.Limit, total))
	if errors.Is(err, errKeptKeysGone) {
		writeError(w, r, apicode.PageTokenExpired, pageTokenExpiredMessage)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	summaries, err := readPageSummaries(ctx, pool, access.VisibilityArgument(viewer), filters.Moved, keys, v2OrderStatus)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items, ok := inKeptOrder(summaries, keys)
	if !ok {
		writeError(w, r, apicode.PageTokenExpired, pageTokenLostMessage)
		return
	}
	if items, ok = s.enrichIssueListV2(w, r, items); !ok {
		return
	}
	if next := place + len(items); next < total {
		nextToken := continuation.Token{ID: token.ID, Place: uint32(next), Expires: *header.expiresAt}
		w.Header().Add("Link", continuation.NextLink(r.URL.EscapedPath(), v2QueryValues(r), nextToken.Encode()))
	}
	WriteJSON(w, http.StatusOK, newIssueListPageV2(items, total, pageQuery{Limit: filters.Limit, Offset: place}))
}

// errKeptKeysGone is readKeptKeys' answer where the key rows do not hold the places a page reads:
// rows the sweep deleted, once their list expired, after the page read the list's row.
var errKeptKeysGone = errors.New("the continuation's key rows are gone")

// readKeptKeys reads, through q, the kept keys of the continuation id at the places from place to
// end, end excluded, a page of limit keys cut at the list's total. It reads the key rows of the
// chunks place / ChunkSize to (place + limit - 1) / ChunkSize (continuation.KeyRowsStatement), so a
// page of at most ChunkSize keys reads at most two rows, whatever its place, and answers
// errKeptKeysGone where those rows do not run on from the first chunk or hold no key at a place
// the page reads.
func readKeptKeys(ctx context.Context, q queryer, id uuid.UUID, place, limit, end int) ([]string, error) {
	first, last := place/continuation.ChunkSize, (place+limit-1)/continuation.ChunkSize
	rows, err := q.Query(ctx, continuation.KeyRowsStatement, id.String(), first, last)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for next := first; rows.Next(); next++ {
		var chunk int
		var chunkKeys []string
		if err := rows.Scan(&chunk, &chunkKeys); err != nil {
			return nil, err
		}
		if chunk != next {
			return nil, errKeptKeysGone
		}
		if next == first {
			keys = chunkKeys
		} else {
			keys = append(keys, chunkKeys...)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	from, to := place-first*continuation.ChunkSize, end-first*continuation.ChunkSize
	if to > len(keys) {
		return nil, errKeptKeysGone
	}
	return keys[from:to], nil
}

// inKeptOrder is summaries, the issues of keys a key-set read answered in issueListOrder, in the
// order of keys, the kept order; it answers false where the read answered no issue for one of
// keys.
func inKeptOrder(summaries []issueListItemV2, keys []string) ([]issueListItemV2, bool) {
	if len(summaries) != len(keys) {
		return nil, false
	}
	at := make(map[string]int, len(summaries))
	for index, summary := range summaries {
		at[summary.Key] = index
	}
	ordered := make([]issueListItemV2, len(keys))
	for index, key := range keys {
		summary, ok := at[key]
		if !ok {
			return nil, false
		}
		ordered[index] = summaries[summary]
	}
	return ordered, true
}

// changedAfterNextLink is the Link value of a changed_after page that is not complete
// (dispatch://INFRA-7641/spec, "The link"): continuation.CursorLink of r's path as it was sent and
// r's query as the decoder accepted it, with changed_after set to through, its target built as a
// continued page's is (continuation.NextTarget) with no page_token. So a reader that follows it
// reads on from its changed_through with the same filters and limit.
func changedAfterNextLink(r *http.Request, through int64) string {
	return continuation.CursorLink(r.URL.EscapedPath(), v2QueryValues(r), "changed_after", strconv.FormatInt(through, 10))
}
