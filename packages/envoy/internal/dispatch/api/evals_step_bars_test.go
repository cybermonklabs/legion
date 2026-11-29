package api

import (
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// TestTheBarOfARoleTheDeploymentDefinesIsCountedAndStated (dispatch://INFRA-2918): over a Legion
// history whose observed implemented children each stand at a step of `checker`, a role the
// deployment defines, for their last two hours (legionseed.Spec.DeploymentStep), the refresher
// registers the checker's bar in legion-phase-time's three cuts, each a listed headline series of
// hours folded as a quantile, as the seven bars' are. Over a window that starts a day before the
// first day a checker row is stored, which the day rows answer, and over the week before the
// history's end, which the stored figures answer, the list read and the eval's own read answer the
// checker's bar beside the seven, its first day the no-role bar's; every bar, and idle_share, is
// what main's metrics fold of the window's finished issues (metrics.PhaseTimeDay,
// metrics.FoldPhaseTime), so the bars the eval answers add up to the work hours of the window's
// issues; and the checker's bar, drawn by role alone as the seven are, answers no days on the list
// read and its days on the eval's own read. In the items read, the bars the eval answers add up to
// each issue's work hours.
func TestTheBarOfARoleTheDeploymentDefinesIsCountedAndStated(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	// The oldest tree, a day before the next and unseen by the sampler, records no step: its first
	// issues finish a UTC day before the next tree's checker does, so the first window below starts
	// before the checker's first row. The trees span ten days, so the week before the history's end
	// is a range the stored figures answer.
	now := time.Date(2026, 11, 11, 2, 0, 0, 0, time.UTC)
	history := legiontest.Seed(t, database.Pool, legionseed.Spec{
		Project: "STEP", Trees: 8, Now: now, Spacing: 24 * time.Hour, Unobserved: 1, DeploymentStep: true,
	})
	project := history.Project
	storeLegionFacts(t, database, project, now)
	refreshEvalDays(t, evals.New(database, deps.Docs, deps.Events, deps.Attributor), database, now)
	phaseID := evals.EvalID(project, evals.SlugLegionPhaseTime)
	const role = "checker"

	for _, cut := range metrics.Cuts {
		name := metrics.CutSeries(role, cut)
		var series, unit, seriesRole, agg string
		var listed, primary bool
		if err := database.Pool.QueryRow(ctx, `
			select series, unit, role, agg, listed, is_primary from eval_series_current where eval_id = $1 and series = $2
		`, phaseID, name).Scan(&series, &unit, &seriesRole, &agg, &listed, &primary); err != nil {
			t.Fatalf("%s holds no series %s after the refresher wrote the checker's rows: %v", phaseID, name, err)
		}
		if unit != "hours" || seriesRole != evals.RoleHeadline || agg != evals.AggQuantile || !listed || primary {
			t.Errorf("%s's %s is a %s series of %q folded by %s, listed %t and primary %t; want a listed headline series of hours folded by %s, not primary, as the seven bars' are",
				phaseID, name, seriesRole, unit, agg, listed, primary, evals.AggQuantile)
		}
	}

	var first, checkerFirst time.Time
	if err := database.Pool.QueryRow(ctx, `
		select min(day), min(day) filter (where series = $2) from eval_days where eval_id = $1 and repo = ''
	`, phaseID, role).Scan(&first, &checkerFirst); err != nil {
		t.Fatalf("read the first days of %s: %v", phaseID, err)
	}
	if !checkerFirst.After(first) {
		t.Fatalf("the checker's first row is on %s and the eval's on %s, so no window starts before the checker's row", checkerFirst.Format(time.DateOnly), first.Format(time.DateOnly))
	}
	end := measures.Midnight(now).AddDate(0, 0, 1)
	whole, week := evals.Range{From: first.UTC(), To: end}, evals.Range{From: end.AddDate(0, 0, -7), To: end}
	if built := figuresBuiltOf(t, database.Pool, []string{project}); !evals.FiguresOffered(nil, week, nil) || built[project].Before(week.To) {
		t.Fatalf("%s's figures stand built through %v, so no read of the week before %s reads them", project, built[project], end.Format(time.DateOnly))
	}
	near := func(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) <= 1e-6 }
	for _, window := range []evals.Range{whole, week} {
		days := fmt.Sprintf("%s..%s", window.From.Format(time.DateOnly), window.To.Format(time.DateOnly))
		query := url.Values{"from": {window.From.Format(time.RFC3339)}, "to": {window.To.Format(time.RFC3339)}, "limit": {"200"}}
		list := findEval(t, evalGet[evalListResponse](t, handler, "/api/v1/projects/"+project+"/evals?"+query.Encode()).Items, project, evals.SlugLegionPhaseTime)
		detail := evalGet[evalDetailResponse](t, handler, "/api/v1/projects/"+project+"/evals/"+evals.SlugLegionPhaseTime+"?"+query.Encode())
		if len(detail.Items) == 0 {
			t.Fatalf("the own read of %s over %s answers no version", evals.SlugLegionPhaseTime, days)
		}
		own := detail.Items[0].evalItem

		// Main's metrics over the window's finished issues: each day's parts built from that day's
		// stored facts as of its end, as the refresher builds them, folded over every day at once.
		var parts []measures.DayPart
		work := 0.0
		for day := window.From; day.Before(window.To); day = day.AddDate(0, 0, 1) {
			closed, err := legionfacts.ReadClosedIn(ctx, database.Pool, project, day, day.AddDate(0, 0, 1), day.AddDate(0, 0, 1))
			if err != nil {
				t.Fatalf("read the issues of %s that closed on %s: %v", project, day.Format(time.DateOnly), err)
			}
			facts := make([]metrics.IssueFacts, len(closed))
			for i, row := range closed {
				facts[i] = row.IssueFacts
				work += row.WorkHours
			}
			if len(facts) > 0 {
				parts = append(parts, metrics.PhaseTimeDay(day, facts)...)
			}
		}
		folded := metrics.FoldPhaseTime(parts, metrics.ScopeAll)
		if folded == nil || folded.Bars[role].Issues == 0 {
			t.Fatalf("main's metrics fold no checker bar over %s, so there is nothing to compare", days)
		}

		for read, item := range map[string]evalItem{"the list read": list, "the own read": own} {
			what := read + " of " + days
			stated := map[string]evals.SeriesValues{}
			answered := 0.0
			for _, series := range item.Series {
				name := series.Series.Series
				if strings.Contains(name, ":") {
					continue
				}
				stated[name] = series
				if hours := series.Window["hours"]; hours != nil {
					answered += *hours
				}
			}
			if len(stated) != len(folded.Bars) {
				t.Errorf("%s answers the bars %v of every issue, and main's metrics fold %d", what, slices.Sorted(maps.Keys(stated)), len(folded.Bars))
			}
			for bar, want := range folded.Bars {
				got, held := stated[bar]
				if !held {
					t.Errorf("%s answers no bar %s, which main's metrics fold with %g hours on %d issues", what, bar, want.Hours, want.Issues)
					continue
				}
				figures := got.Window
				if !near(figures["hours"], want.Hours) || !near(figures["n"], float64(want.N)) || !near(figures["issues"], float64(want.Issues)) ||
					(want.MedianPerIssue == nil) != (figures["median_per_issue"] == nil) || (want.MedianPerIssue != nil && !near(figures["median_per_issue"], *want.MedianPerIssue)) {
					t.Errorf("%s answers bar %s with hours %s, n %s, issues %s and median_per_issue %s; main's metrics fold %g, %d, %d and %s",
						what, bar, showFigure(figures["hours"]), showFigure(figures["n"]), showFigure(figures["issues"]), showFigure(figures["median_per_issue"]),
						want.Hours, want.N, want.Issues, showFigure(want.MedianPerIssue))
				}
				if folded.IdleShare == nil || !near(figures["idle_share"], *folded.IdleShare) {
					t.Errorf("%s answers bar %s with idle_share %s; main's metrics fold %s", what, bar, showFigure(figures["idle_share"]), showFigure(folded.IdleShare))
				}
			}
			if math.Abs(answered-work) > 1e-6 {
				t.Errorf("the bars %s answers hold %g hours, and the window's finished issues worked %g", what, answered, work)
			}
			checker := stated[role]
			if checker.DataSince == nil || stated["no_role"].DataSince == nil || *checker.DataSince != *stated["no_role"].DataSince {
				t.Errorf("%s answers the checker's bar from %s and the no-role bar from %s, want one first day: the fold counts every finished issue on each bar",
					what, mustJSON(t, checker.DataSince), mustJSON(t, stated["no_role"].DataSince))
			}
			t.Logf("%s: %d bars holding %g hours, the checker's %s, idle_share %s", what, len(stated), answered, showFigure(checker.Window["hours"]), showFigure(checker.Window["idle_share"]))
		}
		if points := seriesValues(t, list, role).Days; points == nil || len(points) != 0 {
			t.Errorf("the list read of %s answers the checker's bar %d days (null: %t), want [], as it answers every bar drawn by role", days, len(points), points == nil)
		}
		if points := seriesValues(t, own, role).Days; len(points) == 0 {
			t.Errorf("the own read of %s answers the checker's bar no day, want the days that hold a row of it", days)
		}
	}
	query := url.Values{"from": {whole.From.Format(time.RFC3339)}, "to": {whole.To.Format(time.RFC3339)}, "limit": {"200"}}
	list := findEval(t, evalGet[evalListResponse](t, handler, "/api/v1/projects/"+project+"/evals?"+query.Encode()).Items, project, evals.SlugLegionPhaseTime)
	work, checked := 0.0, 0

	// Issue by issue, the bars the eval answers add up to the issue's work hours.
	items := evalGet[evalItemsResponse](t, handler, "/api/v1/projects/"+project+"/evals/"+evals.SlugLegionPhaseTime+"/items?row_kind=issue&"+query.Encode())
	for _, row := range items.Items {
		hours, timed := row.Cols[legionfacts.ColumnWorkHours].(float64)
		if row.Range != "window" || !timed {
			continue
		}
		bars := 0.0
		for _, series := range list.Series {
			if name := series.Series.Series; !strings.Contains(name, ":") {
				if value, held := row.Cols[legionfacts.ColumnBarPrefix+name].(float64); held {
					bars += value
				}
			}
		}
		if math.Abs(bars-hours) > 1e-6 {
			t.Errorf("%s worked %g hours, and the bars the eval answers hold %g of them", row.RowKey, hours, bars)
		}
		work += hours
		checked++
	}
	if checked == 0 {
		t.Fatal("the items read answers no issue of the window with its work hours, so no issue's bars were added up")
	}
	t.Logf("%d issues' bars add up to their work hours, %g hours in all", checked, work)
}
