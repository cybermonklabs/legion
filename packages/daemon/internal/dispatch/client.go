package dispatch

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	githubwire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/tlsalert"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const requestTimeout = 10 * time.Second

const unstampedUserAgent = "legion-daemon/(devel)"

const dispatchServer = "Dispatch"

type HTTPClient struct {
	baseURL      string
	userAgent    string
	timeout      time.Duration
	requestClock func(method, path string) clock.Clock
	httpClient   *http.Client
	readBack     *http.Client
	session      string
	contract     string
	encode       func(any) ([]byte, error)
	decode       func([]byte, any) error
}

type Option func(*HTTPClient)

const DaemonContractHeader = "Legion-Daemon-Contract"

func WritesAs(session string) Option {
	return func(c *HTTPClient) { c.session = session }
}

func Release(release string) Option {
	return func(c *HTTPClient) {
		if release != "" {
			c.userAgent = "legion-daemon/" + release
		}
	}
}

// WithRequestClock selects the clock for the client's request timeout.
// A nil selector or nil result uses the real clock.
func WithRequestClock(selectClock func(method, path string) clock.Clock) Option {
	return func(c *HTTPClient) { c.requestClock = selectClock }
}

func New(baseURL string, contract int, transport http.RoundTripper, options ...Option) *HTTPClient {
	c := &HTTPClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		userAgent:  unstampedUserAgent,
		timeout:    requestTimeout,
		httpClient: &http.Client{Transport: transport},
		readBack: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		contract: strconv.Itoa(contract),
		encode:   json.Marshal,
		decode:   json.Unmarshal,
	}
	for _, option := range options {
		option(c)
	}
	return c
}

func BearerTransport(token string, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return bearerTransport{authorization: "Bearer " + token, base: base}
}

type bearerTransport struct {
	authorization string
	base          http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	presented := r.Clone(r.Context())
	if strings.EqualFold(r.URL.Hostname(), firstRequest(r).URL.Hostname()) {
		presented.Header.Set("Authorization", b.authorization)
	}
	return b.base.RoundTrip(presented)
}

func firstRequest(r *http.Request) *http.Request {
	for r.Response != nil && r.Response.Request != nil {
		r = r.Response.Request
	}
	return r
}

func (c *HTTPClient) ListIssues(ctx context.Context, project string, statuses []string) ([]IssueSummary, error) {
	query := url.Values{}
	query.Set("project", project)
	return c.listIssues(ctx, query, statuses)
}

func (c *HTTPClient) ListChildren(ctx context.Context, parent string) ([]IssueSummary, error) {
	query := url.Values{}
	query.Set("parent", parent)
	return c.listIssues(ctx, query, nil)
}

func (c *HTTPClient) listIssues(ctx context.Context, query url.Values, statuses []string) ([]IssueSummary, error) {
	response, err := c.wholeIssueList(ctx, query)
	if err != nil {
		return nil, err
	}

	wanted := make(map[string]struct{}, len(statuses))
	for _, status := range statuses {
		wanted[status] = struct{}{}
	}
	issues := make([]IssueSummary, 0, len(response))
	for _, issue := range response {
		if len(wanted) > 0 {
			if _, ok := wanted[issue.Status]; !ok {
				continue
			}
		}
		issues = append(issues, issue.summary())
	}
	return issues, nil
}

func (c *HTTPClient) RankOrder(ctx context.Context, project string) (RankOrder, error) {
	var response struct {
		Project  string             `json:"project"`
		Revision *int64             `json:"revision"`
		Keys     []string           `json:"keys"`
		Unread   *issues.RankUnread `json:"unread"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/projects/"+url.PathEscape(project)+"/rank-order", nil, &response); err != nil {
		return RankOrder{}, err
	}
	if response.Unread != nil {
		return RankOrder{}, fmt.Errorf("Dispatch could not read the committed order of %s (%s): %s", project, response.Unread.Code, response.Unread.Reason)
	}
	if response.Project != project || response.Keys == nil || response.Revision == nil || *response.Revision < 0 {
		return RankOrder{}, fmt.Errorf("Dispatch returned an invalid committed order for %s", project)
	}
	return RankOrder{Project: project, Revision: *response.Revision, Keys: response.Keys}, nil
}

func (c *HTTPClient) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (DeliveryRankAnswer, error) {
	if returned == nil {
		returned = []string{}
	}
	if starting == nil {
		starting = []string{}
	}
	var response struct {
		issues.DeliveryRankDecision
		Unread *issues.RankUnread `json:"unread"`
	}
	path := "/api/v2/projects/" + url.PathEscape(project) + "/delivery-rank"
	body := issues.DeliveryRankRequest{Returned: returned, Starting: starting, Holding: holding, Waiting: waiting}
	if err := c.request(ctx, http.MethodPost, path, body, &response); err != nil {
		if NoRoute(err) {
			err = fmt.Errorf("%w: %w", ErrNoDeliveryRankRoute, err)
		}
		return DeliveryRankAnswer{}, err
	}
	if response.Unread != nil {
		return DeliveryRankAnswer{Unread: response.Unread}, nil
	}
	return DeliveryRankAnswer{Decision: &response.DeliveryRankDecision}, nil
}

func (c *HTTPClient) ParkedLabelled(ctx context.Context, project string) ([]IssueSummary, error) {
	query := url.Values{}
	query.Set("project", project)
	query.Set("label", LegionLabel)
	query["status"] = ParkedStatuses

	issues, err := c.listIssues(ctx, query, ParkedStatuses)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(issues, func(issue IssueSummary) bool { return !issue.HandedOver }), nil
}

// IssueRowPath is the read of an issue without its documents.
func IssueRowPath(key string) string {
	return "/api/v2/issues/" + url.PathEscape(key) + "?exclude=artifacts"
}

func (c *HTTPClient) IssueRow(ctx context.Context, key string) (Issue, error) {
	var response issueResponse
	if err := c.request(ctx, http.MethodGet, IssueRowPath(key), nil, &response); err != nil {
		return Issue{}, err
	}
	return response.issue(), nil
}

func (c *HTTPClient) WebhookAppInstalled(ctx context.Context, repo string) (bool, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var response githubwire.AppInstallationResponse
	if err := c.request(ctx, http.MethodGet, "/api/v2/repositories/"+url.PathEscape(owner)+"/"+url.PathEscape(name)+"/app-installation", nil, &response); err != nil {
		return false, err
	}
	return response.Installed, nil
}

func (c *HTTPClient) ProjectDefaultRepo(ctx context.Context, project string) (string, error) {
	projects, err := wholeList(ctx, c, "/api/v2/projects", func(listed projectResponse) string { return listed.Key })
	if err != nil {
		return "", err
	}
	for _, listed := range projects {
		if listed.Key == project {
			return listed.DefaultRepo, nil
		}
	}
	return "", fmt.Errorf("Dispatch lists no project %s", project)
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (c *HTTPClient) SetStatusAt(ctx context.Context, issue Issue, status string) (Issue, error) {
	return c.setStatus(ctx, issue, status, "")
}

// SetStatusAtKeyed sends a status write that a daemon sends again after a restart. Dispatch keeps a
// key with the route it came on, so the key names the route's version: a write that an older build
// sent under /api/v1 is then refused by its expected_sequence instead of by its key.
func (c *HTTPClient) SetStatusAtKeyed(ctx context.Context, issue Issue, status, key string) (Issue, error) {
	return c.setStatus(ctx, issue, status, keyOnV2(key))
}

func keyOnV2(key string) string { return key + ":v2" }

func (c *HTTPClient) setStatus(ctx context.Context, issue Issue, status, key string) (Issue, error) {
	var response issueResponse
	if err := c.patchIssue(ctx, issue.Key, key, issues.Patch{Status: &status, ExpectedSeq: readAt(issue)}, &response); err != nil {
		return Issue{}, err
	}
	answered := response.issue()
	if answered.Status != "" && answered.Status != status && answered.LastSeq == issue.LastSeq {
		return answered, &StatusKept{Asked: status, Issue: answered}
	}
	return answered, nil
}

func readAt(issue Issue) *int64 {
	if issue.LastSeq == 0 {
		return nil
	}
	return &issue.LastSeq
}

func (c *HTTPClient) patchIssue(ctx context.Context, issue, key string, patch issues.Patch, into any) error {
	return c.requestKeyed(ctx, http.MethodPatch, "/api/v2/issues/"+url.PathEscape(issue), key, struct {
		issues.Patch
		Actor actor `json:"actor"`
	}{patch, c.actor(issue)}, into)
}

// CheckIssueAdmission checks an active issue, or advances a todo issue under the saved reservation's
// key of /api/v2 (keyOnV2).
func (c *HTTPClient) CheckIssueAdmission(ctx context.Context, key string, revision int64, reservation string, moveToActive bool) (int64, error) {
	patch := issues.Patch{ExpectedSeq: &revision, CheckAdmission: true}
	requestKey := ""
	if moveToActive {
		patch.Status = new("in_progress")
		requestKey = keyOnV2("legion:admission:" + reservation)
	}
	var response struct {
		issueResponse
		AdmissionChecked bool `json:"admission_checked"`
	}
	err := c.patchIssue(ctx, key, requestKey, patch, &response)
	var refusal *Error
	if !moveToActive && (Missing(err) || errors.As(err, &refusal) && refusal.Code == "ISSUE_CHANGED") {
		return 0, nil
	}
	if moveToActive && VerdictOf(err) == Refused &&
		errors.As(err, &refusal) && refusal.Code != IdempotencyKeyReused {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !response.AdmissionChecked {
		return 0, fmt.Errorf("Dispatch did not confirm admission for %s", key)
	}
	issue := response.issue()
	standing := issue.LastSeq == revision
	if moveToActive {
		standing = issue.LastSeq > revision && issue.Status == *patch.Status
	}
	if issue.Key != key || !issue.HandedOver || !standing {
		return 0, fmt.Errorf("Dispatch admission for %s answered %s at revision %d with status %q", key, issue.Key, issue.LastSeq, issue.Status)
	}
	return issue.LastSeq, nil
}

func (c *HTTPClient) ReleaseClaim(ctx context.Context, key string) error {
	return c.request(ctx, http.MethodDelete, "/api/v2/issues/"+url.PathEscape(key)+"/claim", struct {
		Actor actor `json:"actor"`
	}{c.actor(key)}, nil)
}

func (c *HTTPClient) PutGatedSteps(ctx context.Context, project string, steps []string) error {
	if steps == nil {
		steps = []string{}
	}
	return c.request(ctx, http.MethodPatch, "/api/v2/projects/"+url.PathEscape(project), struct {
		projects.Patch
		Actor actor `json:"actor"`
	}{projects.Patch{GatedSteps: &steps}, c.actor(project)}, nil)
}

// ProjectControllerPublication names the sessions of a project's controller; nil names none.
type ProjectControllerPublication struct {
	Session       *string
	StatusSession *string
	Revision      int64
}

func (publication ProjectControllerPublication) write() (legion.ProjectControllerWrite, error) {
	session, sessionErr := json.Marshal(publication.Session)
	statusSession, statusErr := json.Marshal(publication.StatusSession)
	revision, revisionErr := json.Marshal(publication.Revision)
	return legion.ProjectControllerWrite{Session: session, StatusSession: statusSession, Revision: revision},
		errors.Join(sessionErr, statusErr, revisionErr)
}

func (c *HTTPClient) PutProjectController(ctx context.Context, project string, publication ProjectControllerPublication) (legion.ProjectControllerRecord, error) {
	write, err := publication.write()
	if err != nil {
		return legion.ProjectControllerRecord{}, err
	}
	var stored legion.ProjectControllerRecord
	if err := c.request(ctx, http.MethodPut, "/api/v2/projects/"+url.PathEscape(project)+"/controller", struct {
		legion.ProjectControllerWrite
		Actor actor `json:"actor"`
	}{write, c.actor(project)}, &stored); err != nil {
		return legion.ProjectControllerRecord{}, err
	}
	return stored, nil
}

func (c *HTTPClient) PutDesignGates(ctx context.Context, key string, gates []DesignGateDocument, open *bool) error {
	if gates == nil {
		gates = []DesignGateDocument{}
	}
	return c.request(ctx, http.MethodPut, "/api/v1/issues/"+url.PathEscape(key)+"/design-gates", designGatesWrite{
		Gates: gates,
		Open:  open,
		Actor: c.actor(key),
	}, nil)
}

func (c *HTTPClient) PutRoleHolders(ctx context.Context, key string, holders []RoleHolder) error {
	if holders == nil {
		holders = []RoleHolder{}
	}
	return c.request(ctx, http.MethodPut, "/api/v2/issues/"+url.PathEscape(key)+"/role-holder-session-set", roleHoldersWrite{
		Holders: holders,
		Actor:   c.actor(key),
	}, nil)
}

// IssueStepEnds reads the workflow records that can prove an already delivered step end.
func (c *HTTPClient) IssueStepEnds(ctx context.Context, key string) ([]StepEnd, error) {
	var response struct {
		Issue string `json:"issue"`
		Tasks []struct {
			Steps []StepEnd `json:"steps"`
		} `json:"tasks"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v1/issues/"+url.PathEscape(key)+"/steps", nil, &response); err != nil {
		return nil, err
	}
	if response.Issue != key {
		return nil, fmt.Errorf("read step ends of %s: Dispatch answered for %q", key, response.Issue)
	}
	if response.Tasks == nil {
		return nil, fmt.Errorf("read step ends of %s: Dispatch returned no task list", key)
	}
	var ends []StepEnd
	for i, task := range response.Tasks {
		if task.Steps == nil {
			return nil, fmt.Errorf("read step ends of %s: Dispatch returned no step list for task %d", key, i+1)
		}
		for j, step := range task.Steps {
			if step.ID == "" {
				return nil, fmt.Errorf("read step ends of %s: Dispatch returned step %d of task %d without an ID", key, j+1, i+1)
			}
			ends = append(ends, step)
		}
	}
	return ends, nil
}

func stepPath(issue, id string) string {
	return workflowIssuePath(issue) + "/steps/" + url.PathEscape(id)
}

func (c *HTTPClient) PutStep(ctx context.Context, key, id string, write report.StepWrite) error {
	return c.request(ctx, http.MethodPut, stepPath(key, id), struct {
		report.StepWrite
		Actor actor `json:"actor"`
	}{write, c.actor(key)}, nil)
}

func (c *HTTPClient) PutStepRating(ctx context.Context, key, id string, write report.StepRatingWrite) error {
	return c.request(ctx, http.MethodPut, stepPath(key, id)+"/rating", struct {
		report.StepRatingWrite
		Actor actor `json:"actor"`
	}{write, c.actor(key)}, nil)
}

func (c *HTTPClient) PutStepExperiment(ctx context.Context, key, id string, write report.StepExperimentWrite) error {
	return c.request(ctx, http.MethodPut, stepPath(key, id)+"/experiment", struct {
		report.StepExperimentWrite
		Actor actor `json:"actor"`
	}{write, c.actor(key)}, nil)
}

func (c *HTTPClient) PutStepCommits(ctx context.Context, key, id string, write report.StepCommitsWrite) error {
	return c.request(ctx, http.MethodPut, stepPath(key, id)+"/commit-set", struct {
		report.StepCommitsWrite
		Actor actor `json:"actor"`
	}{write, c.actor(key)}, nil)
}

func (c *HTTPClient) PutPlan(ctx context.Context, key, id string, plan report.PlanWrite) error {
	return c.request(ctx, http.MethodPut, workflowIssuePath(key)+"/plans/"+url.PathEscape(id), struct {
		report.PlanWrite
		Actor actor `json:"actor"`
	}{plan, c.actor(key)}, nil)
}

func (c *HTTPClient) PutAttestation(ctx context.Context, issue string, key AttestationKey, write report.AttestationWrite) error {
	path := fmt.Sprintf("%s/attestations/%d/%s/%s/%d", workflowIssuePath(issue), key.Generation,
		url.PathEscape(key.Task), url.PathEscape(key.Attester), key.Place)
	return c.request(ctx, http.MethodPut, path, struct {
		report.AttestationWrite
		Actor actor `json:"actor"`
	}{write, c.actor(issue)}, nil)
}

func (c *HTTPClient) HandOver(ctx context.Context, issue Issue, status string) error {
	patch := issues.Patch{Status: &status, ExpectedSeq: readAt(issue)}
	if !issue.HandedOver {
		patch.LabelsAdd = &[]string{LegionLabel}
	}
	return c.patchIssue(ctx, issue.Key, "", patch, nil)
}

func (c *HTTPClient) PostComment(ctx context.Context, key, body, idempotencyKey string) error {
	return c.postComment(ctx, key, idempotencyKey, posts.CommentCreate{Body: body}, c.actor(key))
}

func IssueArtifactsPath(key string) string {
	return "/api/v2/issues/" + url.PathEscape(key) + "/artifacts"
}

func (c *HTTPClient) Artifacts(ctx context.Context, key string) ([]Artifact, error) {
	return wholeList(ctx, c, IssueArtifactsPath(key), func(artifact Artifact) string { return artifact.ID })
}

func (c *HTTPClient) UploadArtifact(ctx context.Context, key, name, content, idempotencyKey string) (string, error) {
	var response struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := c.requestKeyed(ctx, http.MethodPost, IssueArtifactsPath(key), idempotencyKey, struct {
		documents.ArtifactUpload
		Actor actor `json:"actor"`
	}{documents.ArtifactUpload{Name: name, Content: &content}, c.actor(key)}, &response); err != nil {
		return "", err
	}
	if response.Artifact.Slug == "" {
		return "", fmt.Errorf("upload Dispatch document %s of %s: the answer names no slug", name, key)
	}
	return response.Artifact.Slug, nil
}

func (c *HTTPClient) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	events := []json.RawMessage{}
	for {
		page, err := c.EventsPage(ctx, key, after)
		if err != nil {
			var unread *EventLogError
			if errors.As(err, &unread) {
				unread.Event += len(events)
			}
			return nil, err
		}
		events = append(events, page.Events...)
		if !page.More {
			return events, nil
		}
		after = page.Last
	}
}

func (c *HTTPClient) EventsPage(ctx context.Context, key string, after int64) (EventPage, error) {
	query := url.Values{}
	query.Set("after", fmt.Sprint(after))
	query.Set("limit", fmt.Sprint(eventPageLimit))
	events, err := issueEvents[json.RawMessage](ctx, c, c.httpClient, key, query)
	if err != nil {
		return EventPage{}, err
	}
	last := after
	for i, raw := range events {
		var event Event
		if err := c.decode(raw, &event); err != nil {
			return EventPage{}, &EventLogError{Event: i + 1, Err: fmt.Errorf("page issue events for %s: %w", key, err)}
		}
		if event.Seq <= last {
			return EventPage{}, &EventLogError{Event: i + 1, Seq: event.Seq,
				Err: fmt.Errorf("page issue events for %s: non-ascending sequence %d after %d", key, event.Seq, last)}
		}
		last = event.Seq
	}
	return EventPage{Events: events, Last: last, More: len(events) == eventPageLimit}, nil
}

// EachEventBetween calls visit with each event of an issue after one sequence and up to another, in
// ascending order, until visit answers false or no event is left in that range; upTo below 1 sets no
// upper bound. It asks Dispatch for one page of that range at a time, so it reads no event past upTo
// and no page past the one where visit stops, and it decodes only an event's sequence before visit takes it.
func (c *HTTPClient) EachEventBetween(ctx context.Context, key string, after, upTo int64, visit func(seq int64, event json.RawMessage) (bool, error)) error {
	for read := 0; upTo < 1 || after < upTo; {
		query := url.Values{"after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(eventPageLimit)}}
		// Dispatch keeps a sequence in a 32-bit column and refuses a before past it; no event is past that.
		if upTo > 0 && upTo < math.MaxInt32 {
			query.Set("before", strconv.FormatInt(upTo+1, 10))
		}
		events, err := issueEvents[json.RawMessage](ctx, c, c.httpClient, key, query)
		if err != nil {
			return err
		}
		for _, raw := range events {
			read++
			seq, err := eventSeq(raw)
			if err != nil {
				return &EventLogError{Event: read, Err: fmt.Errorf("page issue events for %s: %w", key, err)}
			}
			switch {
			case seq <= after:
				return &EventLogError{Event: read, Seq: seq, Err: fmt.Errorf("page issue events for %s: non-ascending sequence %d after %d", key, seq, after)}
			case upTo > 0 && seq > upTo:
				return &EventLogError{Event: read, Seq: seq, Err: fmt.Errorf("page issue events for %s: sequence %d is past %d, the end of the range asked for", key, seq, upTo)}
			}
			after = seq
			if more, err := visit(seq, raw); err != nil || !more {
				return err
			}
		}
		if len(events) < eventPageLimit {
			return nil
		}
	}
	return nil
}

// EachEventBetween calls visit as HTTPClient.EachEventBetween does. Where client lacks that method, it
// visits the events that client.EventsAfter answers, up to upTo.
func EachEventBetween(ctx context.Context, client Client, key string, after, upTo int64, visit func(seq int64, event json.RawMessage) (bool, error)) error {
	if paged, ok := client.(interface {
		EachEventBetween(context.Context, string, int64, int64, func(int64, json.RawMessage) (bool, error)) error
	}); ok {
		return paged.EachEventBetween(ctx, key, after, upTo, visit)
	}
	events, err := client.EventsAfter(ctx, key, after)
	if err != nil {
		return err
	}
	for i, raw := range events {
		seq, err := eventSeq(raw)
		switch {
		case err != nil:
			return &EventLogError{Event: i + 1, Err: fmt.Errorf("page issue events for %s: %w", key, err)}
		case seq <= after:
			continue
		case upTo > 0 && seq > upTo:
			return nil
		}
		if more, err := visit(seq, raw); err != nil || !more {
			return err
		}
	}
	return nil
}

func eventSeq(raw json.RawMessage) (int64, error) {
	var event struct {
		Seq int64 `json:"seq"`
	}
	err := json.Unmarshal(raw, &event)
	return event.Seq, err
}

type EventPage struct {
	Events []json.RawMessage
	Last   int64
	More   bool
}

func (c *HTTPClient) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if id < 1 {
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: an event id is 1 or more", id, key)
	}
	events, err := issueEvents[json.RawMessage](ctx, c, c.readBack, key, url.Values{"ids": {strconv.FormatInt(id, 10)}})
	if err != nil {
		return nil, false, err
	}
	switch {
	case len(events) == 0:
		return nil, false, nil
	case len(events) > 1:
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: Dispatch answered %d events, not one", id, key, len(events))
	}
	var event Event
	if err := c.decode(events[0], &event); err != nil {
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: %w", id, key, err)
	}
	switch {
	case event.ID == 0 || event.IssueKey == "":
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: Dispatch answered an event that names no id or no issue", id, key)
	case event.ID != id || event.IssueKey != key:
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: Dispatch answered event %d of %s", id, key, event.ID, event.IssueKey)
	}
	return events[0], true, nil
}

func (c *HTTPClient) ProjectEvent(ctx context.Context, project string, id int64) (json.RawMessage, bool, error) {
	if id < 1 {
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: an event id is 1 or more", id, project)
	}
	events, err := readEvents[json.RawMessage](ctx, c, c.readBack, "/api/v2/events?after="+strconv.FormatInt(id-1, 10)+"&limit=1")
	switch {
	case refusedAs(err, PositionInvalid):
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: %w", id, project, ErrEventBeyondHorizon)
	case err != nil:
		return nil, false, err
	case len(events) == 0:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: %w", id, project, ErrEventBeyondHorizon)
	case len(events) > 1:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered %d events, not one", id, project, len(events))
	}
	var event Event
	if err := c.decode(events[0], &event); err != nil {
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: %w", id, project, err)
	}
	switch {
	case event.ID == 0:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered an event that names no id", id, project)
	case event.ID < id:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered event %d", id, project, event.ID)
	case event.ID > id:
		return nil, false, nil
	case event.Project == "":
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered an event that names no project", id, project)
	case event.Project != project:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered an event of %s", id, project, event.Project)
	}
	return events[0], true, nil
}

type EventLogError struct {
	Event int
	Seq   int64
	Err   error
}

func (e *EventLogError) Error() string { return e.Err.Error() }
func (e *EventLogError) Unwrap() error { return e.Err }

const eventPageLimit = 200

// NoticeBody names an issue post and whether its author matches the client that writes notices.
type NoticeBody struct {
	Event    string
	Body     string
	ByWriter bool
}

func (c *HTTPClient) NoticeBodiesSince(ctx context.Context, key string, since time.Time) ([]NoticeBody, error) {
	writer := c.actor(key)
	before := int64(0)
	bodies := []NoticeBody{}
	for {
		query := url.Values{}
		query.Set("sort", "-seq")
		query.Set("limit", fmt.Sprint(eventPageLimit))
		if before != 0 {
			query.Set("before", fmt.Sprint(before))
		}
		events, err := issueEvents[Event](ctx, c, c.httpClient, key, query)
		if err != nil {
			return nil, err
		}
		if len(events) == 0 {
			return bodies, nil
		}
		for _, event := range events {
			if event.CreatedAt.Before(since) {
				return bodies, nil
			}
			var whole func(ctx context.Context, key, id string) (noticePost, error)
			switch event.Type {
			case "comment.created":
				whole = c.commentBody
			case "message.created":
				whole = c.messageBody
			default:
				continue
			}
			var post struct {
				ID            string          `json:"id"`
				Body          string          `json:"body"`
				BodyTruncated bool            `json:"body_truncated"`
				DeletedAt     json.RawMessage `json:"deleted_at"`
				Suggestion    json.RawMessage `json:"suggestion"`
			}
			if err := json.Unmarshal(event.Payload, &post); err != nil {
				return nil, fmt.Errorf("decode %s event %d for %s: %w", event.Type, event.Seq, key, err)
			}
			if present(post.DeletedAt) || present(post.Suggestion) {
				continue
			}
			if post.Body == "" {
				return nil, fmt.Errorf("decode %s event %d for %s: payload body is required", event.Type, event.Seq, key)
			}
			author := event.Actor
			byWriter := author.Actor == Actor(writer) && (author.Proven || c.session == "" && author.Owner == nil)
			body := post.Body
			if post.BodyTruncated {
				read, err := whole(ctx, key, post.ID)
				if err != nil {
					return nil, err
				}
				byWriter = byWriter && read.ID == post.ID && read.EditedAt == nil &&
					strings.HasPrefix(read.Body, post.Body)
				body = read.Body
			}
			bodies = append(bodies, NoticeBody{Event: event.Type, Body: body, ByWriter: byWriter})
		}
		if len(events) < eventPageLimit {
			return bodies, nil
		}
		next := events[len(events)-1].Seq
		if next <= 0 || next >= before && before != 0 {
			return nil, fmt.Errorf("page issue events for %s: non-descending sequence %d", key, next)
		}
		before = next
	}
}

func present(member json.RawMessage) bool {
	return len(member) > 0 && string(member) != "null"
}

type noticePost struct {
	ID       string  `json:"id"`
	Body     string  `json:"body"`
	EditedAt *string `json:"edited_at"`
}

func (c *HTTPClient) commentBody(ctx context.Context, key, id string) (noticePost, error) {
	var post noticePost
	if err := c.request(ctx, http.MethodGet, "/api/v2/comments/"+url.PathEscape(id), nil, &post); err != nil {
		return noticePost{}, fmt.Errorf("read Dispatch comment %s of %s: %w", id, key, err)
	}
	if post.Body == "" {
		return noticePost{}, fmt.Errorf("read Dispatch comment %s of %s: the comment carries no body", id, key)
	}
	return post, nil
}

func (c *HTTPClient) messageBody(ctx context.Context, key, id string) (noticePost, error) {
	var thread struct {
		noticePost
		Replies []noticePost `json:"replies"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/messages/"+url.PathEscape(id), nil, &thread); err != nil {
		return noticePost{}, fmt.Errorf("read Dispatch message %s of %s: %w", id, key, err)
	}
	for _, post := range append([]noticePost{thread.noticePost}, thread.Replies...) {
		if post.ID != id {
			continue
		}
		if post.Body == "" {
			return noticePost{}, fmt.Errorf("read Dispatch message %s of %s: the message carries no body", id, key)
		}
		return post, nil
	}
	return noticePost{}, fmt.Errorf("read Dispatch message %s of %s: its conversation does not hold it", id, key)
}

func ArtifactPath(id string) string {
	return "/api/v2/artifacts/" + url.PathEscape(id)
}

func (c *HTTPClient) Approval(ctx context.Context, artifactID string) (Approval, error) {
	var response artifactResponse
	path := ArtifactPath(artifactID)
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return Approval{}, err
	}
	if response.Approval == nil {
		return Approval{}, failedRead(path, "the response has no approval", fmt.Errorf("Dispatch artifact %q has no approval", artifactID))
	}
	carries, carryKnown, err := DecodeCarriesVersion(response.Approval.CarriesVersion)
	if err != nil {
		return Approval{}, failedRead(path, "the approval carries an invalid version", fmt.Errorf("Dispatch artifact %q approval: %w", artifactID, err))
	}
	issueKey := ""
	if response.IssueKey != nil {
		issueKey = *response.IssueKey
	}
	approved := Approval{
		IssueKey:       issueKey,
		State:          response.Approval.State,
		LatestVersion:  response.Approval.LatestVersion,
		Version:        response.Approval.Version,
		Reason:         response.Approval.Reason,
		Primary:        response.Primary,
		Role:           response.Role,
		Slug:           response.Slug,
		CurrentSHA256:  response.Approval.CurrentSHA256,
		DigestOwed:     response.Approval.DigestOwed,
		Kind:           DecodeReviewKind(response.Approval.Kind),
		CarriesVersion: carries,
		CarryKnown:     carryKnown,
	}
	if response.Approval.At != nil {
		at, err := time.Parse(time.RFC3339Nano, *response.Approval.At)
		if err != nil {
			return Approval{}, failedRead(path, "the approval timestamp is not RFC 3339",
				fmt.Errorf("Dispatch artifact %q approval has no RFC 3339 at: %w", artifactID, err))
		}
		approved.At = at.UTC()
	}
	if response.Approval.Seq != nil {
		approved.Seq = *response.Approval.Seq
	}
	if response.Approval.By != nil {
		approved.By = Actor(*response.Approval.By)
	}
	if response.Approval.State == "awaiting" {
		approved.AskID, approved.WaitingOn = deref(response.Approval.AskID), response.Approval.WaitingOn
	}
	return approved, nil
}

func (c *HTTPClient) Ask(ctx context.Context, id string) (Ask, error) {
	var response askReadResponse
	if err := c.request(ctx, http.MethodGet, "/api/v2/asks/"+url.PathEscape(id), nil, &response); err != nil {
		return Ask{}, err
	}
	if response.State == "" {
		return Ask{}, fmt.Errorf("Dispatch ask %q answered no state", id)
	}
	read := Ask{State: response.State}
	switch answer, resolution := response.Answer, response.Resolution; {
	case read.State == "answered" && answer != nil && answer.User != "":
		read.ClosedBy = Actor{Kind: "user", ID: answer.User}
	case resolution != nil:
		read.ClosedBy = Actor(resolution.Actor)
	}
	return read, nil
}

func (c *HTTPClient) Reviews(ctx context.Context, artifactID string) ([]Review, error) {
	path := ArtifactPath(artifactID) + "/reviews"
	response, err := wholeList(ctx, c, path, func(review reviewResponse) string { return review.ID })
	if err != nil {
		return nil, err
	}
	reviews, err := decodeReviews(artifactID, response)
	if err != nil {
		return nil, failedRead(path, "a review in the response has an invalid carries_version", err)
	}
	return reviews, nil
}

func decodeReviews(artifactID string, response []reviewResponse) ([]Review, error) {
	reviews := make([]Review, len(response))
	for i, review := range response {
		carries, known, err := DecodeCarriesVersion(review.CarriesVersion)
		if err != nil {
			return nil, fmt.Errorf("Dispatch artifact %q review %d of the list: %w", artifactID, i+1, err)
		}
		reviews[i] = Review{Version: review.Version, State: review.State, Actor: Actor(review.Actor), At: review.CreatedAt.UTC(),
			Reason: deref(review.Reason), Kind: DecodeReviewKind(review.Kind), CarriesVersion: carries, CarryKnown: known}
	}
	return reviews, nil
}

func (c *HTTPClient) DocumentVersion(ctx context.Context, artifactID string, version int) (string, error) {
	var response struct {
		Markdown *string `json:"markdown"`
	}
	if err := c.request(ctx, http.MethodGet, ArtifactPath(artifactID)+"/versions/"+strconv.Itoa(version), nil, &response); err != nil {
		return "", err
	}
	if response.Markdown == nil {
		return "", fmt.Errorf("Dispatch artifact %q version %d answered no markdown: it is no document", artifactID, version)
	}
	return *response.Markdown, nil
}

func (c *HTTPClient) VersionBlocks(ctx context.Context, artifactID string, version int) ([]DocumentBlock, error) {
	return c.versionBlocks(ctx, artifactID, version, "include=blocks")
}

func (c *HTTPClient) versionBlocks(ctx context.Context, artifactID string, version int, query string) ([]DocumentBlock, error) {
	path := ArtifactPath(artifactID) + "/versions/" + strconv.Itoa(version) + "?" + query
	if version < 1 {
		return nil, failedRead(path, "no request was sent because a document version must be positive",
			fmt.Errorf("read Dispatch document %s at version %d: a version is 1 or more", artifactID, version))
	}
	var response versionBlocksResponse
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	if response.Blocks == nil {
		return nil, ErrNoBlocks
	}
	if response.Number != version {
		cause := fmt.Sprintf("Dispatch answered version %d", response.Number)
		return nil, failedRead(path, cause, fmt.Errorf("read Dispatch document %s at version %d: %s", artifactID, version, cause))
	}
	blocks := make([]DocumentBlock, 0, len(*response.Blocks))
	for _, block := range *response.Blocks {
		if block.From < 0 || block.To < block.From || block.To > len(response.Markdown) {
			return nil, failedRead(path, "a block's byte range is outside the returned Markdown",
				fmt.Errorf("read Dispatch document %s at version %d: block %s spans %d to %d of %d bytes", artifactID, version, block.ID, block.From, block.To, len(response.Markdown)))
		}
		rendering := response.Markdown[block.From:block.To]
		_, rest, opened := strings.Cut(rendering, "\n")
		closing := strings.LastIndexByte(rest, '\n')
		if !opened || closing < 0 {
			return nil, failedRead(path, "the returned Markdown does not fence a block",
				fmt.Errorf("read Dispatch document %s at version %d: block %s is %q, not a fenced block", artifactID, version, block.ID, rendering))
		}
		attributes := make(map[string]string, len(block.Attributes))
		for _, attribute := range block.Attributes {
			attributes[attribute.Name] = string(attribute.Value)
		}
		blocks = append(blocks, DocumentBlock{ID: block.ID, BlockID: block.BlockID, Type: block.Type, Attributes: attributes, Text: rest[:closing]})
	}
	return blocks, nil
}

func (c *HTTPClient) PlanDocument(ctx context.Context, artifactID string, version int) (DocumentVersion, error) {
	blocks, err := c.versionBlocks(ctx, artifactID, version, "include=blocks&task-identities=true")
	if err != nil {
		return DocumentVersion{}, err
	}
	document := DocumentVersion{ArtifactID: artifactID, Version: version, Blocks: blocks}
	var artifact struct {
		IssueKey *string `json:"issue_key"`
	}
	if err := c.request(ctx, http.MethodGet, ArtifactPath(artifactID), nil, &artifact); err != nil {
		return DocumentVersion{}, err
	}
	if artifact.IssueKey != nil {
		document.IssueKey = *artifact.IssueKey
	}
	return document, nil
}

func (c *HTTPClient) ArtifactChanges(ctx context.Context, artifactID string, from, to int) (documents.ArtifactChanges, error) {
	query := url.Values{}
	query.Set("version_from", fmt.Sprint(from))
	query.Set("version_to", fmt.Sprint(to))
	var changes documents.ArtifactChanges
	if err := c.request(ctx, http.MethodGet, ArtifactPath(artifactID)+"/changes?"+query.Encode(), nil, &changes); err != nil {
		var refusal *Error
		switch {
		case !errors.As(err, &refusal):
		case artifactNotFound(refusal):
			return documents.ArtifactChanges{}, documentNotFound(err)
		case NoRoute(err), refusal.Status == http.StatusMethodNotAllowed:
			return documents.ArtifactChanges{}, fmt.Errorf("%w: %w", ErrNoChangesRoute, err)
		}
		return documents.ArtifactChanges{}, err
	}
	return changes, nil
}

func (c *HTTPClient) ApprovedVersionBefore(ctx context.Context, artifactID string, version int) (int, []Review, error) {
	reviews, err := c.Reviews(ctx, artifactID)
	if err != nil {
		var refusal *Error
		if errors.As(err, &refusal) && artifactNotFound(refusal) {
			return 0, nil, documentNotFound(err)
		}
		return 0, nil, err
	}
	approved := 0
	var passed []Review
	for _, review := range reviews {
		switch {
		case review.State != "approved" || review.Version >= version:
		case !review.ByPerson():
			passed = append(passed, review)
		default:
			approved = max(approved, review.Version)
		}
	}
	return approved, passed, nil
}

func documentNotFound(err error) error {
	return fmt.Errorf("%w: %w", ErrDocumentNotFound, err)
}

func (c *HTTPClient) Whoami(ctx context.Context) (Caller, error) {
	var caller Caller
	if err := c.request(ctx, http.MethodGet, "/api/v2/me", nil, &caller); err != nil {
		return Caller{}, err
	}
	return caller, nil
}

// TokenHolder is what Dispatch's GET /api/v2/me says of a token: the project the token names, nil
// where it names none, whether it was held to a project and lost it, and the scopes it holds.
type TokenHolder struct {
	Project     *string
	ProjectLost bool
	Scopes      []string
}

// CallerOf asks the Dispatch at baseURL who holds token: GET /api/v2/me with token as its bearer and
// no credential of the daemon's, bounded as every request of the client is. It follows no redirect,
// takes no answer but 200 OK, and reads the answer strictly (readTokenHolder).
func CallerOf(ctx context.Context, baseURL string, contract int, token string) (TokenHolder, error) {
	const path = "/api/v2/me"
	c := New(baseURL, contract, onlyOK{BearerTransport(token, nil)})
	var answer json.RawMessage
	if _, err := c.exchange(ctx, c.readBack, http.MethodGet, path, "", nil, &answer); err != nil {
		return TokenHolder{}, err
	}
	return readTokenHolder(path, answer)
}

// meField is how one field of GET /api/v2/me is typed, as Dispatch's MeV2 declares it.
type meField int

const (
	meNullableString meField = iota
	meBool
	meStrings
	meKind
)

var meFields = map[string]meField{
	"kind": meKind, "person": meNullableString, "session": meNullableString, "service": meNullableString,
	"project": meNullableString, "project_scope": meNullableString, "project_lost": meBool, "scopes": meStrings,
	"cut": meNullableString, "member_kind": meNullableString, "sign_in_required": meBool, "admin": meBool,
	"origins": meStrings,
}

// readTokenHolder reads the answer of GET /api/v2/me strictly: one JSON object in which each field
// Dispatch declares appears at most once, under its exact name and with its declared type; kind is
// user or agent, and scopes is present as a list of strings. A field Dispatch added later is
// passed over. Any other answer is an InvalidRead.
func readTokenHolder(path string, body []byte) (TokenHolder, error) {
	malformed := func(why string) (TokenHolder, error) { return TokenHolder{}, InvalidRead(path, why) }
	decoder := json.NewDecoder(bytes.NewReader(body))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return malformed("the response is not a JSON object")
	}
	var holder TokenHolder
	seen := map[string]bool{}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return malformed("the response is not a JSON object")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return malformed("the response is not a JSON object")
		}
		kind, declared := meFields[name]
		if !declared {
			continue
		}
		if seen[name] {
			return malformed("the response names " + name + " twice")
		}
		seen[name] = true
		null := bytes.Equal(bytes.TrimSpace(value), []byte("null"))
		switch kind {
		case meNullableString:
			var text *string
			if json.Unmarshal(value, &text) != nil {
				return malformed("the response's " + name + " is neither a string nor null")
			}
			if name == "project" {
				holder.Project = text
			}
		case meBool:
			var flag bool
			if null || json.Unmarshal(value, &flag) != nil {
				return malformed("the response's " + name + " is not a boolean")
			}
			if name == "project_lost" {
				holder.ProjectLost = flag
			}
		case meStrings:
			var list []*string
			if null || json.Unmarshal(value, &list) != nil || slices.Contains(list, nil) {
				return malformed("the response's " + name + " is not a list of strings")
			}
			if name == "scopes" {
				holder.Scopes = make([]string, len(list))
				for i, item := range list {
					holder.Scopes[i] = *item
				}
			}
		case meKind:
			var text string
			if null || json.Unmarshal(value, &text) != nil || text != "user" && text != "agent" {
				return malformed("the response's kind is neither user nor agent")
			}
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return malformed("the response is not a JSON object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return malformed("the response holds more than one JSON value")
	}
	if !seen["kind"] {
		return malformed("the response names no kind")
	}
	if !seen["scopes"] {
		return malformed("the response names no scopes")
	}
	return holder, nil
}

type onlyOK struct {
	base http.RoundTripper
}

func (o onlyOK) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := o.base.RoundTrip(r)
	if err != nil || response.StatusCode == http.StatusOK || response.StatusCode/100 != 2 {
		return response, err
	}
	_ = response.Body.Close()
	return nil, &Error{Status: response.StatusCode, Message: "Dispatch answered " + response.Status + ", not 200 OK"}
}

// CheckProjectRead verifies project visibility without relying on the issue list.
// The route returns null when no daemon setting exists. A proxy's successful response
// or a redirect does not prove access.
func (c *HTTPClient) CheckProjectRead(ctx context.Context, project string) error {
	path := "/api/v2/projects/" + url.PathEscape(project) + "/legion/daemon"
	var setting *struct {
		Project string `json:"project"`
	}
	if _, err := c.exchange(ctx, c.readBack, http.MethodGet, path, "", nil, &setting); err != nil {
		return err
	}
	if setting != nil && setting.Project != project {
		return fmt.Errorf("Dispatch GET %s: setting names a different project", path)
	}
	return nil
}

func (c *HTTPClient) request(ctx context.Context, method, path string, body, into any) error {
	return c.requestKeyed(ctx, method, path, "", body, into)
}

func (c *HTTPClient) requestKeyed(ctx context.Context, method, path, key string, body, into any) error {
	_, err := c.exchange(ctx, c.httpClient, method, path, key, body, into)
	return err
}

func (c *HTTPClient) exchange(ctx context.Context, client *http.Client, method, path, key string, body, into any) (http.Header, error) {
	payload, header, err := c.callWithHeaders(ctx, client, method, path, key, body, into != nil, nil)
	if err != nil || into == nil {
		return header, err
	}
	if err := c.decode(payload, into); err != nil {
		failure := fmt.Errorf("decode Dispatch %s %s response: %w", method, path, err)
		if method == http.MethodGet {
			failure = failedRead(path, "the response does not match the expected JSON", failure)
		}
		return nil, failure
	}
	return header, nil
}

func (c *HTTPClient) callWithHeaders(ctx context.Context, client *http.Client, method, path, key string, body any, decoded bool, headers http.Header) (_ []byte, _ http.Header, err error) {
	bounded, cancel := c.bounded(ctx, method, path)
	defer cancel()
	var unreadBodyStatus int
	if method == http.MethodGet {
		defer func() {
			if err == nil {
				return
			}
			cause := safeReadCause(err)
			if ctx.Err() == nil && errors.Is(bounded.Err(), context.DeadlineExceeded) && errors.Is(err, context.DeadlineExceeded) {
				cause = fmt.Sprintf("context deadline exceeded after %s", c.timeout)
			}
			if unreadBodyStatus != 0 {
				cause = "could not read the response body: " + cause
				if unreadBodyStatus/100 != 2 {
					cause = readHTTPStatus(unreadBodyStatus) + ", " + cause
				}
			}
			err = failedRead(path, cause, err)
		}()
	}

	var encoded []byte
	if body != nil {
		encoded, err = c.encode(body)
		if err != nil {
			return nil, nil, fmt.Errorf("encode Dispatch %s %s: %w", method, path, err)
		}
	}
	response, err := c.open(bounded, client, method, path, key, encoded, headers)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()
	echoed, replayed := keyedHeaders(response, key)
	if decoded && response.StatusCode/100 == 2 && (key == "" || echoed) && attachment(response.Header) {
		return nil, nil, fmt.Errorf("read Dispatch %s %s (%s): %w", method, path, response.Status, ErrStoredFile)
	}
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		unreadBodyStatus = response.StatusCode
		return nil, nil, c.unreadAnswer(method, path, err)
	}
	if response.StatusCode/100 != 2 {
		refusal := dispatchError(response.StatusCode, response.Status, payload)
		refusal.Echoed, refusal.Replayed = echoed, replayed
		return nil, nil, refusal
	}
	if key != "" && !echoed {
		return nil, nil, &Error{Status: response.StatusCode, Message: fmt.Sprintf("Dispatch's %s answer named no key back, so it is no answer of the keyed layer", response.Status), Replayed: replayed}
	}
	return payload, response.Header, nil
}

func (c *HTTPClient) bounded(ctx context.Context, method, path string) (context.Context, context.CancelFunc) {
	if c.requestClock != nil {
		if clk := c.requestClock(method, path); clk != nil {
			return clk.WithTimeout(ctx, c.timeout)
		}
	}
	return context.WithTimeout(ctx, c.timeout)
}

func (c *HTTPClient) open(ctx context.Context, client *http.Client, method, path, key string, encoded []byte, headers http.Header) (*http.Response, error) {
	route := c.baseURL + path
	request, err := http.NewRequestWithContext(ctx, method, route, bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("create Dispatch %s %s: %w", method, path, redact.RequestError(dispatchServer, route, err))
	}
	for name, values := range headers {
		request.Header[name] = values
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", c.userAgent)
	request.Header.Set(DaemonContractHeader, c.contract)
	if encoded != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		request.Header.Set(IdempotencyKeyHeader, key)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("call Dispatch %s %s: %w", method, path, transportFailure(redact.RequestError(dispatchServer, route, err)))
	}
	return response, nil
}

func (c *HTTPClient) unreadAnswer(method, path string, err error) error {
	return fmt.Errorf("read Dispatch %s %s: %w", method, path, transportFailure(redact.RequestError(dispatchServer, c.baseURL+path, err)))
}

func keyedHeaders(response *http.Response, key string) (echoed, replayed bool) {
	return key != "" && response.Header.Get(IdempotencyKeyHeader) == key,
		strings.TrimSpace(response.Header.Get(IdempotencyReplayedHeader)) == "?1"
}

var ErrStoredFile = errors.New("the answer is a stored file's bytes (Content-Disposition: attachment), not Dispatch's JSON")

func attachment(header http.Header) bool {
	disposition, _, _ := strings.Cut(header.Get("Content-Disposition"), ";")
	return strings.EqualFold(strings.TrimSpace(disposition), "attachment")
}

func TransportRefusal(err error) bool {
	var certErr *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	return errors.As(err, &certErr) || errors.As(err, &record) || tlsalert.In(err) ||
		errors.Is(err, http.ErrSchemeMismatch)
}

func transportFailure(err error) error {
	if TransportRefusal(err) {
		return err
	}
	return &TransientError{Err: err}
}

const DaemonSessionPrefix = "legion-daemon:"

func DaemonSession(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return DaemonSessionPrefix + project
}

func (c *HTTPClient) actor(key string) actor {
	if c.session != "" {
		return sessionActor(c.session)
	}
	return sessionActor(DaemonSession(key))
}

func sessionActor(session string) actor {
	return actor{Kind: "session", ID: session}
}

func dispatchError(status int, statusText string, payload []byte) *Error {
	var response struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(payload, &response); err != nil {
		response.Error = strings.TrimSpace(string(payload))
	}
	if response.Error == "" {
		response.Error = statusText
	}
	return &Error{Status: status, Code: response.Code, Message: response.Error}
}
