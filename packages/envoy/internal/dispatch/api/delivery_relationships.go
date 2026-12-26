package api

import "context"

func (s *server) projectDeliveryPopulationText(ctx context.Context, pop *deliveryPopulation) error {
	var texts []*string
	for i := range pop.prs {
		texts = append(texts, &pop.prs[i].Title)
	}
	for i := range pop.waiting {
		texts = append(texts, &pop.waiting[i].Title)
	}
	for i := range pop.groups {
		texts = append(texts, &pop.groups[i].Name)
	}
	for i := range pop.unownedP0 {
		texts = append(texts, &pop.unownedP0[i].Title)
	}
	for _, jobs := range pop.jobsByRun {
		for i := range jobs {
			texts = append(texts, &jobs[i].Name)
		}
	}
	for _, jobs := range pop.windowJobs {
		for i := range jobs {
			texts = append(texts, &jobs[i].Name)
		}
	}
	titles := make(map[string]*string, len(pop.titles))
	for key, title := range pop.titles {
		value := title
		titles[key] = &value
		texts = append(texts, &value)
	}
	issues := make(map[string]*deliveryIssue, len(pop.issues))
	for key, issue := range pop.issues {
		value := issue
		issues[key] = &value
		texts = append(texts, &value.title, value.priorityFrom)
	}
	if err := projectRelationshipText(ctx, s.deps.Store.Pool, texts...); err != nil {
		return err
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
	return nil
}
