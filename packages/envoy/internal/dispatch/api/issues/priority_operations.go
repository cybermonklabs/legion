package issues

import (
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
	}
}

type priorityHandlers struct{ server func() *core.Server }

func (h priorityHandlers) list(ctx context.Context, in *routing.In[priorities.PrioritiesQuery, struct{}]) (*resource.Answer[priorities.PrioritiesV2], error) {
	s, query := &Server{Server: h.server()}, in.Query()
	projects := make([]string, 0, len(query.Project))
	for _, project := range query.Project {
		if named := strings.TrimSpace(project); named != "" {
			projects = append(projects, named)
		}
	}
	withIssues := slices.Contains(query.Include, "fault_issues")
	summary := query.Limit == 0 && !withIssues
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
		Page:                core.NewPage[displaymodel.PriorityRow](nil, live, query.PageQuery),
		WorkUnderNoPriority: priorities.WorkUnderNoPriorityV2{Count: body.WorkUnderNoPriority.Count},
		PriorityWorkParked:  priorities.PriorityWorkParkedV2{Count: body.PriorityWorkParked.Count},
		Empty:               body.Empty,
	}
	if query.Limit > 0 {
		answer.Page = core.PageOf(body.Priorities, query.PageQuery)
		s.readPriorityTrees(ctx, wantsTrees(in), answer.Items)
		s.readPriorityReferences(ctx, wantsTrees(in), func() (model.Actor, error) {
			caller, _, err := in.Callers().Admitted()
			if err != nil {
				return model.Actor{}, err
			}
			return caller.(model.Actor), nil
		}, answer.Items)
	}
	if !summary {
		answer.WorkUnderNoPriority.ByProject = &body.WorkUnderNoPriority.ByProject
		answer.PriorityWorkParked.ByPriority = &body.PriorityWorkParked.ByPriority
	}
	if withIssues {
		answer.WorkUnderNoPriority.Issues = &body.WorkUnderNoPriority.Issues
		answer.PriorityWorkParked.Issues = &body.PriorityWorkParked.Issues
	}
	return &resource.Answer[priorities.PrioritiesV2]{Body: answer}, nil
}

func (h priorityHandlers) create(ctx context.Context, in *routing.In[struct{}, priorities.CreatePriorityInput]) (*resource.Answer[displaymodel.Priority], error) {
	s, input := &Server{Server: h.server()}, in.Body()
	actor, err := writerOf(in, input.Actor)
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
	return &resource.Answer[displaymodel.Priority]{Body: priorityAnswer(displaymodel.Priority{
		ID:          id,
		Title:       input.Title,
		Description: input.Description,
		Owner:       input.Owner,
		Rank:        order,
		State:       prioritystore.StateLive,
		MadeAt:      at,
		MadeBy:      actor,
	}, wantsTrees(in))}, nil
}

func (h priorityHandlers) change(ctx context.Context, in *routing.In[struct{}, priorities.PatchPriorityInput]) (*resource.Answer[displaymodel.Priority], error) {
	s, id, input := &Server{Server: h.server()}, in.Path("id"), in.Body()
	if err := s.priorityHeld(ctx, id); err != nil {
		return nil, err
	}
	actor, err := writerOf(in, input.Actor)
	if err != nil {
		return nil, err
	}
	priority, err := s.changePriority(ctx, actor, id, input, wantsTrees(in))
	if err != nil {
		return nil, err
	}
	return &resource.Answer[displaymodel.Priority]{Body: priority}, nil
}

func (h priorityHandlers) delete(ctx context.Context, in *routing.In[struct{}, resource.ActorInput]) (*struct{}, error) {
	s, id := &Server{Server: h.server()}, in.Path("id")
	if err := s.priorityHeld(ctx, id); err != nil {
		return nil, err
	}
	actor, err := writerOf(in, in.Body().Actor)
	if err != nil {
		return nil, err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := prioritystore.SetState(ctx, tx, id, prioritystore.StateGone, actor, s.Clock().Now().UTC()); err != nil {
		return nil, priorityWriteRefusal(id, err)
	}
	event, err := s.AppendEvent(ctx, tx, priorityEvent(actor, id, model.PriorityDeleted))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.Publish(ctx, event)
	return nil, nil
}

func (s *Server) priorityHeld(ctx context.Context, id string) error {
	_, held, err := prioritystore.Read(ctx, s.Deps.Store.Pool, id)
	if err == nil && !held {
		err = apicode.Refuse(apicode.PriorityNotFound, "no priority of the id %q", id)
	}
	return err
}

func writerOf[Q, B any](in *routing.In[Q, B], supplied *model.Actor) (model.Actor, error) {
	actor, err := in.Callers().From(supplied)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

func wantsTrees[Q, B any](in *routing.In[Q, B]) bool { return in.Header(texttrees.Header) == "1" }
