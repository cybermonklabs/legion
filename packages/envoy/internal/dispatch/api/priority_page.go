package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var priorityPageKeys = []string{"advances", "open", "limit", "offset", "after"}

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

func (s *server) servesPriorityPage(ctx context.Context) bool {
	_, atCut := asof.CutFrom(ctx)
	return !atCut && !s.priorityPageOff
}

const (
	priorityPageAfterRefused = "after pages a listing of one priority's issues alone: advances=<priority id> " +
		"with no other query key but open and limit; page any other listing with limit and offset"
	priorityPageAfterAtCut = "after pages only the present listing of one priority's issues: a listing read at a " +
		"past time, from as_of or from a token's cut, pages with limit and offset"
	priorityPageAfterUndecoded = "after is not a cursor a page of one priority's issues answered in next_after"
)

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

var (
	priorityPageStatusOrder = issueStatusOrderSQL("m.status", true)
	priorityPageOrder       = priorityPageStatusOrder + `, m.rank, m.created_at, m.issue_key`
)

const (
	priorityPageMembers = `m.priority_id = $1 and (not $2::boolean or m.closed_at is null)`
	priorityPageLive    = `exists (select from priority_nodes live where live.kind = '` + prioritystore.KindPriority + `'
			and live.id = $1 and live.state = '` + prioritystore.StateLive + `')`
)

const priorityPageMatches = `
		from priority_members m
		where ` + priorityPageMembers + ` and ` + priorityPageLive

var priorityListKeys = `select m.issue_key` + priorityPageMatches + `
		order by ` + priorityPageOrder

type priorityPageFrom int

const (
	priorityPageAtOffset priorityPageFrom = iota
	priorityPageAfter
)

func priorityPageQuery(from priorityPageFrom) string {
	cursor, offset, position := "", "\n\t\toffset $4", "p.place - $4"
	if from == priorityPageAfter {
		cursor, offset, position = `
		  and (`+priorityPageOrder+`) > ($4::integer, $5::text, $6::timestamptz, $7::text)`, "", "p.place"
	}
	reads := listingReadsNow
	return `with recursive priority_page as materialized (
		select m.issue_key as key, row_number() over (order by ` + priorityPageOrder + `) as place` + priorityPageMatches + cursor + `
		order by ` + priorityPageOrder + `
		limit $3 + 1` + offset + `
	), priority_page_count as materialized (
		select count(*) as total` + priorityPageMatches + `
	), listed as (
		select p.key, p.place, true as in_page from priority_page p where ` + position + ` <= $3
		union all
		select (select m.issue_key from priority_members m where ` + priorityPageMembers + ` limit 1), 0, false
		where not exists (select 1 from priority_page) and (select c.total from priority_page_count c) > 0
	), ` + issueSummaryRead("listed", "listed join issues i on i.key = listed.key", `(select c.total from priority_page_count c) as total,
	       exists (select 1 from priority_page p where `+position+` > $3) as more,
	       listed.in_page, listed.place,
	       `+issueSummaryColumnsWithMoved(issueAdvancesColumns, priorityPageMovedColumns, reads.values), reads,
		issueSummaryJoins(reads.values, issueProgressGroupedJoin, "")) + `
`
}

const priorityPageMovedColumns = `null::timestamptz, null::jsonb`

type priorityPageShapes struct {
	atOffset, after string
}

var priorityPageTexts = priorityPageShapes{
	atOffset: priorityPageQuery(priorityPageAtOffset),
	after:    priorityPageQuery(priorityPageAfter),
}

func priorityPageStatement(priority string, open bool, page *issuePage) (string, []any) {
	arguments := []any{priority, open, page.limit}
	if after := page.after; after != nil {
		return priorityPageTexts.after, append(arguments, after.Status, after.Rank, after.CreatedAt, after.Key)
	}
	return priorityPageTexts.atOffset, append(arguments, page.offset)
}

func (s *server) readPriorityPage(w http.ResponseWriter, r *http.Request, priority string, open bool, page *issuePage) (issues []displaymodel.IssueSummary, total int, more, ok bool) {
	text, arguments := priorityPageStatement(priority, open, page)
	issues, total, more, err := s.scanPriorityPage(r.Context(), text, arguments)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, 0, false, false
	}
	if !s.finishIssueListing(w, r, issues, true, nil) {
		return nil, 0, false, false
	}
	s.shapeComponentsReasons(r, issues)
	return issues, total, more, true
}

func (s *server) listPriorityPage(w http.ResponseWriter, r *http.Request, priority string, open bool, page *issuePage) {
	issues, total, more, ok := s.readPriorityPage(w, r, priority, open, page)
	if !ok {
		return
	}
	answer := page.holding(issues, total)
	if more && len(issues) > 0 {
		answer.NextAfter = priorityPageCursorOf(issues[len(issues)-1])
	}
	WriteJSON(w, http.StatusOK, answer)
}

type priorityPageScanRows struct {
	issues []displaymodel.IssueSummary
	places []int64
}

func (p *priorityPageScanRows) Len() int           { return len(p.issues) }
func (p *priorityPageScanRows) Less(i, j int) bool { return p.places[i] < p.places[j] }
func (p *priorityPageScanRows) Swap(i, j int) {
	p.places[i], p.places[j] = p.places[j], p.places[i]
	p.issues[i], p.issues[j] = p.issues[j], p.issues[i]
}

func (s *server) scanPriorityPage(ctx context.Context, text string, arguments []any) ([]displaymodel.IssueSummary, int, bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, text, arguments...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	listed := priorityPageScanRows{issues: []displaymodel.IssueSummary{}}
	actors := make(actorDecodeCache)
	var row issueSummaryRow
	var inPage bool
	var place int64
	total, more := 0, false
	targets := row.targets(&total, &more, &inPage, &place)
	for rows.Next() {
		row = issueSummaryRow{}
		if err := rows.Scan(targets...); err != nil {
			return nil, 0, false, err
		}
		if !inPage {
			continue
		}
		issue, err := row.resolveWith(actors)
		if err != nil {
			return nil, 0, false, err
		}
		listed.issues = append(listed.issues, issue)
		listed.places = append(listed.places, place)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	sort.Sort(&listed)
	return listed.issues, total, more, nil
}
