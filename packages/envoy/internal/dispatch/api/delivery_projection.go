package api

import (
	"context"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func (s *server) projectDeliverySettings(ctx context.Context, settings delivery.DeliverySettings) (delivery.DeliverySettings, error) {
	if !viewerHidesRows(ctx) {
		return settings, nil
	}
	texts := []*string{
		&settings.DeployRepo, &settings.DeployWorkflowPath, &settings.PRChecksWorkflowPath,
		&settings.UpdatedBy.ID,
	}
	for _, list := range []*[]string{&settings.ProductionJobNames, &settings.PopulationAuthors, &settings.ExcludedRepos} {
		*list = slices.Clone(*list)
		for i := range *list {
			texts = append(texts, &(*list)[i])
		}
	}
	for _, field := range []**string{
		&settings.ProductionApplyStepName, &settings.StagingE2EJobName,
		&settings.StagingApplyJobName, &settings.PRChecksRollupJobName, &settings.LastError,
		&settings.UpdatedBy.Owner, &settings.UpdatedBy.Service, &settings.UpdatedBy.Project,
	} {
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
	if err := projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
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
	for key, issue := range pop.issues {
		value := new(issue)
		value.components = slices.Clone(value.components)
		if value.priorityFrom != nil {
			value.priorityFrom = new(*value.priorityFrom)
		}
		issues[key] = value
		texts = append(texts, &value.title, value.priorityFrom)
	}
	if err := projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return deliveryPopulation{}, err
	}
	for key, title := range titles {
		pop.titles[key] = *title
	}
	for key, issue := range issues {
		if issue.priorityFrom != nil && *issue.priorityFrom == "" {
			issue.priorityFrom = nil
		}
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
	for i := range answer.PRs {
		pr := &answer.PRs[i]
		texts = append(texts, &pr.Title)
		if pr.IssueTitle != nil {
			pr.IssueTitle = new(*pr.IssueTitle)
			texts = append(texts, pr.IssueTitle)
		}
		if pr.PriorityFrom != nil {
			pr.PriorityFrom = new(*pr.PriorityFrom)
			texts = append(texts, pr.PriorityFrom)
		}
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
	type titleField struct {
		values map[string]string
		key    string
		text   *string
	}
	titleFields := make([]titleField, 0, len(answer.IssueTitles)+len(answer.SessionTitles))
	answer.IssueTitles = maps.Clone(answer.IssueTitles)
	answer.SessionTitles = maps.Clone(answer.SessionTitles)
	for _, titles := range []map[string]string{answer.IssueTitles, answer.SessionTitles} {
		for key, title := range titles {
			value := new(title)
			titleFields = append(titleFields, titleField{titles, key, value})
			texts = append(texts, value)
		}
	}
	if answer.Freshness.LastError != nil {
		answer.Freshness.LastError = new(*answer.Freshness.LastError)
		texts = append(texts, answer.Freshness.LastError)
	}
	if err := projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return deliveryTimelineWithMeasures{}, err
	}
	for i := range answer.PRs {
		if from := answer.PRs[i].PriorityFrom; from != nil && *from == "" {
			answer.PRs[i].PriorityFrom = nil
		}
	}
	for _, field := range titleFields {
		field.values[field.key] = *field.text
	}
	return answer, nil
}

func deliveryMeasuresText(answer *deliveryMeasuresResponse) []*string {
	var texts []*string
	answer.UnownedP0 = slices.Clone(answer.UnownedP0)
	for i := range answer.UnownedP0 {
		texts = append(texts, &answer.UnownedP0[i].Title)
	}
	if answer.Freshness.LastError != nil {
		answer.Freshness.LastError = new(*answer.Freshness.LastError)
		texts = append(texts, answer.Freshness.LastError)
	}
	return texts
}

func (s *server) projectDeliveryMeasures(ctx context.Context, answer deliveryMeasuresResponse) (deliveryMeasuresResponse, error) {
	if !viewerHidesRows(ctx) {
		return answer, nil
	}
	if err := projectRelationshipText(ctx, s.deps.Store.Pool, deliveryMeasuresText(&answer)...); err != nil {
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
	if err := projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return deliveryPipelineResponse{}, err
	}
	return answer, nil
}
