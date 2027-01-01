package core

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/measures"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type deliveryPipelineResponse struct {
	Days              []string                       `json:"days"`
	ComputedAt        time.Time                      `json:"computed_at"`
	PRChecks          deliveryPipelinePRChecks       `json:"pr_checks"`
	StagingE2E        *measures.DeployJobTiming      `json:"staging_e2e"`
	StagingApply      *measures.DeployJobTiming      `json:"staging_apply"`
	ProductionApply   measures.DeployJobTiming       `json:"production_apply"`
	MergeToProduction measures.LeadTimeTiming        `json:"merge_to_production"`
	OpenedToMerge     measures.LeadTimeTiming        `json:"opened_to_merge"`
	Targets           measures.Targets               `json:"targets"`
	Freshness         delivery.DeliveryFreshnessView `json:"freshness"`
}

type deliveryPipelinePRChecks struct {
	Run         measures.Timing       `json:"run"`
	SlowestJobs []measures.JobTiming  `json:"slowest_jobs"`
	FailingJobs []measures.FailingJob `json:"failing_jobs"`
}

type pipelinePopulation struct {
	checks, deploys delivery.RunsWithJobs
	leadTimes       deliveryPopulation
}

func (s *Server) ReadPipelinePopulation(ctx context.Context, settings delivery.DeliverySettings, at time.Time) (pipelinePopulation, error) {
	from := measures.WindowStart(at)
	to := from.AddDate(0, 0, measures.ShownDayCount)
	var pop pipelinePopulation
	if err := poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) error {
			ci, err := delivery.ReadCIRows(ctx, s.Deps.Store.Pool, settings.DeployRepo, from, to, measures.DeployCardJobNames(measures.DeployCards(settings)))
			pop.checks, pop.deploys = ci.Checks, ci.Deploys
			return err
		},
		func(ctx context.Context) (err error) {
			pop.leadTimes, err = s.readDeliveryRows(ctx, settings, from, to, url.Values{}, false, false)
			return err
		},
	); err != nil {
		return pipelinePopulation{}, err
	}
	if pop.leadTimes.missesProject {
		viewer, _ := ViewerFrom(ctx)
		if err := pop.leaveOutUnseenRuns(ctx, s.Deps.Store.Pool, viewer, settings.DeployRepo); err != nil {
			return pipelinePopulation{}, err
		}
	}
	return pop, nil
}

func (p *pipelinePopulation) leaveOutUnseenRuns(ctx context.Context, q store.Queryer, viewer model.Viewer, repository string) error {
	var numbers []int
	var branches, heads, keys []string
	for _, run := range p.checks.Runs {
		keys = append(keys, issuesOfBranch(run)...)
		if run.PRNumber != nil {
			numbers = append(numbers, *run.PRNumber)
			continue
		}
		heads = append(heads, run.HeadSHA)
		if run.HeadBranch != nil && *run.HeadBranch != "" {
			branches = append(branches, *run.HeadBranch)
		}
	}
	pulls := map[string][]int{}
	if len(heads) > 0 {
		rows, err := q.Query(ctx, `select number, head_ref, head_sha from pull_request_heads
			where lower(repo) = lower($1) and (head_ref = any($2) or head_sha = any($3))`, repository, distinct(branches), distinct(heads))
		if err != nil {
			return fmt.Errorf("read the pull requests of runs that name none: %w", err)
		}
		var number int
		var branch, head string
		if _, err := pgx.ForEachRow(rows, []any{&number, &branch, &head}, func() error {
			numbers = append(numbers, number)
			pulls[branch], pulls[head] = append(pulls[branch], number), append(pulls[head], number)
			return nil
		}); err != nil {
			return fmt.Errorf("read the pull requests of runs that name none: %w", err)
		}
	}
	sights, err := PullRequestSights(ctx, q, viewer, repository, distinct(numbers))
	if err != nil {
		return err
	}
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	p.checks.Runs, p.checks.Jobs = runsWhere(p.checks.Runs, p.checks.Jobs, func(run delivery.DeliveryRun) bool {
		ran := pulls[run.HeadSHA]
		if run.PRNumber != nil {
			ran = []int{*run.PRNumber}
		} else if run.HeadBranch != nil {
			ran = slices.Concat(ran, pulls[*run.HeadBranch])
		}
		return len(ran) > 0 && !slices.ContainsFunc(ran, func(number int) bool {
			sight, told := sights[number]
			return !told || sight.Hidden
		}) && !slices.ContainsFunc(issuesOfBranch(run), func(key string) bool { return hidden[key] })
	})
	return nil
}

func distinct[T cmp.Ordered](values []T) []T {
	slices.Sort(values)
	return slices.Compact(values)
}

func deliveryPipelineCompute(settings delivery.DeliverySettings, pop pipelinePopulation, at, now time.Time) deliveryPipelineResponse {
	days := measures.ShownDays(at)
	rollup := ""
	if settings.PRChecksRollupJobName != nil {
		rollup = *settings.PRChecksRollupJobName
	}
	run, slowest, failing := measures.PRChecks(pop.checks.Runs, pop.checks.Jobs, days, at, rollup, measures.SlowestMinResults)
	timings := measures.DeployJobs(pop.deploys.Runs, pop.deploys.Jobs, measures.DeployCards(settings), days)
	stagingE2E := optionalDeployJobTiming(timings, measures.CardStagingE2E)
	stagingApply := optionalDeployJobTiming(timings, measures.CardStagingApply)
	derived := pop.leadTimes.derive(settings)
	mergeToProduction, openedToMerge := measures.LeadTimes(derived.measuresPRs(), days)
	return deliveryPipelineResponse{
		Days:              days,
		ComputedAt:        now,
		PRChecks:          deliveryPipelinePRChecks{Run: run, SlowestJobs: slowest, FailingJobs: failing},
		StagingE2E:        stagingE2E,
		StagingApply:      stagingApply,
		ProductionApply:   timings[measures.CardProductionApply],
		MergeToProduction: mergeToProduction,
		OpenedToMerge:     openedToMerge,
		Targets:           measures.DefaultTargets,
		Freshness:         derived.freshness,
	}
}

func optionalDeployJobTiming(timings map[measures.DeployJobCardID]measures.DeployJobTiming, card measures.DeployJobCardID) *measures.DeployJobTiming {
	timing, exists := timings[card]
	if !exists {
		return nil
	}
	return &timing
}

func (p pipelinePopulation) narrowedTo(settings delivery.DeliverySettings, at time.Time) pipelinePopulation {
	start := measures.WindowStart(at)
	startedInShownDays := func(run delivery.DeliveryRun) bool { return !run.StartedAt.Before(start) }
	narrowed := pipelinePopulation{leadTimes: p.leadTimes.narrowedTo(settings, start)}
	narrowed.checks.Runs, narrowed.checks.Jobs = runsWhere(p.checks.Runs, p.checks.Jobs, startedInShownDays)
	narrowed.deploys.Runs, narrowed.deploys.Jobs = runsWhere(p.deploys.Runs, p.deploys.Jobs, startedInShownDays)
	return narrowed
}

func pipelineNextExpiry(pop pipelinePopulation, now time.Time) time.Time {
	next := nextUTCMidnight(now)
	consider := func(at time.Time) {
		if at.After(now) && at.Before(next) {
			next = at
		}
	}
	for _, run := range pop.checks.Runs {
		outcome, ok := measures.OutcomeOf(run.Conclusion)
		if !ok || (outcome != measures.OutcomeSuccess && outcome != measures.OutcomeFailure) || run.CompletedAt == nil {
			continue
		}
		consider(*run.CompletedAt)
		consider(run.CompletedAt.Add(measures.FailingWindow).Add(time.Nanosecond))
	}
	return next
}
