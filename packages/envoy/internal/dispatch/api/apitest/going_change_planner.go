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
