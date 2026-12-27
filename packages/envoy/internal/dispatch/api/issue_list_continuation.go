package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

type issueContinuationRow struct {
	id      uuid.UUID
	owner   string
	route   string
	path    string
	filters string
}

func newIssueContinuationRow(r *http.Request, owner string) issueContinuationRow {
	var id uuid.UUID
	_, _ = rand.Read(id[:])
	return issueContinuationRow{
		id: id, owner: owner, route: r.Pattern, path: r.PathValue("key"),
		filters: continuation.FilterDigest(v2QueryValues(r)),
	}
}

const issueContinuationRowArguments = 5

func (row issueContinuationRow) arguments() []any {
	arguments := [issueContinuationRowArguments]any{row.id.String(), row.owner, row.route, row.path, row.filters}
	return arguments[:]
}

type continuedFirstPage struct {
	total   int
	expires *time.Time
}

func (s *server) answerContinuedIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, owner string) {
	ctx := r.Context()
	row := newIssueContinuationRow(r, owner)
	var page continuedFirstPage
	var items []issueListItemV2
	var ok bool
	if read.routeStatus == "" {
		err := s.inContinuationSnapshot(ctx, func(tx pgx.Tx) error {
			var pageKeys []string
			var err error
			if page, pageKeys, err = keepContinuedList(ctx, tx, read, row); err != nil {
				return err
			}
			items, err = readFirstPageItems(ctx, tx, read, pageKeys)
			return err
		})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		items, ok = s.enrichIssueListV2(w, r, items, read.known)
	} else {
		items, ok = s.readRouteStatusPage(w, r, read.routeStatus, read.known, nil, s.inContinuationSnapshot,
			func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
				return readContinuedRouteCandidates(ctx, tx, read)
			},
			func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster routeRoster) ([]issueListItemV2, error) {
				var pageKeys []string
				var err error
				if page, pageKeys, err = keepRouteStatusList(ctx, tx, read, candidates, roster, row); err != nil {
					return nil, err
				}
				return readFirstPageItems(ctx, tx, read, pageKeys)
			})
	}
	if !ok {
		return
	}
	if page.expires != nil {
		token := continuation.Token{ID: row.id, Place: uint32(len(items)), Expires: *page.expires}
		w.Header().Add("Link", continuation.NextLink(r.URL.EscapedPath(), v2QueryValues(r), token.Encode()))
	}
	s.writeIssueListPageV2(w, r, newIssueListPageV2(items, page.total, read.page))
}

func (s *server) inContinuationSnapshot(ctx context.Context, read func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, read)
}

type keyStatementSettings struct{ set, restore string }

type keyStatementSetting struct{ name, value string }

func newKeyStatementSettings(settings ...keyStatementSetting) keyStatementSettings {
	before := make([]string, len(settings))
	set := make([]string, 0, 2*len(settings))
	restore := make([]string, len(settings))
	for index, setting := range settings {
		placeholder := `'dispatch.restore_` + setting.name + `'`
		before[index] = `current_setting('` + setting.name + `') as ` + setting.name
		set = append(set, `set_config(`+placeholder+`, b.`+setting.name+`, true)`)
		restore[index] = `set_config('` + setting.name + `', current_setting(` + placeholder + `), true)`
	}
	for _, setting := range settings {
		set = append(set, `set_config('`+setting.name+`', '`+setting.value+`', true)`)
	}
	return keyStatementSettings{
		set: `with before as materialized (
		select ` + strings.Join(before, `,
		       `) + `
	)
	select ` + strings.Join(set, `,
	       `) + `
	from before b`,
		restore: `select ` + strings.Join(restore, `,
	       `),
	}
}

const (
	issueKeyStatementWorkMem        = "64MB"
	issueKeyStatementRandomPageCost = "1.1"
)

var (
	issueKeyStatementPins = newKeyStatementSettings(
		keyStatementSetting{"enable_seqscan", "off"},
		keyStatementSetting{"enable_bitmapscan", "off"},
		keyStatementSetting{"enable_sort", "off"},
	)
	issueKeyStatementPlanner = newKeyStatementSettings(
		keyStatementSetting{"work_mem", issueKeyStatementWorkMem},
		keyStatementSetting{"random_page_cost", issueKeyStatementRandomPageCost},
	)
)

const issueContinuationTransactionStatement = `select set_config('synchronous_commit', 'off', true), set_config('plan_cache_mode', 'force_custom_plan', true)`

func settingsAroundKeyStatement(read v2IssueListRead) *keyStatementSettings {
	switch {
	case read.continued.filters.Ancestor || read.continued.filters.Key:
		return nil
	case read.continued.index:
		return &issueKeyStatementPins
	default:
		return &issueKeyStatementPlanner
	}
}

func sendKeyStatement(ctx context.Context, tx pgx.Tx, read v2IssueListRead, arguments []any, scan func(pgx.BatchResults) error) error {
	text, err := v2IssueListText(read.continued)
	if err != nil {
		return err
	}
	settings := settingsAroundKeyStatement(read)
	batch := &pgx.Batch{}
	batch.Queue(issueContinuationTransactionStatement)
	if settings != nil {
		batch.Queue(settings.set)
	}
	batch.Queue(text, arguments...)
	if settings != nil {
		batch.Queue(settings.restore)
	}
	results := tx.SendBatch(ctx, batch)
	if err := readKeyStatementBatch(results, settings != nil, scan); err != nil {
		_ = results.Close()
		return err
	}
	return results.Close()
}

func readKeyStatementBatch(results pgx.BatchResults, settings bool, scan func(pgx.BatchResults) error) error {
	if _, err := results.Exec(); err != nil {
		return err
	}
	if settings {
		if _, err := results.Exec(); err != nil {
			return err
		}
	}
	if err := scan(results); err != nil {
		return err
	}
	if settings {
		if _, err := results.Exec(); err != nil {
			return err
		}
	}
	return nil
}

func readFirstPageItems(ctx context.Context, tx pgx.Tx, read v2IssueListRead, pageKeys []string) ([]issueListItemV2, error) {
	if len(pageKeys) == 0 {
		return nil, nil
	}
	summaries, err := readPageSummaries(ctx, tx, read.viewer, read.moved, pageKeys, v2OrderStatus)
	if err != nil {
		return nil, err
	}
	items, ok := inKeptOrder(summaries, pageKeys)
	if !ok {
		return nil, errFirstPageKeysUnread
	}
	return items, nil
}

func keepContinuedList(ctx context.Context, tx pgx.Tx, read v2IssueListRead, row issueContinuationRow) (continuedFirstPage, []string, error) {
	var arguments []any
	if read.continued.index {
		arguments = read.indexContinuedArguments(row)
	} else {
		arguments = append(append(read.arguments(true, 0, 0), read.page.Limit), row.arguments()...)
	}
	var page continuedFirstPage
	var pageKeys []string
	if err := sendKeyStatement(ctx, tx, read, arguments, func(results pgx.BatchResults) error {
		return results.QueryRow().Scan(&page.total, &pageKeys, &page.expires)
	}); err != nil {
		return continuedFirstPage{}, nil, err
	}
	return page, pageKeys, nil
}

func readContinuedRouteCandidates(ctx context.Context, tx pgx.Tx, read v2IssueListRead) ([]v2IssueRouteCandidate, error) {
	var candidates []v2IssueRouteCandidate
	err := sendKeyStatement(ctx, tx, read, read.arguments(true, 0, 0), func(results pgx.BatchResults) error {
		rows, err := results.Query()
		if err != nil {
			return err
		}
		candidates, err = collectIssueRouteCandidatesV2(rows, false)
		return err
	})
	return candidates, err
}

func keepRouteStatusList(ctx context.Context, tx pgx.Tx, read v2IssueListRead, candidates []v2IssueRouteCandidate, roster routeRoster, row issueContinuationRow) (continuedFirstPage, []string, error) {
	kept := routeCandidateKeys(keptRouteCandidates(candidates, roster, read.routeStatus, 0))
	page := continuedFirstPage{total: len(kept)}
	pageKeys := pageOf(kept, read.page).Items
	if len(kept) > len(pageKeys) {
		text, err := v2IssueListText(v2IssueListTextKey{continued: true, keptKeys: true})
		if err != nil {
			return continuedFirstPage{}, nil, err
		}
		if page.expires, err = keepIssueList(ctx, tx, text, append([]any{kept, read.viewer}, row.arguments()...)); err != nil {
			return continuedFirstPage{}, nil, err
		}
	}
	return page, pageKeys, nil
}

var errFirstPageKeysUnread = errors.New("the first page's read by key answered fewer issues than its key statement kept")

func keepIssueList(ctx context.Context, tx pgx.Tx, text string, arguments []any) (*time.Time, error) {
	var expires time.Time
	if err := tx.QueryRow(ctx, text, arguments...).Scan(&expires); err != nil {
		return nil, err
	}
	return &expires, nil
}

const issueContinuedColumns = `i.key, i.project_key, i.status, i.rank, i.created_at`

func issuePlainIndexContinuedV2Query(oneProject bool, order v2Order) string {
	param := nextParameters(3)
	limit := param()
	return `with ` + issueContinuedFiltered("issues i", "", issueContinuedColumns, issuePlainIndexFiltersV2(oneProject)) + `, ` +
		issueContinuedKeyWrite(param, limit, order, false)
}

func issueStoredContinuedV2Query(oneProject, pinned bool, order v2Order, drops, routes bool) string {
	param, _, _, pinnedJoin := issueFilteredParameters(v2IssueFilterSet{}, pinned)
	columns := issueContinuedColumns
	if routes {
		columns = issueFilteredRouteColumns
	}
	with := issueChainFilterTermsV2Stored(drops) + `, ` +
		issueContinuedFiltered("issues i", pinnedJoin, columns, `where `+issuePlainProjectFilterV2(oneProject)+`
		  and `+issuePlainStoredFilterArmsOver(drops, issueListArmsOverSets))
	if routes {
		return issueFilteredRoutesText(with, order)
	}
	limit := param()
	return `with recursive ` + with + `, ` + issueContinuedKeyWrite(param, limit, order, true)
}

func issueContinuedListingV2Query(f v2IssueFilterSet, pinned bool, terms v2IssueFilterTerms, routes bool, order v2Order) string {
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
	return `with recursive ` + with + `, ` + issueContinuedKeyWrite(param, limit, order, true)
}

func issueContinuedPlainTerms(terms v2IssueFilterTerms) string {
	seen := issueSeenV2("$19")
	with := ""
	if terms.Advances {
		with += issueAdvancesStatedTerms(advancesLiveNow, seen) + `, `
		if terms.Own {
			with += issueAdvancesOriginatingTerms(seen) + `, `
		} else {
			with += issueAdvancingTerms(false, seen) + `, `
		}
	}
	if terms.Priority {
		with += issuePriorityFilterTermsV2 + `, `
	}
	return with
}

func issueContinuedPlainFilters(oneProject bool, terms v2IssueFilterTerms) string {
	filters := `where ` + issueFilteredRowFilterOver(oneProject, true, issueListArmsOverSets)
	if terms.Priority {
		filters += "\n\t\t  and " + issueListPriorityFilter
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

func issueContinuedFiltered(from, pinnedJoin, columns, filters string) string {
	return `filtered as not materialized (
		select ` + columns + `
		from ` + from + pinnedJoin + `
		` + filters + `
	)`
}

var issueListArmsOverSets = issueListArms{
	updatedFrom: `($4::timestamptz is null or i.key in (select l.key from issue_list_times l where l.updated_at >= $4))`,
	updatedTo:   `($18::timestamptz is null or i.key in (select l.key from issue_list_times l where l.updated_at < $18))`,
	closed: `(($9::timestamptz is null and $10::timestamptz is null) or i.key in (select l.key from issue_list_times l
		      where ($9::timestamptz is null or l.closed_at >= $9) and ($10::timestamptz is null or l.closed_at < $10)))`,
	board: `
		  and ` + issueBoardOpenAsksArmV2 + issueBoardWalkArmsV2("$19", "$23", "$24", "$25", "$22", "$20"),
}

const issueContinuationFilteredProjects = `array(select p.key from projects p where exists (select 1 from filtered i where i.project_key = p.key) order by p.key)`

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

const (
	pageTokenInvalidMessage = `page_token names no part of a list this route answered: follow the Link rel="next" the page before it answered as it is, or read the list again from its first page with continuation=true`
	pageTokenExpiredMessage = "this continued list expired 15 minutes after its first page: read the list again from its first page with continuation=true"
	pageTokenLostMessage    = "this continued list keeps an issue you may no longer read: read the list again from its first page with continuation=true"
	pageTokenCallerMessage  = "page_token names a list another caller read: read the list from its first page with continuation=true yourself"
	pageTokenFiltersMessage = `page_token names a list read with other filters or options: send the query of the Link rel="next" the page before it answered as it is, or read the list with these filters from its first page with continuation=true`
)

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

func readIssueContinuationHeader(ctx context.Context, q queryer, id uuid.UUID) (issueContinuationHeader, error) {
	var header issueContinuationHeader
	err := q.QueryRow(ctx, continuation.HeaderStatement, id.String()).Scan(
		&header.now, &header.owner, &header.route, &header.path, &header.filters, &header.projects, &header.total, &header.expiresAt)
	return header, err
}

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
	if items, ok = s.enrichIssueListV2(w, r, items, nil); !ok {
		return
	}
	if next := place + len(items); next < total {
		nextToken := continuation.Token{ID: token.ID, Place: uint32(next), Expires: *header.expiresAt}
		w.Header().Add("Link", continuation.NextLink(r.URL.EscapedPath(), v2QueryValues(r), nextToken.Encode()))
	}
	s.writeIssueListPageV2(w, r, newIssueListPageV2(items, total, pageQuery{Limit: filters.Limit, Offset: place}))
}

var errKeptKeysGone = errors.New("the continuation's key rows are gone")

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

func changedAfterNextLink(r *http.Request, through int64) string {
	return continuation.CursorLink(r.URL.EscapedPath(), v2QueryValues(r), "changed_after", strconv.FormatInt(through, 10))
}
