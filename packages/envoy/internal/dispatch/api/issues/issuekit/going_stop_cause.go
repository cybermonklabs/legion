package issuekit

import "github.com/sjawhar/envoy/internal/dispatch/model"

// StopCauseOf is stopCauseOf for the command bar (api/going), which judges before a write runs
// whether the write stops its issue's open descendants.
func StopCauseOf(before, after model.Issue, cancelled bool) (string, bool) {
	return stopCauseOf(before, after, cancelled)
}
