//go:build testhooks

package apitest

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const AskRewriteStopped = "the rewrite did not finish"

type draftWatcher struct {
	*httptest.ResponseRecorder
	drafted func()
}

func (w draftWatcher) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("event: draft\n")) {
		w.drafted()
	}
	return w.ResponseRecorder.Write(p)
}

func StreamUntilDrafted(t *testing.T, handler http.Handler, target, login string, drafted func()) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(draftWatcher{response, drafted}, Accepting(EventStream, NewDispatchRequest(t, http.MethodGet, target, nil, login)))
	return response
}

func StreamFrames(text string) []string {
	var frames []string
	for _, block := range strings.Split(strings.TrimSpace(text), "\n\n") {
		var event, data string
		for _, line := range strings.Split(block, "\n") {
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				event = value
			} else if value, ok := strings.CutPrefix(line, "data: "); ok {
				data = value
			}
		}
		if event != "" {
			frames = append(frames, event+" "+data)
		}
	}
	return frames
}
