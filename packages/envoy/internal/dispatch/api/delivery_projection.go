package api

import (
	"context"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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

func (s *server) projectDeliveryFreshness(ctx context.Context, views ...*delivery.DeliveryFreshnessView) error {
	every, err := s.socketSeesEveryProject(ctx)
	if err == nil && !every {
		hideDeliveryFreshness(views...)
	}
	return err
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
	if err := s.projectDeliveryFreshness(ctx, &answer.Freshness, &answer.Measures.Freshness); err != nil {
		return deliveryTimelineWithMeasures{}, err
	}
	if !viewerHidesRows(ctx) {
		return answer, nil
	}
	var texts []*string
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
	for i := range answer.SessionGroups {
		texts = append(texts, &answer.SessionGroups[i].Name)
	}
	answer.SessionTitles = maps.Clone(answer.SessionTitles)
	titles := make(map[string]*string, len(answer.SessionTitles))
	for key, title := range answer.SessionTitles {
		value := new(title)
		titles[key] = value
		texts = append(texts, value)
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

func (s *server) projectDeliveryMeasures(ctx context.Context, answer deliveryMeasuresResponse) (deliveryMeasuresResponse, error) {
	if err := s.projectDeliveryFreshness(ctx, &answer.Freshness); err != nil {
		return deliveryMeasuresResponse{}, err
	}
	return answer, nil
}

func (s *server) projectDeliveryPipeline(ctx context.Context, answer deliveryPipelineResponse) (deliveryPipelineResponse, error) {
	if err := s.projectDeliveryFreshness(ctx, &answer.Freshness); err != nil {
		return deliveryPipelineResponse{}, err
	}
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
	if err := s.projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return deliveryPipelineResponse{}, err
	}
	return answer, nil
}
