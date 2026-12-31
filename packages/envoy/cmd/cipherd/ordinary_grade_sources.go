package main

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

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
}

func newOrdinaryGradeService(settings *config.OrdinaryGrades, st *store.Store, values secretstore.Store, prefix string, app secrets.GitHubApp, client *http.Client) *api.OrdinaryGrades {
	if settings == nil {
		return nil
	}
	// The broker's GitHub reads take the client's transport: nil, the broker's direct HTTPS
	// transport, unless a test supplies one.
	transport := client.Transport
	client = redirects.Refused(client)
	app.Base, app.HTTP = "", client
	s := ordinaryGradeSources{settings: settings, secretStore: values, secretPrefix: prefix, app: app, http: client}
	engine := &ordinarygrade.InstallEngine{
		Policy: ordinarygrade.InstallPolicy{
			Allows:               s.allowsInstall,
			GitHubInstallationID: settings.GitHubInstallationID,
			ProtectedWorkflow:    settings.ProtectedWorkflow,
			ProtectedWorkflowRef: settings.ProtectedWorkflowRef,
		},
		GitHub: s,
	}
	return api.NewOrdinaryGrades(st, api.OrdinaryGradeSources{
		Writer: api.OrdinaryGradeWriter(settings.Writer), Installer: engine,
		InstallationID: settings.GitHubInstallationID, PublicationBucket: settings.PublicationBucket,
		SharedLayoutRepository: settings.SharedLayoutRepository,
		AllowsRead:             s.allowsRead,
		InstallationToken:      s.installationToken, ReadRate: s.readRate, Transport: transport,
	})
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

// configuredInstaller reports whether the actor is a Kubernetes pod session whose issuer and
// service account subject an entry of the configured installers names exactly, and is not the
// writer. Only a pod session carries the issuer and subject of the pod token it enrolled with. A
// session that enrolled with a machine identity, as an experiment pod's session does with the
// identity its token server serves, is not a pod session, so it never matches, whatever subject it
// carries.
func (s ordinaryGradeSources) configuredInstaller(actor ordinarygrade.InstallActor) bool {
	writer := s.settings.Writer
	if actor.Kind != "pod" || actor.Issuer == "" || (actor.Issuer == writer.Issuer && actor.Subject == writer.Subject) {
		return false
	}
	return slices.Contains(s.settings.Installers, config.OrdinaryGradeInstaller{Issuer: actor.Issuer, Subject: actor.Subject})
}

// allowsRead applies the same static scope to a stored admission, and requires the admission's
// installation and protected workflow to be the configured ones. An admission whose actor is not
// a configured installer now is not read, whenever it was stored.
func (s ordinaryGradeSources) allowsRead(admission ordinarygrade.InstallAdmission) bool {
	return admission.InstallClaim.Valid() && admission.InstallationID == s.settings.GitHubInstallationID &&
		admission.ProtectedWorkflow == s.settings.ProtectedWorkflow && admission.ProtectedWorkflowRef == s.settings.ProtectedWorkflowRef &&
		s.allowsInstall(admission.Actor, admission.Install.InstallRequest)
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
// at most three pages of 100. It fills the event from GitHub's answer. It reads with the token
// installToken minted for the request's repository ID, after GitHub named that ID's repository as
// the request does. An answer it cannot decode is unknown.
func (s ordinaryGradeSources) ReadInstallEvent(ctx context.Context, req ordinarygrade.InstallRequest) (ordinarygrade.InstallEvent, error) {
	repository, ok := ordinaryGradeRepositoryPath(req.Repository)
	if !ok {
		return ordinarygrade.InstallEvent{}, ordinarygrade.ErrInstallUnverified
	}
	token, err := s.installToken(ctx, req)
	if err != nil {
		return ordinarygrade.InstallEvent{}, err
	}
	query := url.Values{"ref": {req.Ref}, "per_page": {"100"}}
	for range ordinaryGradeActivityPages {
		answer, err := s.get(ctx, repository+"/activity?"+query.Encode(), token)
		if err != nil {
			return ordinarygrade.InstallEvent{}, err
		}
		var rows []struct {
			ID        int64  `json:"id"`
			Ref       string `json:"ref"`
			Before    string `json:"before"`
			After     string `json:"after"`
			Type      string `json:"activity_type"`
			Timestamp string `json:"timestamp"`
		}
		if jsonv2.Unmarshal(answer.body, &rows) != nil {
			return ordinarygrade.InstallEvent{}, ordinarygrade.ErrForwardUnknown
		}
		for _, row := range rows {
			if row.ID != req.Push.EventID {
				continue
			}
			return ordinarygrade.InstallEvent{
				Ref: row.Ref, Type: row.Type,
				Push: ordinarygrade.InstallPush{EventID: row.ID, Before: row.Before, After: row.After, Timestamp: row.Timestamp},
			}, nil
		}
		next := ordinaryGradeNextCursor(answer.header)
		if next == "" {
			break
		}
		query.Set("after", next)
	}
	return ordinarygrade.InstallEvent{}, ordinarygrade.ErrInstallUnverified
}

// ordinaryGradeNextCursor is the after cursor of the answer's rel="next" link, or "".
func ordinaryGradeNextCursor(header http.Header) string {
	for _, value := range header.Values("Link") {
		for link := range strings.SplitSeq(value, ",") {
			target, params, ok := strings.Cut(strings.TrimSpace(link), ";")
			if !ok || !strings.Contains(params, `rel="next"`) {
				continue
			}
			u, err := url.Parse(strings.Trim(strings.TrimSpace(target), "<>"))
			if err != nil {
				return ""
			}
			return u.Query().Get("after")
		}
	}
	return ""
}

// ReadInstallCaller reads the caller file at the pushed revision and the ID of the workflow at
// that path, with a token installToken mints as for ReadInstallEvent. It fills the caller from
// GitHub's answers. An answer it cannot decode is unknown; a decoded answer that shows no file at
// the caller path, or a workflow at another path, is a refusal. A 404 for the caller file is a
// refusal, but a 404 for the workflow is unknown: the file is at the pushed commit, so GitHub has
// not yet registered its workflow, and the installer retries.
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
	answer, err := s.get(ctx, repository+"/contents/"+strings.Join(segments, "/")+"?"+url.Values{"ref": {req.Push.After}}.Encode(), token)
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
		return ordinarygrade.InstallCaller{}, ordinarygrade.ErrForwardUnknown
	}
	if file.Type != "file" {
		return ordinarygrade.InstallCaller{}, ordinarygrade.ErrInstallUnverified
	}
	answer, err = s.get(ctx, repository+"/actions/workflows/"+url.PathEscape(path.Base(req.CallerPath)), token)
	if errors.Is(err, errOrdinaryGradeNotFound) {
		return ordinarygrade.InstallCaller{}, ordinarygrade.ErrForwardUnknown
	}
	if err != nil {
		return ordinarygrade.InstallCaller{}, err
	}
	var workflow struct {
		ID   int64  `json:"id"`
		Path string `json:"path"`
	}
	if jsonv2.Unmarshal(answer.body, &workflow) != nil {
		return ordinarygrade.InstallCaller{}, ordinarygrade.ErrForwardUnknown
	}
	if workflow.Path != file.Path {
		return ordinarygrade.InstallCaller{}, ordinarygrade.ErrInstallUnverified
	}
	return ordinarygrade.InstallCaller{WorkflowID: workflow.ID, Path: file.Path, Blob: file.SHA}, nil
}

// get reads one GitHub answer. A 404 is the refusal ErrInstallUnverified, which still wraps
// errOrdinaryGradeNotFound so that a caller can tell it from GitHub's other refusals.
func (s ordinaryGradeSources) get(ctx context.Context, target, token string) (ordinaryGradeProviderAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, ordinaryGradeProviderTimeout)
	defer cancel()
	answer, err := ordinaryGradeGET(ctx, s.http, target, token, ordinaryGradeAnswerLimit)
	if errors.Is(err, errOrdinaryGradeNotFound) {
		return ordinaryGradeProviderAnswer{}, errors.Join(ordinarygrade.ErrInstallUnverified, err)
	}
	return answer, err
}
