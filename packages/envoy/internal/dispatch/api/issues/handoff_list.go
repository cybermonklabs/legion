package issues

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var handoffListBounds = core.ListBoundsForAPI{Default: core.DefaultListLimit, Max: core.MaxListLimit, Counts: true}

var (
	handoffCreated    = keyset.Column{SQL: "created_at", Type: keyset.Time}
	handoffID         = keyset.Column{SQL: "id", Type: keyset.UUID}
	handoffsByVersion = keyset.Order{Name: "version", Fixed: true, Columns: []keyset.Column{
		{SQL: "version", Type: keyset.Integer}, handoffCreated, handoffID,
	}}
	handoffOrders = []keyset.Order{
		{Name: "created_at", Fixed: true, Columns: []keyset.Column{handoffCreated, handoffID}}, handoffsByVersion,
	}
)

type issueHandoffListQuery struct {
	routing.ListQuery `dispatch:"private"`
	Phase             string         `query:"phase"`
	IDs               *string        `query:"ids"`
	Include           []string       `query:"include,comma" enum:"body" renders:"body"`
	Sort              core.QuerySort `query:"sort" enum:"created_at,version" default:"-created_at"`
}

type handoffListQuery struct {
	Issue                 string `query:"issue" required:"true"`
	issueHandoffListQuery `dispatch:"private"`
}

type handoffList struct {
	Items []handoffV2 `json:"items"`
	Total int         `json:"total"`
	Next  *string     `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page and with limit=0."`
	Left  []string    `json:"left,omitempty"`
}

type handoffSelection struct {
	Issue  string
	Where  string
	Args   []any
	Behind string
	Place  []any
	Order  string
	Limit  int
	Offset int
	Body   bool
}

func handoffsOf(issue, phase string, invalid apicode.Code) (handoffSelection, error) {
	kept := handoffSelection{Issue: issue, Where: "issue_key = $1", Args: []any{issue}}
	if phase == "" {
		return kept, nil
	}
	kept.and("phase = $%d", phase)
	return kept, HandoffPhaseRefusal(phase, invalid)
}

func (kept *handoffSelection) and(condition string, value any) {
	kept.Args = append(kept.Args, value)
	kept.Where += " and " + fmt.Sprintf(condition, len(kept.Args))
}

func (kept *handoffSelection) page(page *keyset.Page, order keyset.Order) {
	kept.Order, kept.Limit = order.Terms(), page.Fetch()
	if page.After != nil {
		kept.Behind, kept.Place = " and "+order.After(len(kept.Args)+1), order.Arguments(page.After)
	}
}

func handoffPlace(order keyset.Order) func(handoffV2) keyset.Place {
	return func(handoff handoffV2) keyset.Place {
		place := keyset.Place{keyset.IntegerValue(handoff.CreatedAt.UnixMicro()), keyset.UUIDValue(uuid.MustParse(handoff.ID))}
		if order.Name == handoffsByVersion.Name {
			return slices.Insert(place, 0, keyset.IntegerValue(int64(handoff.Version)))
		}
		return place
	}
}

func (s *Server) listHandoffsOfIssue(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	query := core.V2Query[issueHandoffListQuery](r)
	kept, err := handoffsAsked(key, query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page := core.V2Page(r)
	order, _ := routing.OrderNamed(handoffOrders, query.Sort)
	kept.page(page, order)
	var list handoffList
	list.Items, list.Total, err = s.readHandoffs(r.Context(), kept)
	list.Items, list.Next = keyset.Cut(*page, list.Items, handoffPlace(order))
	if err == nil && kept.Body {
		err = list.boundBodies(texttrees.Wanted(r))
	}
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	core.WriteJSON(w, http.StatusOK, list)
}

func handoffsAsked(issue string, query issueHandoffListQuery) (handoffSelection, error) {
	kept, err := handoffsOf(issue, query.Phase, apicode.InvalidInput)
	if err != nil {
		return kept, err
	}
	kept.Body = slices.Contains(query.Include, "body")
	if query.IDs != nil {
		ids, err := parseHandoffBodyIDs([]string{*query.IDs}, apicode.InvalidInput, apicode.InvalidInput, apicode.CapExceeded)
		if err != nil {
			return kept, err
		}
		kept.and("id = any($%d::uuid[])", ids)
	}
	return kept, nil
}

func (s *Server) readHandoffs(ctx context.Context, kept handoffSelection) ([]handoffV2, int, error) {
	var total int
	var handoffs []handoffV2
	columns := legionkit.HandoffColumns
	if kept.Body {
		columns += ", body"
	}
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select count(*) from handoffs where `+kept.Where, kept.Args...).Scan(&total); err != nil {
			return fmt.Errorf("count the issue's handoffs: %w", err)
		}
		rows, err := tx.Query(ctx, `select `+columns+` from handoffs where `+kept.Where+kept.Behind+` order by `+kept.Order+
			fmt.Sprintf(` limit $%d offset $%d`, len(kept.Args)+len(kept.Place)+1, len(kept.Args)+len(kept.Place)+2),
			slices.Concat(kept.Args, kept.Place, []any{kept.Limit, kept.Offset})...)
		if err != nil {
			return err
		}
		handoffs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (handoffV2, error) {
			if !kept.Body {
				summary, err := legionkit.ScanHandoff(row)
				return handoffV2{HandoffSummary: summary}, err
			}
			var body string
			summary, err := legionkit.ScanHandoff(row, &body)
			return handoffV2{HandoffSummary: summary, Body: &body}, err
		})
		if err != nil {
			return err
		}
		summaries := make([]*model.HandoffSummary, len(handoffs))
		for index := range handoffs {
			summaries[index] = &handoffs[index].HandoffSummary
		}
		return core.ProjectHandoffIdentities(ctx, tx, kept.Issue, summaries)
	})
	return handoffs, total, err
}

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
