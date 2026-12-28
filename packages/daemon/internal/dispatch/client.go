package dispatch

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/tlsalert"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
	log          *slog.Logger
	contract     string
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

func Logs(log *slog.Logger) Option {
	return func(c *HTTPClient) {
		if log != nil {
			c.log = log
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
		log:      slog.Default(),
		contract: strconv.Itoa(contract),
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
	var response []issueSummaryResponse
	if err := c.request(ctx, http.MethodGet, "/api/v1/issues?"+query.Encode(), nil, &response); err != nil {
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

func (c *HTTPClient) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (DeliveryRankAnswer, error) {
	if returned == nil {
		returned = []string{}
	}
	if starting == nil {
		starting = []string{}
	}
	if holding == nil {
		holding = []string{}
	}
	if waiting == nil {
		waiting = []string{}
	}
	body := struct {
		Returned []string `json:"returned"`
		Starting []string `json:"starting"`
		Holding  []string `json:"holding"`
		Waiting  []string `json:"waiting"`
	}{returned, starting, holding, waiting}
	var response deliveryRankResponse
	path := "/api/v1/projects/" + url.PathEscape(project) + "/delivery-rank"
	if err := c.request(ctx, http.MethodPost, path, body, &response); err != nil {
		if NoRoute(err) {
			err = fmt.Errorf("%w: %w", ErrNoDeliveryRankRoute, err)
		}
		return DeliveryRankAnswer{}, err
	}
	if response.Unread != nil {
		return DeliveryRankAnswer{Unread: response.Unread}, nil
	}
	return DeliveryRankAnswer{Decision: &response.RankDecision}, nil
}

func (c *HTTPClient) ParkedLabelled(ctx context.Context, project string) ([]IssueSummary, error) {
	query := url.Values{}
	query.Set("project", project)
	query.Set("label", LegionLabel)
	query["status"] = ParkedStatuses

	var response []issueSummaryResponse
	if err := c.request(ctx, http.MethodGet, "/api/v1/issues?"+query.Encode(), nil, &response); err != nil {
		return nil, err
	}
	issues := make([]IssueSummary, len(response))
	for i, issue := range response {
		issues[i] = issue.summary()
	}
	return issues, nil
}

func (c *HTTPClient) IssueRow(ctx context.Context, key string) (Issue, error) {
	issue, _, err := c.issueRowWithPath(ctx, key)
	return issue, err
}

func (c *HTTPClient) issueRowWithPath(ctx context.Context, key string) (Issue, string, error) {
	var response issueResponse
	path, err := c.readIssue(ctx, key, issueReads[:], issueRowFallback, &response)
	if err != nil {
		return Issue{}, "", err
	}
	return response.issue(), path, nil
}

func ReadIssueRowWithPath(ctx context.Context, client Client, key string) (Issue, string, error) {
	if reader, ok := client.(*HTTPClient); ok {
		return reader.issueRowWithPath(ctx, key)
	}
	issue, err := client.IssueRow(ctx, key)
	return issue, "", err
}

func (c *HTTPClient) IssueChildren(ctx context.Context, key string) (IssueFamily, error) {
	var response struct {
		IssueFamily
		RequirementsAsNodes issueMarker `json:"requirements_as_nodes"`
	}
	path, err := c.readIssue(ctx, key, childrenReads[:], issueChildrenFallback, &response)
	if err != nil {
		return IssueFamily{}, err
	}
	if response.Children == nil {
		return IssueFamily{}, fmt.Errorf("Dispatch's answer of GET %s has no children member", path)
	}
	response.IssueFamily.RequirementsAsNodes = bool(response.RequirementsAsNodes)
	return response.IssueFamily, nil
}

func (c *HTTPClient) SpecificationChecks(ctx context.Context, key string, revision *int64) (SpecChecks, error) {
	path := specificationPath(key, revision)
	var answer SpecChecks
	if err := c.request(ctx, http.MethodGet, path, nil, &answer); err != nil {
		return SpecChecks{}, err
	}
	if answer.Checks == nil || answer.Digest == "" || (revision != nil && answer.Revision != *revision) {
		return SpecChecks{}, InvalidRead(path, "expected the requested specification revision, its digest and checks")
	}
	for _, check := range answer.Checks {
		if check.ID == "" || (check.State != "settled" && check.State != "proposed") {
			return SpecChecks{}, InvalidRead(path, "a specification check lacks an identity or a valid state")
		}
	}
	return answer, nil
}

func (c *HTTPClient) SpecificationBasis(ctx context.Context, key string, revision *int64, completeTargets bool) (SpecBasis, error) {
	path := specificationPath(key, revision)
	if completeTargets {
		if revision == nil {
			path += "?complete_targets=true"
		} else {
			path += "&complete_targets=true"
		}
	}
	var answer SpecBasis
	if err := c.request(ctx, http.MethodGet, path, nil, &answer); err != nil {
		return SpecBasis{}, err
	}
	if answer.Requirements == nil || answer.Checks == nil || answer.Digest == "" || answer.Revision == nil || *answer.Revision < 0 ||
		(revision != nil && *answer.Revision != *revision) {
		return SpecBasis{}, InvalidRead(path, "expected the requested specification revision, its digest, requirements and checks")
	}
	for _, req := range answer.Requirements {
		if req.Kind != "requirement" || req.ID == "" || req.Ref != "dispatch://requirement/"+req.ID ||
			(req.State != "settled" && req.State != "proposed") {
			return SpecBasis{}, InvalidRead(path, "a specification requirement lacks an identity or a valid state")
		}
	}
	for _, check := range answer.Checks {
		if check.ID == "" || (check.State != "settled" && check.State != "proposed") {
			return SpecBasis{}, InvalidRead(path, "a specification check lacks an identity or a valid state")
		}
	}
	return answer, nil
}

func specificationPath(key string, revision *int64) string {
	path := "/api/v2/issues/" + url.PathEscape(key) + "/requirements"
	if revision != nil {
		path += "?revision=" + strconv.FormatInt(*revision, 10)
	}
	return path
}

func ReadApprovedSpecification(ctx context.Context, client Client, issue Issue, approval Approval) (SpecBasis, error) {
	if !approval.Primary || approval.IssueKey != issue.Key || !approval.ByPerson() || !approval.Stands() ||
		approval.QueryRevision == nil || *approval.QueryRevision < 0 || approval.DigestOwed == nil ||
		deref(approval.ContentSHA256) == "" || deref(approval.CurrentSHA256) == "" {
		return SpecBasis{}, fmt.Errorf("Dispatch did not show a standing specification review by a person on the primary document of %s", issue.Key)
	}
	answer, err := client.SpecificationBasis(ctx, issue.Key, approval.QueryRevision, false)
	if err != nil {
		return SpecBasis{}, err
	}
	if answer.Digest != *approval.ContentSHA256 || answer.Digest != *approval.CurrentSHA256 {
		return SpecBasis{}, fmt.Errorf("the digest of the stored specification of %s at query revision %d differs from the standing approval", issue.Key, *approval.QueryRevision)
	}
	return answer, nil
}

const (
	issueRowFallback      = "Dispatch does not serve the issue row read; reading the issue's whole detail"
	issueChildrenFallback = "Dispatch does not serve the issue children read; reading the issue's whole detail"
)

func (c *HTTPClient) readIssue(ctx context.Context, key string, reads []issueRead, fallback string, into any) (string, error) {
	escaped := url.PathEscape(key)
	first := reads[0]
	path := first.route + escaped + first.requirementsQuery
	err := c.request(ctx, http.MethodGet, path, nil, into)
	if requirementsMemberNotServed(err) {
		path = first.path(escaped)
		err = c.request(ctx, http.MethodGet, path, nil, into)
	}
	for _, next := range reads[1:] {
		if !issueReadNotServed(err) {
			return path, err
		}
		nextPath := next.path(escaped)
		c.log.Warn(fallback, "issue", key, "refused", ReadFailureDetail(err), "next_read", http.MethodGet+" "+nextPath)
		path = nextPath
		err = c.request(ctx, http.MethodGet, path, nil, into)
	}
	return path, err
}

type issueRead struct{ route, query, requirementsQuery string }

func (r issueRead) path(escaped string) string { return r.route + escaped + r.query }

var issueReads = [...]issueRead{
	{route: "/api/v2/issues/", query: "?exclude=artifacts", requirementsQuery: "?exclude=artifacts&include=requirements_as_nodes"},
	{route: "/api/v2/issues/"},
	{route: "/api/v1/issues/"},
}

var childrenReads = [...]issueRead{
	{route: "/api/v2/issues/", query: "?exclude=artifacts&include=children", requirementsQuery: "?exclude=artifacts&include=children,requirements_as_nodes"},
	{route: "/api/v2/issues/", query: "?include=children"},
	{route: "/api/v1/issues/"},
}

func (c *HTTPClient) IssueResults(ctx context.Context, key string) (IssueResults, error) {
	return c.issueResults(ctx, key, "")
}

func (c *HTTPClient) IssueResultsAt(ctx context.Context, key, commit string) (IssueResults, error) {
	if commit == "" {
		return IssueResults{}, fmt.Errorf("read the results of %s at a commit: no commit is named", key)
	}
	return c.issueResults(ctx, key, commit)
}

func (c *HTTPClient) issueResults(ctx context.Context, key, commit string) (IssueResults, error) {
	path := "/api/v1/issues/" + url.PathEscape(key) + "/results"
	if commit != "" {
		path += "?" + url.Values{"at": {commit}}.Encode()
	}
	var response IssueResults
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return IssueResults{}, err
	}
	if response.Issue != key {
		return IssueResults{}, fmt.Errorf("read the results of %s: Dispatch answered the results of %q", key, response.Issue)
	}
	return response, nil
}

func issueReadNotServed(err error) bool {
	var refusal *Error
	if !errors.As(err, &refusal) {
		return false
	}
	switch {
	case refusal.Status < http.StatusBadRequest, httpoutage.Is(refusal.Status),
		refusal.Status == http.StatusNotFound && refusal.Code == IssueNotFound:
		return false
	}
	return true
}

func requirementsMemberNotServed(err error) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusBadRequest && refusal.Code == "INVALID_QUERY" &&
		strings.HasPrefix(refusal.Message, "include takes ") && strings.HasSuffix(refusal.Message, `; "requirements_as_nodes" is none of them`)
}

func (c *HTTPClient) WebhookAppInstalled(ctx context.Context, repo string) (bool, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var response struct {
		Installed bool `json:"installed"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v1/github/app-installation/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil, &response); err != nil {
		return false, err
	}
	return response.Installed, nil
}

func (c *HTTPClient) ProjectDefaultRepo(ctx context.Context, project string) (string, error) {
	var projects []struct {
		Key         string `json:"key"`
		DefaultRepo string `json:"default_repo"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v1/projects", nil, &projects); err != nil {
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

func (c *HTTPClient) SetStatusAtKeyed(ctx context.Context, issue Issue, status, key string) (Issue, error) {
	return c.setStatus(ctx, issue, status, key)
}

func (c *HTTPClient) setStatus(ctx context.Context, issue Issue, status, key string) (Issue, error) {
	var response issueResponse
	if err := c.requestKeyed(ctx, http.MethodPatch, "/api/v1/issues/"+url.PathEscape(issue.Key), key, daemonWrite{
		Status:           status,
		ExpectedSequence: issue.LastSeq,
		Actor:            c.actor(issue.Key),
	}, &response); err != nil {
		return Issue{}, err
	}
	answered := response.issue()
	if answered.Status != "" && answered.Status != status && answered.LastSeq == issue.LastSeq {
		return answered, &StatusKept{Asked: status, Issue: answered}
	}
	return answered, nil
}

func (c *HTTPClient) SetAcceptanceStatus(ctx context.Context, write AcceptanceWrite) (Issue, error) {
	var response issueResponse
	if err := c.requestKeyed(ctx, http.MethodPatch, "/api/v1/issues/"+url.PathEscape(write.Issue), write.Key, daemonWrite{
		Status:                    write.Status,
		ExpectedSequence:          write.Sequence,
		RefuseOpenForeignChildren: true,
		Actor:                     c.actor(write.Issue),
	}, &response); err != nil {
		return Issue{}, err
	}
	return response.issue(), nil
}

func (c *HTTPClient) SetStatusMarked(ctx context.Context, issue Issue, status, writeID string, keyRound int) (Issue, error) {
	var response issueResponse
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(issue.Key)+"/status-writes",
		statusWriteKey(writeID, issue.LastSeq, keyRound), markedStatusWrite{
			Status:           status,
			ExpectedSequence: issue.LastSeq,
			WriteID:          writeID,
			Actor:            c.actor(issue.Key),
		}, &response); err != nil {
		return Issue{}, err
	}
	return response.issue(), nil
}

func (c *HTTPClient) ReleaseClaim(ctx context.Context, key string) error {
	return c.request(ctx, http.MethodDelete, "/api/v1/issues/"+url.PathEscape(key)+"/claim", daemonWrite{Actor: c.actor(key)}, nil)
}

func (c *HTTPClient) PutGatedSteps(ctx context.Context, project string, steps []string) error {
	if steps == nil {
		steps = []string{}
	}
	return c.request(ctx, http.MethodPut, "/api/v1/projects/"+url.PathEscape(project)+"/gated-steps", gatedStepsWrite{
		Steps: steps,
		Actor: c.actor(project),
	}, nil)
}

type ProjectControllerPublication struct {
	Session       *string `json:"session"`
	StatusSession *string `json:"status_session"`
	Revision      int64   `json:"revision"`
}

type ProjectControllerRecord struct {
	Session       *string    `json:"session"`
	StatusSession *string    `json:"status_session"`
	WrittenAt     *time.Time `json:"written_at"`
	Revision      *int64     `json:"revision"`
}

func (c *HTTPClient) PutProjectController(ctx context.Context, project string, publication ProjectControllerPublication) (ProjectControllerRecord, error) {
	var stored ProjectControllerRecord
	if err := c.request(ctx, http.MethodPut, "/api/v1/projects/"+url.PathEscape(project)+"/controller", struct {
		ProjectControllerPublication
		Actor actor `json:"actor"`
	}{publication, c.actor(project)}, &stored); err != nil {
		return ProjectControllerRecord{}, err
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

func (c *HTTPClient) PutStep(ctx context.Context, key, id string, write StepWrite) error {
	return c.request(ctx, http.MethodPut, "/api/v1/issues/"+url.PathEscape(key)+"/steps/"+url.PathEscape(id), stepWrite{
		StepWrite: write,
		Actor:     c.actor(key),
	}, nil)
}

func (c *HTTPClient) PutStepRating(ctx context.Context, key, id string, write StepWrite, rating PlanRating) error {
	return c.request(ctx, http.MethodPut, "/api/v1/issues/"+url.PathEscape(key)+"/steps/"+url.PathEscape(id)+"/rating", stepRatingWrite{
		StepWrite:  write,
		PlanRating: rating,
		Actor:      c.actor(key),
	}, nil)
}

func (c *HTTPClient) PutStepExperiment(ctx context.Context, key, id string, write StepWrite, experiment StepExperiment) error {
	return c.request(ctx, http.MethodPut, "/api/v1/issues/"+url.PathEscape(key)+"/steps/"+url.PathEscape(id)+"/experiment", stepExperimentWrite{
		StepWrite:      write.identity(),
		StepExperiment: experiment,
		Actor:          c.actor(key),
	}, nil)
}

func (c *HTTPClient) PutStepCommits(ctx context.Context, key, id string, write StepWrite, commits StepCommits) error {
	return c.request(ctx, http.MethodPut, "/api/v1/issues/"+url.PathEscape(key)+"/steps/"+url.PathEscape(id)+"/commit-set", stepCommitsWrite{
		StepWrite:   write.identity(),
		StepCommits: commits,
		Actor:       c.actor(key),
	}, nil)
}

func (c *HTTPClient) PutPlan(ctx context.Context, key, id string, plan PlanWrite) error {
	return c.request(ctx, http.MethodPut, "/api/v1/issues/"+url.PathEscape(key)+"/plans/"+url.PathEscape(id), planWrite{
		PlanWrite: plan,
		Actor:     c.actor(key),
	}, nil)
}

func (c *HTTPClient) PutAttestation(ctx context.Context, issue string, key AttestationKey, write AttestationWrite) error {
	path := fmt.Sprintf("/api/v1/issues/%s/attestations/%d/%s/%s/%d", url.PathEscape(issue), key.Generation,
		url.PathEscape(key.Task), url.PathEscape(key.Attester), key.Place)
	return c.request(ctx, http.MethodPut, path, attestationWrite{AttestationWrite: write, Actor: c.actor(issue)}, nil)
}

func (c *HTTPClient) HandOver(ctx context.Context, issue Issue, status string) error {
	write := daemonWrite{Status: status, ExpectedSequence: issue.LastSeq, Actor: c.actor(issue.Key)}
	if !issue.HandedOver {
		write.LabelsAdd = []string{LegionLabel}
	}
	return c.request(ctx, http.MethodPatch, "/api/v1/issues/"+url.PathEscape(issue.Key), write, nil)
}

func (c *HTTPClient) PostComment(ctx context.Context, key, body, idempotencyKey string) error {
	return c.requestKeyed(ctx, http.MethodPost, "/api/v1/issues/"+url.PathEscape(key)+"/comments", idempotencyKey, daemonWrite{
		Body:  body,
		Actor: c.actor(key),
	}, nil)
}

func IssueArtifactsPath(key string) string {
	return "/api/v1/issues/" + url.PathEscape(key) + "/artifacts"
}

func (c *HTTPClient) Artifacts(ctx context.Context, key string) ([]Artifact, error) {
	var response []issueArtifactResponse
	if err := c.request(ctx, http.MethodGet, IssueArtifactsPath(key), nil, &response); err != nil {
		return nil, err
	}
	artifacts := make([]Artifact, len(response))
	for i, artifact := range response {
		latest := 0
		for _, version := range artifact.Versions {
			latest = max(latest, version.Number)
		}
		artifacts[i] = Artifact{
			ID: artifact.ID, Slug: artifact.Slug, Kind: artifact.Kind, Primary: artifact.Primary, Role: artifact.Role,
			LatestVersion: latest,
		}
	}
	return artifacts, nil
}

func (c *HTTPClient) UploadArtifact(ctx context.Context, key, name, content string) (string, error) {
	var response struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := c.request(ctx, http.MethodPost, "/api/v1/issues/"+url.PathEscape(key)+"/artifacts", artifactUpload{
		Name:    name,
		Content: content,
		Actor:   c.actor(key),
	}, &response); err != nil {
		return "", err
	}
	if response.Artifact.Slug == "" {
		return "", fmt.Errorf("upload Dispatch document %s of %s: the answer names no slug", name, key)
	}
	return response.Artifact.Slug, nil
}

// whole-document token, the number of its newest version and its count of deletes. The route also
// answers the document's markdown, which is not kept. A 404 ARTIFACT_NOT_FOUND, an issue that
// holds no document of that slug, is ErrDocumentNotFound wrapped around Dispatch's own refusal, so
// a caller tells a document never written from a read that failed.
func (c *HTTPClient) ArtifactToken(ctx context.Context, key, slug string) (DocumentToken, error) {
	var response struct {
		Token       string `json:"token"`
		Version     *int   `json:"version"`
		DeleteCount *int64 `json:"delete_count"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v1/issues/"+url.PathEscape(key)+"/artifacts/"+url.PathEscape(slug)+"/text", nil, &response); err != nil {
		var refusal *Error
		if errors.As(err, &refusal) && artifactNotFound(refusal) {
			return DocumentToken{}, documentNotFound(err)
		}
		return DocumentToken{}, err
	}
	if response.Token == "" {
		return DocumentToken{}, fmt.Errorf("read the token of Dispatch document %s of %s: the answer names no token", slug, key)
	}
	read := DocumentToken{Token: response.Token, DeleteCount: response.DeleteCount}
	if response.Version != nil {
		read.Version = *response.Version
	}
	return read, nil
}

// whole-document token over names (precondition.document), at the count of deletes over names
// (delete_count), and returns the slug Dispatch filed it under. An empty token names none, which is
// the first write of a document. A token the document moved past is refused 409
// PRECONDITION_FAILED, whose body names the token that stands (current.document): that refusal is
// a *StaleDocument carrying it, so the caller can write again over what stands now. Every other
// refusal is Dispatch's *Error, as every route's is.
func (c *HTTPClient) UploadArtifactOver(ctx context.Context, key, name, content string, over DocumentToken) (string, error) {
	upload := artifactUpload{Name: name, Content: content, Actor: c.actor(key), DeleteCount: over.DeleteCount}
	if over.Token != "" {
		upload.Precondition = &uploadPrecondition{Document: over.Token}
	}
	payload, err := c.call(ctx, http.MethodPost, "/api/v1/issues/"+url.PathEscape(key)+"/artifacts", upload)
	var refusal *Error
	if errors.As(err, &refusal) && refusal.Status == http.StatusConflict && refusal.Code == preconditionFailed {
		var stale struct {
			Current struct {
				Document string `json:"document"`
			} `json:"current"`
		}
		_ = json.Unmarshal(payload, &stale)
		return "", &StaleDocument{Current: stale.Current.Document, Err: refusal}
	}
	if err != nil {
		return "", err
	}
	var response struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(payload, &response); err != nil {
		return "", fmt.Errorf("decode Dispatch POST upload of %s of %s response: %w", name, key, err)
	}
	if response.Artifact.Slug == "" {
		return "", fmt.Errorf("upload Dispatch document %s of %s: the answer names no slug", name, key)
	}
	return response.Artifact.Slug, nil
}

const preconditionFailed = "PRECONDITION_FAILED"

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
	var events []json.RawMessage
	if err := c.request(ctx, http.MethodGet, "/api/v1/issues/"+url.PathEscape(key)+"/events?"+query.Encode(), nil, &events); err != nil {
		return EventPage{}, err
	}
	last := after
	for i, raw := range events {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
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

type EventPage struct {
	Events []json.RawMessage
	Last   int64
	More   bool
}

func (c *HTTPClient) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if id < 1 {
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: an event id is 1 or more", id, key)
	}
	var events []json.RawMessage
	if err := c.requestThrough(ctx, c.readBack, http.MethodGet, "/api/v1/issues/"+url.PathEscape(key)+"/events?ids="+strconv.FormatInt(id, 10), "", nil, &events); err != nil {
		return nil, false, err
	}
	switch {
	case events == nil:
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: Dispatch answered null, not a list of events", id, key)
	case len(events) == 0:
		return nil, false, nil
	case len(events) > 1:
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: Dispatch answered %d events, not one", id, key, len(events))
	}
	var event struct {
		ID       *int64  `json:"id"`
		IssueKey *string `json:"issue_key"`
	}
	if err := json.Unmarshal(events[0], &event); err != nil {
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: %w", id, key, err)
	}
	switch {
	case event.ID == nil || event.IssueKey == nil:
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: Dispatch answered an event that names no id or no issue", id, key)
	case *event.ID != id || *event.IssueKey != key:
		return nil, false, fmt.Errorf("read Dispatch event %d of %s: Dispatch answered event %d of %s", id, key, *event.ID, *event.IssueKey)
	}
	return events[0], true, nil
}

func (c *HTTPClient) ProjectEvent(ctx context.Context, project string, id int64) (json.RawMessage, bool, error) {
	if id < 1 {
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: an event id is 1 or more", id, project)
	}
	var events []json.RawMessage
	if err := c.requestThrough(ctx, c.readBack, http.MethodGet, "/api/v1/events/log?after="+strconv.FormatInt(id-1, 10)+"&limit=1", "", nil, &events); err != nil {
		return nil, false, err
	}
	switch {
	case events == nil:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered null, not a list of events", id, project)
	case len(events) == 0:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: %w", id, project, ErrEventBeyondHorizon)
	case len(events) > 1:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered %d events, not one", id, project, len(events))
	}
	var event struct {
		ID      *int64  `json:"id"`
		Project *string `json:"project"`
	}
	if err := json.Unmarshal(events[0], &event); err != nil {
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: %w", id, project, err)
	}
	switch {
	case event.ID == nil:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered an event that names no id", id, project)
	case *event.ID < id:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered event %d", id, project, *event.ID)
	case *event.ID > id:
		return nil, false, nil
	case event.Project == nil:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered an event that names no project", id, project)
	case *event.Project != project:
		return nil, false, fmt.Errorf("read Dispatch project event %d of %s: Dispatch answered an event of %s", id, project, *event.Project)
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

// NoticeBody is the body of one post of an issue, with Event, the type of the event that created
// it: comment.created, or message.created for a notice a daemon before comments posted.
type NoticeBody struct {
	Event string
	Body  string
}

func (c *HTTPClient) NoticeBodiesSince(ctx context.Context, key string, since time.Time) ([]NoticeBody, error) {
	before := int64(0)
	bodies := []NoticeBody{}
	for {
		query := url.Values{}
		query.Set("order", "desc")
		query.Set("limit", fmt.Sprint(eventPageLimit))
		if before != 0 {
			query.Set("before", fmt.Sprint(before))
		}
		var events []issueEventResponse
		path := "/api/v1/issues/" + url.PathEscape(key) + "/events?" + query.Encode()
		if err := c.request(ctx, http.MethodGet, path, nil, &events); err != nil {
			return nil, err
		}
		if len(events) == 0 {
			return bodies, nil
		}
		for _, event := range events {
			if event.CreatedAt.Before(since) {
				return bodies, nil
			}
			var whole func(ctx context.Context, key, id string) (string, error)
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
			body := post.Body
			if post.BodyTruncated {
				read, err := whole(ctx, key, post.ID)
				if err != nil {
					return nil, err
				}
				body = read
			}
			bodies = append(bodies, NoticeBody{Event: event.Type, Body: body})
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

func (c *HTTPClient) commentBody(ctx context.Context, key, id string) (string, error) {
	var response struct {
		Comment struct {
			Body string `json:"body"`
		} `json:"comment"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v1/comments/"+url.PathEscape(id), nil, &response); err != nil {
		return "", fmt.Errorf("read Dispatch comment %s of %s: %w", id, key, err)
	}
	if response.Comment.Body == "" {
		return "", fmt.Errorf("read Dispatch comment %s of %s: the comment carries no body", id, key)
	}
	return response.Comment.Body, nil
}

func (c *HTTPClient) messageBody(ctx context.Context, key, id string) (string, error) {
	var response struct {
		Message struct {
			Body string `json:"body"`
		} `json:"message"`
	}
	path := "/api/v1/issues/" + url.PathEscape(key) + "/messages/" + url.PathEscape(id)
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return "", fmt.Errorf("read Dispatch message %s of %s: %w", id, key, err)
	}
	if response.Message.Body == "" {
		return "", fmt.Errorf("read Dispatch message %s of %s: the message carries no body", id, key)
	}
	return response.Message.Body, nil
}

func ArtifactPath(id string) string {
	return "/api/v1/artifacts/" + url.PathEscape(id)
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
		QueryRevision:  response.Approval.QueryRevision,
		ContentSHA256:  response.Approval.ContentSHA256,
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
	if err := c.request(ctx, http.MethodGet, "/api/v1/asks/"+url.PathEscape(id), nil, &response); err != nil {
		return Ask{}, err
	}
	if response.Ask.State == "" {
		return Ask{}, fmt.Errorf("Dispatch ask %q answered no state", id)
	}
	read := Ask{State: response.Ask.State}
	switch answer, resolution := response.Ask.Answer, response.Ask.Resolution; {
	case read.State == "answered" && answer != nil && answer.User != "":
		read.ClosedBy = Actor{Kind: "user", ID: answer.User}
	case resolution != nil:
		read.ClosedBy = Actor(resolution.Actor)
	}
	return read, nil
}

func (c *HTTPClient) Reviews(ctx context.Context, artifactID string) ([]Review, error) {
	var response []reviewResponse
	path := "/api/v1/artifacts/" + url.PathEscape(artifactID) + "/reviews"
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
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
	if err := c.request(ctx, http.MethodGet, "/api/v1/artifacts/"+url.PathEscape(artifactID)+"/versions/"+strconv.Itoa(version), nil, &response); err != nil {
		return "", err
	}
	if response.Markdown == nil {
		return "", fmt.Errorf("Dispatch artifact %q version %d answered no markdown: it is no document", artifactID, version)
	}
	return *response.Markdown, nil
}

func (c *HTTPClient) VersionBlocks(ctx context.Context, artifactID string, version int) ([]DocumentBlock, error) {
	return c.versionBlocks(ctx, artifactID, version, "blocks=true")
}

func (c *HTTPClient) versionBlocks(ctx context.Context, artifactID string, version int, query string) ([]DocumentBlock, error) {
	path := "/api/v1/artifacts/" + url.PathEscape(artifactID) + "/versions/" + strconv.Itoa(version) + "?" + query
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
	blocks, err := c.versionBlocks(ctx, artifactID, version, "blocks=true&task-identities=true")
	if err != nil {
		return DocumentVersion{}, err
	}
	document := DocumentVersion{ArtifactID: artifactID, Version: version, Blocks: blocks}
	var artifact struct {
		IssueKey *string `json:"issue_key"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v1/artifacts/"+url.PathEscape(artifactID), nil, &artifact); err != nil {
		return DocumentVersion{}, err
	}
	if artifact.IssueKey != nil {
		document.IssueKey = *artifact.IssueKey
	}
	return document, nil
}

func (c *HTTPClient) ArtifactChanges(ctx context.Context, artifactID string, from, to int) (ArtifactChanges, error) {
	query := url.Values{}
	query.Set("from", fmt.Sprint(from))
	query.Set("to", fmt.Sprint(to))
	var changes ArtifactChanges
	if err := c.request(ctx, http.MethodGet, "/api/v1/artifacts/"+url.PathEscape(artifactID)+"/changes?"+query.Encode(), nil, &changes); err != nil {
		var refusal *Error
		switch {
		case !errors.As(err, &refusal):
		case artifactNotFound(refusal):
			return ArtifactChanges{}, documentNotFound(err)
		case NoRoute(err), refusal.Status == http.StatusMethodNotAllowed:
			return ArtifactChanges{}, fmt.Errorf("%w: %w", ErrNoChangesRoute, err)
		}
		return ArtifactChanges{}, err
	}
	return changes, nil
}

func (c *HTTPClient) ApprovedVersionBefore(ctx context.Context, artifactID string, version int) (int, []Review, error) {
	var response []reviewResponse
	if err := c.request(ctx, http.MethodGet, "/api/v1/artifacts/"+url.PathEscape(artifactID)+"/reviews", nil, &response); err != nil {
		var refusal *Error
		if errors.As(err, &refusal) && artifactNotFound(refusal) {
			return 0, nil, documentNotFound(err)
		}
		return 0, nil, err
	}
	reviews, err := decodeReviews(artifactID, response)
	if err != nil {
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

func (c *HTTPClient) WriteHandoff(ctx context.Context, write HandoffWrite) (Handoff, error) {
	path := "/api/v1/issues/" + url.PathEscape(write.Issue) + "/handoffs/" + url.PathEscape(write.Phase)
	var written handoffResponse
	err := c.requestKeyed(ctx, http.MethodPost, path, write.Key, handoffWriteBody{StepSession: write.Session, Body: write.Body}, &written)
	if err == nil {
		if differs := c.handoffNotOwn(write, written); differs != "" {
			return Handoff{}, fmt.Errorf("Dispatch answered the %s handoff write of %s with version %d (id %s), which %s: the write failed",
				write.Phase, write.Issue, written.Version, written.ID, differs)
		}
		return written.handoff(), nil
	}
	if VerdictOf(err) != Committed {
		return Handoff{}, err
	}
	var newest handoffResponse
	if readErr := c.request(ctx, http.MethodGet, path+"/latest", nil, &newest); readErr != nil {
		return Handoff{}, fmt.Errorf("%w; read the newest %s handoff of %s: %w", err, write.Phase, write.Issue, readErr)
	}
	if differs := c.handoffNotOwn(write, newest); differs != "" {
		return Handoff{}, fmt.Errorf("%w; the newest %s handoff of %s, version %d, %s", err, write.Phase, write.Issue, newest.Version, differs)
	}
	if stored := StoredHandoffBody(write.Body); newest.Body != stored {
		return Handoff{}, fmt.Errorf("%w; the newest %s handoff of %s, version %d, is the daemon's for %s and holds another report (%d bytes, not this write's %d)",
			err, write.Phase, write.Issue, newest.Version, write.Session, len(newest.Body), len(stored))
	}
	return newest.handoff(), nil
}

func StoredHandoffBody(body string) string {
	return strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
}

func (c *HTTPClient) handoffNotOwn(write HandoffWrite, recorded handoffResponse) string {
	writer := c.actor(write.Issue)
	switch {
	case recorded.Author.Kind != writer.Kind || recorded.Author.ID != writer.ID:
		return fmt.Sprintf("is %s %s's, not the daemon's own (%s %s)", recorded.Author.Kind, recorded.Author.ID, writer.Kind, writer.ID)
	case recorded.StepSession == "":
		return fmt.Sprintf("names no step_session, not %s: a Dispatch that stores no step_session took the write and dropped it", write.Session)
	case recorded.StepSession != write.Session:
		return fmt.Sprintf("names step_session %s, not %s", recorded.StepSession, write.Session)
	}
	return ""
}

func (c *HTTPClient) Whoami(ctx context.Context) (Caller, error) {
	var caller Caller
	if err := c.request(ctx, http.MethodGet, "/api/v1/whoami", nil, &caller); err != nil {
		return Caller{}, err
	}
	return caller, nil
}

// CheckProjectRead verifies project visibility without relying on the issue list.
// The route returns null when no daemon setting exists. A proxy's successful response
// or a redirect does not prove access.
func (c *HTTPClient) CheckProjectRead(ctx context.Context, project string) error {
	path := "/api/v1/projects/" + url.PathEscape(project) + "/legion/daemon"
	var setting *struct {
		Project string `json:"project"`
	}
	if err := c.requestThrough(ctx, c.readBack, http.MethodGet, path, "", nil, &setting); err != nil {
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
	return c.requestThrough(ctx, c.httpClient, method, path, key, body, into)
}

func (c *HTTPClient) requestThrough(ctx context.Context, client *http.Client, method, path, key string, body, into any) error {
	payload, err := c.callThrough(ctx, client, method, path, key, body, into != nil)
	if err != nil {
		return err
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(payload, into); err != nil {
		failure := fmt.Errorf("decode Dispatch %s %s response: %w", method, path, err)
		if method == http.MethodGet {
			return failedRead(path, "the response does not match the expected JSON", failure)
		}
		return failure
	}
	return nil
}

func (c *HTTPClient) call(ctx context.Context, method, path string, body any) ([]byte, error) {
	return c.callKeyed(ctx, method, path, "", body, false)
}

func (c *HTTPClient) callKeyed(ctx context.Context, method, path, key string, body any, decoded bool) ([]byte, error) {
	return c.callThrough(ctx, c.httpClient, method, path, key, body, decoded)
}

func (c *HTTPClient) callThrough(ctx context.Context, client *http.Client, method, path, key string, body any, decoded bool) (_ []byte, err error) {
	withTimeout := context.WithTimeout
	if c.requestClock != nil {
		if clk := c.requestClock(method, path); clk != nil {
			withTimeout = clk.WithTimeout
		}
	}
	bounded, cancel := withTimeout(ctx, c.timeout)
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
		encoded, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode Dispatch %s %s: %w", method, path, err)
		}
	}
	route := c.baseURL + path
	request, err := http.NewRequestWithContext(bounded, method, route, bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("create Dispatch %s %s: %w", method, path, redact.RequestError(dispatchServer, route, err))
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", c.userAgent)
	request.Header.Set(DaemonContractHeader, c.contract)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		request.Header.Set(IdempotencyKeyHeader, key)
	}

	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("call Dispatch %s %s: %w", method, path, transportFailure(redact.RequestError(dispatchServer, route, err)))
	}
	defer response.Body.Close()
	echoed := key != "" && response.Header.Get(IdempotencyKeyHeader) == key
	replayed := strings.TrimSpace(response.Header.Get(IdempotencyReplayedHeader)) == "?1"
	if decoded && response.StatusCode/100 == 2 && (key == "" || echoed) && attachment(response.Header) {
		return nil, fmt.Errorf("read Dispatch %s %s (%s): %w", method, path, response.Status, ErrStoredFile)
	}
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		unreadBodyStatus = response.StatusCode
		return nil, fmt.Errorf("read Dispatch %s %s: %w", method, path, transportFailure(redact.RequestError(dispatchServer, route, err)))
	}
	if response.StatusCode/100 != 2 {
		refusal := dispatchError(response.StatusCode, response.Status, payload)
		refusal.Echoed, refusal.Replayed = echoed, replayed
		return payload, refusal
	}
	if key != "" && !echoed {
		return nil, &Error{Status: response.StatusCode, Message: fmt.Sprintf("Dispatch's %s answer named no key back, so it is no answer of the keyed layer", response.Status), Replayed: replayed}
	}
	return payload, nil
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
		Code   string          `json:"code"`
		Error  string          `json:"error"`
		Issues json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(payload, &response); err != nil {
		response.Error = strings.TrimSpace(string(payload))
	}
	if response.Error == "" {
		response.Error = statusText
	}
	refusal := &Error{Status: status, Code: response.Code, Message: response.Error}
	if len(response.Issues) == 0 {
		return refusal
	}
	switch response.Code {
	case ForeignChildOpen:
		_ = json.Unmarshal(response.Issues, &refusal.Issues)
	case ParentStatusConflict:
		var holding []struct {
			Key      string `json:"key"`
			Status   string `json:"status"`
			Relation string `json:"relation"`
		}
		if json.Unmarshal(response.Issues, &holding) != nil {
			return refusal
		}
		for _, issue := range holding {
			if issue.Relation == "child" || issue.Relation == "descendant" {
				refusal.Issues = append(refusal.Issues, ForeignChild{Key: issue.Key, Project: claim.ProjectOfKey(issue.Key), Status: issue.Status})
			}
		}
	}
	return refusal
}
