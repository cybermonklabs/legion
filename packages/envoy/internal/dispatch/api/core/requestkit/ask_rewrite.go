package requestkit

import (
	"encoding/json"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

type HandlerRefusal struct {
	Status        int    `json:"-" dispatch:"private"`
	Code, Message string `json:"-" dispatch:"private"`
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
		return HandlerRefusal{Status: http.StatusInternalServerError, Code: code, Message: err.Error()}
	}
	return HandlerRefusal{Status: answer.Status, Code: body.Code, Message: body.Error}
}
