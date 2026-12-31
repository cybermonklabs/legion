package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const goingSentNotUndoneWords = "sent, not undone: its route has no Undo"

func goingUndoRefusalPasses(status int, code string) bool {
	return status == http.StatusUnauthorized || code == apicode.GoingPlanChanged.Name() || code == apicode.GoingRunNotEnded.Name()
}
