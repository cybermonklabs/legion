//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
			_, err = api.EndGoingRunForTest(ctx, rig.Database.Pool, run.ID, frame)
		} else {
			_, err = api.AppendGoingEventForTest(ctx, rig.Database.Pool, run.ID, frame)
		}
		if err != nil {
			t.Fatalf("store the %s frame: %v", frame.Name, err)
		}
	}
	return run.ID
}

func (rig GoingRoutesRig) AnswerBody(t *testing.T, target, lastEventID string, trees bool) string {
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
	return response.Body.String()
}

func (rig GoingRoutesRig) AnswerFrames(t *testing.T, target, lastEventID string, trees bool) []model.GraphFrame {
	t.Helper()
	body := rig.AnswerBody(t, target, lastEventID, trees)
	if strings.HasSuffix(target, "/stream") {
		return apitest.StreamedFrames(t, body)
	}
	var read model.GraphReferences
	if err := json.Unmarshal([]byte(body), &read); err != nil {
		t.Fatalf("decode the answer of %s: %v: %s", target, err, body)
	}
	return read.Node.Frames
}
