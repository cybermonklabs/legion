package evaladapter

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dayparts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type populationSettings struct{ settings delivery.DeliverySettings }

func Settings(settings delivery.DeliverySettings) ports.PopulationSettings {
	return &populationSettings{settings: settings}
}

// Population views belong to this adapter; unwrapping preserves settings that the registry does not record.
func DeliverySettings(settings ports.PopulationSettings) delivery.DeliverySettings {
	return settings.(*populationSettings).settings
}

func (s *populationSettings) Built() ports.BuiltSettings {
	return ports.BuiltSettings{
		ProductionJobNames:      s.settings.ProductionJobNames,
		ProductionApplyStepName: s.settings.ProductionApplyStepName,
		StagingE2EJobName:       s.settings.StagingE2EJobName,
		StagingApplyJobName:     s.settings.StagingApplyJobName,
		DeployRepo:              s.settings.DeployRepo,
	}
}

func (s *populationSettings) WithBuilt(built ports.BuiltSettings) ports.PopulationSettings {
	next := s.settings
	next.ProductionJobNames, next.ProductionApplyStepName = built.ProductionJobNames, built.ProductionApplyStepName
	next.StagingE2EJobName, next.StagingApplyJobName = built.StagingE2EJobName, built.StagingApplyJobName
	next.DeployRepo = built.DeployRepo
	return Settings(next)
}

func (s *populationSettings) WithDeployRepo(repo string) ports.PopulationSettings {
	next := s.settings
	next.DeployRepo = repo
	return Settings(next)
}

func (s *populationSettings) Production() ports.ProductionRule {
	return productionView{s.settings.Production()}
}
func (s *populationSettings) Cards() ports.DeployCards {
	return cardsView{measures.DeployCards(s.settings)}
}

type productionView struct{ rule delivery.Production }

func (v productionView) JobNames() []string       { return v.rule.JobNames }
func (v productionView) ApplyStep() *string       { return v.rule.ApplyStep }
func (v productionView) JudgedJobNames() []string { return v.rule.JudgedJobNames() }

type cardsView struct{ cards []measures.DeployJobCard }

func (v cardsView) Len() int                        { return len(v.cards) }
func (v cardsView) ID(i int) string                 { return string(v.cards[i].CardID) }
func (v cardsView) Rule(i int) ports.ProductionRule { return productionView{v.cards[i].Production} }
func (v cardsView) JobNames(keep func(string) bool) []string {
	if keep == nil {
		return measures.DeployCardJobNames(v.cards)
	}
	cards := slices.DeleteFunc(slices.Clone(v.cards), func(card measures.DeployJobCard) bool { return !keep(string(card.CardID)) })
	return measures.DeployCardJobNames(cards)
}

func (*deliveryProvider) Settings(ctx context.Context, q store.Queryer) (ports.PopulationSettings, error) {
	settings, err := delivery.GetSettings(ctx, q)
	if errors.Is(err, delivery.ErrNoSettings) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return Settings(settings), nil
}

type pullRequestView struct{ row *delivery.DeliveryPullRequest }

func (v pullRequestView) Key() ports.PullRequestKey {
	return ports.PullRequestKey{Repo: v.row.Repo, Number: v.row.Number}
}
func (v pullRequestView) Opened() bool         { return v.row.CreatedAt != nil }
func (v pullRequestView) MergedAt() *time.Time { return v.row.MergedAt }
func (v pullRequestView) HasAttribution() bool { return v.row.Attribution != nil }
func (v pullRequestView) IssueKey() *string    { return v.row.IssueKey }
func (v pullRequestView) DeployRunID() *int64 {
	if v.row.Deploy == nil {
		return nil
	}
	return v.row.Deploy.RunID
}

type pullRequestsView struct {
	rows []delivery.DeliveryPullRequest
	refs []*delivery.DeliveryPullRequest
}

func PullRequests(rows []delivery.DeliveryPullRequest) ports.PullRequests {
	return pullRequestsView{rows: rows}
}
func (v pullRequestsView) Len() int {
	if v.refs != nil {
		return len(v.refs)
	}
	return len(v.rows)
}
func (v pullRequestsView) At(i int) ports.PullRequest {
	if v.refs != nil {
		return pullRequestView{v.refs[i]}
	}
	return pullRequestView{&v.rows[i]}
}
func (v pullRequestsView) All() iter.Seq[ports.PullRequest] {
	return func(yield func(ports.PullRequest) bool) {
		for i := range v.Len() {
			if !yield(v.At(i)) {
				return
			}
		}
	}
}
func (v pullRequestsView) Slice(from, to int) ports.PullRequests {
	if v.refs != nil {
		return pullRequestsView{refs: v.refs[from:to]}
	}
	return PullRequests(v.rows[from:to])
}
func (v pullRequestsView) InRepo(repo string) ports.PullRequests {
	if v.refs != nil {
		return pullRequestsView{refs: slices.DeleteFunc(v.refs, func(pr *delivery.DeliveryPullRequest) bool { return pr.Repo != repo })}
	}
	var refs []*delivery.DeliveryPullRequest
	for i := range v.rows {
		if v.rows[i].Repo == repo {
			refs = append(refs, &v.rows[i])
		}
	}
	return pullRequestsView{refs: refs}
}

type pullRequestDaysView struct {
	rows    [][]delivery.DeliveryPullRequest
	refused []*delivery.RefusedWindow
}

func (v pullRequestDaysView) Day(i int) ports.PullRequests      { return PullRequests(v.rows[i]) }
func (v pullRequestDaysView) Refused(i int) ports.RefusedWindow { return RefusedWindow(v.refused[i]) }
func (*deliveryProvider) PullRequestsOnDays(ctx context.Context, q store.Queryer, days []time.Time) (ports.PullRequestDays, error) {
	rows, refused, err := delivery.ListPullRequestsOnDays(ctx, q, days)
	if err != nil {
		return nil, err
	}
	return pullRequestDaysView{rows, refused}, nil
}

type runView struct{ row *delivery.DeliveryRun }

func Run(row *delivery.DeliveryRun) ports.Run { return runView{row} }
func (v runView) Repo() string                { return v.row.Repo }
func (v runView) ID() int64                   { return v.row.RunID }
func (v runView) StartedAt() time.Time        { return v.row.StartedAt }
func (v runView) PRNumber() *int              { return v.row.PRNumber }
func (v runView) IsPush() bool                { return v.row.Event != nil && *v.row.Event == "push" }

type runsView struct{ rows []delivery.DeliveryRun }

func (v runsView) Len() int { return len(v.rows) }
func (v runsView) All() iter.Seq[ports.Run] {
	return func(yield func(ports.Run) bool) {
		for i := range v.rows {
			if !yield(Run(&v.rows[i])) {
				return
			}
		}
	}
}

type runJobsView struct {
	jobs map[int64][]delivery.DeliveryRunJob
}

func (v runJobsView) Len() int { return len(v.jobs) }
func jobsOf(jobs ports.RunJobs) map[int64][]delivery.DeliveryRunJob {
	if jobs == nil {
		return nil
	}
	return jobs.(runJobsView).jobs
}

type runsWithJobsView struct{ rows delivery.RunsWithJobs }

func RunsWithJobs(rows delivery.RunsWithJobs) ports.RunsWithJobs { return runsWithJobsView{rows} }
func (v runsWithJobsView) Runs() ports.Runs                      { return runsView{v.rows.Runs} }
func (v runsWithJobsView) Jobs() ports.RunJobs                   { return runJobsView{v.rows.Jobs} }

func (*deliveryProvider) CheckRows(ctx context.Context, q store.Queryer, repo string, from, to time.Time) (ports.RunsWithJobs, error) {
	rows, err := delivery.ReadCheckRows(ctx, q, repo, from, to)
	if err != nil {
		return nil, err
	}
	return RunsWithJobs(rows), nil
}

type applyRowsView struct{ rows *delivery.ApplyRows }

func ApplyRows(rows *delivery.ApplyRows) ports.ApplyRows {
	if rows == nil {
		return nil
	}
	return applyRowsView{rows}
}
func (v applyRowsView) Runs() ports.Runs { return runsView{v.rows.Runs} }
func (*deliveryProvider) ApplyRows(ctx context.Context, q store.Queryer, settings ports.PopulationSettings, from time.Time) (ports.ApplyRows, error) {
	rows, err := delivery.ReadApplyRows(ctx, q, DeliverySettings(settings), from)
	if err != nil {
		return nil, err
	}
	return ApplyRows(&rows), nil
}

func (*deliveryProvider) RunsByID(ctx context.Context, q store.Queryer, repo string, ids []int64) (ports.Runs, error) {
	rows, err := q.Query(ctx, `select `+delivery.RunColumns+` from delivery_runs where repo = $1 and run_id = any($2)`, repo, ids)
	if err != nil {
		return nil, fmt.Errorf("read the attributed deploy runs of %s: %w", repo, err)
	}
	defer rows.Close()
	var runs []delivery.DeliveryRun
	for rows.Next() {
		run, err := delivery.ScanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("read an attributed deploy run of %s: %w", repo, err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return runsView{runs}, nil
}

type deploysView struct{ rows delivery.Deploys }

func Deploys(rows delivery.Deploys) ports.Deploys { return deploysView{rows} }
func (v deploysView) Started() ports.RunsWithJobs { return RunsWithJobs(v.rows.Started) }
func (v deploysView) Applied() iter.Seq[int64] {
	return func(yield func(int64) bool) {
		for _, apply := range v.rows.Applies {
			if !yield(apply.RunID) {
				return
			}
		}
	}
}
func (v deploysView) Earlier() ports.PullRequests { return PullRequests(v.rows.Earlier) }
func (v deploysView) ShippedBy(prs ports.PullRequests) ports.ShippedPullRequests {
	return shippedView{v.rows.ShippedBy(prs.(pullRequestsView).rows)}
}

type shippedView struct {
	rows map[int64][]*delivery.DeliveryPullRequest
}

func (v shippedView) Run(id int64) ports.PullRequests { return pullRequestsView{refs: v.rows[id]} }

type daysDeploysView struct{ rows delivery.DaysDeploys }

func (v daysDeploysView) Day(i int) ports.Deploys           { return Deploys(v.rows.Deploys[i]) }
func (v daysDeploysView) Refused(i int) ports.RefusedWindow { return RefusedWindow(v.rows.Refused[i]) }
func (v daysDeploysView) Applies() ports.ApplyRows          { return ApplyRows(&v.rows.Applies) }
func (*deliveryProvider) DaysDeploys(ctx context.Context, pool *store.Pool, settings ports.PopulationSettings, days []time.Time, applies bool) (ports.DaysDeploys, error) {
	rows, err := delivery.ReadDaysDeploys(ctx, pool, DeliverySettings(settings), days, applies)
	if err != nil {
		return nil, err
	}
	return daysDeploysView{rows}, nil
}

type ciRowsView struct{ rows delivery.CIRows }

func CIRows(rows delivery.CIRows) ports.CIRows   { return ciRowsView{rows} }
func (v ciRowsView) Checks() ports.RunsWithJobs  { return RunsWithJobs(v.rows.Checks) }
func (v ciRowsView) Deploys() ports.RunsWithJobs { return RunsWithJobs(v.rows.Deploys) }

type ciDaysView struct{ rows []delivery.CIDay }

func (v ciDaysView) Day(i int) ports.CIRows            { return CIRows(v.rows[i].CIRows) }
func (v ciDaysView) Refused(i int) ports.RefusedWindow { return RefusedWindow(v.rows[i].Refused) }
func (*deliveryProvider) CIDays(ctx context.Context, pool *store.Pool, repo string, days []time.Time, names []string) (ports.CIDays, error) {
	rows, err := delivery.ReadCIDays(ctx, pool, repo, days, names)
	if err != nil {
		return nil, err
	}
	return ciDaysView{rows}, nil
}

type refusedWindowView struct{ window *delivery.RefusedWindow }

func RefusedWindow(window *delivery.RefusedWindow) ports.RefusedWindow {
	if window == nil {
		return nil
	}
	return refusedWindowView{window}
}

func DeliveryRefusedWindow(window ports.RefusedWindow) *delivery.RefusedWindow {
	if window == nil {
		return nil
	}
	return window.(refusedWindowView).window
}

func (v refusedWindowView) Repo() string   { return v.window.Repo }
func (v refusedWindowView) Bound() int     { return v.window.Bound }
func (v refusedWindowView) Window() string { return v.window.Window() }
func (v refusedWindowView) String() string { return v.window.String() }

type deployHistoriesView struct {
	rows map[string]delivery.RunsWithJobs
}

func (v deployHistoriesView) Repo(repo string) ports.RunsWithJobs { return RunsWithJobs(v.rows[repo]) }
func (v deployHistoriesView) All() iter.Seq[ports.RunsWithJobs] {
	return func(yield func(ports.RunsWithJobs) bool) {
		for _, rows := range v.rows {
			if !yield(RunsWithJobs(rows)) {
				return
			}
		}
	}
}
func (*deliveryProvider) DeployHistory(ctx context.Context, pool *store.Pool, repos, names []string, readers, runsPerRead int) (ports.DeployHistories, error) {
	rows, _, err := delivery.ReadDeployHistory(ctx, pool, repos, names, readers, runsPerRead)
	if err != nil {
		return nil, err
	}
	return deployHistoriesView{rows}, nil
}
func (*deliveryProvider) PullRequestsMergedBefore(ctx context.Context, pool *store.Pool, to time.Time) (ports.PullRequests, error) {
	rows, err := delivery.ReadPullRequestsMergedBefore(ctx, pool, to)
	if err != nil {
		return nil, err
	}
	return PullRequests(rows), nil
}

type historyRowsView struct{ rows delivery.HistoryRows }

func (v historyRowsView) PullRequests() ports.PullRequests { return PullRequests(v.rows.PullRequests) }
func (v historyRowsView) Deploys() ports.DeployHistories   { return deployHistoriesView{v.rows.Deploys} }
func (*deliveryProvider) HistoryRows(ctx context.Context, pool *store.Pool, repos, names []string, to time.Time) (ports.HistoryRows, error) {
	rows, err := delivery.ReadHistoryRows(ctx, pool, repos, names, to)
	if err != nil {
		return nil, err
	}
	return historyRowsView{rows}, nil
}

type containmentView struct{ applied map[int64]delivery.Apply }

func (v runsWithJobsView) Containment(production ports.ProductionRule) ports.Containment {
	applies := delivery.ProductionApplies(v.rows.Runs, v.rows.Jobs, production.(productionView).rule).Applies
	judged := containmentView{applied: make(map[int64]delivery.Apply, len(applies))}
	for _, apply := range applies {
		judged.applied[apply.RunID] = apply
	}
	return judged
}
func (v containmentView) IDs() iter.Seq[int64] { return maps.Keys(v.applied) }
func (v containmentView) Has(id int64) bool    { _, held := v.applied[id]; return held }
func (v containmentView) SameAt(other ports.Containment, id int64) bool {
	apply, held := v.applied[id]
	old, was := other.(containmentView).applied[id]
	return held == was && apply == old
}

type repositoryHistoryView struct {
	containment               ports.Containment
	runByID                   map[int64]*delivery.DeliveryRun
	shipped                   map[int64][]*delivery.DeliveryPullRequest
	deploysByDay, pushesByDay map[time.Time][]delivery.DeliveryRun
	jobs                      map[int64][]delivery.DeliveryRunJob
}

func (v runsWithJobsView) History(repo string, prs ports.PullRequests, production ports.ProductionRule) ports.RepositoryHistory {
	h := &repositoryHistoryView{
		containment: v.Containment(production), runByID: make(map[int64]*delivery.DeliveryRun, len(v.rows.Runs)),
		shipped: map[int64][]*delivery.DeliveryPullRequest{}, deploysByDay: map[time.Time][]delivery.DeliveryRun{},
		pushesByDay: map[time.Time][]delivery.DeliveryRun{}, jobs: v.rows.Jobs,
	}
	for pr := range prs.All() {
		row := pr.(pullRequestView).row
		deploy := row.Deploy
		if row.Repo != repo || deploy == nil || deploy.RunID == nil {
			continue
		}
		if h.containment.Has(*deploy.RunID) {
			h.shipped[*deploy.RunID] = append(h.shipped[*deploy.RunID], row)
		}
	}
	for i := range v.rows.Runs {
		run := &v.rows.Runs[i]
		h.runByID[run.RunID] = run
		day := dayparts.Midnight(run.StartedAt)
		h.deploysByDay[day] = append(h.deploysByDay[day], *run)
		if run.Event != nil && *run.Event == "push" {
			h.pushesByDay[day] = append(h.pushesByDay[day], *run)
		}
	}
	return h
}
func (v *repositoryHistoryView) Containment() ports.Containment { return v.containment }
func (v *repositoryHistoryView) Run(id int64) (ports.Run, bool) {
	run, held := v.runByID[id]
	if !held {
		return nil, false
	}
	return Run(run), true
}
func (v *repositoryHistoryView) Shipped(id int64) ports.PullRequests {
	return pullRequestsView{refs: v.shipped[id]}
}
func (v *repositoryHistoryView) DeployDays() iter.Seq[time.Time] { return maps.Keys(v.deploysByDay) }
func (v *repositoryHistoryView) Deploys(day time.Time) ports.Runs {
	return runsView{v.deploysByDay[day]}
}
func (v *repositoryHistoryView) PushDays() iter.Seq[time.Time]   { return maps.Keys(v.pushesByDay) }
func (v *repositoryHistoryView) Pushes(day time.Time) ports.Runs { return runsView{v.pushesByDay[day]} }
func (v *repositoryHistoryView) Jobs() ports.RunJobs             { return runJobsView{v.jobs} }

type pullRequestParts struct{ prs []measures.PR }

func (*deliveryProvider) NewPullRequestParts() ports.PullRequestParts { return &pullRequestParts{} }
func (p *pullRequestParts) Add(pr ports.PullRequest, deployed bool) {
	row := *pr.(pullRequestView).row
	if !deployed {
		row.Deploy = nil
	}
	p.prs = append(p.prs, measures.PROf(row))
}
func (p *pullRequestParts) MergeToProduction(day time.Time) []dayparts.Part {
	return measures.MergeToProductionDay(day, p.prs)
}
func (p *pullRequestParts) FirstCommitToProduction(day time.Time) []dayparts.Part {
	return measures.FirstCommitToProductionDay(day, p.prs)
}
func (p *pullRequestParts) OpenToProduction(day time.Time) []dayparts.Part {
	return measures.OpenToProductionDay(day, p.prs)
}
func (p *pullRequestParts) OpenToMerge(day time.Time) []dayparts.Part {
	return measures.OpenToMergeDay(day, p.prs)
}
func (p *pullRequestParts) ReworkShare(day time.Time) []dayparts.Part {
	return measures.ReworkShareDay(day, p.prs)
}

type deployParts struct{ runs []measures.Run }

func (*deliveryProvider) NewDeployParts() ports.DeployParts { return &deployParts{} }
func (p *deployParts) Add(run ports.Run, reached bool, shipped int) {
	row := run.(runView).row
	p.runs = append(p.runs, measures.Run{ID: row.RunID, StartedAt: row.StartedAt, Conclusion: row.Conclusion,
		ReachedProduction: reached, ShippedPRs: shipped})
}
func (p *deployParts) DeployFrequency(day time.Time) []dayparts.Part {
	return measures.DeployFrequencyDay(day, p.runs)
}
func (p *deployParts) DeployRunSuccess(day time.Time) []dayparts.Part {
	return measures.DeployRunSuccessDay(day, p.runs)
}

type runParts struct{ runs []delivery.DeliveryRun }

func (*deliveryProvider) NewRunParts() ports.RunParts { return &runParts{} }
func (p *runParts) Add(run ports.Run)                 { p.runs = append(p.runs, *run.(runView).row) }
func (p *runParts) PRChecks(day time.Time, jobs ports.RunJobs) []dayparts.Part {
	return measures.PRChecksDay(day, p.runs, jobsOf(jobs))
}
func (p *runParts) DeployJobs(day time.Time, jobs ports.RunJobs, cards ports.DeployCards) ports.CardDayParts {
	var held []measures.DeployJobCard
	if cards != nil {
		held = cards.(cardsView).cards
	}
	return cardDayPartsView{measures.DeployJobsDay(day, p.runs, jobsOf(jobs), held)}
}

type cardDayPartsView struct {
	parts map[measures.DeployJobCardID][]dayparts.Part
}

func (v cardDayPartsView) Card(id string) []dayparts.Part {
	return v.parts[measures.DeployJobCardID(id)]
}
