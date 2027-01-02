package access

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type eventPagesV2Query struct {
	Issue       []string `query:"issue" required:"true"`
	IssueBefore []string `query:"issue_before"`
	EventsLimit int      `query:"events_limit" default:"200" min:"1" max:"200"`
	Include     []string `query:"include,comma" enum:"criteria"`
}

type eventPagesV2 struct {
	Pages       []issueEventPageV2 `json:"pages"`
	EventsLimit int                `json:"events_limit"`
}

type issueEventPageV2 struct {
	IssueKey string                  `json:"issue_key"`
	Events   []projectedIssueEventV2 `json:"events"`
	Error    *issueEventPageErrorV2  `json:"error"`
}

type issueEventPageErrorV2 struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

type projectedIssueEventV2 struct {
	Seq       int         `json:"seq"`
	Type      string      `json:"type"`
	CreatedAt time.Time   `json:"created_at"`
	Actor     model.Actor `json:"actor"`
}

func eventPageCursors(r *http.Request, query eventPagesV2Query) ([]int64, error) {
	if len(query.Issue) == 0 || len(query.Issue) > core.MaxEventIDs {
		return nil, core.Errorf(apicode.InvalidQuery, "issue names %d issues; it names from 1 to %d distinct issue keys", len(query.Issue), core.MaxEventIDs)
	}
	indexes := make(map[string]int, len(query.Issue))
	before := make([]int64, len(query.Issue))
	for index, key := range query.Issue {
		if key == "" {
			return nil, core.Errorf(apicode.InvalidQuery, "issue must name a nonempty issue key")
		}
		if _, repeated := indexes[key]; repeated {
			return nil, core.Errorf(apicode.InvalidQuery, "issue repeats %q; it names from 1 to %d distinct issue keys", key, core.MaxEventIDs)
		}
		indexes[key] = index
		before[index] = int64(core.MaxIntegerColumn) + 1
	}
	cursors := make([]bool, len(query.Issue))
	for _, cursor := range query.IssueBefore {
		key, raw, separated := strings.Cut(cursor, ":")
		if !separated || key == "" {
			return nil, core.Errorf(apicode.PositionInvalid, "issue_before takes <issue key>:<seq>, with seq an integer from 0 to %d; %q is none", core.MaxIntegerColumn, cursor)
		}
		index, requested := indexes[key]
		if !requested {
			return nil, core.Errorf(apicode.InvalidQuery, "issue_before names %q, which issue does not request", key)
		}
		if cursors[index] {
			return nil, core.Errorf(apicode.InvalidQuery, "issue_before names %q more than once; each issue takes one before seq", key)
		}
		read, err := core.OwnerEventsReadOf(r, core.OwnerEventsV2Query{Before: &raw}, 0)
		if err != nil {
			return nil, err
		}
		before[index] = *read.Before
		cursors[index] = true
	}
	return before, nil
}

func (s *Server) listEventPagesV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventPagesV2Query](r)
	before, err := eventPageCursors(r, query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pages, err := s.readIssueEventPagesV2(r.Context(), query, before)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, eventPagesV2{Pages: pages, EventsLimit: query.EventsLimit})
}

func (s *Server) readIssueEventPagesV2(ctx context.Context, query eventPagesV2Query, before []int64) ([]issueEventPageV2, error) {
	shown, arguments := core.ShownEventTypeSQL(ctx, []any{query.Issue, before, query.EventsLimit})
	seen := ""
	if viewer, _ := core.ViewerFrom(ctx); core.ViewerHidesRows(ctx) {
		arguments = append(arguments, access.VisibilityArgument(viewer))
		seen = ` and ` + access.ProjectClause("i.project_key", "$"+strconv.Itoa(len(arguments)))
	}
	criteria := ""
	if !slices.Contains(query.Include, core.EventIncludeCriteria) {
		criteria = ` and ` + core.NoCriterionOnlyNodeChangeSQL
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select requested.ordinality::int, i.key is not null, page.seq, page.type, page.created_at, page.actor
		from unnest($1::text[], $2::bigint[]) with ordinality as requested(issue_key, before_seq, ordinality)
		left join issues i on i.key = requested.issue_key`+seen+`
		left join lateral (
			select e.seq, `+shown+` as type, e.created_at, e.actor
			from events e
			where e.issue_key = i.key and e.seq < requested.before_seq`+criteria+`
			order by e.seq desc limit $3
		) page on true
		order by requested.ordinality, page.seq desc
	`, arguments...)
	if err != nil {
		return nil, fmt.Errorf("read issue event pages: %w", err)
	}
	defer rows.Close()
	pages := make([]issueEventPageV2, len(query.Issue))
	for index, key := range query.Issue {
		pages[index] = issueEventPageV2{IssueKey: key, Events: []projectedIssueEventV2{}}
	}
	actors := make([][]byte, 0)
	for rows.Next() {
		var ordinal int
		var held bool
		var seq pgtype.Int4
		var kind pgtype.Text
		var createdAt pgtype.Timestamptz
		var actor []byte
		if err := rows.Scan(&ordinal, &held, &seq, &kind, &createdAt, &actor); err != nil {
			return nil, fmt.Errorf("scan issue event page: %w", err)
		}
		page := &pages[ordinal-1]
		if !held {
			page.Error = &issueEventPageErrorV2{Code: apicode.IssueNotFound.Name(), Error: "no issue " + page.IssueKey}
			continue
		}
		if !seq.Valid {
			continue
		}
		if len(page.Events) == 0 {
			page.Events = make([]projectedIssueEventV2, 0, query.EventsLimit)
		}
		page.Events = append(page.Events, projectedIssueEventV2{Seq: int(seq.Int32), Type: kind.String, CreatedAt: createdAt.Time})
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read issue event page rows: %w", err)
	}
	actorIndex := 0
	for page := range pages {
		for index := range pages[page].Events {
			event := &pages[page].Events[index]
			if event.Type == contracts.DispatchWithheldEvent {
				event.Actor = core.WithheldEventActor
			} else if err := json.Unmarshal(actors[actorIndex], &event.Actor); err != nil {
				return nil, fmt.Errorf("decode event actor: %w", err)
			}
			actorIndex++
		}
	}
	return pages, nil
}
