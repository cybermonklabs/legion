package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/engineevent"
)

func (c *HTTPClient) EngineEventsAfter(ctx context.Context, project string, after int64) (engineevent.EngineEventsPage, error) {
	query := url.Values{"project": {project}, "after": {strconv.FormatInt(after, 10)}, "limit": {"500"}}
	var page engineevent.EngineEventsPage
	err := c.request(ctx, http.MethodGet, "/api/v2/engine/events?"+query.Encode(), nil, &page)
	return page, err
}

func (c *HTTPClient) Snapshot(ctx context.Context, project string) (engineevent.EngineSnapshot, error) {
	query := url.Values{"project": {project}}
	snapshot := engineevent.EngineSnapshot{Watermark: -1}
	if err := c.request(ctx, http.MethodGet, "/api/v2/engine/snapshot?"+query.Encode(), nil, &snapshot); err != nil {
		return engineevent.EngineSnapshot{}, err
	}
	if snapshot.Project != project {
		return engineevent.EngineSnapshot{}, fmt.Errorf("Dispatch engine snapshot names project %q, want %q", snapshot.Project, project)
	}
	if snapshot.Watermark < 0 {
		return engineevent.EngineSnapshot{}, fmt.Errorf("Dispatch engine snapshot for %s has no valid watermark", project)
	}
	// Missing sections must not be mistaken for an authoritative empty project.
	if snapshot.Issues == nil || snapshot.Obligations == nil || snapshot.Rank.OrderedKeys == nil ||
		snapshot.SessionRequests == nil || snapshot.Plans == nil || snapshot.ArchitectAuthority == nil {
		return engineevent.EngineSnapshot{}, fmt.Errorf("Dispatch engine snapshot for %s is missing a required section", project)
	}
	return snapshot, nil
}

func (c *HTTPClient) PostEngineArchitectAuthority(ctx context.Context, issue string, request engineevent.EngineArchitectAuthorityRequest) (engineevent.EngineHTTPAnswer, error) {
	return c.postEngineRequest(ctx, issue, "architect-authority", "architect_authority", request.RequestID, request)
}

func (c *HTTPClient) PostEngineAdmissionGrant(ctx context.Context, issue string, request engineevent.EngineAdmissionGrantRequest) (engineevent.EngineHTTPAnswer, error) {
	return c.postEngineRequest(ctx, issue, "admission-grants", "admission_grant", request.RequestID, request)
}

func (c *HTTPClient) PostEngineObligation(ctx context.Context, issue string, request engineevent.EngineObligationRequest) (engineevent.EngineHTTPAnswer, error) {
	return c.postEngineRequest(ctx, issue, "obligations", "obligation", request.RequestID, request)
}

func (c *HTTPClient) PostEngineSessionFact(ctx context.Context, issue string, request engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
	return c.postEngineRequest(ctx, issue, "session-facts", "session_fact", request.RequestID, request)
}

func (c *HTTPClient) PostEngineCloseRequest(ctx context.Context, issue string, request engineevent.EngineCloseRequest) (engineevent.EngineHTTPAnswer, error) {
	return c.postEngineRequest(ctx, issue, "close-requests", "close_request", request.RequestID, request)
}

func (c *HTTPClient) postEngineRequest(ctx context.Context, issue, route, kind, id string, request any) (engineevent.EngineHTTPAnswer, error) {
	wire, requestErr := c.call(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(issue)+"/"+route, request)
	if len(wire) == 0 && requestErr != nil {
		return engineevent.EngineHTTPAnswer{}, requestErr
	}
	var answer engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(wire, &answer); err != nil {
		if requestErr != nil {
			return engineevent.EngineHTTPAnswer{}, requestErr
		}
		return engineevent.EngineHTTPAnswer{}, fmt.Errorf("decode Dispatch %s answer: %w", kind, err)
	}
	matches := answer.RequestID == id && answer.RequestKind == kind
	switch answer.Answer {
	case "refused", "cancelled":
		// Dispatch can return a durable negative answer with a non-2xx status.
		if matches {
			return answer, nil
		}
	case "committed":
		if matches && requestErr == nil {
			return answer, nil
		}
	}
	if requestErr != nil {
		return engineevent.EngineHTTPAnswer{}, requestErr
	}
	return engineevent.EngineHTTPAnswer{}, fmt.Errorf("Dispatch returned no matching answer for %s request %s", kind, id)
}
