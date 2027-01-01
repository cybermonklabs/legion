//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

type ScriptedDecisions struct {
	Yes     []string
	Picks   map[string]string
	Faults  chan struct{}
	Held    chan struct{}
	Left    chan struct{}
	Release chan struct{}
	HoldOn  string
	Seen    func(body []byte)
	// in and out are the tokens the stand-in reports for each call, one each where they are zero.
	In, Out int
	Shown   *ShownStates
	// Opening is how long the stand-in's first connection waits before it answers, as a server's
	// first connection to the decision model does; ScriptDecisions reads it from the first script.
	// Warmed hears each request that asks no decision.
	Opening time.Duration
	Warmed  chan struct{}
}

type ShownStates struct {
	sync.Mutex
	States []string
}

func (s *ShownStates) All() string {
	s.Lock()
	defer s.Unlock()
	return strings.Join(s.States, "\n")
}

type ScriptedTitles string

// proseTokens is what every prose stand-in in this package reports one call spent.
const ProseTokens = 7

func (s ScriptedTitles) Write(context.Context, changeplan.Bound, string, string) (changeplan.Written, error) {
	return changeplan.Written{Words: string(s), Tokens: ProseTokens}, nil
}

// HeardTitles writes as ScriptedTitles does and keeps the system words and the input of each call,
// so that a test can see what the prose model was given.
type HeardTitles struct {
	ScriptedTitles
	mu    sync.Mutex
	heard []string
}

// Write keeps what it was given, then writes as ScriptedTitles does.
func (h *HeardTitles) Write(ctx context.Context, bound changeplan.Bound, system, input string) (changeplan.Written, error) {
	h.mu.Lock()
	h.heard = append(h.heard, system+"\n"+input)
	h.mu.Unlock()
	return h.ScriptedTitles.Write(ctx, bound, system, input)
}

// Heard is the system words and the input of every call, in the order of the calls.
func (h *HeardTitles) Heard() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.heard...)
}
