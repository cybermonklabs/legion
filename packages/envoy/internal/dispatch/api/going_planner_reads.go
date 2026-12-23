package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (a *AgentListener) plannerPage(ctx context.Context, lease agentwire.CallRequest, caller resolvedCaller) (json.RawMessage, *agentwire.Error) {
	var page goingrun.Context
	if err := a.s.goingPageArguments(ctx, lease.Run, agentwire.ReadProgress, &page); err != nil {
		return nil, goingWorkerError(agentwire.CallClaim, lease.Run, err)
	}
	if !text.IsIssueKey(page.Issue) {
		return nil, nil
	}
	_, status := a.readableProject(ctx, goingReadCaller(caller), agentReadRoute{issue: page.Issue})
	switch status {
	case http.StatusOK:
		body, err := json.Marshal(struct {
			Issue string `json:"issue"`
		}{page.Issue})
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
	switch request.Kind {
	case agentwire.KindIssueCandidates:
		if request.Tool != "dispatch_read" {
			return none, goingAgentRefusal(agentwire.CodeUnknownTool, "this candidate read only takes dispatch_read")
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
		answer, err = a.s.goingPeopleCandidates(ctx, doer, args.Query, args.Limit)
	}
	if err != nil {
		var invalid GoingArgumentError
		if errors.As(err, &invalid) {
			return none, goingAgentRefusal(agentwire.CodeBadRequest, "%s", invalid.Error())
		}
		return none, goingAgentFailed(agentwire.CallCall, err)
	}
	return answer, nil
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
