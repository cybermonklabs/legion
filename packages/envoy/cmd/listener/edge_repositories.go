package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ghrename"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/serverwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	edgeRepositoriesPath        = "/v1/project-repositories"
	edgeRepositoryRefresh       = 30 * time.Second
	edgeRepositoryAnswerLife    = 60 * time.Second
	edgeRepositoryReadTimeout   = 5 * time.Second
	edgeRepositoryReadsAtOnce   = 8
	edgeRepositoryBodyLimit     = 1 << 20
	edgeRepositoryErrorExcerpt  = 512
	edgeRepositoryMaxRetryAfter = time.Minute
)

const (
	withheldNotInProject  = "not_in_project"
	withheldAnswerUnknown = "answer_unknown"
)

var errRepositoriesUnknown = errors.New("the repositories of the project's issues could not be read")

type repositoryAnswer struct {
	repositories []string
	readAt       time.Time
}

type edgeRepositories struct {
	brokerURL string
	account   ciphertoken.Account
	projects  []string
	client    *http.Client
	now       func() time.Time
	withheld  *metrics.Counter
	logger    *logging.Logger
	renames   ghrename.Renames

	mu        sync.Mutex
	answers   map[string]repositoryAnswer
	notBefore map[string]time.Time
	unread    map[string]int
	unlisted  int
	unremoved map[string]bool
	passes    atomic.Uint64
}

func newEdgeRepositories(brokerURL string, account ciphertoken.Account, projects []string, withheld *metrics.Counter, logger *logging.Logger) *edgeRepositories {
	return &edgeRepositories{
		brokerURL: strings.TrimSuffix(brokerURL, "/"),
		account:   account,
		projects:  projects,
		client:    &http.Client{Timeout: sendRequestBound(edgeRepositoryReadTimeout)},
		now:       time.Now,
		withheld:  withheld,
		logger:    logger,
		answers:   map[string]repositoryAnswer{},
		notBefore: map[string]time.Time{},
	}
}

func newEdgeWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_edge_github_withheld_total",
		"Frames the edge listener withheld from a session, by reason: not_in_project, project_not_held, ambiguous_key, prototype_key, dispatch_project_unread, another_session_form, session_list, shown_form_subject and scope_subject acknowledged undelivered, answer_unknown acknowledged undelivered with its gap mark owed to the session's next frame")
}

func (e *edgeRepositories) read(ctx context.Context, project string) ([]string, error) {
	bearer, err := e.account.Read()
	if err != nil {
		return nil, fmt.Errorf("%w: read the listener's own account: %w", errRepositoriesUnknown, err)
	}
	ctx, cancel := context.WithTimeout(ctx, sendRequestBound(edgeRepositoryReadTimeout))
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, e.brokerURL+edgeRepositoriesPath+"?project="+url.QueryEscape(project), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRepositoriesUnknown, err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	response, err := e.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%w: ask the broker: %w", errRepositoriesUnknown, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, edgeRepositoryBodyLimit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read the broker's answer: %w", errRepositoriesUnknown, err)
	}
	if response.StatusCode != http.StatusOK {
		unknown := fmt.Errorf("%w: the broker answered %d: %s", errRepositoriesUnknown, response.StatusCode, excerpt(body))
		if response.StatusCode == http.StatusServiceUnavailable {
			if wait, _ := serverwait.Read(response.Header, e.now()); wait > 0 {
				e.mu.Lock()
				e.notBefore[project] = e.now().Add(min(wait, edgeRepositoryMaxRetryAfter))
				e.mu.Unlock()
				return nil, &serverwait.Waited{Err: unknown, Wait: wait}
			}
		}
		return nil, unknown
	}
	if len(body) > edgeRepositoryBodyLimit {
		return nil, fmt.Errorf("%w: the broker's answer is longer than %d bytes", errRepositoriesUnknown, edgeRepositoryBodyLimit)
	}
	var answer struct {
		Project      string    `json:"project"`
		Repositories *[]string `json:"repositories"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("%w: decode the broker's answer: %w", errRepositoriesUnknown, err)
	}
	if answer.Project != project || answer.Repositories == nil {
		return nil, fmt.Errorf("%w: the broker answered for project %q with repositories %v, not a list for %s", errRepositoriesUnknown, answer.Project, answer.Repositories, project)
	}
	for _, repository := range *answer.Repositories {
		if owner, name, ok := strings.Cut(repository, "/"); !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("%w: the broker's answer names %q, which is no owner/name", errRepositoriesUnknown, repository)
		}
	}
	e.mu.Lock()
	e.answers[project] = repositoryAnswer{repositories: *answer.Repositories, readAt: e.now()}
	delete(e.notBefore, project)
	e.mu.Unlock()
	e.noteRefresh(project, nil)
	return *answer.Repositories, nil
}

func (e *edgeRepositories) readFresh(ctx context.Context, projects []string) ([]string, error) {
	answers, errs := e.readEach(ctx, projects)
	var repositories []string
	for i := range projects {
		if errs[i] != nil {
			return nil, errs[i]
		}
		repositories = append(repositories, answers[i]...)
	}
	return repositories, nil
}

func (e *edgeRepositories) refresh(ctx context.Context) {
	now := e.now()
	e.mu.Lock()
	due := make([]string, 0, len(e.projects))
	for _, project := range e.projects {
		if until, waiting := e.notBefore[project]; !waiting || !now.Before(until) {
			due = append(due, project)
		}
	}
	e.mu.Unlock()
	_, errs := e.readEach(ctx, due)
	for i, err := range errs {
		if err != nil {
			e.noteRefresh(due[i], err)
		}
	}
}

func (e *edgeRepositories) noteRefresh(project string, err error) {
	e.mu.Lock()
	failed, failing := e.unread[project]
	answer, answered := e.answers[project]
	now := e.now()
	switch {
	case err != nil:
		if e.unread == nil {
			e.unread = map[string]int{}
		}
		e.unread[project] = failed + 1
	case failing:
		delete(e.unread, project)
	}
	e.mu.Unlock()
	switch {
	case err != nil && !failing:
		withheldFrom := now
		if answered {
			withheldFrom = answer.readAt.Add(edgeRepositoryAnswerLife)
		}
		e.logger.Warn("edge listener could not read its project's repositories; its last answer, if any, decides its sessions' GitHub events until withheld_from, they are withheld from then until a read succeeds, and the listener logs again once one does",
			slog.String("project", project), slog.Time("withheld_from", withheldFrom), slog.String("error", err.Error()))
	case err == nil && failing:
		e.logger.Info("edge listener read its project's repositories again; its sessions' GitHub events are decided by the new answer",
			slog.String("project", project), slog.Int("failed_reads", failed))
	}
}

func (e *edgeRepositories) readEach(ctx context.Context, projects []string) ([][]string, []error) {
	answers := make([][]string, len(projects))
	errs := make([]error, len(projects))
	slots := make(chan struct{}, edgeRepositoryReadsAtOnce)
	var reads sync.WaitGroup
	for i, project := range projects {
		reads.Add(1)
		go func() {
			defer reads.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			answers[i], errs[i] = e.read(ctx, project)
		}()
	}
	reads.Wait()
	return answers, errs
}

func excerpt(body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(text) > edgeRepositoryErrorExcerpt {
		return text[:edgeRepositoryErrorExcerpt] + "…"
	}
	return text
}

func (e *edgeRepositories) standing(projects []string) (repositories []string, complete bool) {
	now := e.now()
	complete = len(projects) > 0
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, project := range projects {
		answer, ok := e.answers[project]
		if !ok || now.Sub(answer.readAt) >= edgeRepositoryAnswerLife {
			complete = false
			continue
		}
		repositories = append(repositories, answer.repositories...)
	}
	return repositories, complete
}

func (e *edgeRepositories) relayVerdict(projects []string, subject string, data []byte) frameVerdict {
	repoSubject := subject
	if contracts.IsGithubCIKindSubject(subject) {
		repoSubject = e.renames.CanonicalTopic(subject)
	}
	owner, name, named, err := eventRepository(repoSubject, data)
	if err != nil {
		return frameUnread(err)
	}
	if !named {
		return frameDrops(withheldNotInProject)
	}
	repositories, complete := e.standing(projects)
	if repositoryNamed(repositories, owner, name) {
		return frameVerdict{action: framePass, answered: true}
	}
	if complete {
		return frameVerdict{action: frameDrop, reason: withheldNotInProject, answered: true}
	}
	return frameAnswerUnknownVerdict()
}

func eventRepository(subject string, data []byte) (owner, name string, named bool, err error) {
	if !frameIsJSON(data) {
		return "", "", false, nil
	}
	payload, named, err := roleframe.Payload(data)
	if err != nil || !named {
		return "", "", false, err
	}
	var repo string
	ci := contracts.IsGithubCIKindSubject(subject)
	if ci {
		repo, named, err = ciFrameRepository(payload)
	} else {
		repo, named, err = roleframe.JSONString(payload, "repo")
	}
	if err != nil || !named {
		return "", "", false, err
	}
	owner, name, found := strings.Cut(repo, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false, nil
	}
	if ci {
		subjectOwner, subjectRepo, ok := githubSubjectRepository(subject)
		if !ok || !strings.EqualFold(subjectOwner, contracts.SanitizeSubjectSegment(owner)) ||
			!strings.EqualFold(subjectRepo, contracts.SanitizeSubjectSegment(name)) {
			return "", "", false, nil
		}
	}
	return owner, name, true, nil
}

func ciFrameRepository(payload []byte) (string, bool, error) {
	repository, found, err := roleframe.JSONField(payload, "repository")
	if err != nil || !found {
		return "", false, err
	}
	var markerRepo string
	if err := json.Unmarshal(repository, &markerRepo); err == nil && markerRepo != "" {
		_, marker, err := roleframe.JSONString(payload, "body_omitted")
		return markerRepo, marker, err
	}
	fullName, found, err := roleframe.JSONString(repository, "full_name")
	if err != nil || found {
		return fullName, found, err
	}
	holder, found, err := roleframe.JSONField(repository, "owner")
	if err != nil || !found {
		return "", false, err
	}
	owner, found, err := roleframe.JSONString(holder, "login")
	if err != nil || !found {
		return "", false, err
	}
	name, found, err := roleframe.JSONString(repository, "name")
	if err != nil || !found {
		return "", false, err
	}
	return owner + "/" + name, true, nil
}

func repositoryNamed(repositories []string, owner, name string) bool {
	for _, repository := range repositories {
		answerOwner, answerName, _ := strings.Cut(repository, "/")
		if strings.EqualFold(answerOwner, owner) && strings.EqualFold(answerName, name) {
			return true
		}
	}
	return false
}

func githubSubjectRepository(subject string) (owner, name string, ok bool) {
	rest, found := strings.CutPrefix(subject, contracts.GithubTopicPrefix)
	if !found {
		return "", "", false
	}
	if form, mergeState := strings.CutPrefix(subject, native.GithubMergeStatePrefix); mergeState {
		_, rest, _ = strings.Cut(form, ".")
	}
	tokens := strings.SplitN(rest, ".", 3)
	if len(tokens) < 2 || !isRepositoryToken(tokens[0]) || !isRepositoryToken(tokens[1]) || (tokens[0] == "_" && tokens[1] == "_") {
		return "", "", false
	}
	return tokens[0], tokens[1], true
}

func isRepositoryToken(token string) bool {
	return token != "" && token != "*" && token != ">"
}

func repositoryAmong(repositories []string, owner, name string) bool {
	for _, repository := range repositories {
		answerOwner, answerName, _ := strings.Cut(repository, "/")
		tokens := strings.Split(strings.TrimPrefix(contracts.GithubRepositoryPrefix(answerOwner, answerName), contracts.GithubTopicPrefix), ".")
		if len(tokens) == 2 && strings.EqualFold(tokens[0], owner) && strings.EqualFold(tokens[1], name) {
			return true
		}
	}
	return false
}
