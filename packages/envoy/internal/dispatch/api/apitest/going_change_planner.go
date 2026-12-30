//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync"
)

type ScriptedDecisions struct {
	Yes   []string
	Picks map[string]string
	Held  chan struct{}
	Left  chan struct{}
	Shown *ShownStates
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

func (s ScriptedTitles) Write(context.Context, string, string) (string, int, error) {
	return string(s), 7, nil
}
