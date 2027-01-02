package engine

import (
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/agenthost/abi"
)

const (
	ProtocolMajor = 1
	MaxGeneration = 1<<53 - 1

	CapabilitySessionGeneration = "session-generation"
	CapabilityFrameCommit       = "frame-commit"

	ToolSessionMeta = "legion/session"
)

type Method[Params, Result any] string

type Notification[Params any] string

const (
	SessionOpen   Method[OpenParams, OpenResult]   = "session/open"
	SessionRebind Method[RebindParams, OpenResult] = "session/rebind"
	SessionClose  Method[SessionRef, Empty]        = "session/close"
	FrameCommit   Method[FrameCommitParams, Empty] = "frame/commit"

	FrameDeliver  Notification[FrameParams]    = "frame/deliver"
	FrameWithdraw Notification[WithdrawParams] = "frame/withdraw"
)

type Generation uint64

// CheckGeneration accepts a strictly higher generation on open and rebind, and only the current generation on other requests.
func CheckGeneration(current, received Generation, advance bool) error {
	if received == 0 || received > MaxGeneration {
		return fmt.Errorf("session generation %d is not a positive JSON-safe integer", received)
	}
	if advance && received <= current {
		return fmt.Errorf("session generation %d must be greater than %d", received, current)
	}
	if !advance && received != current {
		return fmt.Errorf("session generation %d does not match %d", received, current)
	}
	return nil
}

type SessionRef struct {
	SessionID  string     `json:"sessionId"`
	Generation Generation `json:"generation"`
}

type OpenParams struct {
	SessionRef
	ProtocolMajor int          `json:"protocolMajor"`
	Dir           string       `json:"dir"`
	Title         string       `json:"title,omitempty"`
	SeenEventIDs  []string     `json:"seenEventIds,omitempty"`
	Sources       []abi.Source `json:"sources,omitzero"`
	Capabilities  []string     `json:"capabilities,omitzero"`
}

type RebindParams struct {
	SessionRef
	Dir          string       `json:"dir"`
	Title        string       `json:"title,omitempty"`
	SeenEventIDs []string     `json:"seenEventIds,omitempty"`
	Sources      []abi.Source `json:"sources,omitzero"`
	Capabilities []string     `json:"capabilities,omitzero"`
}

type OpenResult struct {
	SessionRef
	ProtocolMajor int      `json:"protocolMajor"`
	Capabilities  []string `json:"capabilities"`
	SocketPath    string   `json:"socketPath,omitempty"`
}

type FrameCommitParams struct {
	SessionRef
	FrameID  string       `json:"frameId"`
	Evidence abi.Evidence `json:"evidence"`
}

type FrameParams struct {
	SessionRef
	FrameID string      `json:"frameId"`
	Message abi.Message `json:"message"`
}

type WithdrawParams struct {
	SessionRef
	FrameID string `json:"frameId"`
	Why     string `json:"why"`
}

type Empty struct{}

type Declaration struct {
	Name   string
	Params reflect.Type
	Result reflect.Type
}

func Declarations() []Declaration {
	return []Declaration{
		methodDeclaration(SessionOpen), methodDeclaration(SessionRebind), methodDeclaration(SessionClose), methodDeclaration(FrameCommit),
		notificationDeclaration(FrameDeliver), notificationDeclaration(FrameWithdraw),
	}
}

func methodDeclaration[P, R any](method Method[P, R]) Declaration {
	return Declaration{Name: string(method), Params: reflect.TypeFor[P](), Result: reflect.TypeFor[R]()}
}

func notificationDeclaration[P any](notification Notification[P]) Declaration {
	return Declaration{Name: string(notification), Params: reflect.TypeFor[P]()}
}
