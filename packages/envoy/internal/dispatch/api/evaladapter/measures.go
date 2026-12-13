package evaladapter

import (
	"context"
	"iter"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dayparts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type deliveryProvider struct {
	attributor *delivery.Attributor
}

func Delivery(attributor *delivery.Attributor) ports.Delivery {
	return &deliveryProvider{attributor: attributor}
}

func (*deliveryProvider) EmptyResult() ports.DeliveryResult {
	return resultView{result: &measures.Result{}}
}

func (d *deliveryProvider) Resolve(ctx context.Context, q store.Queryer, keys []ports.PullRequestKey, visit func(ports.PullRequestKey, iter.Seq[ports.Candidate])) error {
	pulls := make([]delivery.PullRequestKey, len(keys))
	for i, key := range keys {
		pulls[i] = delivery.PullRequestKey{Repo: key.Repo, Number: key.Number}
	}
	resolved, err := d.attributor.ResolvedCandidates(ctx, q, pulls)
	if err != nil {
		return err
	}
	for key, candidates := range resolved {
		visit(ports.PullRequestKey{Repo: key.Repo, Number: key.Number}, Candidates(candidates))
	}
	return nil
}

func Candidates(candidates []delivery.ResolvedCandidate) iter.Seq[ports.Candidate] {
	return func(yield func(ports.Candidate) bool) {
		for _, candidate := range candidates {
			if !yield(ports.Candidate{Key: candidate.Key, Project: candidate.Project, Owned: candidate.Owned, OwnedHere: candidate.OwnedHere, TooDeep: candidate.TooDeep}) {
				return
			}
		}
	}
}

func (*deliveryProvider) Metadata() ports.DeliveryMetadata {
	return ports.DeliveryMetadata{
		SeriesDeploys: measures.SeriesDeploys, SeriesRuns: measures.SeriesRuns,
		SeriesMinutes: measures.SeriesMinutes, SeriesPRs: measures.SeriesPRs,
		SeriesPerDeploy: measures.SeriesPerDeploy, SeriesPerPR: measures.SeriesPerPR, SeriesUpperBound: measures.SeriesUpperBound,
		JobSeriesPrefix: measures.JobSeriesPrefix, SlowestMinResults: measures.SlowestMinResults,
		DeploysPerDay:              measures.DefaultTargets.DeploysPerDay,
		ChangeFailureRate:          measures.DefaultTargets.ChangeFailureRate,
		MergeToProductionMinutes:   measures.DefaultTargets.MergeToProductionMinutes,
		OpenedToMergeMedianMinutes: measures.DefaultTargets.OpenedToMergeMedianMinutes,
		DeployRunSuccessRate:       measures.DefaultTargets.DeployRunSuccessRate,
		UnownedP0:                  measures.DefaultTargets.UnownedP0,
		ChangeRetention:            delivery.ChangeRetention, ChangeKindEvalDays: delivery.ChangeKindEvalDays,
		EvalDaysWrittenByDefaults:        delivery.EvalDaysWrittenByDefaults,
		EvalDaysWrittenBySettingsRewrite: delivery.EvalDaysWrittenBySettingsRewrite,
		EvalDaysWrittenByRebuild:         delivery.EvalDaysWrittenByRebuild,
		SettingsRecordedRef:              delivery.SettingsRecordedRef, DefaultsJudgingRef: delivery.DefaultsJudgingRef,
		RunKindDeploy: string(delivery.DeliveryRunKindDeploy), RunKindPRChecks: string(delivery.DeliveryRunKindPRChecks),
		CardProductionApply: string(measures.CardProductionApply),
		CardStagingE2E:      string(measures.CardStagingE2E),
		CardStagingApply:    string(measures.CardStagingApply),
	}
}

func blankFigures(names ...string) map[string]*float64 {
	figures := make(map[string]*float64, len(names))
	for _, name := range names {
		figures[name] = nil
	}
	return figures
}

func deployFrequencyFigures(folded *measures.DeployFrequency) map[string]*float64 {
	stats := blankFigures("per_day", "deploys", "with_prs", "with_prs_per_day")
	if folded != nil {
		stats["per_day"], stats["deploys"] = new(folded.PerDay), new(float64(folded.SuccessfulDeploys))
		stats["with_prs"], stats["with_prs_per_day"] = new(float64(folded.DeploysWithPRs)), new(folded.WithPRsPerDay)
	}
	return stats
}

func (*deliveryProvider) DeployFrequency(parts []dayparts.Part, from, to time.Time) map[string]*float64 {
	return deployFrequencyFigures(measures.FoldDeployFrequency(parts, measures.Window{From: from, To: to}))
}

func deployRunSuccessFigures(folded *measures.DeployRunSuccess) map[string]*float64 {
	stats := blankFigures("rate", "concluded", "reached_production", "cancelled")
	if folded != nil {
		stats["rate"], stats["concluded"] = folded.Rate, new(float64(folded.Concluded))
		stats["reached_production"], stats["cancelled"] = new(float64(folded.ReachedProduction)), new(float64(folded.Cancelled))
	}
	return stats
}

func (*deliveryProvider) DeployRunSuccess(parts []dayparts.Part) map[string]*float64 {
	return deployRunSuccessFigures(measures.FoldDeployRunSuccess(parts))
}

func hasSeries(parts []dayparts.Part, series string) bool {
	return slices.ContainsFunc(parts, func(part dayparts.Part) bool { return part.Series == series })
}

func leadTimeFigures(n int, median, p90, max *float64) map[string]*float64 {
	return map[string]*float64{"n": new(float64(n)), "median": median, "p90": p90, "max": max}
}

func (*deliveryProvider) LeadTime(parts []dayparts.Part) map[string]*float64 {
	if !hasSeries(parts, measures.SeriesMinutes) {
		return blankFigures("n", "median", "p90", "max")
	}
	cell := measures.FoldLeadTime(parts)
	return leadTimeFigures(cell.N, cell.MedianMinutes, cell.P90Minutes, cell.MaxMinutes)
}

func (*deliveryProvider) ReworkShare(parts []dayparts.Part) map[string]*float64 {
	return map[string]*float64{"rate": measures.FoldReworkShare(parts)}
}

func changeFailureRateFigures(folded measures.ChangeFailureRate) (perDeploy, perPR, upperBound map[string]*float64) {
	perDeploy = blankFigures("rate", "confirmed", "pending", "rejected", "total")
	perPR = blankFigures("rate", "confirmed", "pending", "rejected", "reverts", "total")
	upperBound = blankFigures("rate", "confirmed_or_pending")
	if folded != (measures.ChangeFailureRate{}) {
		flagged := func(stats map[string]*float64, flags measures.FlagCounts) {
			stats["confirmed"], stats["pending"] = new(float64(flags.Confirmed)), new(float64(flags.Pending))
			stats["rejected"], stats["total"] = new(float64(flags.Rejected)), new(float64(flags.Total))
			if flags.Total > 0 {
				stats["rate"] = new(flags.Rate)
			}
		}
		flagged(perDeploy, folded.PerDeploy.FlagCounts)
		flagged(perPR, folded.PerPR)
		perPR["reverts"] = new(float64(folded.PerPR.Reverts))
		upperBound["confirmed_or_pending"] = new(float64(folded.PerDeploy.ConfirmedOrPending))
		if folded.PerDeploy.Total > 0 {
			upperBound["rate"] = new(folded.PerDeploy.UpperBoundRate)
		}
	}
	return perDeploy, perPR, upperBound
}

func (*deliveryProvider) ChangeFailureRate(parts []dayparts.Part) (map[string]*float64, map[string]*float64, map[string]*float64) {
	return changeFailureRateFigures(measures.FoldChangeFailureRate(parts))
}

func (*deliveryProvider) TimeToRestore(parts []dayparts.Part) map[string]*float64 {
	return map[string]*float64{"median": measures.FoldTimeToRestore(parts).MedianMinutes}
}

func (*deliveryProvider) Timing(parts []dayparts.Part) map[string]*float64 {
	stats := blankFigures("n", "median", "p90", "success", "failure", "cancelled", "success_rate")
	if hasSeries(parts, measures.SeriesMinutes) {
		cell := measures.FoldTiming(parts)
		stats["n"], stats["median"], stats["p90"] = new(float64(cell.N)), cell.MedianMinutes, cell.P90Minutes
		stats["success"], stats["failure"], stats["cancelled"] = new(float64(cell.Success)), new(float64(cell.Failure)), new(float64(cell.Cancelled))
		stats["success_rate"] = cell.SuccessRate
	}
	return stats
}

type leadTimeView struct{ cell *measures.LeadTimeCell }

func LeadTime(cell *measures.LeadTimeCell) ports.LeadTime { return leadTimeView{cell: cell} }

func (v leadTimeView) Statistics() map[string]*float64 {
	return leadTimeFigures(v.cell.N, v.cell.MedianMinutes, v.cell.P90Minutes, v.cell.MaxMinutes)
}

type resultView struct{ result *measures.Result }

func Result(result *measures.Result) ports.DeliveryResult { return resultView{result: result} }

func (v resultView) DeployFrequency() map[string]*float64 {
	return deployFrequencyFigures(&v.result.DeployFrequency)
}
func (v resultView) DeployRunSuccess() map[string]*float64 {
	return deployRunSuccessFigures(&v.result.DeployRunSuccess)
}
func (v resultView) ChangeFailureRate() (map[string]*float64, map[string]*float64, map[string]*float64) {
	return changeFailureRateFigures(v.result.ChangeFailureRate)
}
func (v resultView) MergeToProduction() map[string]*float64 {
	spread := &v.result.LeadTime.MergeToProduction
	return leadTimeFigures(spread.N, spread.MedianMinutes, spread.P90Minutes, spread.MaxMinutes)
}
func (v resultView) OpenedToMerge() map[string]*float64 {
	spread := &v.result.LeadTime.OpenedToMerge
	return leadTimeFigures(spread.N, spread.MedianMinutes, spread.P90Minutes, spread.MaxMinutes)
}
