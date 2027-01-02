package runtime

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ExecutionScope identifies a generation independently of the claim's current process.
type ExecutionScope struct {
	Claim           claim.Token
	Generation      uint64
	Project         string
	Issue           string
	Tree            string
	StartBinding    string
	Locator         *Locator
	IssuedAt        time.Time
	StopRequestedAt time.Time
	EndedAt         time.Time
	EndKind         ExecutionScopeEndKind
}

// ExecutionScopeEndKind identifies the positive evidence for the end of an exact scope.
type ExecutionScopeEndKind string

const (
	ScopeEnded         ExecutionScopeEndKind = "scope-ended"
	ScopePodLost       ExecutionScopeEndKind = "pod-lost"
	ScopeLocalEnded    ExecutionScopeEndKind = "local-ended"
	ScopeStartRefused  ExecutionScopeEndKind = "start-refused"
	ScopeSealedNoStart ExecutionScopeEndKind = "sealed-no-start"
)

// ExecutionScopeEnd binds positive evidence to the exact scope it settles.
type ExecutionScopeEnd struct {
	Claim        claim.Token
	Generation   uint64
	StartBinding string
	Locator      *Locator
	Kind         ExecutionScopeEndKind
	At           time.Time
}

func (s ExecutionScope) End(kind ExecutionScopeEndKind, at time.Time) ExecutionScopeEnd {
	return ExecutionScopeEnd{Claim: s.Claim, Generation: s.Generation, StartBinding: s.StartBinding,
		Locator: s.Locator, Kind: kind, At: at}
}

// ExecutionScopeEndReader reports only verified evidence that the exact scope ended.
type ExecutionScopeEndReader interface {
	ExecutionScopeEnd(context.Context, Locator, uint64) (ExecutionScopeEndKind, error)
}
