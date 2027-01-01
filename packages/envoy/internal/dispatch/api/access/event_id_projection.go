package access

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type eventIDRead struct {
	ID      int64  `json:"id"`
	Type    string `json:"type"`
	Kind    string `json:"kind,omitempty" enum:"approval,question"`
	Project string `json:"project,omitempty"`
}

// EventRecordProjectSQL names the event's project, including when its owner supplies the key.
const EventRecordProjectSQL = `coalesce(e.project_key, i.project_key, ar.project_key)`

// EventRecordFromSQL joins each event to its issue and document.
const EventRecordFromSQL = `
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
`

var askStateEventList = "('" + strings.Join(asof.AskStateTypes(), "', '") + "')"

const eventVisibilityArgument = `(select arg from record_visibility)`

var eventOwnerVisible = access.OwnedRowClause(EventRecordProjectSQL, "ar.session_id", eventVisibilityArgument)

var eventIDsStatement = `
	select e.id, e.type,
	       case when e.type in ` + askStateEventList + ` and e.payload->>'kind' in ('approval', 'question')
	            then e.payload->>'kind' else '' end,
	       case when e.type in ` + askStateEventList + ` and e.payload->>'kind' in ('approval', 'question')
	            then coalesce(` + EventRecordProjectSQL + `, '') else '' end
	` + EventRecordFromSQL + `
	where e.id > $1 and e.id <= $2`

func (s *Server) readEventIDs(ctx context.Context, who model.Actor, after, through int64, limit int) ([]eventIDRead, error) {
	prefix, visible, args, err := eventLogRecordVisibility(ctx, who, []any{after, through, limit})
	if err != nil {
		return nil, err
	}
	statement := prefix + eventIDsStatement + visible
	if prefix != core.NoRecordVisibility {
		statement += ` and ((` + EventRecordProjectSQL + ` is null and ar.session_id is null) or ` + eventOwnerVisible + `)`
	}
	if cut, atCut := asof.CutFrom(ctx); atCut {
		args = append(args, cut.Time())
		statement += ` and e.created_at <= $` + strconv.Itoa(len(args))
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, statement+` order by e.id limit $3`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (eventIDRead, error) {
		var event eventIDRead
		err := row.Scan(&event.ID, &event.Type, &event.Kind, &event.Project)
		return event, err
	})
}

// AskProjectScope names the project and text filters of an ask read.
type AskProjectScope struct {
	Project               []string `query:"project"`
	ExcludeProject        []string `query:"exclude_project"`
	ExcludeQuestionPrefix string   `query:"exclude_question_prefix"`
}

// AskProjectKeys returns the nonblank project values from an ask read.
func AskProjectKeys(values []string) []string {
	keys := make([]string, 0, len(values))
	for _, value := range values {
		if key := strings.TrimSpace(value); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// AskFilterKind maps the query's kind to the stored ask kind.
func AskFilterKind(kind string) (string, error) {
	switch kind {
	case "", "approval":
		return kind, nil
	case "ask":
		return "question", nil
	default:
		return "", core.Errorf(apicode.InvalidQuery, "kind must be approval or ask")
	}
}
