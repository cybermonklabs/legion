package checkkit

import (
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// planWordsError is that the stored words of a plan are no valid document.
type planWordsError struct{ error }

func (e planWordsError) Unwrap() error { return e.error }

// StoredPlanRefusals are the refusals that StoredPlanFault gives.
var StoredPlanRefusals = []apicode.Refusal{
	{Condition: apicode.SelectedPlanMalformed, Code: apicode.DocSchema},
	{Condition: apicode.SelectedPlanVersionMissing, Code: apicode.VersionNotFound},
	core.DocumentNewerContentRefusal,
}

// StoredPlanFault is the refusal of a read whose request names no plan, where err is that the version of a plan which
// the read needs has no row, is no valid document, or is of a newer schema. Any other error stays as it is. The refusal
// has the words of storedPlanErrorTold, and errors.Is still finds the class of the cause. The server logs no
// refusal of these codes by itself, so the line that names the issue of the plan and its version is written here.
func (s *Server) StoredPlanFault(err error) error {
	unread, is := errors.AsType[*storedPlanError](err)
	if !is {
		return err
	}
	var code apicode.Code
	_, malformed := errors.AsType[planWordsError](unread.cause)
	switch {
	case errors.Is(unread.cause, pgx.ErrNoRows):
		code = apicode.VersionNotFound
	case errors.Is(unread.cause, pmdoc.ErrUnknownElement):
		code = apicode.DocNewerContent
	case malformed:
		code = apicode.DocSchema
	default:
		return err
	}
	s.Log().Warn("dispatch: a stored plan could not be read", "issue", unread.issue, "plan_version", unread.version)
	return &apicode.Refused{Code: code, Message: unread.words, Cause: err}
}
