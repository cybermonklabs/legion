package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	goingKeptNotUndoneWords = "not undone: its route has no Undo"
	goingSentNotUndoneWords = "sent, not undone: its route has no Undo"
	goingMadeNotUndoneWords = "made, not undone: its route has no Undo, and what it made stays"
)

var goingNotUndoneWords = map[goingapi.Leaves]string{
	goingapi.LeavesNothing: goingKeptNotUndoneWords,
	goingapi.LeavesSent:    goingSentNotUndoneWords,
	goingapi.LeavesMade:    goingMadeNotUndoneWords,
}

func goingUndoRefusalPasses(status int, code apicode.Code) bool {
	return status == http.StatusUnauthorized || code == apicode.GoingPlanChanged || code == apicode.GoingRunNotEnded
}

func goingCodeWords(code apicode.Code) string {
	if code.IsZero() {
		return "no code"
	}
	return code.Name()
}
