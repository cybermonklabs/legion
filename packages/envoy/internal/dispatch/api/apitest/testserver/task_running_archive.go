//go:build testhooks

package testserver

import (
	"net/http"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func HoldPlanGitHubRead(t *testing.T, rig TaskWorkflowRig, path string) (<-chan struct{}, func()) {
	t.Helper()
	rig.Github.Mu.Lock()
	answer := rig.Github.Answers[http.MethodGet+" "+path]
	rig.Github.Mu.Unlock()
	if answer == nil {
		t.Fatalf("no GitHub fixture answers %s", path)
	}
	asked, release := make(chan struct{}), make(chan struct{})
	var reached, released sync.Once
	let := func() { released.Do(func() { close(release) }) }
	testcleanup.Add(t, let)
	rig.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, r *http.Request) {
		reached.Do(func() { close(asked) })
		select {
		case <-release:
			answer(w, r)
		case <-t.Context().Done():
		}
	})
	return asked, let
}
