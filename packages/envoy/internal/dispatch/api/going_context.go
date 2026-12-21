package api

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func goingContextFrom(input *goingContextInput) (*goingrun.Context, error) {
	if input == nil {
		return nil, nil
	}
	scope := goingrun.Context{
		Path: strings.TrimSpace(input.Path), Project: strings.ToUpper(strings.TrimSpace(input.Project)),
		Issue: strings.ToUpper(strings.TrimSpace(input.Issue)), Document: strings.TrimSpace(input.Document),
		Session: strings.TrimSpace(input.Session),
	}
	switch {
	case scope.Project != "" && !projectKeyPattern.MatchString(scope.Project):
		return nil, errorf(apicode.InvalidProject, "%s", projectKeyProblem("context.project", scope.Project))
	case scope.Issue != "" && !text.IsIssueKey(scope.Issue):
		return nil, errorf(apicode.GoingInput, "context.issue must be an issue key or empty")
	case itemblocks.Units16(scope.Path) > 2000:
		return nil, errorf(apicode.GoingInput, "context.path is longer than 2000 characters")
	}
	if !goingScopeSegment(scope.Document) {
		scope.Document = ""
	}
	if _, problem := agentStreamSessionID(scope.Session); problem != "" {
		scope.Session = ""
	}
	if input.Selection != nil {
		block := strings.TrimSpace(input.Selection.Block)
		if itemblocks.Units16(block) > 200 || strings.IndexFunc(block, unicode.IsControl) >= 0 {
			return nil, errorf(apicode.GoingInput, "context.selection.block must be at most 200 characters with no control characters")
		}
		selected := strings.TrimSpace(input.Selection.Text)
		n := 0
		for i := range selected {
			if n == contracts.GoingSelectionRuneMax {
				selected = selected[:i]
				break
			}
			n++
		}
		if selected != "" || block != "" {
			scope.Selection = &goingrun.Selection{Text: selected, Block: block}
		}
	}
	for _, raw := range input.Issues {
		key := strings.ToUpper(strings.TrimSpace(raw))
		if text.IsIssueKey(key) && !slices.Contains(scope.Issues, key) {
			scope.Issues = append(scope.Issues, key)
			if len(scope.Issues) == contracts.GoingSelectedIssuesMax {
				break
			}
		}
	}
	return nonemptyGoingScope(scope), nil
}

func nonemptyGoingScope(scope goingrun.Context) *goingrun.Context {
	if scope.Path == "" && scope.Project == "" && scope.Issue == "" && scope.Document == "" &&
		scope.Selection == nil && len(scope.Issues) == 0 && scope.Session == "" {
		return nil
	}
	return &scope
}

func goingScopeSegment(value string) bool {
	return value != "" && value != "." && value != ".." && len(value) <= text.MaxTargetBytes &&
		!strings.ContainsAny(value, "/\\#?%@") && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

// Only allow a contextual path to carry details of the record it actually names.
// Query, fragment and third-party URL text never become model input.
func goingScopePath(p string, scope goingrun.Context) (path string, document bool) {
	switch p {
	case "/inbox", "/agents", "/agents/workspace", "/projects":
		return p, false
	}
	if scope.Session != "" && p == "/agents/"+scope.Session+"/live" {
		return "/agents/" + url.PathEscape(scope.Session) + "/live", false
	}
	if scope.Issue != "" {
		base := "/issues/" + scope.Issue
		if suffix, ok := strings.CutPrefix(p, base); ok {
			switch suffix {
			case "/spec":
				if scope.Document == "spec" {
					return p, true
				}
			case "/verification", "/plan":
				if scope.Document != "" { // The role was checked before the document joined the scope.
					return p, true
				}
			case "", "/activity", "/children", "/artifacts", "/conversation", "/collaborators", "/decisions", "/steps", "/dashboard", "/threads":
				return p, false
			default:
				if scope.Document != "" && suffix == "/artifacts/"+scope.Document {
					return base + "/artifacts/" + url.PathEscape(scope.Document), true
				}
			}
		}
	}
	if scope.Project != "" {
		base := "/projects/" + scope.Project
		if suffix, ok := strings.CutPrefix(p, base); ok {
			switch suffix {
			case "", "/architecture", "/issues", "/documents":
				return p, false
			default:
				if scope.Document != "" && suffix == "/documents/"+scope.Document {
					return base + "/documents/" + url.PathEscape(scope.Document), true
				}
			}
		}
	}
	return "", false
}

// resolvedGoingContext is evidence for the model, not a run's persisted request.
// A model consumer must get this from the server immediately before use.
type resolvedGoingContext struct {
	Scope         *goingrun.Context `json:"scope,omitempty"`
	IssueTitle    string            `json:"issue_title,omitempty"`
	DocumentTitle string            `json:"document_title,omitempty"`
	IssueTitles   []string          `json:"issue_titles,omitempty"`
	SessionTitle  *string           `json:"session_title,omitempty"`
}

func (s *server) authorizedGoingScope(ctx context.Context, actor model.Actor, hints *goingrun.Context) (*goingrun.Context, error) {
	resolved, err := s.resolveGoingContext(ctx, actor, hints)
	return resolved.Scope, err
}

func (s *server) goingRunContext(ctx context.Context, id string, budgetEnds time.Time) (resolvedGoingContext, error) {
	caller, err := s.goingGrantCaller(ctx, id, budgetEnds)
	if err != nil {
		return resolvedGoingContext{}, err
	}
	if !caller.actor.Credential.Holds(model.ScopePerson) {
		return resolvedGoingContext{}, errRunNeedsPersonCredential()
	}
	hints, err := goingrun.ReadContext(ctx, s.deps.Store.Pool, id, caller.actor.ID)
	if err != nil {
		return resolvedGoingContext{}, err
	}
	actor := caller.actor
	// The acting mark is for writes. A run that started at a browser reads with
	// the browser's visibility; a personal token stays a token.
	if actor.Credential.TokenID == "" {
		actor.Act = nil
	}
	// Resolve again even if a caller passed a context from an earlier tool read.
	ctx = context.WithValue(ctx, requestViewerKey{}, &lazyViewer{caller: actor})
	return s.resolveGoingContext(ctx, actor, hints)
}

func (s *server) resolveGoingContext(ctx context.Context, actor model.Actor, hints *goingrun.Context) (resolvedGoingContext, error) {
	if hints == nil {
		return resolvedGoingContext{}, nil
	}
	ctx = withRequestViewer(ctx, actor)
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return resolvedGoingContext{}, err
	}
	path, err := url.PathUnescape(hints.Path)
	if err != nil {
		path = ""
	}
	path = strings.TrimSuffix(path, "/")
	roleIssue, rolePredicate := goingRoleTab(path)
	var scope goingrun.Context
	if hints.Project != "" && viewerReads(viewer, hints.Project) {
		_, found, err := projectVisibility(ctx, s.deps.Store.Pool, hints.Project)
		if err != nil {
			return resolvedGoingContext{}, err
		}
		if found {
			scope.Project = hints.Project
		}
	}
	var resolved resolvedGoingContext
	refs := make([]string, 0, len(hints.Issues)+3)
	issueAt, documentAt, blockAt := -1, -1, -1
	if hints.Issue != "" {
		issueAt = len(refs)
		refs = append(refs, "dispatch://"+hints.Issue)
	}
	if hints.Document != "" {
		var owner, suffix string
		switch {
		case hints.Issue != "":
			owner, suffix = hints.Issue, "/artifact/"+hints.Document
			if hints.Document == "spec" {
				suffix = "/spec"
			}
		case scope.Project != "":
			owner, suffix = scope.Project, "/artifact/"+hints.Document
		}
		if owner != "" {
			ref := "dispatch://" + owner + suffix
			if _, ok := text.ParseRef(ref, s.deps.Origins); ok {
				documentAt = len(refs)
				refs = append(refs, ref)
				if hints.Selection != nil && hints.Selection.Block != "" {
					blockRef := ref + "#b-" + text.EncodeBlockID(hints.Selection.Block)
					if _, ok := text.ParseRef(blockRef, s.deps.Origins); ok {
						blockAt = len(refs)
						refs = append(refs, blockRef)
					}
				}
			}
		}
	}
	selectedAt := len(refs)
	for _, key := range hints.Issues {
		refs = append(refs, "dispatch://"+key)
	}
	if len(refs) > 0 {
		answers, err := s.referenceTargets(ctx, actor, actor, refs, nil)
		if err != nil {
			return resolvedGoingContext{}, err
		}
		if issueAt >= 0 && !answers[issueAt].Gone {
			scope.Issue, resolved.IssueTitle = hints.Issue, answers[issueAt].Name
		}
		if documentAt >= 0 && (hints.Issue == "" || scope.Issue != "") && !answers[documentAt].Gone && answers[documentAt].DeletedAt == nil {
			matches := true
			if rolePredicate != "" {
				matches = false
				if scope.Issue != "" && roleIssue == scope.Issue {
					if err := s.deps.Store.Pool.QueryRow(ctx, `select exists (
						select 1 from artifacts a where a.issue_key = $1 and a.slug = $2 and `+rolePredicate+`
					)`, scope.Issue, hints.Document).Scan(&matches); err != nil {
						return resolvedGoingContext{}, err
					}
				}
			}
			if matches {
				scope.Document, resolved.DocumentTitle = hints.Document, answers[documentAt].Name
			}
		}
		for i, answer := range answers[selectedAt:] {
			if !answer.Gone {
				scope.Issues = append(scope.Issues, hints.Issues[i])
				resolved.IssueTitles = append(resolved.IssueTitles, answer.Name)
			}
		}
		_, documentPath := goingScopePath(path, scope)
		if hints.Selection != nil && documentPath && (hints.Selection.Block == "" ||
			(blockAt >= 0 && !answers[blockAt].Gone && answers[blockAt].DeletedAt == nil)) {
			scope.Selection = hints.Selection
		}
	}
	if hints.Session != "" {
		// The live page is singular here; a different, even readable session is not this page's context.
		candidate := scope
		candidate.Session = hints.Session
		if p, _ := goingScopePath(path, candidate); strings.HasPrefix(p, "/agents/") && strings.HasSuffix(p, "/live") {
			var visible bool
			party := []string{"session:" + hints.Session}
			if err := s.deps.Store.Pool.QueryRow(ctx, `select `+access.PartyClause("$1::text[]", "$2"),
				party, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
				return resolvedGoingContext{}, err
			}
			if visible {
				sessions, err := s.knownSessionsOf(ctx, []string{hints.Session})
				if err != nil {
					return resolvedGoingContext{}, err
				}
				if len(sessions) == 1 {
					scope.Session, resolved.SessionTitle = sessions[0].SessionID, sessions[0].Title
				}
			}
		}
	}
	scope.Path, _ = goingScopePath(path, scope)
	resolved.Scope = nonemptyGoingScope(scope)
	return resolved, nil
}

func goingRoleTab(path string) (issue, predicate string) {
	underIssue, ok := strings.CutPrefix(path, "/issues/")
	if !ok {
		return "", ""
	}
	key, tab, _ := strings.Cut(underIssue, "/")
	switch tab {
	case "plan":
		return key, aliasedPlanRole
	case "verification":
		return key, aliasedVerificationRole
	default:
		return "", ""
	}
}
