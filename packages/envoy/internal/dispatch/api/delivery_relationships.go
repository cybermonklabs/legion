package api

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func (s *server) projectDeliveryRows(ctx context.Context, pop *deliveryPopulation) error {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return nil
	}
	var issues, sessions []string
	for _, rows := range [][]delivery.DeliveryPullRequest{pop.prs, pop.waiting} {
		for _, row := range rows {
			if row.IssueKey != nil {
				issues = append(issues, *row.IssueKey)
			}
			sessions = append(sessions, row.Sessions...)
		}
	}
	hidden, err := hiddenIssueKeys(ctx, s.deps.Store.Pool, issues)
	if err != nil {
		return err
	}
	visibleSessions, err := s.projectVisibleSessions(ctx, sessions, viewer)
	if err != nil {
		return err
	}
	project := func(rows []delivery.DeliveryPullRequest) []delivery.DeliveryPullRequest {
		rows = slices.DeleteFunc(rows, func(row delivery.DeliveryPullRequest) bool {
			return row.IssueKey != nil && hidden[*row.IssueKey]
		})
		for i := range rows {
			if len(rows[i].Sessions) > 0 && !visibleSessions[rows[i].Sessions[0]] {
				if pop.hiddenParent == nil {
					pop.hiddenParent = make(map[delivery.PullRequestKey]bool)
				}
				pop.hiddenParent[delivery.PullRequestKey{Repo: rows[i].Repo, Number: rows[i].Number}] = true
			}
			if slices.ContainsFunc(rows[i].Sessions, func(id string) bool { return !visibleSessions[id] }) {
				rows[i].Sessions = slices.DeleteFunc(slices.Clone(rows[i].Sessions), func(id string) bool { return !visibleSessions[id] })
			}
		}
		return rows
	}
	pop.prs, pop.waiting = project(pop.prs), project(pop.waiting)
	return nil
}
