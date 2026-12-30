package access

import (
	"context"

	"fmt"
	"net/http"

	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	eventIDPosition = core.PositionFieldForAPI{Field: "id", Type: core.PositionInteger}

	dismissedPosition = core.PositionFieldForAPI{Field: "dismissed_at,thread_id", Type: core.PositionTimeAndID}
)

type eventLogV2Query struct {
	core.PageQuery `dispatch:"private"`
	After          *string        `query:"after"`
	Before         *string        `query:"before"`
	Sort           core.QuerySort `query:"sort" enum:"id" default:"id"`
}

type myThreadsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Kind           []string `query:"kind,comma" enum:"reply,agent"`
	State          string   `query:"state" enum:"unread,inbox,dismissed" default:"unread"`
	After          *string  `query:"after"`
	Before         *string  `query:"before"`
	Issue          string   `query:"issue"`
	Artifact       string   `query:"artifact"`
}

type myThreadsV2 struct {
	core.LogPage[displaymodel.MyReplyRow] `dispatch:"private"`
	AsOf                                  time.Time `json:"as_of"`
}

func (s *Server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventLogV2Query](r)
	positions, err := core.IntegerPositions(query.After, query.Before, eventIDPosition.Field, s.HighestEventID(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	through, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	order := core.LogOrder(r, query.Sort, eventIDPosition.Field, positions)
	after := int64(0)
	if positions.After != nil {
		after = *positions.After
	}
	arguments := []any{after, through}
	statement := core.EventSelect + ` where e.id > $1 and e.id <= $2`
	if positions.Before != nil {
		arguments = append(arguments, *positions.Before)
		statement += ` and e.id < $3`
	}
	caller := s.RequestReader(r)
	prefix, visible, arguments, err := eventLogRecordVisibility(r.Context(), caller, arguments)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	statement += visible
	arguments = append(arguments, query.Limit, query.Offset)
	statement += fmt.Sprintf(` order by e.id %s limit $%d offset $%d`, core.SqlDirection(order), len(arguments)-1, len(arguments))
	events, err := s.ReadEventRows(r.Context(), caller, prefix+statement, arguments...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, core.LogPage[model.Event]{Items: events, Total: nil, Limit: query.Limit, Offset: query.Offset})
}

func (s *Server) listMyThreadsV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[myThreadsV2Query](r)
	reply, agent, err := parseThreadKinds(query.Kind)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !reply && !agent {
		reply = true
	}
	issue, artifact, err := parseThreadOwner(query.Issue, query.Artifact)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var from, after *myRepliesCursor
	for _, position := range []struct {
		name string
		raw  *string
		into **myRepliesCursor
	}{{"after", query.After, &after}, {"before", query.Before, &from}} {
		if position.raw == nil {
			continue
		}
		if query.State != myRepliesStateDismissed {
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery,
				"%s reads the dismissed threads alone, state=%s, which are ordered by when each was dismissed", position.name, myRepliesStateDismissed))
			return
		}
		if *position.into, err = dismissedThreadPosition(position.name, *position.raw); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	limit := query.Limit
	response, err := s.readMyReplies(r, caller, myRepliesRead{
		reply: reply, agent: agent, state: query.State,
		limit: &limit, offset: query.Offset, from: from, after: after, issue: issue, artifact: artifact,
		trees:    core.WantsDisplayTrees(r),
		afterRaw: core.Deref(query.After),
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := myThreadsV2{LogPage: core.LogPage[displaymodel.MyReplyRow]{Items: response.Rows, Limit: query.Limit, Offset: query.Offset}, AsOf: response.AsOf}
	if query.State != myRepliesStateDismissed {
		answer.Total = &response.Total
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func dismissedThreadPosition(name, raw string) (*myRepliesCursor, error) {
	at, thread, found := strings.Cut(raw, ",")
	refusal := core.Errorf(apicode.PositionInvalid,
		"%s reads the dismissed threads' %s, an RFC3339 time and a thread id joined by a comma; %q is none", name, dismissedPosition.Field, raw)
	if !found {
		return nil, refusal
	}
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		return nil, refusal
	}
	parsed, err := uuid.Parse(thread)
	if err != nil {
		return nil, refusal
	}
	return &myRepliesCursor{at: at, thread: parsed.String()}, nil
}

func dismissedAfterWritten(ctx context.Context, tx pgx.Tx, login, raw string, after *myRepliesCursor, visibility []byte) error {
	var reached bool
	if err := tx.QueryRow(ctx, myDismissedReachesQuery, login, after.at, after.thread, visibility).Scan(&reached); err != nil {
		return fmt.Errorf("read the newest dismissal of %s: %w", login, err)
	}
	if !reached {
		return core.Errorf(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no thread has been dismissed at or after it", raw, dismissedPosition.Field)
	}
	return nil
}
