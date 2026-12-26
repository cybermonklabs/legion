package api

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) projectDeliveryRowsOn(ctx context.Context, q store.Queryer, pop *deliveryPopulation, earlier *[]delivery.DeliveryPullRequest) error {
	viewer, held := viewerFrom(ctx)
	if !held || viewer.All {
		return nil
	}
	populations := [][]delivery.DeliveryPullRequest{pop.prs, pop.waiting}
	if earlier != nil {
		populations = append(populations, *earlier)
	}
	var issues, sessions []string
	var pulls []delivery.PullRequestKey
	seen := map[delivery.PullRequestKey]bool{}
	for _, rows := range populations {
		for _, row := range rows {
			pull := delivery.PullRequestKey{Repo: refs.RepoKey(row.Repo), Number: row.Number}
			if !seen[pull] {
				seen[pull] = true
				pulls = append(pulls, pull)
			}
			if row.IssueKey != nil {
				issues = append(issues, *row.IssueKey)
			}
			sessions = append(sessions, row.Sessions...)
		}
	}
	var denied map[delivery.PullRequestKey]bool
	if !viewer.EveryProject {
		uses, err := s.readPullRequestItemUses(ctx, q, viewer, pulls)
		if err != nil {
			return err
		}
		denied = make(map[delivery.PullRequestKey]bool, len(pulls))
		for i, pull := range pulls {
			denied[pull] = uses[i].Hidden || uses[i].UnobservedKind
		}
	}
	hidden, err := hiddenIssueKeys(ctx, q, issues)
	if err != nil {
		return err
	}
	visibleSessions, err := projectVisibleSessionsOn(ctx, q, sessions, viewer)
	if err != nil {
		return err
	}
	project := func(rows []delivery.DeliveryPullRequest) []delivery.DeliveryPullRequest {
		rows = slices.DeleteFunc(slices.Clone(rows), func(row delivery.DeliveryPullRequest) bool {
			return denied[delivery.PullRequestKey{Repo: refs.RepoKey(row.Repo), Number: row.Number}] || row.IssueKey != nil && hidden[*row.IssueKey]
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
	if earlier != nil {
		*earlier = project(*earlier)
	}
	return nil
}

func (s *server) projectDeliveryCheckRuns(ctx context.Context, repo string, checks delivery.RunsWithJobs) (delivery.RunsWithJobs, error) {
	if _, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); !carried {
		return checks, nil
	}
	ctx, tx, viewer, err := s.beginItemRead(ctx)
	if err != nil {
		return delivery.RunsWithJobs{}, err
	}
	defer tx.Rollback(ctx)
	return s.projectDeliveryCheckRunsOn(ctx, tx, viewer, repo, checks)
}

func (s *server) projectDeliveryCheckRunsOn(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, checks delivery.RunsWithJobs) (delivery.RunsWithJobs, error) {
	if viewer.All || viewer.EveryProject {
		return checks, nil
	}
	var pulls []delivery.PullRequestKey
	seen := map[int]bool{}
	for _, run := range checks.Runs {
		if run.PRNumber != nil && !seen[*run.PRNumber] {
			seen[*run.PRNumber] = true
			pulls = append(pulls, delivery.PullRequestKey{Repo: repo, Number: *run.PRNumber})
		}
	}
	if len(pulls) == 0 {
		return checks, nil
	}
	uses, err := s.readPullRequestItemUses(ctx, q, viewer, pulls)
	if err != nil {
		return delivery.RunsWithJobs{}, err
	}
	denied := make(map[int]bool, len(pulls))
	for i, pull := range pulls {
		denied[pull.Number] = uses[i].Hidden || uses[i].UnobservedKind
	}
	checks.Runs, checks.Jobs = runsWhere(checks.Runs, checks.Jobs, func(run delivery.DeliveryRun) bool {
		return run.PRNumber == nil || !denied[*run.PRNumber]
	})
	return checks, nil
}
