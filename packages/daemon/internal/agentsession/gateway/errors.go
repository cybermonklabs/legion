package gateway

import (
	"errors"
	"fmt"
	"runtime/debug"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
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

func parameterError(sid uuid.UUID, code, detail string) error {
	return acp.NewInvalidParams(legionacp.ErrorData{Code: code, SessionID: sid.String(), Detail: detail})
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

func quarantinedError(sid uuid.UUID, reason string) error {
	return refusal(codeInvalidRequest, "Session set aside", legionacp.ErrorData{
		Code: legionacp.ErrSessionQuarantined, SessionID: sid.String(), State: "quarantined", Detail: reason,
	})
}

func logError(sid uuid.UUID, err error) error {
	var clientErr *acp.RequestError
	if errors.As(err, &clientErr) {
		return clientErr
	}
	var quarantined *sessionlog.Quarantined
	if errors.As(err, &quarantined) {
		return quarantinedError(sid, quarantined.Reason)
	}
	switch {
	case errors.Is(err, event.ErrUnsupportedLayout):
		return actorRefusal(sid.String(), legionacp.ErrUnsupportedEvent, err.Error())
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
	case errors.Is(err, sessionlog.ErrCompactionBusy):
		return actorRefusal(sid.String(), "compaction_busy", err.Error())
	case errors.Is(err, sessionlog.ErrIdle):
		return err
	case errors.Is(err, sessionlog.ErrForkPoint), errors.Is(err, sessionlog.ErrRewindPoint), errors.Is(err, sessionlog.ErrNotRewindable):
		return invalidParams("%v", err)
	}
	return internal(err)
}

func internal(err error) error {
	return acp.NewInternalError(legionacp.ErrorData{Code: legionacp.ErrInternal, Detail: err.Error()})
}

func (c *conn) asRefusal(err *error) {
	if recover() != nil {
		c.g.opts.Logger.Error("gateway: recovered a request panic", "connection", c.id, "stack", string(debug.Stack()))
		*err = errors.New("the gateway stopped this request; other sessions can continue")
	}
	var re *acp.RequestError
	if *err != nil && !errors.As(*err, &re) {
		*err = internal(*err)
	}
}
