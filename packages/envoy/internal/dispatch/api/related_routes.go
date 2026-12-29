package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const relatedExcludeLimit = 50

type relatedRequest struct {
	Title         string   `json:"title"`
	Text          string   `json:"text"`
	ExcludeIssue  string   `json:"exclude_issue"`
	ExcludeIssues []string `json:"exclude_issues"`
	KeywordsOnly  bool     `json:"keywords_only"`
}

func (request relatedRequest) checkText() string {
	title, text := strings.TrimSpace(request.Title), strings.TrimSpace(request.Text)
	if title == "" || text == "" {
		return title + text
	}
	return title + "\n" + text
}

func (s *server) getRelated(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	keywordsOnly, present, valid := apiform.QueryBool(query, "keywords_only", false, true)
	if present && !valid {
		writeError(w, r, apicode.InvalidQuery, "keywords_only must be true or false")
		return
	}
	request := relatedRequest{
		Title:         query.Get("title"),
		Text:          query.Get("text"),
		ExcludeIssue:  query.Get("exclude_issue"),
		ExcludeIssues: query["exclude_issues"],
		KeywordsOnly:  keywordsOnly,
	}
	if length := text.Units16(request.checkText()); length > contracts.SearchQueryMax {
		tooLong := apiform.CapExceeded("title and text", length, contracts.SearchQueryMax)
		writeError(w, r, tooLong.Code, tooLong.Message+"; send a longer text with POST")
		return
	}
	s.answerRelated(w, r, request, false)
}

func (s *server) postRelated(w http.ResponseWriter, r *http.Request) {
	var request relatedRequest
	if err := decodeJSON(r, &request); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if length := text.Units16(request.Title); length > contracts.IssueTitleMax {
		capExceeded(w, r, "title", length, contracts.IssueTitleMax)
		return
	}
	s.answerRelated(w, r, request, true)
}

func (s *server) answerRelated(w http.ResponseWriter, r *http.Request, request relatedRequest, question bool) {
	project := r.PathValue("key")
	if !projectKeyPattern.MatchString(project) {
		writeError(w, r, apicode.InvalidProject, projectKeyProblem("key", project))
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !slices.Contains(viewer.Sees, project) {
		s.writeHandlerError(w, r, errProjectNotFound())
		return
	}
	request.ExcludeIssue = strings.TrimSpace(request.ExcludeIssue)
	if request.ExcludeIssue != "" {
		if err := s.requireProjectIssue(r, project, request.ExcludeIssue); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	excluded := make([]string, 0, len(request.ExcludeIssues))
	for _, key := range request.ExcludeIssues {
		if key = strings.TrimSpace(key); key != "" {
			excluded = append(excluded, key)
		}
	}
	if err := s.requireProjectIssues(r, project, excluded); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	suggestions := s.relatedCheck(r.Context(), relatedInput{
		project:       project,
		text:          request.checkText(),
		title:         request.Title,
		excludeIssue:  request.ExcludeIssue,
		excludeIssues: excluded,
		keywordsOnly:  request.KeywordsOnly,
		question:      question,
		trees:         texttrees.Wanted(r),
		viewer:        fixedRelatedViewer(viewer),
	})
	WriteJSON(w, http.StatusOK, suggestions)
}

func (s *server) requireProjectIssue(r *http.Request, project, key string) error {
	if !text.IsIssueKey(key) {
		return errorf(apicode.ExcludeIssueInput, "exclude_issue %q is not an issue key", key)
	}
	var issueProject string
	err := s.deps.Store.Pool.QueryRow(r.Context(), `select project_key from issues where key = $1`, key).Scan(&issueProject)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && issueProject != project && !projectSeen(r.Context())(issueProject) {
		return errorf(apicode.ExcludeIssueInput, "exclude_issue issue %s not found", key)
	}
	if err != nil {
		return err
	}
	if issueProject != project {
		return errorf(apicode.ExcludeIssueInput, "exclude_issue %s is not an issue of project %s", key, project)
	}
	return nil
}

func (s *server) requireProjectIssues(r *http.Request, project string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if len(keys) > relatedExcludeLimit {
		return errorf(apicode.ExcludeIssueInput,
			"exclude_issues takes at most %d issues; %d were sent", relatedExcludeLimit, len(keys))
	}
	for _, key := range keys {
		if !text.IsIssueKey(key) {
			return errorf(apicode.ExcludeIssueInput, "exclude_issues %q is not an issue key", key)
		}
	}
	var missing []string
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `
		select coalesce(array_agg(k.key order by k.ordinality), '{}')
		  from unnest($1::text[]) with ordinality k(key, ordinality)
		 where not exists (select 1 from issues i where i.key = k.key and i.project_key = $2)
	`, keys, project).Scan(&missing); err != nil {
		return err
	}
	if len(missing) > 0 {
		return errorf(apicode.ExcludeIssueInput,
			"exclude_issues %s is not an issue of project %s", missing[0], project)
	}
	return nil
}

var relatedSourceKinds = map[string]bool{"issue": true, "ask": true, "decision_block": true}

var (
	RelatedCheckOutcomes    = []string{relatedFound, relatedNone, relatedNotMade}
	RelatedCheckSearchModes = []string{relatedMeaningAndKeywords, relatedKeywordsOnly}
)

var RelatedCheckReasons = []string{
	relatedReasonBlankText, relatedReasonTimeout, relatedReasonCancelled, relatedReasonSearchFailed,
	relatedReasonAlreadyExists, relatedReasonProjectUnresolved, relatedReasonNoEmbedder, relatedReasonMeaningTimeout,
	relatedReasonEmbedFailed, relatedReasonMeaningFailed, relatedReasonKeywordsRequested, relatedReasonTooManyBlocks,
}

func (s *server) getRelatedChecks(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	var report model.RelatedChecksReport
	var projects []string
	if project := strings.TrimSpace(query.Get("project")); project != "" {
		if !projectKeyPattern.MatchString(project) {
			writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
			return
		}
		report.Project = &project
		projects = []string{project}
	}
	if kind := strings.TrimSpace(query.Get("source_kind")); kind != "" {
		if !relatedSourceKinds[kind] {
			writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("source_kind %q is not issue, ask or decision_block", kind))
			return
		}
		report.SourceKind = &kind
	}
	from, to, err := parseOptionalWindow(query)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	report.From, report.To = from, to
	if err := asks.ReportRelatedChecksUnchecked(r.Context(), s.deps.Store.Pool, &report, projects); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, report)
}
