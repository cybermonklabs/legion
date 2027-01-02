package dispatchlauncher

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"unicode/utf8"

	"github.com/sjawhar/envoy/launcherwire"
)

// Error is a launcher command failure with a stable code and a detail to show the caller.
type Error struct {
	Code   string
	Detail string
	cause  error
	exit   int
}

func (e *Error) Error() string { return e.Detail }

// ExitCode gives the launcher's command exit class.
func (e *Error) ExitCode() int {
	if e.exit != 0 {
		return e.exit
	}
	return 1
}

// Unwrap gives the cause of the failure when available.
func (e *Error) Unwrap() error { return e.cause }

// Socket is the local launcher connection at Path, usually from ENVOY_LAUNCHER_SOCKET.
type Socket struct{ Path string }

// Ask opens a connection, sends one agent or declare-wait request, and reads its answer.
// The request supplies a fresh ID. The caller can bound the exchange through ctx.
func (s Socket) Ask(ctx context.Context, req launcherwire.Request) ([]byte, error) {
	_, data, err := s.exchange(ctx, req)
	return data, err
}

func (s Socket) exchange(ctx context.Context, req launcherwire.Request) (any, []byte, error) {
	request, err := json.Marshal(req)
	if err != nil {
		return nil, nil, &Error{Code: "LAUNCHER_BAD_REQUEST", Detail: "Cannot encode the launcher request.", cause: err}
	}
	wireRequest, err := launcherwire.DecodeRequest(request)
	if err != nil {
		return nil, nil, &Error{Code: "LAUNCHER_BAD_REQUEST", Detail: "Invalid launcher request.", cause: err}
	}
	var id string
	switch req := wireRequest.(type) {
	case launcherwire.AgentRequest:
		id = req.ID
	case launcherwire.DeclareWaitRequest:
		id = req.ID
	}
	if id == "" {
		return nil, nil, &Error{Code: "LAUNCHER_BAD_REQUEST", Detail: "The launcher command requires an agent or declare-wait request with an ID."}
	}
	if s.Path == "" {
		return nil, nil, &Error{Code: "LAUNCHER_NOT_CONFIGURED", Detail: "ENVOY_LAUNCHER_SOCKET is empty."}
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", s.Path)
	if err != nil {
		return nil, nil, launcherConnectionError(ctx, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	if _, err := conn.Write(append(request, '\n')); err != nil {
		return nil, nil, launcherConnectionError(ctx, err)
	}
	data, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		if _, wait := wireRequest.(launcherwire.DeclareWaitRequest); wait && len(data) != 0 && ctx.Err() == nil {
			return nil, nil, &Error{Code: "LAUNCHER_MALFORMED_ANSWER", Detail: "The launcher closed an incomplete declare-wait answer.", cause: err}
		}
		return nil, nil, launcherConnectionError(ctx, err)
	}
	if !utf8.Valid(data) {
		return nil, nil, &Error{Code: "LAUNCHER_MALFORMED_ANSWER", Detail: "The launcher sent an answer with invalid UTF-8."}
	}
	answer, err := launcherAnswer(wireRequest, id, data)
	if err != nil {
		return nil, nil, err
	}
	return answer, data, nil
}

func launcherAnswer(req launcherwire.Request, id string, data []byte) (any, error) {
	var answer any
	var err error
	switch req.(type) {
	case launcherwire.AgentRequest:
		answer, err = launcherwire.DecodeAgentAnswer(data)
	case launcherwire.DeclareWaitRequest:
		answer, err = launcherwire.DecodeDeclareWaitAnswer(data)
	}
	if err != nil {
		return nil, &Error{Code: "LAUNCHER_MALFORMED_ANSWER", Detail: "The launcher sent a malformed answer.", cause: err}
	}
	var answerID string
	switch value := answer.(type) {
	case launcherwire.AgentIdentity:
		answerID = value.ID
	case launcherwire.WaitSaved:
		answerID = value.ID
	case launcherwire.WaitRefused:
		answerID = value.ID
	case launcherwire.VersionRefused:
		answerID = value.ID
	}
	if answerID != id {
		return nil, &Error{Code: "LAUNCHER_MALFORMED_ANSWER", Detail: "The launcher answer has a different request ID."}
	}
	if refusal, ok := answer.(launcherwire.VersionRefused); ok {
		return nil, &Error{Code: "LAUNCHER_VERSION_REFUSED", Detail: fmt.Sprintf("The launcher refused version %d. It supports %v.", launcherwire.Version, refusal.Supported)}
	}
	return answer, nil
}

func launcherConnectionError(ctx context.Context, err error) *Error {
	if cause := context.Cause(ctx); cause != nil {
		return &Error{Code: "LAUNCHER_NO_ANSWER", Detail: "The launcher did not answer in time.", cause: cause}
	}
	return &Error{Code: "LAUNCHER_CLOSED", Detail: "The launcher connection ended before it gave an answer.", cause: err}
}
