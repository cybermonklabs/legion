package gateway

import (
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
)

const (
	codeInvalidRequest   = -32600
	codeMethodNotFound   = -32601
	codeResourceNotFound = -32002
)

func refusal(code int, message string, data legionacp.ErrorData) error {
	return acp.NewRequestError(code, message, data)
}

func invalidParams(format string, a ...any) error {
	return acp.NewInvalidParams(legionacp.ErrorData{Code: legionacp.ErrInvalidParams, Detail: fmt.Sprintf(format, a...)})
}

func authRequired(detail string) error {
	return acp.NewAuthRequired(legionacp.ErrorData{Code: legionacp.ErrAuthRequired, Detail: detail})
}

func methodNotFound(method string) error {
	return refusal(codeMethodNotFound, "Method not found", legionacp.ErrorData{Code: legionacp.ErrMethodNotFound, Detail: method})
}

func actorRefusal(sid, code, detail string) error {
	return refusal(codeInvalidRequest, "Invalid request", legionacp.ErrorData{Code: code, SessionID: sid, Detail: detail})
}

func actorError(sid string, actor event.Actor, err error) error {
	if errors.Is(err, sessionlog.ErrForbidden) {
		return actorRefusal(sid, legionacp.ErrForbidden, fmt.Sprintf("%s may not set %s", actor, legionacp.KeyActingFor))
	}
	return err
}

func endedError(sid uuid.UUID, detail string) error {
	return refusal(codeInvalidRequest, "Invalid request", legionacp.ErrorData{Code: legionacp.ErrSessionEnded, SessionID: sid.String(), State: string(sessionlog.StateEnded), Detail: detail})
}

func logError(sid uuid.UUID, err error) error {
	var clientErr *acp.RequestError
	if errors.As(err, &clientErr) {
		return clientErr
	}
	switch {
	case errors.Is(err, sessionlog.ErrNoSession):
		return refusal(codeResourceNotFound, "Resource not found", legionacp.ErrorData{Code: legionacp.ErrSessionNotFound, SessionID: sid.String()})
	case errors.Is(err, sessionlog.ErrEnded):
		return endedError(sid, "the session has ended and takes no input")
	case errors.Is(err, sessionlog.ErrForbidden):
		id := ""
		if sid != uuid.Nil {
			id = sid.String()
		}
		return actorRefusal(id, legionacp.ErrForbidden, err.Error())
	case errors.Is(err, sessionlog.ErrDeliveryTaken):
		return actorRefusal(sid.String(), legionacp.ErrDeliveryTaken, err.Error())
	case errors.Is(err, sessionlog.ErrIdle):
		return err
	}
	return internal(err)
}

func internal(err error) error {
	return acp.NewInternalError(legionacp.ErrorData{Code: legionacp.ErrInternal, Detail: err.Error()})
}

func asRefusal(err *error) {
	var re *acp.RequestError
	if *err != nil && !errors.As(*err, &re) {
		*err = internal(*err)
	}
}
