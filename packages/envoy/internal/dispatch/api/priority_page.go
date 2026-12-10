package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// A page of one priority's issues is GET /api/v1/issues?advances=<id> with no filter but `open`,
// paged by `limit` and `offset` or by `after`: the request the priorities page and a priority's own
// page send for their first rows (`advances=<id>&open=true&limit=200&offset=0`). The listing's text
// (issueSummaryQuery) gathers every member issue of the priority, sorts them all by the listing's
// order (issueListOrder) and then cuts the page, so a page of 200 of a priority of 2,977 issues
// read and sorted the 2,977. Once the fills of priority_members, of the fields it stores and of the
// order it stores have recorded themselves done (priorityPageSource), such a request sends a
// statement of its own (priorityPageQuery), which reads the priority's entries of
// priority_members_order (migration 20261206095645), an index of the priority's members in the
// listing's order, in that order, sorts none of them and stops one row past the page
// (priorityPageQuery says which other entries it can read), and answers what the listing's text
// answers: the same issues, in the same order, with the same columns and the same total
// (TestAPriorityPageAnswersAsTheGeneralListing). A paged answer of it carries next_after, the
// cursor of its last row, when more rows follow; `after` reads the page after that row.

// priorityPageKeys are the query keys a page of one priority's issues carries: one `advances` id
// and its page, open or not. A request that carries any other key, a filter, `pinned`, `moved`,
// `own`, `route_status` or a cut, is answered by the listing's text.
var priorityPageKeys = []string{"advances", "open", "limit", "offset", "after"}

// priorityPageRequest answers the priority a request asks a page of one priority's issues of,
// where it is one: ids, none and some are its `advances` values as parseAdvancesFilter reads them,
// exactly one id and no keyword, and query names no key but priorityPageKeys.
func priorityPageRequest(query url.Values, ids []string, none, some bool) (string, bool) {
	if len(ids) != 1 || none || some {
		return "", false
	}
	for key := range query {
		if !slices.Contains(priorityPageKeys, key) {
			return "", false
		}
	}
	return ids[0], true
}

// priorityPageSource says whether a page of one priority's issues sends its own statement, and
// which values that statement reads each row's repository, priority and component owner from: the
// listing's source for a request that names an `advances` key (listingSource), stored or
// resolved, once the fills of priority_members' fields (priorityMembersFieldsFilled) and of its
// order (priorityMembersOrderFilled) are done too, since the statement reads the status, the close,
// the rank and the creation time of each member from the table. Until then, and where a test turned
// it off (server.priorityPageOff), the page sends the listing's text.
func (s *server) priorityPageSource(ctx context.Context) (issueListingSource, bool) {
	if s.priorityPageOff {
		return listingWalk, false
	}
	source := s.listingSource(ctx, true)
	if source == listingWalk || !s.priorityMembersFieldsFilled(ctx) || !s.priorityMembersOrderFilled(ctx) {
		return listingWalk, false
	}
	return source, true
}

// The refusals of an `after` the page's statement cannot answer: one on a request that is no page
// of one priority's issues, one on a listing read at a cut, from as_of or from a token, whose rows
// the page's statement does not read (it reads priority_members, which holds the present alone),
// and one on such a page while the server still sends the listing's text for it
// (priorityPageSource), which pages by offset alone.
const (
	priorityPageAfterRefused = "after pages a listing of one priority's issues alone: advances=<priority id> " +
		"with no other query key but open and limit; page any other listing with limit and offset"
	priorityPageAfterAtCut = "after pages only the present listing of one priority's issues: a listing read at a " +
		"past time, from as_of or from a token's cut, pages with limit and offset"
	priorityPageAfterUnserved = "after pages a listing of one priority's issues once this server reads the " +
		"order priority_members stores, which it does not read yet; page with limit and offset"
	priorityPageAfterUndecoded = "after is not a cursor a page of one priority's issues answered in next_after"
)

// priorityPageCursor is where a page of one priority's issues resumes: the place in the listing's
// order of the last row the page before it answered, which is the key of priority_members_order
// after the priority: the status's place (priorityPageStatusOrder), 1 to 9 in the lifecycle and
// issueStatusOutsidePlace for a status outside it, the rank, the creation time and the key. The
// answer carries it as an opaque URL-safe string (priorityPageCursorOf), base64 of its JSON, which
// only this route reads.
type priorityPageCursor struct {
	Status    int       `json:"s"`
	Rank      string    `json:"r"`
	CreatedAt time.Time `json:"c"`
	Key       string    `json:"k"`
}

func priorityPageCursorOf(issue displaymodel.IssueSummary) string {
	cursor := priorityPageCursor{Status: issueStatusOutsidePlace, Rank: issue.Rank, CreatedAt: issue.CreatedAt.UTC(), Key: issue.Key}
	if place := slices.Index(model.IssueStatuses, issue.Status); place >= 0 {
		cursor.Status = place + 1
	}
	encoded, err := json.Marshal(cursor)
	if err != nil {
		panic("encode a priority page's cursor: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(encoded)
}

// parsePriorityPageCursor reads `after`, one value that priorityPageCursorOf wrote: a status place
// from 1 to issueStatusOutsidePlace, a rank, a creation time and a key, the rank and the key
// without NUL, which PostgreSQL's text cannot hold. Anything else is refused.
func parsePriorityPageCursor(values []string) (*priorityPageCursor, error) {
	refusal := errorf(apicode.InvalidQuery, priorityPageAfterUndecoded)
	if len(values) != 1 {
		return nil, refusal
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(values[0]))
	if err != nil {
		return nil, refusal
	}
	var read struct {
		Status    *int       `json:"s"`
		Rank      *string    `json:"r"`
		CreatedAt *time.Time `json:"c"`
		Key       *string    `json:"k"`
	}
	if err := json.Unmarshal(raw, &read); err != nil || read.Status == nil || read.Rank == nil || read.CreatedAt == nil || read.Key == nil || *read.Key == "" {
		return nil, refusal
	}
	if *read.Status < 1 || *read.Status > issueStatusOutsidePlace {
		return nil, refusal
	}
	if !text.Storable(*read.Rank) || !text.Storable(*read.Key) {
		return nil, refusal
	}
	return &priorityPageCursor{Status: *read.Status, Rank: *read.Rank, CreatedAt: *read.CreatedAt, Key: *read.Key}, nil
}

// priorityPageStatusOrder is the listing's status order over the status priority_members stores,
// with issueStatusOutsidePlace for a status outside the lifecycle, the expression
// priority_members_order indexes, and priorityPageOrder the whole of the listing's order over the
// stored row: the status, the rank, the creation time and the key, in the collations the index
// holds them in, which are the listing's (migration 20261206095645). The listing's own order leaves
// a status outside the lifecycle null (issueStatusCase), which sorts after every place of it as
// issueStatusOutsidePlace does, so the two order every row alike.
var (
	priorityPageStatusOrder = issueStatusOrderSQL("m.status", true)
	priorityPageOrder       = priorityPageStatusOrder + `, m.rank, m.created_at, m.issue_key`
)

// priorityPageMembers are the priority's members a page counts and lists, of the row of
// priority_members aliased `m`: those of the priority $1, and the open ones alone where $2.
// priorityPageLive holds the page to a priority that is live, as priorityMembersLive joins the
// listing's members to one: it names no row, so the planner runs it once, as a one-time filter.
const (
	priorityPageMembers = `m.priority_id = $1 and (not $2::boolean or m.closed_at is null)`
	priorityPageLive    = `exists (select from priority_nodes live where live.kind = '` + prioritystore.KindPriority + `'
			and live.id = $1 and live.state = '` + prioritystore.StateLive + `')`
)

// priorityPageFrom is where a page of one priority's issues starts: at an offset, or after a
// cursor's row (priorityPageCursor).
type priorityPageFrom int

const (
	priorityPageAtOffset priorityPageFrom = iota
	priorityPageAfter
)

// priorityPageQuery writes the statement of a page of one priority's issues that starts from
// from, with each row's values read as source reads them (listingReadsOf, stored or resolved). $1 is
// the priority, $2 whether the page lists open issues alone and $3 its limit; $4 is the offset at
// priorityPageAtOffset, and the cursor's status place, rank, creation time and key are $4 to $7
// after a cursor's row.
//
// The cursor's row comparison is in the index's order, so it is the index's own condition (as
// myRepliesDismissedCursor is). The page reads $3 + 1 rows: the one past the page says whether
// more rows follow, which is when the answer carries next_after. row_number numbers the rows in
// the order the index answers in, so nothing sorts them, and the answer lists them in that order:
// the statement orders nothing after the joins, and scanPriorityPage puts the rows at their places,
// so no node of the plan sorts the page. row_number numbers the rows before the offset skips any,
// so at an offset a row's position on the page is its place less the offset. The statement
// subtracts the offset from the place and never adds it to $3: the listing takes any offset up to
// math.MaxInt, and answers an empty page with its total there, where the offset plus $3 passes the
// largest bigint. The count reads the same entries of the same index, which carries `closed_at`,
// so it reads no row of the table, and it reads the page's snapshot, as the listing's count does.
// An empty page of a priority that has members lists one of them marked `in_page` false, which
// carries the total (issueSummaryQuery says why).
//
// The scan of the index stops once it holds those $3 + 1 rows, but it can read more entries than
// them: at an offset it reads each entry before the offset, which the limit then skips, and on a
// page of open issues alone it reads each closed entry it meets, which the filter throws away, so
// a page near the end of a priority's open issues can read each closed entry after them.
func priorityPageQuery(source issueListingSource, from priorityPageFrom) string {
	reads := listingReadsOf(source, listingPageSeed)
	cursor, offset, position := "", "\n\t\toffset $4", "p.place - $4"
	if from == priorityPageAfter {
		cursor, offset, position = `
		  and (`+priorityPageOrder+`) > ($4::integer, $5::text, $6::timestamptz, $7::text)`, "", "p.place"
	}
	return `with recursive priority_page as materialized (
		select m.issue_key as key, row_number() over (order by ` + priorityPageOrder + `) as place
		from priority_members m
		where ` + priorityPageMembers + ` and ` + priorityPageLive + cursor + `
		order by ` + priorityPageOrder + `
		limit $3 + 1` + offset + `
	), priority_page_count as materialized (
		select count(*) as total
		from priority_members m
		where ` + priorityPageMembers + ` and ` + priorityPageLive + `
	), listed as (
		select p.key, p.place, true as in_page from priority_page p where ` + position + ` <= $3
		union all
		select (select m.issue_key from priority_members m where ` + priorityPageMembers + ` limit 1), 0, false
		where not exists (select 1 from priority_page) and (select c.total from priority_page_count c) > 0
	), subjects as (
		select key from listed
	), ` + reads.walk + reads.advancesTerms + `, ` + reads.valueTerms + `
	select (select c.total from priority_page_count c) as total,
	       exists (select 1 from priority_page p where ` + position + ` > $3) as more,
	       listed.in_page, listed.place,
	       ` + issueSummaryColumns(issueAdvancesColumns, reads.values) + `
	from listed join issues i on i.key = listed.key
	` + issueSummaryJoins(true, reads.values, priorityPageMovedJoin) + `
`
}

// priorityPageMovedJoin is the listing's move read (backlogMoveLateral) gated off: a page of one
// priority's issues names no `moved` (priorityPageKeys), so its rows answer the move's two cells
// null as a listing without it does, and the statement binds no parameter of the move's gate.
var priorityPageMovedJoin = backlogMoveLateral("i", "false")

// priorityPageShapes are the two texts of one source a page of one priority's issues picks from
// by where it starts (priorityPageFrom).
type priorityPageShapes struct {
	atOffset, after string
}

func priorityPageShapesOf(source issueListingSource) priorityPageShapes {
	return priorityPageShapes{
		atOffset: priorityPageQuery(source, priorityPageAtOffset),
		after:    priorityPageQuery(source, priorityPageAfter),
	}
}

// priorityPageSources are the texts a page of one priority's issues sends, of each of the two
// sources it is sent from (priorityPageSource), and priorityPageTexts the package's.
type priorityPageSources struct {
	stored, resolved priorityPageShapes
}

var priorityPageTexts = priorityPageSources{stored: priorityPageShapesOf(listingStored), resolved: priorityPageShapesOf(listingResolved)}

func (sources priorityPageSources) of(source issueListingSource) priorityPageShapes {
	if source == listingResolved {
		return sources.resolved
	}
	return sources.stored
}

// priorityPageStatement is the text and the arguments of page of priority's issues, open ones
// alone where open, read from source.
func priorityPageStatement(source issueListingSource, priority string, open bool, page issuePage) (string, []any) {
	texts := priorityPageTexts.of(source)
	arguments := []any{priority, open, page.limit}
	if after := page.after; after != nil {
		return texts.after, append(arguments, after.Status, after.Rank, after.CreatedAt, after.Key)
	}
	return texts.atOffset, append(arguments, page.offset)
}

// listPriorityPage answers page of priority's issues, open ones alone where open, from its own
// statement read from source: the page's rows, finished as every listing's are
// (finishIssueListing), each with the tree of its components reason as every listing's rows carry
// it (shapeComponentsReasons), with the count of the priority's members, and, where more rows
// follow, the cursor of its last row as next_after.
func (s *server) listPriorityPage(w http.ResponseWriter, r *http.Request, source issueListingSource, priority string, open bool, page issuePage) {
	text, arguments := priorityPageStatement(source, priority, open, page)
	issues, total, more, err := s.scanPriorityPage(r.Context(), text, arguments)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	issues, ok := s.finishIssueListing(w, r, issues, true, "")
	if !ok {
		return
	}
	s.shapeComponentsReasons(r, issues)
	answer := page.holding(issues, total)
	if more && len(issues) > 0 {
		answer.NextAfter = priorityPageCursorOf(issues[len(issues)-1])
	}
	WriteJSON(w, http.StatusOK, answer)
}

// scanPriorityPage runs a page of one priority's issues (priorityPageQuery) and returns the page's
// rows at their places, the count of the priority's members it lists, and whether more rows follow,
// which the same statement made of the same snapshot. The row the statement answers for an empty
// page carries that count alone, and is dropped before it is resolved, as scanIssuePage drops it.
func (s *server) scanPriorityPage(ctx context.Context, text string, arguments []any) ([]displaymodel.IssueSummary, int, bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, text, arguments...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	type placed struct {
		place int64
		issue displaymodel.IssueSummary
	}
	page := []placed{}
	total, more := 0, false
	for rows.Next() {
		var row issueSummaryRow
		var inPage bool
		var place int64
		if err := rows.Scan(row.targets(&total, &more, &inPage, &place)...); err != nil {
			return nil, 0, false, err
		}
		if !inPage {
			continue
		}
		issue, err := row.resolve()
		if err != nil {
			return nil, 0, false, err
		}
		page = append(page, placed{place: place, issue: issue})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	slices.SortFunc(page, func(a, b placed) int { return cmp.Compare(a.place, b.place) })
	issues := make([]displaymodel.IssueSummary, 0, len(page))
	for _, row := range page {
		issues = append(issues, row.issue)
	}
	return issues, total, more, nil
}
