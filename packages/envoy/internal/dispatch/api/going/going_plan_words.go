package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	goingSentNotUndoneWords = "sent, not undone: its route has no Undo"
	goingMadeNotUndoneWords = "made, not undone: its route has no Undo, and what it made stays"
)

func goingUndoRefusalPasses(status int, code apicode.Code) bool {
	return status == http.StatusUnauthorized || code == apicode.GoingPlanChanged || code == apicode.GoingRunNotEnded
}

func goingCodeWords(code apicode.Code) string {
	if code.IsZero() {
		return "no code"
	}
	return code.Name()
}
