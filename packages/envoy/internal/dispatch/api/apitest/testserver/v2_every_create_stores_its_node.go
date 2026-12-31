//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (r *StoreWriterRig) AsProjectDaemon(t *testing.T, method, path, project string, body any) *httptest.ResponseRecorder {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := r.fresh("a-store-writer-daemon-token")
	r.Broker.Says(token, LiveDaemonTokenOf(caller.Jkt, project))
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, caller.Presenting(t, method, path, token, body))
	return response
}

func (r *StoreWriterRig) CreateTaskLaunchNotice(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	tour := &RouteTour{Handler: r.Handler, Database: r.Database, BrokerTokens: r.Broker, Routes: tourRouteIndex(r.Served)}
	request := taskLaunchNoticeRequest(t, tour, apitest.TourIssue{Key: r.Issue})
	return tour.Send(t, tour.RequireMounted(t, http.MethodPost, TaskLaunchNoticePattern), request, "")
}
