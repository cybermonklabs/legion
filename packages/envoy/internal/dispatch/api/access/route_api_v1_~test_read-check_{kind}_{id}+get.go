//go:build testhooks

package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/_test/read-check/{kind}/{id}",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightDeployment,
	OwnerRules: []ownerrule.Rule{store.OwnerJudgesChecks},
	Description: "Test hook: answer whether the read check of the write routes of a message, comment, ask or result admits the caller to the row {id} of {kind} (message, comment, ask or result): {admitted: true|false}. " +
		"It resolves the caller as those routes resolve it and reads the sight rule of that kind for it, as they do; it writes nothing and answers nothing of the row. " +
		"An id no row holds answers admitted false. Any other {kind} answers 404 NOT_FOUND. An approve-only token may call it.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getReadCheck(arg0, arg1)
	},
	TestHook:    true,
	ID:          &routing.IDRoute{Reason: "a test hook's row id, which the read check reads whole"},
	Read:        core.ReadNoHistory,
	ApproveOnly: true,
	Shape:       core.RouteShape{Status: http.StatusOK, Response: readCheckAnswer{}},
})

type readCheckAnswer struct {
	Admitted bool `json:"admitted"`
}

var readCheckRows = map[string]routing.ProjectPath{
	"ask": routing.ProjectPathAsk, "comment": routing.ProjectPathComment, "message": routing.ProjectPathMessage, "result": routing.ProjectPathResult,
}

func (s *Server) getReadCheck(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	of, known := readCheckRows[r.PathValue("kind")]
	if !known {
		core.WriteError(w, r, apicode.NotFound, "kind must be message, comment, ask or result")
		return
	}
	admitted, err := s.CallerReadsRow(r, caller, of)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, readCheckAnswer{Admitted: admitted})
}
