package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
// for no offset alike.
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
// answers its error, with no Link. A page read without route_status reads its items' route reach
// after the commit, as the same page without continuation reads it after its page. Where the
// transaction kept a continuation, the answer adds (Header().Add, so a Link value another layer
// set stays beside it) Link: <the next target>; rel="next", whose token names the continuation,
// the place after the page's last item and the row's expires_at.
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
		if items, ok = s.enrichIssueListV2(w, r, items, ""); !ok {
			return
		}
	}
	if page.expires != nil {
		token := continuation.Token{ID: row.id, Place: uint32(len(items)), Expires: *page.expires}
		w.Header().Add("Link", continuation.NextLink(r.URL.EscapedPath(), v2QueryValues(r), token.Encode()))
	}
	WriteJSON(w, http.StatusOK, newIssueListPageV2(items, page.total, read.page))
}

// readContinuedFirstPage reads, on tx, the first page of read's list by the statements the same
// page without continuation sends, and, only where rows stay after the page, keeps the list as
// row's continuation (keepIssueList). Without route_status the page statement counts the list
// (its total), and the key statement of read's filters (continuedText) writes the kept keys from
// the list's own filtered and ordered text, reading no summary. With route_status the roster,
// read before the transaction, chooses the kept keys in Go, as it chooses the page's: from every
// match's summary of the unpaged text where the list has none of its own filters
// (applyRouteRoster), and from the candidates' keys and routes otherwise (keptRouteCandidates),
// whose page's summaries are then read by their keys (readPageSummaries); the kept keys go as one
// array to the key statement of route_status (issueRouteStatusContinuedV2Query).
func readContinuedFirstPage(ctx context.Context, tx pgx.Tx, read v2IssueListRead, roster routeRoster, row issueContinuationRow) (continuedFirstPage, error) {
	if read.routeStatus == "" {
		items, total, err := scanIssuePageV2(ctx, tx, read.text(false), read.arguments(false, 0, 0))
		if err != nil || total <= len(items) {
			return continuedFirstPage{items: items, total: total}, err
		}
		expires, err := keepIssueList(ctx, tx, read.continuedText(), append(read.arguments(true, 0, 0), row.arguments()...))
		return continuedFirstPage{items: items, total: total, expires: expires}, err
	}

	var page continuedFirstPage
	var kept []string
	if !read.filters.hasFilter() {
		summaries, err := scanIssueSummariesV2(ctx, tx, read.text(true), read.arguments(true, 0, 0))
		if err != nil {
			return continuedFirstPage{}, err
		}
		summaries = applyRouteRoster(summaries, roster, read.routeStatus)
		page.items = pageOf(summaries, read.page).Items
		kept = make([]string, len(summaries))
		for index, summary := range summaries {
			kept[index] = summary.Key
		}
	} else {
		candidates, err := scanIssueRouteCandidatesV2(ctx, tx, read.text(true), read.arguments(true, 0, 0), false)
		if err != nil {
			return continuedFirstPage{}, err
		}
		chosen := keptRouteCandidates(candidates, roster, read.routeStatus, 0)
		kept = make([]string, len(chosen))
		for index, candidate := range chosen {
			kept[index] = candidate.key
		}
		if pageKeys := pageOf(kept, read.page).Items; len(pageKeys) > 0 {
			if page.items, err = readPageSummaries(ctx, tx, read, pageKeys); err != nil {
				return continuedFirstPage{}, err
			}
			for index := range page.items {
				page.items[index].IssueRouteReach = roster.reach(page.items[index].Route)
			}
		}
	}
	page.total = len(kept)
	if len(kept) <= len(page.items) {
		return page, nil
	}
	var err error
	page.expires, err = keepIssueList(ctx, tx, v2IssueListBuiltByKey[v2IssueListTextKey{routes: true, continued: true}],
		append([]any{kept, read.viewer}, row.arguments()...))
	return page, err
}

// keepIssueList runs a key statement, text with arguments, which writes a continuation's row and
// its key rows in one statement (issueContinuationWrite), and answers the row's expires_at.
func keepIssueList(ctx context.Context, tx pgx.Tx, text string, arguments []any) (*time.Time, error) {
	var expires time.Time
	if err := tx.QueryRow(ctx, text, arguments...).Scan(&expires); err != nil {
		return nil, err
	}
	return &expires, nil
}

// continuedText is the builder's key statement of read's filters, pinned or not
// (issueContinuedListingV2Query).
func (read v2IssueListRead) continuedText() string {
	return v2IssueListBuiltByKey[v2IssueListTextKey{filters: read.filters, pinned: read.pinned, continued: true}]
}

// issueContinuedColumns are the columns of an issue a key statement takes from the list's filtered
// issues: the key and the project it keeps, and the columns of issueListOrder.
const issueContinuedColumns = `i.key, i.project_key, i.status, i.rank, i.created_at`

// issueContinuedListingV2Query writes the key statement of a first page with continuation=true
// and no route_status, for f, a set of the list's own filters other than changed_after, pinned or
// not (dispatch://INFRA-7641/spec, "The first page's statements"). It reads the list's filtered
// issues by the terms of the same set's paged text (issueFilteredStartTerms and
// issueFilteredMatchTerms for ancestor= and key=, issueListFiltered over issueListFiltersV2 for
// the plain list), under the reader's access clause, numbers them in issueListOrder in `kept`,
// and writes them as the continuation (issueContinuationWrite), reading no summary: no chain, no
// summary join and no page. It reads the list whole once, and its row's total and projects come
// from that same read. Neither text reads the move a summary would (moved, $14), so each holds $14
// to its type alone (issueMovedTypeGuard).
//
// Parameters: $1 to $19 as issueFilteredListingV2Query's; then in order the anchor text (if
// f.Ancestor), the keys text[] (if f.Key) and the login text (if pinned), as the paged text binds
// them; then the row's id, owner, route, path and filters (issueContinuationRow.arguments).
func issueContinuedListingV2Query(f v2IssueFilterSet, pinned bool) string {
	param := nextParameters(issueListFiltersV2WithAccessParameters)
	var terms string
	if f.hasFilter() {
		anchorParam, keyParam := "", ""
		if f.Ancestor {
			anchorParam = param()
		}
		if f.Key {
			keyParam = param()
		}
		pinnedJoin := ""
		if pinned {
			pinnedJoin = issuePinnedJoin(param())
		}
		startTerms, chainSource := issueFilteredStartTerms(f, anchorParam, keyParam)
		terms = startTerms + `, ` + issueFilteredMatchTerms("candidates i", pinnedJoin, chainSource, true, issueContinuedColumns, "")
	} else {
		pinnedJoin := ""
		if pinned {
			pinnedJoin = issuePinnedJoin(param())
		}
		terms = issueAdvancesFilterTerms + `, ` + issuePriorityFilterTermsV2WithAccess + `, ` +
			issueListFiltered(issueListFiltersV2WithAccess+issueMovedTypeGuard, issueContinuedColumns, pinnedJoin)
	}
	return `with recursive ` + terms + `, kept as (
		select i.key, i.project_key, row_number() over (order by ` + issueListOrder + `) - 1 as place
		from filtered i
	), ` + issueContinuationWrite(param)
}

// issueRouteStatusContinuedV2Query writes the key statement of a first page with continuation=true
// and route_status, for every set of filters: the roster chose the kept keys in Go, so they come
// as one array, in their order, and `kept` reads each one's project by its key under the reader's
// access clause, which the read that chose them held too, before issueContinuationWrite writes
// them.
//
// Parameters: $1 the kept keys text[]; $2 the viewer jsonb (access.VisibilityArgument); then the
// row's id, owner, route, path and filters (issueContinuationRow.arguments).
func issueRouteStatusContinuedV2Query() string {
	return `with kept as (
		select k.key, i.project_key, k.place - 1 as place
		from unnest($1::text[]) with ordinality as k(key, place)
		join issues i on i.key = k.key
		where ` + access.ProjectClause("i.project_key", "$2") + `
	), ` + issueContinuationWrite(nextParameters(2))
}

// issueContinuationWrite writes the end of a key statement, after its term `kept`, the list's kept
// keys, each with its project and its place from 0 (dispatch://INFRA-7641/spec, "The tables"). It
// inserts the issue_continuations row, binding the next five parameters param names (the row's
// id, owner, route, path and filters), with projects each project of a kept key once, total the
// count of kept keys, created_at the transaction's now() and expires_at that now() plus
// continuation.Life, both on the database's clock; and it inserts the key rows,
// continuation.ChunkSize keys to a row, chunk n holding the places from ChunkSize*n, each row
// after the continuation's own in the same statement, whose foreign key checks at the statement's
// end. It answers the row's expires_at, which the token carries.
func issueContinuationWrite(param func() string) string {
	id, owner, route, path, filters := param(), param(), param(), param(), param()
	return fmt.Sprintf(`continuation as (
		insert into issue_continuations (id, owner, route, path, filters, projects, total, created_at, expires_at)
		select %[1]s::uuid, %[2]s::text, %[3]s::text, %[4]s::text, %[5]s::text,
		       array(select distinct k.project_key from kept k order by k.project_key), count(*),
		       now(), now() + interval '%[6]d seconds'
		from kept
		returning id, expires_at
	), chunks as (
		insert into issue_continuation_keys (continuation_id, chunk, keys)
		select c.id, k.place / %[7]d, array_agg(k.key order by k.place)
		from continuation c cross join kept k
		group by c.id, k.place / %[7]d
	)
	select c.expires_at from continuation c
`, id, owner, route, path, filters, int64(continuation.Life/time.Second), continuation.ChunkSize)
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
// row's own expiry; then that the row is the token's and the request's: its expires_at the
// token's, its route and project path the request's, and the token's place inside the list, above
// 0 (the first page's) and below its total; then its owner; then its filters, the digest of the
// request's query; and last that the caller may still read each project the list keeps, which
// access.ProjectClause decides by an issue's project alone, so no page counts or links past an
// issue the caller may no longer read.
func (header issueContinuationHeader) refusal(r *http.Request, token continuation.Token, owner string, viewer model.Viewer) (code apicode.Code, message string, refused bool) {
	switch {
	case !token.Expires.After(header.now):
		return apicode.PageTokenExpired, pageTokenExpiredMessage, true
	case header.owner == nil:
		return apicode.PageTokenInvalid, pageTokenInvalidMessage, true
	case !header.expiresAt.After(header.now):
		return apicode.PageTokenExpired, pageTokenExpiredMessage, true
	case !header.expiresAt.Equal(token.Expires) || *header.route != r.Pattern || *header.path != r.PathValue("key") ||
		token.Place == 0 || int64(token.Place) >= int64(*header.total):
		return apicode.PageTokenInvalid, pageTokenInvalidMessage, true
	case *header.owner != owner:
		return apicode.PageTokenCaller, pageTokenCallerMessage, true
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
	summaries, err := readPageSummaries(ctx, pool, v2IssueListRead{viewer: access.VisibilityArgument(viewer), moved: filters.Moved}, keys)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items, ok := inKeptOrder(summaries, keys)
	if !ok {
		writeError(w, r, apicode.PageTokenExpired, pageTokenLostMessage)
		return
	}
	if items, ok = s.enrichIssueListV2(w, r, items, ""); !ok {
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
	keys := make([]string, 0, (last-first+1)*continuation.ChunkSize)
	for next := first; rows.Next(); next++ {
		var chunk int
		var chunkKeys []string
		if err := rows.Scan(&chunk, &chunkKeys); err != nil {
			return nil, err
		}
		if chunk != next {
			return nil, errKeptKeysGone
		}
		keys = append(keys, chunkKeys...)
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
// (dispatch://INFRA-7641/spec, "The link"): `<target>; rel="next"`, its target built as a
// continued page's is (continuation.NextTarget), with no page_token: r's path as it was sent, then
// r's query as the decoder accepted it, without offset, continuation and page_token and with
// changed_after set to through, encoded by url.Values.Encode. So a reader that follows it reads on
// from its changed_through with the same filters and limit.
func changedAfterNextLink(r *http.Request, through int64) string {
	decoded := v2QueryValues(r)
	query := make(url.Values, len(decoded))
	for key, values := range decoded {
		switch key {
		case "offset", "continuation", "page_token":
		default:
			query[key] = values
		}
	}
	query["changed_after"] = []string{strconv.FormatInt(through, 10)}
	return "<" + r.URL.EscapedPath() + "?" + query.Encode() + `>; rel="next"`
}
