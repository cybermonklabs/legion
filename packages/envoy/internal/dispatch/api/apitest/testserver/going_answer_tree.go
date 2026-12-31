//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (rig GoingRoutesRig) RecordAnswer(t *testing.T, frames ...going.Event) string {
	t.Helper()
	ctx := context.Background()
	run, err := api.ServerRecordGoingRequestForTest(rig.Server, ctx, apitest.GoingAsker, "", "who closed it?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	for _, frame := range frames {
		if frame.Terminal() {
			_, err = apiMoveGoing.EndGoingRunForTest(ctx, rig.Database.Pool, run.ID, frame)
		} else {
			_, err = apiMoveGoing.AppendGoingEventForTest(ctx, rig.Database.Pool, run.ID, frame)
		}
		if err != nil {
			t.Fatalf("store the %s frame: %v", frame.Name, err)
		}
	}
	return run.ID
}

func (rig GoingRoutesRig) Answer(t *testing.T, target, lastEventID string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s with trees=%t: %d %s", target, trees, response.Code, response.Body.String())
	}
	return response
}

func (rig GoingRoutesRig) AnswerFrames(t *testing.T, contract *TourContract, target, lastEventID string, trees bool) []model.GraphFrame {
	t.Helper()
	answer := rig.Answer(t, target, lastEventID, trees)
	switch {
	case strings.HasSuffix(target, "/stream"):
		return apitest.StreamedFrames(t, answer.Body.String())
	case strings.HasPrefix(target, "/api/v2/"):
		contract.Hold(t, TableRoute(t, "GET /api/v2/references"), answer)
		return apitest.DecodeBody[graph.ReferencesV2ForTest](t, answer).Node.Frames
	default:
		return apitest.DecodeBody[core.GraphReferencesReadForTest](t, answer).Node.Frames
	}
}
