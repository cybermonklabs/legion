package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (a *AgentListener) plannerPage(ctx context.Context, lease agentwire.CallRequest, caller resolvedCaller) (json.RawMessage, *agentwire.Error) {
	var page goingrun.Context
	if err := a.s.goingPageArguments(ctx, lease.Run, agentwire.ReadProgress, &page); err != nil {
		return nil, goingWorkerError(agentwire.CallClaim, lease.Run, err)
	}
	var path string
	switch {
	case text.IsIssueKey(page.Issue):
		path = "/api/v2/issues/" + page.Issue
	case page.Issue == "" && projectKeyPattern.MatchString(page.Project):
		path = "/api/v2/projects/" + page.Project + "/issues"
	default:
		return nil, nil
	}
	_, status := a.readableProject(ctx, goingReadCaller(caller), agentReadRoute{issue: page.Issue, project: page.Project})
	switch status {
	case http.StatusOK:
		if refusal := a.releasePlannerSources(ctx, agentwire.CallClaim, lease, agentwire.ReadProgress, []string{path}); refusal != nil {
			return nil, refusal
		}
		body, err := json.Marshal(struct {
			Issue   string `json:"issue,omitempty"`
			Project string `json:"project,omitempty"`
		}{page.Issue, page.Project})
		return body, goingWorkerError(agentwire.CallClaim, lease.Run, err)
	case http.StatusNotFound:
		return nil, nil
	default:
		return nil, goingAgentRefusal(agentwire.CodeCallFailed, "the run's page could not be read")
	}
}

func (a *AgentListener) plannerCandidates(ctx context.Context, request agentwire.CallRequest, caller resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	var none agentwire.CallAnswer
	if a.private == nil || !caller.hasGoingSignIn() || request.Row != nil {
		return none, goingAgentRefusal(agentwire.CodeCallRefused, "candidate reads need a private worker and a live sign-in")
	}
	caller = goingReadCaller(caller)
	doer := plannerReadDoer{server: a.s, caller: caller}
	var answer agentwire.CallAnswer
	var err error
	var paths []string
	sourceTool := request.Tool
	switch request.Kind {
	case agentwire.KindIssueCandidates:
		if request.Tool == "dispatch_answer" || request.Tool == "dispatch_review" {
			answer, paths, err = a.s.goingDomainCandidates(ctx, doer, caller.actor, request.Tool, request.Arguments)
			break
		}
		if request.Tool == "dispatch_doc_read" {
			var args map[string]string
			if json.Unmarshal(request.Arguments, &args) != nil || len(args) != 1 || !text.IsIssueKey(args["issue"]) {
				return none, goingAgentRefusal(agentwire.CodeBadRequest, "a spec read needs one issue key")
			}
			answer, err = a.s.goingCandidateRead(ctx, doer, caller.actor, request.Tool, request.Arguments)
			if err == nil && answer.Status == http.StatusOK && !answer.Cut {
				var doc struct {
					ID       string `json:"id"`
					Issue    string `json:"issue_key"`
					Primary  bool   `json:"primary"`
					Markdown string `json:"markdown"`
					Token    string `json:"token"`
				}
				if json.Unmarshal(answer.Body, &doc) != nil || doc.ID == "" || doc.Issue != args["issue"] || !doc.Primary {
					return none, goingAgentRefusal(agentwire.CodeCallRefused, "the current spec is not available")
				}
				paths = []string{"/api/v2/issues/" + doc.Issue}
				answer.Body, err = json.Marshal(doc)
				answer.ETag = ""
			}
			break
		}
		if request.Tool != "dispatch_read" {
			return none, goingAgentRefusal(agentwire.CodeUnknownTool, "a candidate must be an issue or its primary document")
		}
		answer, err = a.s.goingCandidateRead(ctx, doer, caller.actor, request.Tool, request.Arguments)
		if err == nil && answer.Status == http.StatusOK && !answer.Cut {
			// The worker needs only these fields. The detail route can include
			// links or rollups which must not reach planning judgments.
			var evidence struct {
				Key      string          `json:"key"`
				Project  string          `json:"project"`
				Title    string          `json:"title"`
				Children json.RawMessage `json:"children,omitempty"`
			}
			if err = json.Unmarshal(answer.Body, &evidence); err == nil {
				paths, err = goingIssueCandidateSources(evidence.Key, evidence.Children)
			}
			if err == nil {
				answer.Body, err = json.Marshal(evidence)
				answer.ETag = ""
			}
		}
	case agentwire.KindPeopleCandidates:
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if json.Unmarshal(request.Arguments, &args) != nil {
			return none, goingAgentRefusal(agentwire.CodeBadRequest, "a people candidate read needs a query and limit")
		}
		sourceTool = agentwire.KindPeopleCandidates
		answer, paths, err = a.s.goingPeopleCandidates(ctx, doer, args.Query, args.Limit)
	}
	if err != nil {
		var invalid GoingArgumentError
		if errors.As(err, &invalid) {
			return none, goingAgentRefusal(agentwire.CodeBadRequest, "%s", invalid.Error())
		}
		return none, goingAgentFailed(agentwire.CallCall, err)
	}
	if answer.Cut {
		answer.Body = nil
	}
	if answer.Status == http.StatusOK && !answer.Cut {
		if refusal := a.releasePlannerSources(ctx, agentwire.CallCall, request, sourceTool, paths); refusal != nil {
			return none, refusal
		}
	} else if _, refusal := a.authorizeWorker(ctx, request); refusal != nil {
		return none, refusal
	}
	return answer, nil
}

func (a *AgentListener) releasePlannerSources(ctx context.Context, call string, request agentwire.CallRequest, tool string, paths []string) *agentwire.Error {
	err := goingrun.WithLeasedPublication(a.publicationContext(ctx, request.Run), a.s.deps.Store.Pool, request.Run, request.LeaseToken, func(tx pgx.Tx) error {
		current, refusal := a.authorizeCallOn(ctx, tx, request, true)
		if refusal != nil {
			return a.markDeniedPublication(refusal)
		}
		if err := checkWorkerSourcePaths(ctx, tx, current, tool, paths); err != nil {
			return a.markDeniedPublication(err)
		}
		if _, refusal := holdPlannerSignIn(ctx, tx, request.Run, current); refusal != nil {
			return a.markDeniedPublication(refusal)
		}
		if err := recordGoingSources(ctx, tx, request.Run, tool, paths, nil); err != nil {
			return err
		}
		return goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken)
	})
	return goingWorkerError(call, request.Run, err)
}

func goingIssueCandidateSources(key string, children json.RawMessage) ([]string, error) {
	if !text.IsIssueKey(key) {
		return nil, errors.New("the candidate projection has no issue key")
	}
	parent := "/api/v2/issues/" + key
	if len(children) == 0 {
		return []string{parent}, nil
	}
	var listed []struct{ Key string }
	if err := json.Unmarshal(children, &listed); err != nil {
		return nil, err
	}
	selector := "?" + url.Values{"include": {"children"}, "parent": {key}}.Encode()
	paths := make([]string, 1, len(listed)+1)
	paths[0] = parent + selector
	for _, child := range listed {
		if !text.IsIssueKey(child.Key) {
			return nil, errors.New("a projected child has no issue key")
		}
		paths = append(paths, "/api/v2/issues/"+child.Key+selector)
	}
	return paths, nil
}

// plannerReadDoer re-enters the existing facing handlers with the already
// authorized person. No caller-controlled headers enter this request.
type plannerReadDoer struct {
	server *server
	caller resolvedCaller
}

func (d plannerReadDoer) Do(request *http.Request) (*http.Response, error) {
	ctx := context.WithValue(request.Context(), resolvedCallerKey{}, d.caller)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.server.deps.Origins.Canonical()+request.URL.RequestURI(), nil)
	if err != nil {
		return nil, err
	}
	out := &goingAgentResponse{header: make(http.Header)}
	d.server.agentReads.ServeHTTP(out, req)
	var body io.Reader = bytes.NewReader(out.body.Bytes())
	if out.cut {
		// The candidate adapter recognizes a body one byte over its bound.
		body = io.MultiReader(body, strings.NewReader("\x00"))
	}
	return &http.Response{StatusCode: out.status, Header: out.header, Body: io.NopCloser(body)}, nil
}
