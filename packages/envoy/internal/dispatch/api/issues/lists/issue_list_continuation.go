package lists

import (
	"net/http"

	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"slices"
	"strconv"
	"strings"
	"time"
)

func issueListContinuationRefused(w http.ResponseWriter, r *http.Request, filters IssueFiltersV2) bool {
	keptPage := filters.PageToken != nil && core.V2Page(r) == nil
	if filters.Limit == 0 && (filters.ChangedAfter != nil || filters.Continuation || keptPage) {
		core.WriteError(w, r, apicode.InvalidLimit, fmt.Sprintf(
			"limit must be one integer from 1 to %d with changed_after or continuation=true, and on a later page of a continued list: limit=0 counts the issues of a list read without them",
			V2IssueList.Max))
		return true
	}
	if !filters.Continuation && !keptPage {
		return false
	}
	if filters.ChangedAfter != nil {
		core.WriteError(w, r, apicode.InvalidQuery,
			`changed_after reads a cursor of its own and takes neither continuation nor page_token: read the next page from the page's changed_through, which its Link rel="next" names`)
		return true
	}
	if _, sent := apiissues.V2QueryValues(r)["offset"]; sent {
		core.WriteError(w, r, apicode.PageTokenOffset,
			"a continued list's place is its page_token's, so it takes no offset: send continuation=true or page_token without offset, or page by offset without either")
		return true
	}
	return false
}

type issueContinuationRow struct {
	id       uuid.UUID
	owner    string
	route    string
	path     string
	filters  string
	projects []string
}

func newIssueContinuationRow(r *http.Request, owner string, sees []string) issueContinuationRow {
	var id uuid.UUID
	_, _ = rand.Read(id[:])
	return issueContinuationRow{
		id: id, owner: owner, route: r.Pattern, path: r.PathValue("key"),
		filters: continuation.FilterDigest(core.SentQuery(r)), projects: sees,
	}
}

const issueContinuationRowArguments = 6

func (row issueContinuationRow) arguments() []any {
	arguments := [issueContinuationRowArguments]any{row.id.String(), row.owner, row.route, row.path, row.filters, row.projects}
	return arguments[:]
}

type continuedFirstPage struct {
	total   int
	expires *time.Time
}

func (s *Server) answerContinuedIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, row issueContinuationRow) {
	ctx := r.Context()
	var page continuedFirstPage
	var items []issueListItemV2
	if read.routeStatus == "" {
		err := s.inContinuationSnapshot(ctx, func(tx pgx.Tx) error {
			var err error
			if ctx, err = read.continuedSnapshotViewer(r, tx, &row); err != nil {
				return err
			}
			var pageKeys []string
			if page, pageKeys, err = keepContinuedList(ctx, tx, read, row); err != nil {
				return err
			}
			items, err = s.readFirstPageItems(ctx, tx, read, pageKeys)
			return err
		})
		if err == nil {
			err = s.enrichIssueListV2(ctx, items, read.known)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else {
		var ok bool
		items, ok = s.readRouteStatusPage(w, r, read.routeStatus, read.known, nil, s.inContinuationSnapshot,
			func(tx pgx.Tx) (context.Context, error) {
				var err error
				ctx, err = read.continuedSnapshotViewer(r, tx, &row)
				return ctx, err
			},
			func(tx pgx.Tx, _ core.RouteRoster, _ bool) ([]v2IssueRouteCandidate, error) {
				return readContinuedRouteCandidates(ctx, tx, read)
			},
			func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error) {
				var pageKeys []string
				var err error
				if page, pageKeys, err = keepRouteStatusList(ctx, tx, read, candidates, roster, row); err != nil {
					return nil, err
				}
				return s.readFirstPageItems(ctx, tx, read, pageKeys)
			})
		if !ok {
			return
		}
	}
	var link string
	if page.expires != nil {
		link = continuedPageLink(r, continuation.Token{ID: row.id, Place: uint32(len(items)), Expires: *page.expires})
	}
	s.writeIssueListPageV2(w, r.WithContext(ctx), newIssueListPageV2(items, page.total, read.page, nil), read.include, link)
}

func (read *v2IssueListRead) continuedSnapshotViewer(r *http.Request, tx pgx.Tx, row *issueContinuationRow) (context.Context, error) {
	ctx, _, err := read.snapshotViewer(r, tx)
	if viewer, ok := core.ViewerFrom(ctx); err == nil && ok {
		row.projects = viewer.Sees
	}
	return ctx, err
}

func (s *Server) inContinuationSnapshot(ctx context.Context, read func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.Deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, read)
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

func (s *Server) readFirstPageItems(ctx context.Context, tx pgx.Tx, read v2IssueListRead, pageKeys []string) ([]issueListItemV2, error) {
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
	return items, s.addListedIssueFields(ctx, tx, items, read.include)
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
		candidates, err = collectIssueRouteCandidatesV2(rows, read.order)
		return err
	})
	return candidates, err
}

func keepRouteStatusList(ctx context.Context, tx pgx.Tx, read v2IssueListRead, candidates []v2IssueRouteCandidate, roster core.RouteRoster, row issueContinuationRow) (continuedFirstPage, []string, error) {
	kept := routeCandidateKeys(keptRouteCandidates(candidates, roster, read.routeStatus, 0))
	page := continuedFirstPage{total: len(kept)}
	pageKeys := core.PageOf(kept, read.page).Items
	if len(kept) > len(pageKeys) {
		text, err := v2IssueListText(v2IssueListTextKey{continued: true, keptKeys: true})
		if err != nil {
			return continuedFirstPage{}, nil, err
		}
		if page.expires, err = keepIssueList(ctx, tx, text, append([]any{kept}, row.arguments()...)); err != nil {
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

func issuePlainIndexContinuedV2Query(oneProject bool, order v2Order) string {
	param := NextParameters(3)
	limit := param()
	return `with ` + issueContinuedFiltered("issues i", "", apiissues.IssueOrderedColumns, issuePlainIndexFiltersV2(oneProject)) + `, ` +
		issueContinuedKeyWrite(param, limit, order)
}

func issueStoredContinuedV2Query(oneProject, pinned bool, order v2Order, drops, routes bool) string {
	param, _, _, pinnedJoin := issueFilteredParameters(v2IssueFilterSet{}, pinned)
	columns := apiissues.IssueOrderedColumns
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
	return `with recursive ` + with + `, ` + issueContinuedKeyWrite(param, limit, order)
}

func issueContinuedListingV2Query(f v2IssueFilterSet, pinned bool, terms v2IssueFilterTerms, routes bool, order v2Order) string {
	param, anchorParam, keyParam, pinnedJoin := issueFilteredParameters(f, pinned)
	columns := apiissues.IssueOrderedColumns
	if routes {
		columns = issueFilteredRouteColumns
	}
	var with string
	switch {
	case !f.hasFilter():
		with = issueContinuedFiltered("issues i", pinnedJoin, columns,
			`where `+issueFilteredRowFilterOver(f.ProjectScan, true, issueListArmsOverSets)+issuePriorityTypeGuard+issueAdvancesTypeGuard)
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
	return `with recursive ` + with + `, ` + issueContinuedKeyWrite(param, limit, order)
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

func issueContinuedKeyWrite(param func() string, limit string, order v2Order) string {
	return `listed as materialized (
		select coalesce(array_agg(i.key order by ` + order.terms() + `), '{}'::text[]) as keys
		from filtered i
	), ` + issueContinuationWrite(param, limit) + `
	select cardinality(l.keys),
	       coalesce(l.keys[1:` + limit + `], '{}'::text[]),
	       (select c.expires_at from continuation c)
	from listed l
`
}

func issueRouteStatusContinuedV2Query() string {
	return `with listed as materialized (
		select $1::text[] as keys
	), ` + issueContinuationWrite(NextParameters(1), "") + `
	select c.expires_at from continuation c
`
}

func issueContinuationWrite(param func() string, more string) string {
	const (
		chunkSize    = continuation.ChunkSize
		midSize      = 10 * chunkSize
		topSize      = 80 * chunkSize
		midPerTop    = topSize / midSize
		chunksPerMid = midSize / chunkSize
	)
	id, owner, route, path, filters, projects := param(), param(), param(), param(), param(), param()
	where := ""
	if more != "" {
		where = "\n\t\twhere cardinality(l.keys) > " + more
	}
	return fmt.Sprintf(`continuation as (
		insert into issue_continuations (id, owner, route, path, filters, projects, total, created_at, expires_at)
		select %[1]s::uuid, %[2]s::text, %[3]s::text, %[4]s::text, %[5]s::text, %[6]s::text[],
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
	pageTokenLostMessage    = "this continued list cannot go on for you: read the list again from its first page with continuation=true"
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

func readIssueContinuationHeader(ctx context.Context, q core.Queryer, id uuid.UUID) (issueContinuationHeader, error) {
	var header issueContinuationHeader
	err := q.QueryRow(ctx, continuation.HeaderStatement, id.String()).Scan(
		&header.now, &header.owner, &header.route, &header.path, &header.filters, &header.projects, &header.total, &header.expiresAt)
	return header, err
}

func (header issueContinuationHeader) refusal(r *http.Request, token continuation.Token, owner string, viewer model.Viewer) error {
	switch {
	case !token.Expires.After(header.now):
		return core.Errorf(apicode.PageTokenExpired, pageTokenExpiredMessage)
	case header.owner == nil:
		return core.Errorf(apicode.PageTokenInvalid, pageTokenInvalidMessage)
	case !header.expiresAt.After(header.now):
		return core.Errorf(apicode.PageTokenExpired, pageTokenExpiredMessage)
	case *header.owner != owner:
		return core.Errorf(apicode.PageTokenCaller, pageTokenCallerMessage)
	case !viewer.All && slices.ContainsFunc(header.projects, func(project string) bool { return !slices.Contains(viewer.Sees, project) }):
		return core.Errorf(apicode.PageTokenExpired, pageTokenLostMessage)
	case !header.expiresAt.Equal(token.Expires) || *header.route != r.Pattern || *header.path != r.PathValue("key"):
		return core.Errorf(apicode.PageTokenInvalid, pageTokenInvalidMessage)
	case *header.filters != continuation.FilterDigest(core.SentQuery(r)):
		return core.Errorf(apicode.PageTokenFilters, pageTokenFiltersMessage)
	case token.Place == 0 || int64(token.Place) >= int64(*header.total):
		return core.Errorf(apicode.PageTokenInvalid, pageTokenInvalidMessage)
	}
	return nil
}

type laterIssuePage struct {
	items   []issueListItemV2
	total   int
	expires time.Time
}

func (s *Server) answerLaterIssueListV2(w http.ResponseWriter, r *http.Request, viewer model.Viewer, filters IssueFiltersV2, owner string) {
	token, err := continuation.DecodeToken(*filters.PageToken)
	if err != nil {
		core.WriteError(w, r, apicode.PageTokenInvalid, pageTokenInvalidMessage)
		return
	}
	ctx := r.Context()
	include := apiissues.IssueListIncludesOf(filters.Include)
	var page laterIssuePage
	routed := filters.RouteStatus != ""
	var roster core.RouteRoster
	var rosterErr error
	if routed {
		roster, rosterErr = s.ReadRouteRosterOnArrival(ctx)
	}
	if include.InSnapshot() || routed {
		err = s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			var err error
			if ctx, viewer, err = issueListSnapshotViewer(r, tx); err != nil {
				return err
			}
			if page, err = readLaterIssuePage(ctx, tx, r, token, owner, viewer, filters); err != nil {
				return err
			}
			if err := s.addListedIssueFields(ctx, tx, page.items, include); err != nil {
				return err
			}
			if routed {
				s.judgeKeptIssueRoutes(ctx, tx, page.items, roster, rosterErr)
			}
			return nil
		})
	} else {
		page, err = readLaterIssuePage(ctx, s.Deps.Store.Pool, r, token, owner, viewer, filters)
	}
	if err == nil && !routed {
		err = s.enrichIssueListV2(ctx, page.items, nil)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	place := int(token.Place)
	var link string
	if end := place + len(page.items); end < page.total {
		link = continuedPageLink(r, continuation.Token{ID: token.ID, Place: uint32(end), Expires: page.expires})
	}
	s.writeIssueListPageV2(w, r.WithContext(ctx), newIssueListPageV2(page.items, page.total, core.PageQuery{Limit: filters.Limit, Offset: place}, nil),
		include, link)
}

func readLaterIssuePage(ctx context.Context, q core.Queryer, r *http.Request, token continuation.Token, owner string, viewer model.Viewer, filters IssueFiltersV2) (laterIssuePage, error) {
	header, err := readIssueContinuationHeader(ctx, q, token.ID)
	if err != nil {
		return laterIssuePage{}, err
	}
	if err := header.refusal(r, token, owner, viewer); err != nil {
		return laterIssuePage{}, err
	}
	place, total := int(token.Place), *header.total
	keys, err := readKeptKeys(ctx, q, token.ID, place, filters.Limit, min(place+filters.Limit, total))
	if errors.Is(err, errKeptKeysGone) {
		return laterIssuePage{}, core.Errorf(apicode.PageTokenExpired, pageTokenExpiredMessage)
	}
	if err != nil {
		return laterIssuePage{}, err
	}
	summaries, err := readPageSummaries(ctx, q, access.VisibilityArgument(viewer), filters.Moved, keys, v2OrderStatus)
	if err != nil {
		return laterIssuePage{}, err
	}
	items, ok := inKeptOrder(summaries, keys)
	if !ok {
		return laterIssuePage{}, core.Errorf(apicode.PageTokenExpired, pageTokenLostMessage)
	}
	return laterIssuePage{items: items, total: total, expires: *header.expiresAt}, nil
}

var errKeptKeysGone = errors.New("the continuation's key rows are gone")

func readKeptKeys(ctx context.Context, q core.Queryer, id uuid.UUID, place, limit, end int) ([]string, error) {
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

func continuedPageLink(r *http.Request, next continuation.Token) string {
	return continuation.NextLink(r.URL.EscapedPath(), core.SentQuery(r), next.Encode())
}

func changedAfterNextLink(r *http.Request, through int64) string {
	return continuation.CursorLink(r.URL.EscapedPath(), core.SentQuery(r), "changed_after", strconv.FormatInt(through, 10))
}
