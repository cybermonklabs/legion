package lists

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

func (s *Server) servesPriorityPage(ctx context.Context) bool {
	_, atCut := asof.CutFrom(ctx)
	return !atCut && !s.Hooks.PriorityPageIsOff()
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
	cursor := priorityPageCursor{Status: issuekit.IssueStatusOutsidePlace, Rank: issue.Rank, CreatedAt: issue.CreatedAt.UTC(), Key: issue.Key}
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
	refusal := core.Errorf(apicode.InvalidQuery, priorityPageAfterUndecoded)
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
	if *read.Status < 1 || *read.Status > issuekit.IssueStatusOutsidePlace {
		return nil, refusal
	}
	if !text.Storable(*read.Rank) || !text.Storable(*read.Key) {
		return nil, refusal
	}
	return &priorityPageCursor{Status: *read.Status, Rank: *read.Rank, CreatedAt: *read.CreatedAt, Key: *read.Key}, nil
}

var (
	priorityPageStatusOrder = issuekit.IssueStatusOrderSQL("m.status", true)
	priorityPageOrder       = priorityPageStatusOrder + `, m.rank, m.created_at, m.issue_key`
)

const (
	priorityPageMembers = `m.priority_id = $1 and (not $2::boolean or m.closed_at is null)`
	priorityPageLive    = `exists (select from priority_nodes live where live.kind = '` + prioritystore.KindPriority + `'
			and live.id = $1 and live.state = '` + prioritystore.StateLive + `')`
)

type priorityListingTexts struct {
	keys, atOffset, after, count string
}

var (
	priorityListings        = priorityListingTextsOf(func(string) string { return "" })
	priorityListingsLimited = priorityListingTextsOf(func(viewer string) string {
		return `
		  and ` + access.ProjectClause(access.KeyProjectSQL("m.issue_key"), viewer)
	})
)

func priorityListingTextsOf(seen func(viewer string) string) priorityListingTexts {
	const matches = `
		from priority_members m
		where ` + priorityPageMembers + ` and ` + priorityPageLive
	keys := func(terms string) string {
		return `select m.issue_key` + matches + terms + `
		order by ` + priorityPageOrder
	}
	return priorityListingTexts{
		keys: keys(seen("$3")),
		atOffset: keys(seen("$5")) + `
		limit $3 offset $4`,
		after: keys(seen("$8")+`
		  and (`+priorityPageOrder+`) > ($4::integer, $5::text, $6::timestamptz, $7::text)`) + `
		limit $3`,
		count: `select count(*)` + matches + seen("$3"),
	}
}

func priorityListingFor(ctx context.Context, priority string, open bool) (texts priorityListingTexts, arguments, viewerArgument []any) {
	if _, limitedMember := core.RestrictedPersonViewer(ctx); limitedMember {
		priority = ""
	}
	texts, viewerArgument = apiissues.TextsForViewer(ctx, priorityListings, priorityListingsLimited)
	return texts, []any{priority, open}, viewerArgument
}

func (s *Server) readPriorityPage(ctx context.Context, priority string, open bool, page *IssuePage) (_ context.Context, issues []displaymodel.IssueSummary, total int, more bool, err error) {
	var texts priorityListingTexts
	var counted []any
	ctx, issues, err = s.ReadIssuePageByKeys(ctx, func(ctx context.Context) (string, []any) {
		read, arguments, viewerArgument := priorityListingFor(ctx, priority, open)
		texts, counted = read, slices.Concat(arguments, viewerArgument)
		if after := page.after; after != nil {
			return texts.after, slices.Concat(arguments, []any{page.limit + 1, after.Status, after.Rank, after.CreatedAt, after.Key}, viewerArgument)
		}
		return texts.atOffset, slices.Concat(arguments, []any{page.limit + 1, page.offset}, viewerArgument)
	}, false, func(batch *pgx.Batch, keys []string) []string {
		batch.Queue(texts.count, counted...).QueryRow(func(row pgx.Row) error { return row.Scan(&total) })
		if more = len(keys) > page.limit; more {
			keys = keys[:page.limit]
		}
		return keys
	})
	return ctx, issues, total, more, err
}

func (s *Server) listPriorityPage(w http.ResponseWriter, r *http.Request, priority string, open bool, page *IssuePage) {
	ctx, issues, total, more, err := s.readPriorityPage(r.Context(), priority, open, page)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r = r.WithContext(ctx)
	if !s.FinishIssueListing(w, r, issues, true, nil) {
		return
	}
	s.ShapeComponentsReasons(r, issues)
	answer := page.holding(issues, total)
	if more && len(issues) > 0 {
		answer.NextAfter = priorityPageCursorOf(issues[len(issues)-1])
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}
