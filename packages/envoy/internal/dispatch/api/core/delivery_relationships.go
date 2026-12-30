package core

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) projectDeliveryRows(ctx context.Context, q store.Queryer, viewer model.Viewer, pop *deliveryPopulation, earlier *[]delivery.DeliveryPullRequest, unfetchable []delivery.PullRequestKey) error {
	pop.unfetchable = len(unfetchable)
	if viewer.All {
		return nil
	}
	var issues, sessions []string
	var pulls []delivery.PullRequestKey
	seen := map[delivery.PullRequestKey]bool{}
	judge := func(repo string, number int) {
		pull := delivery.PullRequestKey{Repo: refs.RepoKey(repo), Number: number}
		if !seen[pull] {
			seen[pull] = true
			pulls = append(pulls, pull)
		}
	}
	for _, pull := range unfetchable {
		judge(pull.Repo, pull.Number)
	}
	for _, rows := range [...][]delivery.DeliveryPullRequest{pop.prs, pop.waiting, *earlier} {
		for _, row := range rows {
			judge(row.Repo, row.Number)
			if row.IssueKey != nil {
				issues = append(issues, *row.IssueKey)
			}
			sessions = append(sessions, row.Sessions...)
		}
	}
	var denied map[delivery.PullRequestKey]bool
	if !viewer.EveryProject {
		uses, err := s.ReadPullRequestItemUses(ctx, q, viewer, pulls)
		if err != nil {
			return err
		}
		denied = make(map[delivery.PullRequestKey]bool, len(pulls))
		for i, pull := range pulls {
			denied[pull] = uses[i].Hidden || uses[i].UnobservedKind
		}
	}
	isDenied := func(repo string, number int) bool {
		return denied[delivery.PullRequestKey{Repo: refs.RepoKey(repo), Number: number}]
	}
	hidden, err := HiddenIssueKeys(ctx, q, issues)
	if err != nil {
		return err
	}
	named := make([]contracts.DispatchWorkflowActor, len(sessions))
	for i, id := range sessions {
		named[i] = contracts.DispatchWorkflowActor{Kind: "session", ID: id}
	}
	hides, err := hiddenAgents(ctx, q, viewer, named)
	if err != nil {
		return err
	}
	hidesSession := func(id string) bool {
		return hides(contracts.DispatchWorkflowActor{Kind: "session", ID: id})
	}
	project := func(rows []delivery.DeliveryPullRequest) []delivery.DeliveryPullRequest {
		rows = slices.DeleteFunc(slices.Clone(rows), func(row delivery.DeliveryPullRequest) bool {
			return isDenied(row.Repo, row.Number) || row.IssueKey != nil && hidden[*row.IssueKey]
		})
		for i := range rows {
			if slices.ContainsFunc(rows[i].Sessions, hidesSession) {
				rows[i].Sessions = slices.DeleteFunc(slices.Clone(rows[i].Sessions), hidesSession)
			}
		}
		return rows
	}
	pop.prs, pop.waiting, *earlier = project(pop.prs), project(pop.waiting), project(*earlier)
	for _, pull := range unfetchable {
		if isDenied(pull.Repo, pull.Number) {
			pop.unfetchable--
		}
	}
	return nil
}

func (s *Server) projectDeliveryCheckRuns(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, checks delivery.RunsWithJobs) (delivery.RunsWithJobs, error) {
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
	uses, err := s.ReadPullRequestItemUses(ctx, q, viewer, pulls)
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
