package main

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	ordinaryGradeGitHubAPI = "https://api.github.com"
	// ordinaryGradeActivityPages bounds the activity an admission reads: the newest 300 events
	// of the ref.
	ordinaryGradeActivityPages = 3
	ordinaryGradeAnswerLimit   = 2 << 20
	// ordinaryGradeAdmissionInFlightWait is how long an admission's read waits before it asks
	// again for a lease that the in-flight limit refused.
	ordinaryGradeAdmissionInFlightWait = 50 * time.Millisecond
)

var errOrdinaryGradeNotFound = errors.New("ordinary grade GitHub resource not found")

// ordinaryGradeSources is the broker's adapter for ordinary grades. Every fact it supplies comes
// from GitHub through the broker's own App installation or from the broker's configuration.
type ordinaryGradeSources struct {
	settings     *config.OrdinaryGrades
	secretStore  secretstore.Store
	secretPrefix string
	app          secrets.GitHubApp
	http         *http.Client
	budget       *store.Store
}

func newOrdinaryGradeService(settings *config.OrdinaryGrades, st *store.Store, values secretstore.Store, prefix string, app secrets.GitHubApp, client *http.Client) *api.OrdinaryGrades {
	if settings == nil {
		return nil
	}
	client = ordinaryGradeClient(client)
	transport := client.Transport
	app.Base, app.HTTP = "", client
	s := ordinaryGradeSources{settings: settings, secretStore: values, secretPrefix: prefix, app: app, http: client, budget: st}
	engine := &ordinarygrade.InstallEngine{
		Policy: ordinarygrade.InstallPolicy{
			Allows:                s.allowsInstall,
			GitHubInstallationID:  settings.GitHubInstallationID,
			ProtectedWorkflow:     settings.ProtectedWorkflow,
			ProtectedWorkflowRef:  settings.ProtectedWorkflowRef,
			SharedRepository:      settings.SharedLayoutRepository,
			SharedLauncherActorID: settings.SharedLauncherActorID,
		},
		GitHub: s,
	}
	return api.NewOrdinaryGrades(st, api.OrdinaryGradeSources{
		Writer: api.OrdinaryGradeWriter(settings.Writer), Installer: engine,
		InstallationID: settings.GitHubInstallationID, PublicationBucket: settings.PublicationBucket,
		SharedLayoutRepository: settings.SharedLayoutRepository,
		AllowsRead:             s.allowsRead,
		ConfiguredInstaller:    s.configuredInstaller,
		RepositoryToken:        s.repositoryToken, ReadRate: s.readRate, Transport: transport,
	})
}

// ordinaryGradeClient is client for every GitHub read of ordinary grades, an admission's and the
// mint's included: it refuses redirects and takes the forwards' own transport
// (api.OrdinaryGradeTransport), not Go's default one, unless a test supplies one. The client's
// transport is nil in production. The client given is not changed.
func ordinaryGradeClient(client *http.Client) *http.Client {
	withTransport := *client
	if withTransport.Transport == nil {
		withTransport.Transport = api.OrdinaryGradeTransport()
	}
	return redirects.Refused(&withTransport)
}

// allowsInstall is the deployment's static scope: a configured installer, for a repository of the
// configured owner.
func (s ordinaryGradeSources) allowsInstall(actor ordinarygrade.InstallActor, req ordinarygrade.InstallRequest) bool {
	if !s.configuredInstaller(actor) {
		return false
	}
	owner, repo, ok := strings.Cut(req.Repository, "/")
	return ok && strings.EqualFold(owner, s.settings.GitHubOwner) && githubname.ValidRepositoryName(repo)
}

// configuredInstaller reports whether the actor acts for a person whom an entry of the configured
// installers names: its Operator, the person the session acted for when it was admitted
// (requests.SessionPrincipal.Person), is an entry's operator exactly. That is a person's own
// session, and a person's pod while it acts for that person. A session that acts for no person
// carries no operator, so it never matches: a service's pod, the writer among them, and a
// machine's session, as an experiment pod's is, whatever account or subject it carries.
func (s ordinaryGradeSources) configuredInstaller(actor ordinarygrade.InstallActor) bool {
	return actor.Operator != "" && slices.Contains(s.settings.Installers, config.OrdinaryGradeInstaller{Operator: actor.Operator})
}

// allowsRead applies the same static scope to a stored admission, and requires the admission's
// installation and protected workflow to be the configured ones. An admission whose actor is not
// a configured installer now is not read, whenever it was stored, and neither is a dedicated
// launch in the shared repository, nor a shared launch whose branch creation's account is not the
// configured shared launcher now.
func (s ordinaryGradeSources) allowsRead(admission ordinarygrade.InstallAdmission) bool {
	mode, shared := admission.Install.Mode, strings.EqualFold(admission.Install.Repository, s.settings.SharedLayoutRepository)
	return admission.InstallClaim.Valid() && admission.InstallationID == s.settings.GitHubInstallationID &&
		admission.ProtectedWorkflow == s.settings.ProtectedWorkflow && admission.ProtectedWorkflowRef == s.settings.ProtectedWorkflowRef &&
		s.allowsInstall(admission.Actor, admission.Install.InstallRequest) &&
		(mode != ordinarygrade.InstallDedicatedLaunch || !shared) &&
		(mode != ordinarygrade.InstallSharedLaunch || shared &&
			s.settings.SharedLauncherActorID > 0 && admission.Install.LauncherActorID == s.settings.SharedLauncherActorID)
}

// installToken mints the read token for the request's repository ID and refuses a request whose
// repository name is not the name GitHub reports for that ID. An installation token can read any
// public repository, so the token's scope alone does not bind the name to the ID. A repository ID
// that the installation cannot read (GitHub's 422) is a refusal; any other failed mint, a 404 for
// an installation the App cannot see among them, is unknown.
func (s ordinaryGradeSources) installToken(ctx context.Context, req ordinarygrade.InstallRequest) (string, error) {
	token, fullName, err := s.repositoryToken(ctx, s.settings.GitHubInstallationID, req.RepositoryID)
	if errors.Is(err, secrets.ErrRepositoryUnreadable) {
		return "", ordinarygrade.ErrInstallUnverified
	}
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(fullName, req.Repository) {
		return "", ordinarygrade.ErrInstallUnverified
	}
	return token, nil
}

// ordinaryGradeRepositoryPath is the API path of the request's repository. installToken has
// checked that it is the name of the request's repository ID.
func ordinaryGradeRepositoryPath(repository string) (string, bool) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || !githubname.ValidRepositoryName(name) {
		return "", false
	}
	return ordinaryGradeGitHubAPI + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name), true
}

// ReadInstallEvent finds the request's activity ID in the newest activity of the request's ref,
// at most three pages of 100, each a read under a lease of the durable budget (get), through each
// page's next cursor (ordinarygrade.ActivityNextCursor, the forward path's parser of the Link
// field). It fills the event from GitHub's answer and, for a shared launch alone, its actor's
// account ID, 0 where GitHub names no actor. It keeps every row it read, with the ref and type
// GitHub names for each, through the end of the page that holds the event, and whether the last
// page it read links an older page. For a shared launch, it reads on while the last row it read is
// not older than the event and the page links an older one, within the three pages, so that the
// run's placement sees every row of the event's timestamp. It reads with the token installToken
// minted for the request's repository ID, after GitHub named that ID's repository as the request
// does. An answer it cannot decode is unknown. For a shared launch, so is a page whose Link field
// the parser cannot read or whose next link holds no cursor: the run's placement depends on
// whether GitHub lists older rows, and, like a body that does not decode, such a page is an answer
// the broker cannot read, not a fact GitHub reports against the request, so the route answers 503
// and the installer may ask again. For the other modes such a page ends the reading, as a page
// with no next link does.
func (s ordinaryGradeSources) ReadInstallEvent(ctx context.Context, req ordinarygrade.InstallRequest) (ordinarygrade.InstallEvent, error) {
	repository, ok := ordinaryGradeRepositoryPath(req.Repository)
	if !ok {
		return ordinarygrade.InstallEvent{}, ordinarygrade.ErrInstallUnverified
	}
	token, err := s.installToken(ctx, req)
	if err != nil {
		return ordinarygrade.InstallEvent{}, err
	}
	shared := req.Mode == ordinarygrade.InstallSharedLaunch
	query := url.Values{"ref": {req.Ref}, "per_page": {"100"}}
	var event ordinarygrade.InstallEvent
	found := false
	for range ordinaryGradeActivityPages {
		answer, err := s.get(ctx, req, repository+"/activity?"+query.Encode(), token)
		if err != nil {
			return ordinarygrade.InstallEvent{}, err
		}
		var rows []struct {
			ID        int64          `json:"id"`
			Ref       string         `json:"ref"`
			Before    string         `json:"before"`
			After     string         `json:"after"`
			Type      string         `json:"activity_type"`
			Timestamp string         `json:"timestamp"`
			Actor     jsontext.Value `json:"actor"`
		}
		if jsonv2.Unmarshal(answer.body, &rows) != nil {
			return ordinarygrade.InstallEvent{}, ordinarygrade.UnknownEvidence("decode GitHub's activity", nil)
		}
		next, readable := ordinarygrade.ActivityNextCursor(answer.header)
		if shared && !readable {
			return ordinarygrade.InstallEvent{}, ordinarygrade.UnknownEvidence("read the next link of GitHub's activity", nil)
		}
		for _, row := range rows {
			push := ordinarygrade.InstallPush{EventID: row.ID, Before: row.Before, After: row.After, Timestamp: row.Timestamp}
			event.Activity = append(event.Activity, ordinarygrade.InstallActivity{Ref: row.Ref, Type: row.Type, InstallPush: push})
			if found || row.ID != req.Push.EventID {
				continue
			}
			found, event.Ref, event.Type, event.Push = true, row.Ref, row.Type, push
			if shared && len(row.Actor) > 0 {
				var actor *struct {
					ID int64 `json:"id"`
				}
				if jsonv2.Unmarshal(row.Actor, &actor) != nil {
					return ordinarygrade.InstallEvent{}, ordinarygrade.UnknownEvidence("decode GitHub's activity actor", nil)
				}
				if actor != nil {
					event.ActorID = actor.ID
				}
			}
		}
		event.More = next != ""
		if found && (!shared || !event.More || event.Activity[len(event.Activity)-1].At().Before(event.Push.At())) {
			return event, nil
		}
		if !event.More {
			break
		}
		query.Set("after", next)
	}
	if found {
		return event, nil
	}
	return ordinarygrade.InstallEvent{}, ordinarygrade.ErrInstallUnverified
}

// ReadInstallCaller reads the caller file at the pushed revision and the ID of the workflow at
// that path, each under a lease of the durable budget (get), with a token installToken mints as
// for ReadInstallEvent. It fills the caller from GitHub's answers. An answer it cannot decode is
// unknown; a decoded answer that shows no file at the caller path, or a workflow at another path,
// is a refusal. A 404 for the caller file is a refusal, but a 404 for the workflow is unknown: the
// file is at the pushed commit, so GitHub has not yet registered its workflow, and the installer
// retries.
func (s ordinaryGradeSources) ReadInstallCaller(ctx context.Context, req ordinarygrade.InstallRequest) (ordinarygrade.InstallCaller, error) {
	repository, ok := ordinaryGradeRepositoryPath(req.Repository)
	if !ok || req.CallerPath == "" {
		return ordinarygrade.InstallCaller{}, ordinarygrade.ErrInstallUnverified
	}
	token, err := s.installToken(ctx, req)
	if err != nil {
		return ordinarygrade.InstallCaller{}, err
	}
	segments := strings.Split(req.CallerPath, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	answer, err := s.get(ctx, req, repository+"/contents/"+strings.Join(segments, "/")+"?"+url.Values{"ref": {req.Push.After}}.Encode(), token)
	if err != nil {
		return ordinarygrade.InstallCaller{}, err
	}
	var file struct {
		Type string `json:"type"`
		Path string `json:"path"`
		SHA  string `json:"sha"`
	}
	if jsonv2.Unmarshal(answer.body, &file) != nil {
		// GitHub answers a directory's path with the list of its entries.
		var listing []struct{}
		if jsonv2.Unmarshal(answer.body, &listing) == nil {
			return ordinarygrade.InstallCaller{}, ordinarygrade.ErrInstallUnverified
		}
		return ordinarygrade.InstallCaller{}, ordinarygrade.UnknownEvidence("decode GitHub's caller file", nil)
	}
	if file.Type != "file" {
		return ordinarygrade.InstallCaller{}, ordinarygrade.ErrInstallUnverified
	}
	answer, err = s.get(ctx, req, repository+"/actions/workflows/"+url.PathEscape(path.Base(req.CallerPath)), token)
	if errors.Is(err, errOrdinaryGradeNotFound) {
		return ordinarygrade.InstallCaller{}, ordinarygrade.UnknownEvidence("read GitHub's workflow: GitHub answered 404, so it has not registered the workflow yet", nil)
	}
	if err != nil {
		return ordinarygrade.InstallCaller{}, err
	}
	var workflow struct {
		ID   int64  `json:"id"`
		Path string `json:"path"`
	}
	if jsonv2.Unmarshal(answer.body, &workflow) != nil {
		return ordinarygrade.InstallCaller{}, ordinarygrade.UnknownEvidence("decode GitHub's workflow", nil)
	}
	if workflow.Path != file.Path {
		return ordinarygrade.InstallCaller{}, ordinarygrade.ErrInstallUnverified
	}
	return ordinarygrade.InstallCaller{WorkflowID: workflow.ID, Path: file.Path, Blob: file.SHA}, nil
}

// ReadInstallRun reads the attempt of the caller's run that a shared launch names,
// `GET /repos/{owner}/{repo}/actions/runs/{run}/attempts/{attempt}`, under a lease of the durable
// budget (get), with a token installToken mints as for ReadInstallEvent. It fills the run from
// GitHub's answer. An answer it cannot decode is unknown, and a 404 is a refusal: the installer
// chose the run from GitHub's answers after the push, so GitHub knows a run that it names.
func (s ordinaryGradeSources) ReadInstallRun(ctx context.Context, req ordinarygrade.InstallRequest) (ordinarygrade.InstallRun, error) {
	repository, ok := ordinaryGradeRepositoryPath(req.Repository)
	if !ok || req.CreationRunID <= 0 || req.CreationRunAttempt <= 0 {
		return ordinarygrade.InstallRun{}, ordinarygrade.ErrInstallUnverified
	}
	token, err := s.installToken(ctx, req)
	if err != nil {
		return ordinarygrade.InstallRun{}, err
	}
	answer, err := s.get(ctx, req, repository+"/actions/runs/"+strconv.FormatInt(req.CreationRunID, 10)+
		"/attempts/"+strconv.FormatInt(req.CreationRunAttempt, 10), token)
	if err != nil {
		return ordinarygrade.InstallRun{}, err
	}
	type repositoryID struct {
		ID int64 `json:"id"`
	}
	var run struct {
		ID             int64        `json:"id"`
		Attempt        int64        `json:"run_attempt"`
		WorkflowID     int64        `json:"workflow_id"`
		Event          string       `json:"event"`
		HeadBranch     string       `json:"head_branch"`
		HeadSHA        string       `json:"head_sha"`
		Created        string       `json:"created_at"`
		Repository     repositoryID `json:"repository"`
		HeadRepository repositoryID `json:"head_repository"`
	}
	if jsonv2.Unmarshal(answer.body, &run) != nil {
		return ordinarygrade.InstallRun{}, ordinarygrade.UnknownEvidence("decode GitHub's workflow run", nil)
	}
	return ordinarygrade.InstallRun{ID: run.ID, Attempt: run.Attempt, RepositoryID: run.Repository.ID,
		HeadRepositoryID: run.HeadRepository.ID, WorkflowID: run.WorkflowID, Event: run.Event,
		HeadBranch: run.HeadBranch, HeadSHA: run.HeadSHA, Created: run.Created}, nil
}

// get reads one GitHub answer for the admission of req under a lease of the durable budget
// (admissionLease), and settles the lease, with no rate reading, once the answer has ended. A 404
// is the refusal ErrInstallUnverified, which still wraps errOrdinaryGradeNotFound so that a caller
// can tell it from GitHub's other refusals. When the budget refuses the lease, get sends nothing.
func (s ordinaryGradeSources) get(ctx context.Context, req ordinarygrade.InstallRequest, target, token string) (_ ordinaryGradeProviderAnswer, err error) {
	lease, err := s.admissionLease(ctx, req)
	if err != nil {
		return ordinaryGradeProviderAnswer{}, err
	}
	defer func() {
		if settleErr := s.settleAdmissionLease(ctx, lease); settleErr != nil {
			err = settleErr
		}
	}()
	readCtx, cancel := context.WithDeadline(ctx, lease.Deadline)
	defer cancel()
	readCtx, cancelRead := context.WithTimeout(readCtx, ordinaryGradeProviderTimeout)
	defer cancelRead()
	answer, err := ordinaryGradeGET(readCtx, s.http, target, token, ordinaryGradeAnswerLimit)
	if errors.Is(err, errOrdinaryGradeNotFound) {
		return ordinaryGradeProviderAnswer{}, errors.Join(ordinarygrade.ErrInstallUnverified, err)
	}
	return answer, err
}

// admissionLease takes a lease of the durable budget for one GitHub read of an admission. The read
// spends the installation allowance under the reserve floor and the in-flight limit, as a roster
// read does, and not the writer's forward limit. Without a current rate window it first reads
// GitHub's rate through the request's repository and opens the window, as the roster does, so an
// admission passes also while no roster reads the rate, as before the first admission. A lease
// that the in-flight limit refuses is asked for again while ctx lasts (reserveAdmissionLease), so
// an admission waits for a slot that a roster's reads or the writer's forwards hold. Any other
// refusal of the budget, the last in-flight refusal once ctx ends, and any failure to read or open
// the window, is unavailable evidence, which the route answers 503 so that the installer retries,
// never a refusal of the request. A repository ID that the installation cannot read is the
// refusal ErrInstallUnverified, as in installToken.
func (s ordinaryGradeSources) admissionLease(ctx context.Context, req ordinarygrade.InstallRequest) (store.OrdinaryGradeBudgetLease, error) {
	if s.budget == nil {
		return store.OrdinaryGradeBudgetLease{}, ordinarygrade.UnknownEvidence("the broker has no GitHub budget store", nil)
	}
	installation := s.settings.GitHubInstallationID
	lease, err := s.reserveAdmissionLease(ctx)
	var refusal *store.OrdinaryGradeBudgetError
	if errors.As(err, &refusal) && refusal.Reason == "unverified_rate" {
		reading, rateErr := s.readRate(ctx, installation, req.RepositoryID)
		switch {
		case errors.Is(rateErr, secrets.ErrRepositoryUnreadable):
			return store.OrdinaryGradeBudgetLease{}, ordinarygrade.ErrInstallUnverified
		case rateErr != nil:
			return store.OrdinaryGradeBudgetLease{}, ordinarygrade.UnknownEvidence("read GitHub's rate limit for the budget", rateErr)
		case reading.InstallationID != installation:
			return store.OrdinaryGradeBudgetLease{}, ordinarygrade.UnknownEvidence("GitHub's rate reading names another installation", nil)
		}
		if err := s.budget.SeedOrdinaryGradeBudget(ctx, reading); err != nil {
			return store.OrdinaryGradeBudgetLease{}, ordinarygrade.UnknownEvidence("open the GitHub budget's rate window", err)
		}
		lease, err = s.reserveAdmissionLease(ctx)
	}
	if err != nil {
		return store.OrdinaryGradeBudgetLease{}, ordinarygrade.UnknownEvidence("take a lease of the GitHub budget", err)
	}
	return lease, nil
}

// reserveAdmissionLease asks the durable budget for an admission read's lease. A lease that the
// in-flight limit refuses is asked for again every ordinaryGradeAdmissionInFlightWait while ctx
// lasts, as a roster read's is: a roster runs as many reads at once as the limit allows, and each
// of its reads and each of the writer's forwards holds its slot for one request only. When ctx
// ends first, it returns the last refusal. Any other answer it returns at once.
func (s ordinaryGradeSources) reserveAdmissionLease(ctx context.Context) (store.OrdinaryGradeBudgetLease, error) {
	for {
		lease, err := s.budget.ReserveOrdinaryGradeAdmissionBudget(ctx, s.settings.GitHubInstallationID)
		var refusal *store.OrdinaryGradeBudgetError
		if !errors.As(err, &refusal) || refusal.Reason != "in_flight" {
			return lease, err
		}
		wait := time.NewTimer(ordinaryGradeAdmissionInFlightWait)
		select {
		case <-wait.C:
		case <-ctx.Done():
			wait.Stop()
			return store.OrdinaryGradeBudgetLease{}, err
		}
	}
}

// settleAdmissionLease settles an admission read's lease with no rate reading, also after its
// request was cut, in up to two tries of a second each. A lease it cannot settle counts as spent
// 30 seconds past its deadline, and the read is unavailable evidence.
func (s ordinaryGradeSources) settleAdmissionLease(ctx context.Context, lease store.OrdinaryGradeBudgetLease) error {
	cleanup := context.WithoutCancel(ctx)
	var err error
	for range 2 {
		attempt, cancel := context.WithTimeout(cleanup, time.Second)
		err = s.budget.FinishOrdinaryGradeBudget(attempt, lease, nil)
		cancel()
		if err == nil {
			return nil
		}
	}
	return ordinarygrade.UnknownEvidence("settle the lease of the GitHub budget", err)
}
