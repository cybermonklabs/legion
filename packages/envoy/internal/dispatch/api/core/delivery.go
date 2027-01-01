package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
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
	if to, err = ParseOptionalRFC3339(query, "to", time.Now().UTC()); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if from, err = ParseOptionalRFC3339(query, "from", to.Add(-defaultDeliveryWindow)); err != nil {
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

func ParseOptionalRFC3339(query url.Values, name string, fallback time.Time) (time.Time, error) {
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

func ParseOptionalWindow(query url.Values) (from, to *time.Time, err error) {
	return ParseWindow(WindowBound{Name: "from", Text: query.Get("from")}, WindowBound{Name: "to", Text: query.Get("to")})
}

type WindowBound struct {
	Name, Text string `json:"-" dispatch:"private"`
}

func ParseWindow(sinceBound, untilBound WindowBound) (since, until *time.Time, err error) {
	if since, err = sinceBound.parsed(); err != nil {
		return nil, nil, err
	}
	if until, err = untilBound.parsed(); err != nil {
		return nil, nil, err
	}
	if since != nil && until != nil && !since.Before(*until) {
		return nil, nil, fmt.Errorf("%s must be before %s", sinceBound.Name, untilBound.Name)
	}
	return since, until, nil
}

func (bound WindowBound) parsed() (*time.Time, error) {
	if strings.TrimSpace(bound.Text) == "" {
		return nil, nil
	}
	parsed, err := parseRFC3339(bound.Name, bound.Text)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

const deliveryNotConfigured = "delivery is not configured; set delivery_settings through PUT /api/v2/settings/delivery"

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
	issues        map[string]deliveryIssue
	components    map[string]delivery.DeliveryComponentView
	unfetchable   unfetchableCount
	missesProject bool
	seenSessions  map[string]bool
}

type unfetchableCount struct {
	count, seen int
	read        int64
}

type unfetchableCounter struct {
	reads atomic.Int64
}

func (c *unfetchableCounter) count(ctx context.Context, pool *store.Pool) (unfetchableCount, error) {
	read := c.reads.Add(1)
	count, err := delivery.CountUnfetchablePullRequests(ctx, pool)
	if err != nil {
		return unfetchableCount{}, err
	}
	return unfetchableCount{count: count, seen: count, read: read}, nil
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

func (s *Server) ReadDeliveryPopulation(ctx context.Context, settings delivery.DeliverySettings, from, to time.Time, query url.Values, withWaiting bool) (deliveryPopulation, error) {
	return s.readDeliveryRows(ctx, settings, from, to, query, withWaiting, true)
}

func (s *Server) readDeliveryRows(ctx context.Context, settings delivery.DeliverySettings, from, to time.Time, query url.Values, withWaiting, withMeasures bool) (deliveryPopulation, error) {
	pool := s.Deps.Store.Pool
	pop := deliveryPopulation{query: query, withWaiting: withWaiting, jobsByRun: map[int64][]delivery.DeliveryRunJob{}, windowJobs: map[int64][]delivery.DeliveryRunJob{}}

	var deploys delivery.Deploys
	independent := []func(ctx context.Context) error{
		func(ctx context.Context) error {
			merged, window, err := delivery.ReadWindowRows(ctx, pool, settings, from, to, withWaiting, withMeasures)
			pop.prs, pop.applyRuns, pop.jobsByRun, deploys = merged.PullRequests, merged.ApplyRuns, merged.ApplyJobs, window
			return err
		},
		func(ctx context.Context) (err error) {
			pop.unfetchable, err = s.unfetchable.count(ctx, pool)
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
	viewer, held := ViewerFrom(ctx)
	if held && !access.SeesEveryRow(viewer) {
		independent = append(independent, func(ctx context.Context) (err error) {
			pop.missesProject, err = MissesProject(ctx, pool, viewer)
			return err
		})
	}
	if err := poolguard.ReadSideBySide(ctx, independent...); err != nil {
		return deliveryPopulation{}, err
	}
	if pop.missesProject {
		if err := pop.leaveOutUnseen(ctx, pool, viewer); err != nil {
			return deliveryPopulation{}, err
		}
	}
	if withMeasures {
		pop.windowRuns, pop.windowJobs = deploys.Started.Runs, deploys.Started.Jobs
		shipped := deploys.ShippedBy(pop.prs)
		pop.windowShipped = make(map[int64]int, len(shipped))
		for runID, prs := range shipped {
			pop.windowShipped[runID] = len(prs)
		}
	}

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
	if pop.issues, err = s.DeliveryIssueFacts(ctx, issueKeys); err != nil {
		return deliveryPopulation{}, err
	}
	if pop.components, err = s.deliveryComponents(ctx, deliveryIssueProjects(pop.issues)); err != nil {
		return deliveryPopulation{}, err
	}
	if pop.missesProject {
		if err := s.unnameUnseen(ctx, pool, &pop, viewer, sessionIDs); err != nil {
			return deliveryPopulation{}, err
		}
	}
	return pop, nil
}

func (p *deliveryPopulation) leaveOutUnseen(ctx context.Context, pool *store.Pool, viewer model.Viewer) error {
	unfetchable, err := delivery.ListUnfetchablePullRequests(ctx, pool)
	if err != nil {
		return err
	}
	numbers := map[string][]int{}
	var keys []string
	for _, pr := range slices.Concat(p.prs, p.waiting, unfetchable) {
		numbers[pr.Repo] = append(numbers[pr.Repo], pr.Number)
		keys = append(keys, issuesNamedBy(pr)...)
	}
	for _, issue := range p.unownedP0 {
		keys = append(keys, issue.Key)
	}
	sights := map[string]map[int]PullRequestSight{}
	for repository, asked := range numbers {
		if sights[repository], err = PullRequestSights(ctx, pool, viewer, repository, asked); err != nil {
			return err
		}
	}
	seen, err := SeenIssues(ctx, pool, keys)
	if err != nil {
		return err
	}
	unseen := func(pr delivery.DeliveryPullRequest) bool {
		return sights[pr.Repo][pr.Number].Hidden || slices.ContainsFunc(issuesNamedBy(pr), func(key string) bool { return !seen[key] })
	}
	p.prs, p.waiting = slices.DeleteFunc(p.prs, unseen), slices.DeleteFunc(p.waiting, unseen)
	p.unfetchable.seen = len(slices.DeleteFunc(unfetchable, unseen))
	p.unownedP0 = slices.DeleteFunc(p.unownedP0, func(issue delivery.UnownedIssue) bool { return !seen[issue.Key] })
	return nil
}

func (s *Server) unnameUnseen(ctx context.Context, q Queryer, p *deliveryPopulation, viewer model.Viewer, sessionIDs []string) error {
	for _, group := range p.groups {
		sessionIDs = append(append(sessionIDs, group.Sessions...), group.CreatedBy.ID, group.UpdatedBy.ID)
	}
	var err error
	if p.seenSessions, err = s.ProjectVisibleSessions(ctx, q, sessionIDs, viewer); err != nil {
		return err
	}
	unseenSession := func(session string) bool { return !p.seesSession(session) }
	maps.DeleteFunc(p.titles, func(session, _ string) bool { return unseenSession(session) })
	p.groups = slices.DeleteFunc(p.groups, func(group delivery.SessionGroup) bool { return slices.ContainsFunc(group.Sessions, unseenSession) })
	for i := range p.groups {
		for _, by := range []*model.Actor{&p.groups[i].CreatedBy, &p.groups[i].UpdatedBy} {
			if by.Kind == "session" && unseenSession(by.ID) {
				*by = model.Actor{Kind: by.Kind, ID: by.ID}
			}
		}
	}

	var sources []string
	for _, issue := range p.issues {
		if issue.priorityFrom != nil {
			sources = append(sources, *issue.priorityFrom)
		}
	}
	seen, err := SeenIssues(ctx, q, sources)
	if err != nil {
		return err
	}
	for key, issue := range p.issues {
		if issue.priorityFrom != nil && !seen[*issue.priorityFrom] {
			issue.priorityFrom = nil
			p.issues[key] = issue
		}
	}
	return nil
}

func (p deliveryPopulation) seesSession(session string) bool {
	return !p.missesProject || p.seenSessions[session]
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
		if len(pr.Sessions) == 0 {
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
		if len(pr.Sessions) > 0 {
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
			UnfetchableCount: p.unfetchable.seen,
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

type deliveryIssue struct {
	project          string
	title            string
	resolvedPriority *int
	priorityFrom     *string
	components       []string
}

var deliveryIssueFactsQuery = `
		with recursive subjects as (select i.key from issues i where i.key = any($1)),
		` + IssueComponentsTerms + `,
		` + refs.IssuePriorityTerms + `
		select i.key, i.project_key, i.title, ` + refs.IssuePriorityColumns + `, coalesce(comp.ids, '{}'::text[])
		from issues i
		` + IssueComponentsJoin + `
		` + refs.IssuePriorityJoin + `
		where i.key = any($1)
	`

func (s *Server) DeliveryIssueFacts(ctx context.Context, keys []string) (map[string]deliveryIssue, error) {
	issues := make(map[string]deliveryIssue, len(keys))
	if len(keys) == 0 {
		return issues, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, deliveryIssueFactsQuery, keys)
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

func (s *Server) deliveryComponents(ctx context.Context, projects []string) (map[string]delivery.DeliveryComponentView, error) {
	components := map[string]delivery.DeliveryComponentView{}
	if len(projects) == 0 {
		return components, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `select project_key, id, title, parent from components where project_key = any($1)`, projects)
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
