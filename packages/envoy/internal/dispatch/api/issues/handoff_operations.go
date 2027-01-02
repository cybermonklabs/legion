package issues

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/handoffs"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// HandoffOperations binds the operations of the handoffs to handlers that run on the server that server
// answers.
func HandoffOperations(server func() *core.Server) []routing.Binding {
	handle := handoffHandlers{server}
	return []routing.Binding{
		routing.Bind(handoffs.List, handle.list, routing.Hooks{}),
		routing.Bind(handoffs.Record, handle.record, routing.Hooks{}),
	}
}

type handoffHandlers struct{ server func() *core.Server }

func (h handoffHandlers) list(ctx context.Context, in *handoffs.ListInput) (*handoffs.ListOutput, error) {
	s := &Server{Server: h.server()}
	if err := s.issueHeld(ctx, in.Issue); err != nil {
		return nil, err
	}
	kept, page, err := handoffsAsked(in)
	if err != nil {
		return nil, err
	}
	var list handoffs.HandoffList
	if list.Items, list.Total, err = s.readHandoffs(ctx, kept); err != nil {
		return nil, core.IssueNotFoundOf(err, in.Issue)
	}
	list.Items, list.Next = keyset.Cut(page.Page, list.Items, func(handoff handoffs.HandoffV2) keyset.Place {
		return keyset.Place{keyset.IntegerValue(handoff.CreatedAt.UnixMicro()), keyset.UUIDValue(uuid.MustParse(handoff.ID))}
	})
	if kept.Body {
		if err := boundHandoffTexts(&list, kept.Asked, in.Trees == "1"); err != nil {
			return nil, err
		}
	}
	return &handoffs.ListOutput{Body: list}, nil
}

func (h handoffHandlers) record(ctx context.Context, in *handoffs.RecordInput) (*handoffs.RecordOutput, error) {
	s, issue, sent := &Server{Server: h.server()}, in.Owner().ID, in.Body
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	if err := HandoffPhaseRefusal(sent.Phase, apicode.InvalidInput); err != nil {
		return nil, err
	}
	writer, err := in.Callers().From(sent.Actor)
	if err != nil {
		return nil, err
	}
	actor := writer.(model.Actor)
	stepSession, err := HandoffStepSession(caller.(model.Actor), issue, actor, sent.StepSession, apicode.InvalidInput)
	if err != nil {
		return nil, err
	}
	text, err := HandoffBodyText(&sent.Body, apicode.InvalidInput)
	if err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	handoff, err := s.recordHandoff(ctx, issue, sent.Phase, text, actor, stepSession, request.DryRun)
	if err != nil {
		return nil, err
	}
	if request.DryRun {
		return &handoffs.RecordOutput{Status: http.StatusOK, Body: handoffs.TriedHandoff{IssueKey: handoff.IssueKey, Phase: handoff.Phase, Version: handoff.Version}}, nil
	}
	return &handoffs.RecordOutput{Status: http.StatusCreated, Body: handoff}, nil
}

func (s *Server) issueHeld(ctx context.Context, key string) error {
	held, err := core.IssueHeld(ctx, s.StoreOf(ctx).Pool, key)
	if err == nil && !held {
		err = core.IssueNotFoundOf(pgx.ErrNoRows, key)
	}
	return err
}

func handoffsAsked(in *handoffs.ListInput) (handoffSelection, resource.PlacePage, error) {
	kept, err := handoffsOf(in.Issue, in.Phase, apicode.InvalidInput)
	if err != nil {
		return kept, resource.PlacePage{}, err
	}
	kept.Body = slices.Contains(in.Include, "body")
	if in.IDs != nil {
		if kept.Asked, err = parseHandoffBodyIDs([]string{strings.Join(in.IDs, ",")}, apicode.InvalidInput, apicode.InvalidInput, apicode.CapExceeded); err != nil {
			return kept, resource.PlacePage{}, err
		}
		kept.and("id = any($%d::uuid[])", kept.Asked)
	}
	page, err := handoffs.Newest.Open(in.Page(), in.Include...)
	if err != nil {
		return kept, page, err
	}
	behind, place := page.Behind(len(kept.Args) + 1)
	kept.Behind, kept.Place, kept.Order, kept.Limit = " and "+behind, place, page.Order.Terms(), page.Fetch()
	return kept, page, nil
}

type handoffSelection struct {
	Issue  string
	Where  string
	Args   []any
	Behind string
	Place  []any
	Order  string
	Asked  []string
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

func (s *Server) readHandoffs(ctx context.Context, kept handoffSelection) ([]handoffs.HandoffV2, int, error) {
	var total int
	var listed []handoffs.HandoffV2
	columns := legionkit.HandoffColumns
	if kept.Body {
		columns += ", body"
	}
	err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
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
		listed, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (handoffs.HandoffV2, error) {
			if !kept.Body {
				summary, err := legionkit.ScanHandoff(row)
				return handoffs.HandoffV2{HandoffSummary: summary}, err
			}
			var body string
			summary, err := legionkit.ScanHandoff(row, &body)
			return handoffs.HandoffV2{HandoffSummary: summary, Body: &body}, err
		})
		if err != nil {
			return err
		}
		summaries := make([]*model.HandoffSummary, len(listed))
		for index := range listed {
			summaries[index] = &listed[index].HandoffSummary
		}
		return core.ProjectHandoffIdentities(ctx, tx, kept.Issue, summaries)
	})
	return listed, total, err
}

// boundHandoffTexts counts the texts of a page in the order that the caller asked for the handoffs, so the first one asked
// is whole, and in the order of the list where the caller named none.
func boundHandoffTexts(list *handoffs.HandoffList, asked []string, trees bool) error {
	ids, stored := make([]string, len(list.Items)), make(map[string]string, len(list.Items))
	for index, item := range list.Items {
		ids[index], stored[item.ID] = item.ID, *item.Body
	}
	if asked != nil {
		ids = slices.DeleteFunc(slices.Clone(asked), func(id string) bool {
			_, listed := stored[id]
			return !listed
		})
	}
	answered, err := answerHandoffBodies(ids, stored, trees)
	if err != nil {
		return err
	}
	bounded := make(map[string]handoffBody, len(answered.Bodies))
	for _, body := range answered.Bodies {
		bounded[body.ID] = body
	}
	for index := range list.Items {
		body := bounded[list.Items[index].ID]
		list.Items[index].Body, list.Items[index].FieldTrees = body.Body, body.FieldTrees
	}
	list.Left = answered.Left
	return nil
}
