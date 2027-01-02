// Package compact chooses how a session replaces the covered part of its context window.
package compact

import (
	"context"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type Name string

type Method interface {
	Name() Name
	Available(Input) (ok bool, why string)
	Run(context.Context, Input) (Result, error)
}

// Input is fixed at the core's compaction boundary. Only Readable may change between methods.
type Input struct {
	Session  uuid.UUID
	CoversTo int64
	Window   modelcall.Request
	// Source includes the retained tail; methods may compact only through CoversTo.
	Source    reqctx.Window
	Summarize func(context.Context, modelcall.Request) (string, event.Usage, error)
	Readable  []event.Item
	Model     modelcall.Route
	Threshold int
	Notes     *event.DocRevision
	NotesSeq  int64
	// TurnInputs are the event sequences the open turn has taken through CoversTo, in log order.
	TurnInputs []int64
	Log        sessionlog.HistoryReads
	Models     modelcall.Caller
	// Estimate renders a candidate with the new head and the uncovered tail for Model.
	Estimate        func(Name, Result) (int, error)
	Before          int
	ShakeMinimum    int
	ShakeOptions    *reqctx.ShakeOptions
	SoftOptions     reqctx.SoftOptions
	SoftUnavailable string

	// The soft summary uses these budgets for the largest known window in the model fallback order.
	SummaryInputTokens  int
	SummaryOutputTokens int
}

type Result struct {
	WindowItems []event.Item
	Raw         []byte
	Provider    *event.ProviderRef
	Frames      [][]byte
	Usage       *event.Usage
	TokensAfter int
}
