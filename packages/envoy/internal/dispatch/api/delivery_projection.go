package api

import (
	"context"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const scopedDeliveryFreshnessError = "delivery reconcile failed"

func hideDeliveryFreshness(views ...*delivery.DeliveryFreshnessView) {
	for _, view := range views {
		view.LastEventAt = nil
		if view.LastError != nil {
			view.LastError = new(scopedDeliveryFreshnessError)
		}
	}
}

// projectDeliverySettings leaves the configured names as they were typed: the settings page saves the
// whole form that it read, so a name without its hidden key would replace the stored one.
func (s *server) projectDeliverySettings(ctx context.Context, settings delivery.DeliverySettings) (delivery.DeliverySettings, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return delivery.DeliverySettings{}, err
	}
	if access.SeesEveryRow(viewer) {
		return settings, nil
	}
	every, err := seesEveryProject(ctx, s.deps.Store.Pool, viewer)
	if err != nil {
		return delivery.DeliverySettings{}, err
	}
	if every {
		return settings, nil
	}
	freshness := delivery.DeliveryFreshnessView{LastEventAt: settings.LastEventAt, LastError: settings.LastError}
	hideDeliveryFreshness(&freshness)
	settings.LastEventAt, settings.LastError = freshness.LastEventAt, freshness.LastError
	texts := []*string{&settings.UpdatedBy.ID}
	for _, field := range []**string{&settings.UpdatedBy.Owner, &settings.UpdatedBy.Service, &settings.UpdatedBy.Project} {
		if *field != nil {
			*field = new(**field)
			texts = append(texts, *field)
		}
	}
	if settings.UpdatedBy.Origin != nil {
		settings.UpdatedBy.Origin = new(*settings.UpdatedBy.Origin)
		origin := settings.UpdatedBy.Origin
		texts = append(texts, &origin.Host, &origin.Machine, &origin.Cwd, &origin.Tmux, &origin.Pane, &origin.SessionTitle)
	}
	if settings.UpdatedBy.Act != nil {
		settings.UpdatedBy.Act = new(*settings.UpdatedBy.Act)
		act := settings.UpdatedBy.Act
		texts = append(texts, &act.Session, &act.TokenID, &act.TokenName, &act.Agent, &act.Run)
	}
	if err := s.projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return delivery.DeliverySettings{}, err
	}
	return settings, nil
}

func (s *server) projectDeliverySelection(ctx context.Context, pop deliveryPopulation) (deliveryPopulation, error) {
	if !viewerHidesRows(ctx) {
		return pop, nil
	}
	var texts []*string
	pop.prs = slices.Clone(pop.prs)
	for i := range pop.prs {
		pop.prs[i].Sessions = slices.Clone(pop.prs[i].Sessions)
		texts = append(texts, &pop.prs[i].Title)
	}
	pop.waiting = slices.Clone(pop.waiting)
	for i := range pop.waiting {
		pop.waiting[i].Sessions = slices.Clone(pop.waiting[i].Sessions)
		texts = append(texts, &pop.waiting[i].Title)
	}
	pop.groups = slices.Clone(pop.groups)
	for i := range pop.groups {
		pop.groups[i].Sessions = slices.Clone(pop.groups[i].Sessions)
		texts = append(texts, &pop.groups[i].Name)
	}
	pop.titles = maps.Clone(pop.titles)
	titles := make(map[string]*string, len(pop.titles))
	for key, title := range pop.titles {
		value := new(title)
		titles[key] = value
		texts = append(texts, value)
	}
	pop.issues = maps.Clone(pop.issues)
	issues := make(map[string]*deliveryIssue, len(pop.issues))
	var from issueKeyProjection
	for key, issue := range pop.issues {
		value := new(issue)
		value.components = slices.Clone(value.components)
		issues[key] = value
		from.fields = append(from.fields, &value.priorityFrom)
	}
	if err := s.projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return deliveryPopulation{}, err
	}
	if err := from.apply(ctx, s.deps.Store.Pool, false); err != nil {
		return deliveryPopulation{}, err
	}
	for key, title := range titles {
		pop.titles[key] = *title
	}
	for key, issue := range issues {
		pop.issues[key] = *issue
	}
	return pop, nil
}

func (s *server) projectDeliveryTimeline(ctx context.Context, answer deliveryTimelineWithMeasures) (deliveryTimelineWithMeasures, error) {
	if !viewerHidesRows(ctx) {
		return answer, nil
	}
	texts := deliveryMeasuresText(&answer.Measures)
	answer.PRs = slices.Clone(answer.PRs)
	var from issueKeyProjection
	for i := range answer.PRs {
		texts = append(texts, &answer.PRs[i].Title)
		from.fields = append(from.fields, &answer.PRs[i].PriorityFrom)
	}
	answer.Runs = slices.Clone(answer.Runs)
	for i := range answer.Runs {
		run := &answer.Runs[i]
		run.FailedJobs = slices.Clone(run.FailedJobs)
		for j := range run.FailedJobs {
			texts = append(texts, &run.FailedJobs[j].Name)
		}
		if run.RootFailingJob != nil {
			run.RootFailingJob = new(*run.RootFailingJob)
			texts = append(texts, &run.RootFailingJob.Name)
		}
		run.PRs = slices.Clone(run.PRs)
		for j := range run.PRs {
			texts = append(texts, &run.PRs[j].Title)
		}
	}
	answer.SessionGroups = slices.Clone(answer.SessionGroups)
	var by []model.Actor
	for i := range answer.SessionGroups {
		texts = append(texts, &answer.SessionGroups[i].Name)
		by = append(by, answer.SessionGroups[i].CreatedBy, answer.SessionGroups[i].UpdatedBy)
	}
	hides, err := hiddenActorsOf(ctx, s.deps.Store.Pool, by...)
	if err != nil {
		return deliveryTimelineWithMeasures{}, err
	}
	for i := range answer.SessionGroups {
		for _, actor := range [...]*model.Actor{&answer.SessionGroups[i].CreatedBy, &answer.SessionGroups[i].UpdatedBy} {
			if hides(*actor) {
				*actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
			}
		}
	}
	answer.SessionTitles = maps.Clone(answer.SessionTitles)
	titles := make(map[string]*string, len(answer.SessionTitles))
	for key, title := range answer.SessionTitles {
		value := new(title)
		titles[key] = value
		texts = append(texts, value)
	}
	if answer.Freshness.LastError != nil {
		answer.Freshness.LastError = new(*answer.Freshness.LastError)
		texts = append(texts, answer.Freshness.LastError)
	}
	if err := s.projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return deliveryTimelineWithMeasures{}, err
	}
	if err := from.apply(ctx, s.deps.Store.Pool, false); err != nil {
		return deliveryTimelineWithMeasures{}, err
	}
	for key, title := range titles {
		answer.SessionTitles[key] = *title
	}
	return answer, nil
}

func deliveryMeasuresText(answer *deliveryMeasuresResponse) []*string {
	if answer.Freshness.LastError == nil {
		return nil
	}
	answer.Freshness.LastError = new(*answer.Freshness.LastError)
	return []*string{answer.Freshness.LastError}
}

func (s *server) projectDeliveryMeasures(ctx context.Context, answer deliveryMeasuresResponse) (deliveryMeasuresResponse, error) {
	if !viewerHidesRows(ctx) {
		return answer, nil
	}
	if err := s.projectRelationshipText(ctx, s.deps.Store.Pool, deliveryMeasuresText(&answer)...); err != nil {
		return deliveryMeasuresResponse{}, err
	}
	return answer, nil
}

func (s *server) projectDeliveryPipeline(ctx context.Context, answer deliveryPipelineResponse) (deliveryPipelineResponse, error) {
	if !viewerHidesRows(ctx) {
		return answer, nil
	}
	texts := []*string{&answer.ProductionApply.Job}
	if answer.StagingE2E != nil {
		answer.StagingE2E = new(*answer.StagingE2E)
		texts = append(texts, &answer.StagingE2E.Job)
	}
	if answer.StagingApply != nil {
		answer.StagingApply = new(*answer.StagingApply)
		texts = append(texts, &answer.StagingApply.Job)
	}
	answer.PRChecks.SlowestJobs = slices.Clone(answer.PRChecks.SlowestJobs)
	for i := range answer.PRChecks.SlowestJobs {
		texts = append(texts, &answer.PRChecks.SlowestJobs[i].Name)
	}
	answer.PRChecks.FailingJobs = slices.Clone(answer.PRChecks.FailingJobs)
	for i := range answer.PRChecks.FailingJobs {
		texts = append(texts, &answer.PRChecks.FailingJobs[i].Name)
	}
	if answer.Freshness.LastError != nil {
		answer.Freshness.LastError = new(*answer.Freshness.LastError)
		texts = append(texts, answer.Freshness.LastError)
	}
	if err := s.projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return deliveryPipelineResponse{}, err
	}
	return answer, nil
}
