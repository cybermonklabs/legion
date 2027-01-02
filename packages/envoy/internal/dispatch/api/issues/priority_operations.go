package issues

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// PriorityOperations binds the operations of the priorities to handlers that run on the server that
// server answers.
func PriorityOperations(server func() *core.Server) []routing.Binding {
	handle := priorityHandlers{server}
	return []routing.Binding{
		routing.Bind(priorities.List, handle.list, routing.Hooks{}),
		routing.Bind(priorities.Create, handle.create, routing.Hooks{}),
		routing.Bind(priorities.Change, handle.change, routing.Hooks{}),
		routing.Bind(priorities.Delete, handle.delete, routing.Hooks{}),
		routing.Bind(priorities.ListActs, handle.listActs, routing.Hooks{}),
	}
}

type priorityHandlers struct{ server func() *core.Server }

func (h priorityHandlers) list(ctx context.Context, in *priorities.ListInput) (*priorities.ListAnswer, error) {
	s := &Server{Server: h.server()}
	projects := make([]string, 0, len(in.Project))
	for _, project := range in.Project {
		if named := strings.TrimSpace(project); named != "" {
			projects = append(projects, named)
		}
	}
	withIssues := slices.Contains(in.Include, "fault_issues")
	summary := in.Limit == 0 && !withIssues
	accesslog.NotePrioritiesForm(ctx, accesslog.PrioritiesV2, accesslog.PrioritiesForm(summary))
	request, _ := routing.RequestOf(ctx)
	if !summary {
		httpanswer.DeclareReadBound(request.Writer(), priorityReadBound)
	}
	body, live, err := s.ReadPriorities(ctx, request.Writer(), projects, summary)
	if err != nil {
		return nil, err
	}
	answer := priorities.PrioritiesV2{
		Page:                core.NewPage[displaymodel.PriorityRow](nil, live, in.Query()),
		WorkUnderNoPriority: priorities.WorkUnderNoPriorityV2{Count: body.WorkUnderNoPriority.Count},
		PriorityWorkParked:  priorities.PriorityWorkParkedV2{Count: body.PriorityWorkParked.Count},
		Empty:               body.Empty,
	}
	if in.Limit > 0 {
		answer.Page = core.PageOf(body.Priorities, in.Query())
		s.readPriorityTrees(ctx, wantsTrees(ctx), answer.Items)
		s.readPriorityReferences(ctx, wantsTrees(ctx), answer.Items)
	}
	if !summary {
		answer.WorkUnderNoPriority.ByProject = &body.WorkUnderNoPriority.ByProject
		answer.PriorityWorkParked.ByPriority = &body.PriorityWorkParked.ByPriority
	}
	if withIssues {
		answer.WorkUnderNoPriority.Issues = &body.WorkUnderNoPriority.Issues
		answer.PriorityWorkParked.Issues = &body.PriorityWorkParked.Issues
	}
	return &priorities.ListAnswer{Body: answer}, nil
}

func (h priorityHandlers) create(ctx context.Context, in *priorities.CreateInput) (*priorities.Answer, error) {
	s, input := &Server{Server: h.server()}, in.Body
	actor, err := writerOf(in.Callers(), input.Actor)
	if err != nil {
		return nil, err
	}
	input.Description = pmdoc.LineFeeds(input.Description)
	input.Title = strings.TrimSpace(pmdoc.LineFeeds(input.Title))
	if input.Title == "" {
		return nil, apicode.Refuse(apicode.PriorityInput, "title is required")
	}
	if err := refusePriorityTitle(input.Title); err != nil {
		return nil, err
	}
	input.Owner = strings.TrimSpace(pmdoc.LineFeeds(input.Owner))
	id := strings.TrimSpace(input.ID)
	if id == "" {
		id = priorityIDFromTitle(input.Title)
	} else if refusal := priorityIDRefusal(id); refusal != "" {
		return nil, apicode.Refuse(apicode.PriorityInput, "%s", refusal)
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	order, err := prioritystore.RankAt(ctx, tx, id, "", "")
	if err != nil {
		return nil, err
	}
	at := s.Clock().Now().UTC()
	values := prioritystore.Attributes{Title: input.Title, Description: input.Description, Owner: input.Owner, Rank: order}
	switch err := prioritystore.Create(ctx, tx, id, values, actor, at); {
	case errors.Is(err, prioritystore.ErrPriorityExists):
		return nil, apicode.Refuse(apicode.PriorityExists, "a priority with the id %q is already written", id)
	case err != nil:
		return nil, err
	}
	event, err := s.AppendEvent(ctx, tx, priorityEvent(actor, id, model.PriorityCreated))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.Publish(ctx, event)
	graphkit.Of(s.Server).StoreDisplayTrees(ctx, id, input.Description)
	return &priorities.Answer{Body: priorityAnswer(displaymodel.Priority{
		ID:          id,
		Title:       input.Title,
		Description: input.Description,
		Owner:       input.Owner,
		Rank:        order,
		State:       prioritystore.StateLive,
		MadeAt:      at,
		MadeBy:      actor,
	}, wantsTrees(ctx))}, nil
}

func (h priorityHandlers) change(ctx context.Context, in *priorities.ChangeInput) (*priorities.Answer, error) {
	s := &Server{Server: h.server()}
	if err := s.priorityHeld(ctx, in.ID); err != nil {
		return nil, err
	}
	actor, err := writerOf(in.Callers(), in.Body.Actor)
	if err != nil {
		return nil, err
	}
	priority, err := s.changePriority(ctx, actor, in.ID, in.Body, wantsTrees(ctx))
	if err != nil {
		return nil, err
	}
	return &priorities.Answer{Body: priority}, nil
}

func (h priorityHandlers) delete(ctx context.Context, in *priorities.DeleteInput) (*struct{}, error) {
	s := &Server{Server: h.server()}
	if err := s.priorityHeld(ctx, in.ID); err != nil {
		return nil, err
	}
	actor, err := writerOf(in.Callers(), cmp.Or(in.Body, &resource.ActorInput{}).Actor)
	if err != nil {
		return nil, err
	}
	tx, err := s.beginPriorityWrite(ctx, in.ID, false)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := prioritystore.SetState(ctx, tx, in.ID, prioritystore.StateGone, actor, s.Clock().Now().UTC()); err != nil {
		return nil, priorityWriteRefusal(in.ID, err)
	}
	event, err := s.AppendEvent(ctx, tx, priorityEvent(actor, in.ID, model.PriorityDeleted))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.Publish(ctx, event)
	return nil, nil
}

func (h priorityHandlers) listActs(ctx context.Context, in *priorities.ListActsInput) (*priorities.ListActsAnswer, error) {
	s := &Server{Server: h.server()}
	if err := s.priorityHeld(ctx, in.ID); err != nil {
		return nil, err
	}
	acts, err := priorityActsOf(ctx, s.Deps.Store.Pool, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Sort == "at" {
		slices.Reverse(acts)
	}
	page := core.PageOf(acts, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})
	reader := s.ReadDisplayTrees(ctx, wantsTrees(ctx))
	shapePriorityActs(reader, page.Items)
	reader.Resolve()
	return &priorities.ListActsAnswer{Body: page}, nil
}

func (s *Server) priorityHeld(ctx context.Context, id string) error {
	_, held, err := prioritystore.Read(ctx, s.StoreOf(ctx).Pool, id)
	if err == nil && !held {
		err = apicode.Refuse(apicode.PriorityNotFound, "no priority of the id %q", id)
	}
	return err
}

func writerOf(callers routing.Callers, supplied *model.Actor) (model.Actor, error) {
	actor, err := callers.From(supplied)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

func wantsTrees(ctx context.Context) bool {
	request, _ := routing.RequestOf(ctx)
	return texttrees.WantedBy(request.Headers)
}
