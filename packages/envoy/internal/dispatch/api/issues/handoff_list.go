package issues

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var handoffListBounds = core.ListBoundsForAPI{Default: core.DefaultListLimit, Max: core.MaxListLimit, Counts: true}

type issueHandoffListQuery struct {
	Phase   string         `query:"phase"`
	IDs     string         `query:"ids"`
	Include []string       `query:"include,comma" enum:"body" renders:"body"`
	Sort    core.QuerySort `query:"sort" enum:"created_at,version" default:"-created_at"`
	Limit   int            `query:"limit"`
}

type handoffListQuery struct {
	Issue                 string `query:"issue"`
	issueHandoffListQuery `dispatch:"private"`
}

type handoffList struct {
	Items []handoffV2 `json:"items"`
	Total int         `json:"total"`
	Left  []string    `json:"left,omitempty"`
}

// handoffSelection is what one read of handoffs keeps, and in which order. Where is a condition
// over the columns of handoffs, with Args as its parameters.
type handoffSelection struct {
	Where string
	Args  []any
	Order string
	Limit int
	Body  bool
}

func handoffListOrderByID(sort core.QuerySort) string {
	direction := ""
	if sort.Descending {
		direction = " desc"
	}
	if sort.Field == "version" {
		return "version" + direction + ", created_at" + direction + ", id" + direction
	}
	return "created_at" + direction + ", id" + direction
}

func (s *Server) listHandoffsOfIssue(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	kept, err := handoffsAsked(r, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var list handoffList
	err = legionkit.Of(s.Server).InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		if list, err = readHandoffList(ctx, tx, kept); err != nil {
			return err
		}
		rows := make([]*model.HandoffSummary, len(list.Items))
		for index := range list.Items {
			rows[index] = &list.Items[index].HandoffSummary
		}
		return core.ProjectHandoffIdentities(ctx, tx, key, rows)
	})
	if err == nil && kept.Body {
		err = list.boundBodies(texttrees.Wanted(r))
	}
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	core.WriteJSON(w, http.StatusOK, list)
}

func handoffsAsked(r *http.Request, key string) (handoffSelection, error) {
	query := core.V2Query[issueHandoffListQuery](r)
	kept := handoffSelection{
		Where: "issue_key = $1", Args: []any{key}, Order: handoffListOrderByID(query.Sort), Limit: query.Limit,
		Body: slices.Contains(query.Include, "body"),
	}
	if query.Phase != "" {
		if err := HandoffPhaseRefusal(query.Phase); err != nil {
			return kept, err
		}
		kept.and("phase = $%d", query.Phase)
	}
	if asked := r.URL.Query()["ids"]; len(asked) > 0 {
		ids, err := parseHandoffBodyIDs(asked)
		if err != nil {
			return kept, err
		}
		kept.and("id = any($%d::uuid[])", ids)
	}
	return kept, nil
}

func (kept *handoffSelection) and(condition string, value any) {
	kept.Args = append(kept.Args, value)
	kept.Where += " and " + fmt.Sprintf(condition, len(kept.Args))
}

func readHandoffList(ctx context.Context, tx pgx.Tx, kept handoffSelection) (handoffList, error) {
	list := handoffList{Items: []handoffV2{}}
	if err := tx.QueryRow(ctx, `select count(*) from handoffs where `+kept.Where, kept.Args...).Scan(&list.Total); err != nil {
		return list, fmt.Errorf("count the handoffs: %w", err)
	}
	if kept.Limit == 0 {
		return list, nil
	}
	columns := legionkit.HandoffColumns
	if kept.Body {
		columns += ", body"
	}
	rows, err := tx.Query(ctx, `select `+columns+` from handoffs where `+kept.Where+` order by `+kept.Order+
		fmt.Sprintf(` limit $%d`, len(kept.Args)+1), append(slices.Clone(kept.Args), kept.Limit)...)
	if err != nil {
		return list, err
	}
	list.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (handoffV2, error) {
		if !kept.Body {
			summary, err := legionkit.ScanHandoff(row)
			return handoffV2{HandoffSummary: summary}, err
		}
		var body string
		summary, err := legionkit.ScanHandoff(row, &body)
		return handoffV2{HandoffSummary: summary, Body: &body}, err
	})
	return list, err
}

// boundBodies leaves out the texts that an answer of bodies would leave out too, and names them.
func (list *handoffList) boundBodies(trees bool) error {
	ids, stored := make([]string, len(list.Items)), make(map[string]string, len(list.Items))
	for index, item := range list.Items {
		ids[index], stored[item.ID] = item.ID, *item.Body
	}
	answered, err := answerHandoffBodies(ids, stored, trees)
	if err != nil {
		return err
	}
	for index := range list.Items {
		list.Items[index].Body = nil
		if index < len(answered.Bodies) {
			list.Items[index].Body, list.Items[index].FieldTrees = answered.Bodies[index].Body, answered.Bodies[index].FieldTrees
		}
	}
	list.Left = answered.Left
	return nil
}
