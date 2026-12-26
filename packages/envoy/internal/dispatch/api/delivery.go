package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/poolguard"
)

const defaultDeliveryWindow = 7 * 24 * time.Hour

const maxDeliveryWindow = 3 * 28 * 24 * time.Hour

var deliveryFacets = []string{"repo", "parent_agent", "session", "issue", "priority", "component", "author", "rework", "deployed"}

var deliveryColorFacets = []string{"repo", "author", "priority", "component", "parent_agent"}

const (
	deliveryNoIssue     = "__no_issue__"
	deliveryNoPriority  = "__no_priority__"
	deliveryNoComponent = "__no_component__"
	deliveryNoSession   = "__no_session__"
)

const (
	deliveryReworkValue  = "value"
	deliveryReworkRework = "rework"
)

var deliveryPrioritySelection = regexp.MustCompile(`^[pP]?([0-3])$`)

func parseDeliveryWindow(query url.Values) (from, to time.Time, err error) {
	if to, err = parseOptionalRFC3339(query, "to", time.Now().UTC()); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if from, err = parseOptionalRFC3339(query, "from", to.Add(-defaultDeliveryWindow)); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, errors.New("from must be before to")
	}
	if to.Sub(from) > maxDeliveryWindow {
		return time.Time{}, time.Time{}, errors.New("from..to must not span more than 84 days")
	}
	return from, to, nil
}

func parseOptionalRFC3339(query url.Values, name string, fallback time.Time) (time.Time, error) {
	if !query.Has(name) {
		return fallback, nil
	}
	return parseRFC3339(name, query.Get(name))
}

func parseRFC3339(name, text string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(text))
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC3339 timestamp", name)
	}
	return parsed, nil
}

func parseOptionalWindow(query url.Values) (from, to *time.Time, err error) {
	return parseWindow(windowBound{name: "from", text: query.Get("from")}, windowBound{name: "to", text: query.Get("to")})
}

type windowBound struct{ name, text string }

func parseWindow(sinceBound, untilBound windowBound) (since, until *time.Time, err error) {
	if since, err = sinceBound.parsed(); err != nil {
		return nil, nil, err
	}
	if until, err = untilBound.parsed(); err != nil {
		return nil, nil, err
	}
	if since != nil && until != nil && !since.Before(*until) {
		return nil, nil, fmt.Errorf("%s must be before %s", sinceBound.name, untilBound.name)
	}
	return since, until, nil
}

func (bound windowBound) parsed() (*time.Time, error) {
	if strings.TrimSpace(bound.text) == "" {
		return nil, nil
	}
	parsed, err := parseRFC3339(bound.name, bound.text)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

func (s *server) deliverySettings(w http.ResponseWriter, r *http.Request) (delivery.DeliverySettings, bool) {
	settings, err := delivery.GetSettings(r.Context(), s.deps.Store.Pool)
	if err != nil {
		if errors.Is(err, delivery.ErrNoSettings) {
			writeError(w, r, apicode.DeliveryNotConfigured, deliveryNotConfigured(requestAPIVersion(r)))
			return delivery.DeliverySettings{}, false
		}
		s.writeHandlerError(w, r, err)
		return delivery.DeliverySettings{}, false
	}
	if settings.LastError != nil && viewerHidesRows(r.Context()) {
		settings.LastError = new(*settings.LastError)
		if err := projectRelationshipText(r.Context(), s.deps.Store.Pool, settings.LastError); err != nil {
			s.writeHandlerError(w, r, err)
			return delivery.DeliverySettings{}, false
		}
	}
	return settings, true
}

func deliveryNotConfigured(version apiVersion) string {
	return "delivery is not configured; set delivery_settings through PUT " + versionPrefix(version) + "/settings/delivery"
}

func (s *server) getDeliveryTimeline(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	from, to, err := parseDeliveryWindow(query)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	settings, ok := s.deliverySettings(w, r)
	if !ok {
		return
	}
	population, err := s.readDeliveryPopulation(r.Context(), settings, from, to, query, true)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	population, err = s.projectDeliverySelection(r.Context(), population)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := s.projectDeliveryTimeline(r.Context(), deliveryTimelineCompute(settings, population, from, to, s.clock().Now().UTC()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func deliveryTimelineCompute(settings delivery.DeliverySettings, pop deliveryPopulation, from, to, now time.Time) deliveryTimelineWithMeasures {
	derived := pop.derive(settings)

	prViews := make([]delivery.DeliveryPRView, 0, len(derived.rows))
	for _, row := range derived.rows {
		if row.matches(derived.selection, "") {
			prViews = append(prViews, row.view)
		}
	}

	waitingViews := make([]delivery.DeliveryWaitingPRView, 0, len(derived.waiting))
	for _, waiting := range derived.waiting {
		if waiting.row.matches(derived.selection, "") {
			waitingViews = append(waitingViews, waiting.view)
		}
	}

	runViews := make([]delivery.DeliveryRunView, 0, len(pop.applyRuns))
	for _, run := range pop.applyRuns {
		if run.StartedAt.Before(from) || !run.StartedAt.Before(to) {
			continue
		}
		jobs := pop.jobsByRun[run.RunID]
		shipped := derived.shipped[run.RunID]
		if shipped == nil {
			shipped = []delivery.DeliveryShippedPRView{}
		}
		runViews = append(runViews, delivery.DeliveryRunView{
			ID: run.RunID, URL: run.URL, HeadSHA: run.HeadSHA, HeadAt: run.HeadCommitAt,
			StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, Conclusion: run.Conclusion,
			Production:     deliveryProductionView(jobs, settings.Production()),
			FailedJobs:     deliveryJobViews(delivery.FailedJobs(jobs)),
			RootFailingJob: deliveryJobView(delivery.RootFailingJob(jobs)),
			PRs:            shipped,
		})
	}
	slices.SortFunc(runViews, func(a, b delivery.DeliveryRunView) int {
		return cmp.Or(a.HeadAt.Compare(b.HeadAt), cmp.Compare(a.ID, b.ID))
	})

	return deliveryTimelineWithMeasures{
		DeliveryTimelineResponse: delivery.DeliveryTimelineResponse{
			Window:          delivery.DeliveryWindowView{From: from, To: to},
			PRs:             prViews,
			Waiting:         waitingViews,
			Runs:            runViews,
			FacetCounts:     deliveryFacetCounts(derived.rows, derived.selection),
			ColorCounts:     deliveryColorCounts(derived.rows),
			Components:      derived.components,
			IssueTitles:     derived.issueTitles,
			Freshness:       derived.freshness,
			SessionGroups:   pop.groups,
			SessionTitles:   derived.sessionTitles,
			SessionPRCounts: derived.sessionPRCounts,
		},
		Measures: deliveryMeasuresOver(settings, pop, derived, from, to, now),
	}
}

type deliveryTimelineWithMeasures struct {
	delivery.DeliveryTimelineResponse
	Measures deliveryMeasuresResponse `json:"measures"`
}

type deliveryPopulation struct {
	query         url.Values
	prs           []delivery.DeliveryPullRequest
	withWaiting   bool
	waiting       []delivery.DeliveryPullRequest
	applyRuns     []delivery.DeliveryRun
	jobsByRun     map[int64][]delivery.DeliveryRunJob
	windowRuns    []delivery.DeliveryRun
	windowJobs    map[int64][]delivery.DeliveryRunJob
	windowShipped map[int64]int
	deployedRepos map[string]bool
	unownedP0     []delivery.UnownedIssue
	groups        []delivery.SessionGroup
	titles        map[string]string
	hiddenParent  map[delivery.PullRequestKey]bool
	issues        map[string]deliveryIssue
	components    map[string]delivery.DeliveryComponentView
	unfetchable   int
}

func (p deliveryPopulation) labeled() bool {
	return p.withWaiting || parseDeliverySelection(p.query, nil).selects()
}

type deliveryDerived struct {
	rows            []deliveryRow
	shipped         map[int64][]delivery.DeliveryShippedPRView
	selection       deliverySelection
	waiting         []deliveryWaitingRow
	components      map[string]delivery.DeliveryComponentView
	issueTitles     map[string]string
	sessionTitles   map[string]string
	sessionPRCounts map[string]int
	freshness       delivery.DeliveryFreshnessView
}

type deliveryWaitingRow struct {
	row  deliveryRow
	view delivery.DeliveryWaitingPRView
}

func (s *server) readDeliveryPopulation(ctx context.Context, settings delivery.DeliverySettings, from, to time.Time, query url.Values, withWaiting bool) (deliveryPopulation, error) {
	return s.readDeliveryRows(ctx, settings, from, to, query, withWaiting, true)
}

func (s *server) readDeliveryRows(ctx context.Context, settings delivery.DeliverySettings, from, to time.Time, query url.Values, withWaiting, withMeasures bool) (deliveryPopulation, error) {
	pool := s.deps.Store.Pool
	pop := deliveryPopulation{query: query, withWaiting: withWaiting, jobsByRun: map[int64][]delivery.DeliveryRunJob{}, windowJobs: map[int64][]delivery.DeliveryRunJob{}}

	var deploys delivery.Deploys
	independent := []func(ctx context.Context) error{
		func(ctx context.Context) error {
			merged, window, err := delivery.ReadWindowRows(ctx, pool, settings, from, to, withWaiting, withMeasures)
			pop.prs, pop.applyRuns, pop.jobsByRun, deploys = merged.PullRequests, merged.ApplyRuns, merged.ApplyJobs, window
			return err
		},
		func(ctx context.Context) (err error) {
			pop.unfetchable, err = delivery.CountUnfetchablePullRequests(ctx, pool)
			return err
		},
		func(ctx context.Context) (err error) {
			pop.deployedRepos, err = delivery.ReadDeployedRepositories(ctx, pool)
			return err
		},
		func(ctx context.Context) (err error) {
			pop.groups, err = delivery.ListSessionGroups(ctx, pool)
			return err
		},
	}
	if withMeasures {
		independent = append(independent, func(ctx context.Context) (err error) {
			pop.unownedP0, err = delivery.ListUnownedP0(ctx, pool, "")
			return err
		})
	}
	if withWaiting {
		independent = append(independent, func(ctx context.Context) (err error) {
			pop.waiting, err = delivery.ListPullRequestsWaitingAt(ctx, pool, settings.DeployRepo, from)
			return err
		})
	}
	if err := poolguard.ReadSideBySide(ctx, independent...); err != nil {
		return deliveryPopulation{}, err
	}
	if err := s.projectDeliveryRows(ctx, &pop); err != nil {
		return deliveryPopulation{}, err
	}
	if withMeasures {
		pop.windowRuns, pop.windowJobs = deploys.Started.Runs, deploys.Started.Jobs
		shipped := deploys.ShippedBy(pop.prs)
		pop.windowShipped = make(map[int64]int, len(shipped))
		for runID, prs := range shipped {
			pop.windowShipped[runID] = len(prs)
		}
	}
	s.productionApplies(ctx, pop.applyRuns, pop.jobsByRun, settings.Production())
	s.productionApplies(ctx, pop.windowRuns, pop.windowJobs, settings.Production())

	if !pop.labeled() {
		return pop, nil
	}
	sessionIDs := []string{}
	issueKeys := []string{}
	for _, pr := range pop.prs {
		sessionIDs = append(sessionIDs, pr.Sessions...)
		if pr.IssueKey != nil {
			issueKeys = append(issueKeys, *pr.IssueKey)
		}
	}
	for _, pr := range pop.waiting {
		sessionIDs = append(sessionIDs, pr.Sessions...)
		if pr.IssueKey != nil {
			issueKeys = append(issueKeys, *pr.IssueKey)
		}
	}
	var err error
	if pop.titles, err = delivery.ResolveSessionTitles(ctx, pool, sessionIDs); err != nil {
		return deliveryPopulation{}, err
	}
	if pop.issues, err = s.deliveryIssueFacts(ctx, issueKeys); err != nil {
		return deliveryPopulation{}, err
	}
	if pop.components, err = s.deliveryComponents(ctx, deliveryIssueProjects(pop.issues)); err != nil {
		return deliveryPopulation{}, err
	}
	return pop, nil
}

func deliveryIssueProjects(issues map[string]deliveryIssue) []string {
	projects := []string{}
	for _, issue := range issues {
		if !slices.Contains(projects, issue.project) {
			projects = append(projects, issue.project)
		}
	}
	return projects
}

func (p deliveryPopulation) derive(settings delivery.DeliverySettings) deliveryDerived {
	parentAgents := delivery.NewParentAgents(p.groups, p.titles)
	sessionTitles := map[string]string{}
	sessionPRCounts := map[string]int{}
	issueTitles := map[string]string{}
	projects := map[string]bool{}
	nameIssue := func(pr delivery.DeliveryPullRequest) {
		if pr.IssueKey == nil {
			return
		}
		if issue, found := p.issues[*pr.IssueKey]; found {
			issueTitles[*pr.IssueKey] = issue.title
			projects[issue.project] = true
		}
	}
	for _, pr := range p.prs {
		nameIssue(pr)
		if len(pr.Sessions) == 0 || p.hiddenParent[delivery.PullRequestKey{Repo: pr.Repo, Number: pr.Number}] {
			continue
		}
		first := pr.Sessions[0]
		sessionPRCounts[first]++
		sessionTitles[first] = delivery.SessionTitle(p.titles, first)
	}
	for _, pr := range p.waiting {
		nameIssue(pr)
	}
	components := map[string]delivery.DeliveryComponentView{}
	for key, component := range p.components {
		if project, _, _ := strings.Cut(key, "/"); projects[project] {
			components[key] = component
		}
	}

	viewOf := func(pr delivery.DeliveryPullRequest) delivery.DeliveryPRView {
		view := delivery.DeliveryPRView{
			ID: pr.Repo + "#" + strconv.Itoa(pr.Number), Repo: pr.Repo, Number: pr.Number, Title: pr.Title, URL: pr.URL,
			Author: pr.Author, CreatedAt: pr.CreatedAt, MergedAt: pr.MergedAt, FirstCommitAt: pr.FirstCommitAt,
			Additions: pr.Additions, Deletions: pr.Deletions, Partial: pr.Partial, Rework: pr.Rework,
			Issue: pr.IssueKey, Components: []string{}, Sessions: pr.Sessions,
			DeployedStatus:    delivery.ComputeDeployedStatus(pr, settings.DeployRepo, p.deployedRepos),
			UnfetchableReason: pr.UnfetchableReason,
			LeadTimed:         new(pr.Deploy != nil && pr.Deploy.LeadTimed),
		}
		if pr.Deploy != nil {
			deployedAt := pr.Deploy.DeployedAt
			view.DeployRun, view.DeployedAt = pr.Deploy.RunID, &deployedAt
		}
		if pr.IssueKey != nil {
			if issue, found := p.issues[*pr.IssueKey]; found {
				view.IssueTitle = &issue.title
				view.Components = issue.components
				if issue.resolvedPriority != nil {
					label := "P" + strconv.Itoa(*issue.resolvedPriority)
					view.Priority, view.PriorityFrom = &label, issue.priorityFrom
				}
			}
		}
		if len(pr.Sessions) > 0 && !p.hiddenParent[delivery.PullRequestKey{Repo: pr.Repo, Number: pr.Number}] {
			agent := parentAgents.Value(pr.Sessions[0])
			view.ParentAgent = &agent
		}
		return view
	}

	rows := make([]deliveryRow, 0, len(p.prs))
	shipped := map[int64][]delivery.DeliveryShippedPRView{}
	for _, pr := range p.prs {
		view := viewOf(pr)
		if view.DeployRun != nil {
			shipped[*view.DeployRun] = append(shipped[*view.DeployRun], delivery.DeliveryShippedPRView{ID: view.ID, Title: view.Title})
		}
		rows = append(rows, newDeliveryRow(view))
	}

	waitingRows := make([]deliveryWaitingRow, 0, len(p.waiting))
	for _, pr := range p.waiting {
		view := viewOf(pr)
		waitingRows = append(waitingRows, deliveryWaitingRow{
			row:  newDeliveryRow(view),
			view: delivery.DeliveryWaitingPRView{MergedAt: *pr.MergedAt, DeployedAt: view.DeployedAt},
		})
	}

	return deliveryDerived{
		rows:            rows,
		shipped:         shipped,
		selection:       parseDeliverySelection(p.query, components),
		waiting:         waitingRows,
		components:      components,
		issueTitles:     issueTitles,
		sessionTitles:   sessionTitles,
		sessionPRCounts: sessionPRCounts,
		freshness: delivery.DeliveryFreshnessView{
			LastEventAt: settings.LastEventAt, LastReconcileAt: settings.LastReconcileAt, LastError: settings.LastError,
			UnfetchableCount: p.unfetchable,
		},
	}
}

func (p deliveryPopulation) narrowedTo(settings delivery.DeliverySettings, from time.Time) deliveryPopulation {
	narrowed := p
	narrowed.prs = make([]delivery.DeliveryPullRequest, 0, len(p.prs))
	var left []delivery.DeliveryPullRequest
	for _, pr := range p.prs {
		if pr.MergedAt.Before(from) {
			left = append(left, pr)
			continue
		}
		narrowed.prs = append(narrowed.prs, pr)
	}
	narrowed.applyRuns, narrowed.jobsByRun = runsWhere(p.applyRuns, p.jobsByRun, func(run delivery.DeliveryRun) bool { return !run.Created().Before(from) })
	narrowed.windowRuns, narrowed.windowJobs = runsWhere(p.windowRuns, p.windowJobs, func(run delivery.DeliveryRun) bool { return !run.StartedAt.Before(from) })
	if !p.withWaiting {
		return narrowed
	}
	waitsAt := func(pr delivery.DeliveryPullRequest) bool {
		return pr.Deploy == nil || !pr.Deploy.DeployedAt.Before(from)
	}
	narrowed.waiting = make([]delivery.DeliveryPullRequest, 0, len(p.waiting)+len(left))
	for _, waiting := range p.waiting {
		if waitsAt(waiting) {
			narrowed.waiting = append(narrowed.waiting, waiting)
		}
	}
	for _, pr := range left {
		if strings.EqualFold(pr.Repo, settings.DeployRepo) && waitsAt(pr) {
			narrowed.waiting = append(narrowed.waiting, pr)
		}
	}
	return narrowed
}

func runsWhere(runs []delivery.DeliveryRun, jobs map[int64][]delivery.DeliveryRunJob, keep func(delivery.DeliveryRun) bool) ([]delivery.DeliveryRun, map[int64][]delivery.DeliveryRunJob) {
	kept := make([]delivery.DeliveryRun, 0, len(runs))
	keptJobs := make(map[int64][]delivery.DeliveryRunJob, len(runs))
	for _, run := range runs {
		if !keep(run) {
			continue
		}
		kept = append(kept, run)
		if runJobs, ok := jobs[run.RunID]; ok {
			keptJobs[run.RunID] = runJobs
		}
	}
	return kept, keptJobs
}

func nextExpiry(pop deliveryPopulation, n time.Duration, now time.Time) time.Time {
	next := nextUTCMidnight(now)
	consider := func(leaves time.Time) {
		if at := leaves.Add(n).Add(time.Nanosecond); at.After(now) && at.Before(next) {
			next = at
		}
	}
	for _, pr := range pop.prs {
		consider(*pr.MergedAt)
	}
	for _, run := range pop.applyRuns {
		consider(run.Created())
		consider(run.StartedAt)
	}
	for _, run := range pop.windowRuns {
		consider(run.StartedAt)
	}
	for _, waiting := range pop.waiting {
		if waiting.Deploy != nil {
			consider(waiting.Deploy.DeployedAt)
		}
	}
	return next
}

func nextUTCMidnight(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
}

func (s *server) getDeliveryRun(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	runID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || runID < 1 {
		writeError(w, r, apicode.RunIDInput, "run id must be a positive integer")
		return
	}
	settings, ok := s.deliverySettings(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	pool := s.deps.Store.Pool
	run, err := delivery.ScanRun(pool.QueryRow(ctx, `select `+delivery.RunColumns+` from delivery_runs where repo = $1 and run_id = $2`, settings.DeployRepo, runID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, r, apicode.DeployRunNotFound, "no run "+strconv.FormatInt(runID, 10)+" of "+settings.DeployRepo)
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	jobs, err := delivery.ListRunJobs(ctx, pool, settings.DeployRepo, runID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	views := make([]delivery.DeliveryRunJobDetailView, len(jobs))
	for i, job := range jobs {
		views[i] = delivery.DeliveryRunJobDetailView{Name: job.Name, StartedAt: job.StartedAt, CompletedAt: job.CompletedAt, Conclusion: job.Conclusion}
	}
	var texts []*string
	for i := range views {
		texts = append(texts, &views[i].Name)
	}
	if err := projectRelationshipText(ctx, pool, texts...); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, delivery.DeliveryRunDetailView{ID: run.RunID, URL: run.URL, Jobs: views})
}

func deliveryJobViews(jobs []delivery.DeliveryRunJob) []delivery.DeliveryRunJobView {
	views := make([]delivery.DeliveryRunJobView, len(jobs))
	for i, job := range jobs {
		views[i] = delivery.DeliveryRunJobView{Name: job.Name, CompletedAt: job.CompletedAt}
	}
	return views
}

func deliveryJobView(job *delivery.DeliveryRunJob) *delivery.DeliveryRunJobView {
	if job == nil {
		return nil
	}
	return &delivery.DeliveryRunJobView{Name: job.Name, CompletedAt: job.CompletedAt}
}

func deliveryProductionView(jobs []delivery.DeliveryRunJob, production delivery.Production) *delivery.DeliveryRunProductionView {
	job := production.Job(jobs)
	if job == nil {
		return nil
	}
	return &delivery.DeliveryRunProductionView{Conclusion: production.Conclusion(*job), CompletedAt: job.CompletedAt}
}

func (s *server) productionApplies(ctx context.Context, runs []delivery.DeliveryRun, jobsByRun map[int64][]delivery.DeliveryRunJob, production delivery.Production) []delivery.Apply {
	judged := delivery.ProductionApplies(runs, jobsByRun, production)
	names := strings.Join(production.JobNames, "\x00")
	for _, missing := range judged.Unmatched {
		if !s.firstToWarn(ctx, warnedProductionRun{repo: missing.Run.Repo, runID: missing.Run.RunID, jobNames: names}, production.JobNames) {
			continue
		}
		attributes := []any{"repo", missing.Run.Repo, "run_id", missing.Run.RunID, "configured_job_names", production.JobNames}
		if jobs, err := delivery.ListRunJobs(ctx, s.deps.Store.Pool, missing.Run.Repo, missing.Run.RunID); err != nil {
			attributes = append(attributes, "job_names_seen", missing.JobNames, "job_names_read_error", err)
		} else {
			seen := make([]string, len(jobs))
			for i, job := range jobs {
				seen[i] = job.Name
			}
			attributes = append(attributes, "job_names_seen", seen)
		}
		s.log().Warn("dispatch delivery: a successfully concluded run has no job matching the configured production_job_names -- it will never count as a deploy", attributes...)
	}
	for _, run := range judged.StepMissing {
		key := warnedProductionRun{repo: run.Repo, runID: run.RunID, jobNames: names, applyStep: *production.ApplyStep}
		if !s.firstToWarn(ctx, key, production.JobNames) {
			continue
		}
		s.log().Warn("dispatch delivery: a run's production job succeeded but lists no step named the configured production_apply_step_name -- it will never count as a deploy",
			"repo", run.Repo, "run_id", run.RunID, "configured_job_names", production.JobNames, "configured_apply_step", *production.ApplyStep)
	}
	return judged.Applies
}

func (s *server) firstToWarn(ctx context.Context, key warnedProductionRun, jobNames []string) bool {
	if _, warned := s.warnedUnmatchedRuns.LoadOrStore(key, struct{}{}); warned {
		return false
	}
	err := s.deps.Store.Pool.QueryRow(ctx, `
		insert into delivery_run_warnings (repo, run_id, job_names, apply_step) values ($1, $2, $3, $4)
		on conflict do nothing
		returning true
	`, key.repo, key.runID, jobNames, key.applyStep).Scan(new(bool))
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.log().Warn("dispatch delivery: could not record a configuration warning for every process, so this process logs it whether or not another already has",
			"repo", key.repo, "run_id", key.runID, "error", err)
	}
	return true
}

type deliveryIssue struct {
	project          string
	title            string
	resolvedPriority *int
	priorityFrom     *string
	components       []string
}

var deliveryIssueFactsQuery = `
		with recursive subjects as (select i.key from issues i where i.key = any($1)),
		` + issueComponentsTerms + `,
		` + refs.IssuePriorityReadTerms(context.Background(), "subjects", "priority_resolved") + `
		select i.key, i.project_key, i.title, ` + refs.IssuePriorityColumns + `, coalesce(comp.ids, '{}'::text[])
		from issues i
		` + issueComponentsJoin + `
		` + refs.IssuePriorityJoin + `
		where i.key = any($1)
	`

func (s *server) deliveryIssueFacts(ctx context.Context, keys []string) (map[string]deliveryIssue, error) {
	issues := make(map[string]deliveryIssue, len(keys))
	if len(keys) == 0 {
		return issues, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, deliveryIssueFactsQuery, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var issue deliveryIssue
		var ids []string
		if err := rows.Scan(&key, &issue.project, &issue.title, &issue.resolvedPriority, &issue.priorityFrom, &ids); err != nil {
			return nil, err
		}
		issue.components = make([]string, len(ids))
		for i, id := range ids {
			issue.components[i] = deliveryComponentKey(issue.project, id)
		}
		issues[key] = issue
	}
	return issues, rows.Err()
}

func deliveryComponentKey(project, id string) string {
	return project + "/" + id
}

func (s *server) deliveryComponents(ctx context.Context, projects []string) (map[string]delivery.DeliveryComponentView, error) {
	components := map[string]delivery.DeliveryComponentView{}
	if len(projects) == 0 {
		return components, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select project_key, id, title, parent from components where project_key = any($1)`, projects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var project, id, title string
		var parent *string
		if err := rows.Scan(&project, &id, &title, &parent); err != nil {
			return nil, err
		}
		view := delivery.DeliveryComponentView{Title: title}
		if parent != nil {
			qualified := deliveryComponentKey(project, *parent)
			view.Parent = &qualified
		}
		components[deliveryComponentKey(project, id)] = view
	}
	return components, rows.Err()
}

type deliveryRow struct {
	view   delivery.DeliveryPRView
	values map[string][]string
	search string
}

func newDeliveryRow(view delivery.DeliveryPRView) deliveryRow {
	values := map[string][]string{
		"repo":     {view.Repo},
		"session":  view.Sessions,
		"issue":    {},
		"author":   {view.Author},
		"rework":   {deliveryReworkValue},
		"deployed": {string(view.DeployedStatus)},
	}
	if view.ParentAgent != nil {
		values["parent_agent"] = []string{*view.ParentAgent}
	} else {
		values["parent_agent"] = []string{deliveryNoSession}
	}
	if view.Rework {
		values["rework"] = []string{deliveryReworkRework}
	}
	switch {
	case view.Issue == nil:
		values["priority"] = []string{deliveryNoIssue}
		values["component"] = []string{deliveryNoIssue}
	default:
		values["issue"] = []string{*view.Issue}
		values["priority"] = []string{deliveryNoPriority}
		if view.Priority != nil {
			values["priority"] = []string{*view.Priority}
		}
		values["component"] = []string{deliveryNoComponent}
		if len(view.Components) > 0 {
			values["component"] = view.Components
		}
	}
	return deliveryRow{view: view, values: values, search: strings.ToLower(view.Title) + "\x00" + strings.ToLower(view.ID)}
}

type deliverySelection struct {
	facets map[string][]string
	search string
}

func (s deliverySelection) selects() bool {
	return s.search != "" || len(s.facets) > 0
}

func parseDeliverySelection(query url.Values, components map[string]delivery.DeliveryComponentView) deliverySelection {
	selection := deliverySelection{facets: map[string][]string{}, search: strings.ToLower(strings.TrimSpace(query.Get("q")))}
	for _, facet := range deliveryFacets {
		values := query[facet]
		if len(values) == 0 {
			continue
		}
		switch facet {
		case "priority":
			normalized := make([]string, len(values))
			for i, value := range values {
				normalized[i] = value
				if match := deliveryPrioritySelection.FindStringSubmatch(value); match != nil {
					normalized[i] = "P" + match[1]
				}
			}
			values = normalized
		case "component":
			values = deliveryComponentDescendants(components, values)
		}
		selection.facets[facet] = values
	}
	return selection
}

func deliveryComponentDescendants(components map[string]delivery.DeliveryComponentView, selected []string) []string {
	children := map[string][]string{}
	for id, component := range components {
		if component.Parent != nil {
			children[*component.Parent] = append(children[*component.Parent], id)
		}
	}
	expanded := []string{}
	stack := slices.Clone(selected)
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if slices.Contains(expanded, id) {
			continue
		}
		expanded = append(expanded, id)
		stack = append(stack, children[id]...)
	}
	return expanded
}

func (row deliveryRow) matches(selection deliverySelection, skip string) bool {
	if selection.search != "" && !strings.Contains(row.search, selection.search) {
		return false
	}
	for facet, selected := range selection.facets {
		if facet == skip {
			continue
		}
		if !slices.ContainsFunc(row.values[facet], func(value string) bool { return slices.Contains(selected, value) }) {
			return false
		}
	}
	return true
}

func deliveryFacetCounts(rows []deliveryRow, selection deliverySelection) map[string]map[string]int {
	counts := make(map[string]map[string]int, len(deliveryFacets))
	for _, facet := range deliveryFacets {
		counts[facet] = map[string]int{}
	}
	for _, row := range rows {
		for _, facet := range deliveryFacets {
			if !row.matches(selection, facet) {
				continue
			}
			for _, value := range row.values[facet] {
				counts[facet][value]++
			}
		}
	}
	return counts
}

func deliveryColorCounts(rows []deliveryRow) map[string]map[string]int {
	counts := make(map[string]map[string]int, len(deliveryColorFacets))
	for _, facet := range deliveryColorFacets {
		counts[facet] = map[string]int{}
	}
	for _, row := range rows {
		for _, facet := range deliveryColorFacets {
			counts[facet][row.values[facet][0]]++
		}
	}
	return counts
}
