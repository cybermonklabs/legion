package requestkit

import (
	"encoding/json"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

type HandlerRefusal struct {
	Status        int    `json:"-" dispatch:"private"`
	code, Message string `json:"-" dispatch:"private"`
}

func (s *Server) HandlerRefusalOf(r *http.Request, err error) HandlerRefusal {
	answer := &core.ErrorAnswer{HeaderForAPI: http.Header{}, Status: http.StatusOK, CallerLogs: r != nil}
	if r != nil {
		r = r.WithContext(apirefusal.WithRoutePolicy(r.Context(), nil))
	}
	s.WriteHandlerError(answer, r, err)
	var body core.ErrorBody
	if decodeErr := json.Unmarshal(answer.Body.Bytes(), &body); decodeErr != nil {
		code, _, _ := apirefusal.VersionPair(core.RequestRefusalForm(r), apicode.InternalError)
		return HandlerRefusal{Status: http.StatusInternalServerError, code: code, Message: err.Error()}
	}
	return HandlerRefusal{Status: answer.Status, code: body.Code, Message: body.Error}
}
