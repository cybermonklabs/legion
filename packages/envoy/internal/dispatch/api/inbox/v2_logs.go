package inbox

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
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/platform/labelfold"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	dismissedPosition = routing.PositionField{Field: "dismissed_at,thread_id", Type: routing.PositionTimeAndID}
)

type myThreadsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Kind           []string `query:"kind,comma" enum:"reply,agent"`
	State          string   `query:"state" enum:"unread,inbox,dismissed" default:"unread"`
	After          *string  `query:"after"`
	Before         *string  `query:"before"`
	Issue          string   `query:"issue"`
	Artifact       string   `query:"artifact"`
	Label          []string `query:"label"`
}

type myThreadsV2 struct {
	core.LogPage[myThreadV2] `dispatch:"private"`
	AsOf                     time.Time `json:"as_of"`
}

// myThreadV2 is a row of GET /api/v2/me/threads: the thread, and the labels its issue carries now,
// an empty list where it has no issue.
type myThreadV2 struct {
	displaymodel.MyReplyRow `dispatch:"private"`
	Labels                  []string `json:"labels" nullable:"false"`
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
	picks, err := issuekit.LabelFilter(query.Label)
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
	page, err := s.readMyReplies(r, caller, myRepliesRead{
		reply: reply, agent: agent, state: query.State,
		limit: &limit, offset: query.Offset, from: from, after: after, issue: issue, artifact: artifact, labels: picks,
		issueLabels: true,
		trees:       texttrees.Wanted(r),
		afterRaw:    core.Deref(query.After),
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := make([]myThreadV2, len(page.Rows))
	for index, row := range page.Rows {
		items[index] = myThreadV2{MyReplyRow: row, Labels: []string{}}
		if row.Issue != nil {
			items[index].Labels = labelfold.Carried(page.labels, row.Issue.Key)
		}
	}
	answer := myThreadsV2{LogPage: core.LogPage[myThreadV2]{Items: items, Limit: query.Limit, Offset: query.Offset}, AsOf: page.AsOf}
	if query.State != myRepliesStateDismissed {
		answer.Total = &page.Total
	}
	routing.WriteJSON(w, http.StatusOK, answer)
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
