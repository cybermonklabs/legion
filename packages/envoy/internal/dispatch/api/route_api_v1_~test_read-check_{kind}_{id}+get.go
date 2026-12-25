package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/_test/read-check/{kind}/{id}",
	Auth:    authAny,
	Sight:   sightDeployment,
	Description: "Test hook: answer whether the read check of the write routes of a message, comment, ask or result admits the caller to the row {id} of {kind} (message, comment, ask or result): {admitted: true|false}. " +
		"It resolves the caller as those routes resolve it and reads the sight rule of that kind for it, as they do; it writes nothing and answers nothing of the row. " +
		"An id no row holds answers admitted false. Any other {kind} answers 404 NOT_FOUND. An approve-only token may call it.",
	Handler:     (*server).getReadCheck,
	TestHook:    true,
	ID:          &idRoute{Reason: "a test hook's row id, which the read check reads whole"},
	Read:        readNoHistory,
	ApproveOnly: true,
	Shape:       routeShape{Status: http.StatusOK, Response: readCheckAnswer{}},
})

type readCheckAnswer struct {
	Admitted bool `json:"admitted"`
}

var readCheckRows = map[string]projectPath{
	"ask": projectPathAsk, "comment": projectPathComment, "message": projectPathMessage, "result": projectPathResult,
}

func (s *server) getReadCheck(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	of, known := readCheckRows[r.PathValue("kind")]
	if !known {
		writeError(w, r, apicode.NotFound, "kind must be message, comment, ask or result")
		return
	}
	admitted, err := s.callerReadsRow(r, caller, of)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, readCheckAnswer{Admitted: admitted})
}
