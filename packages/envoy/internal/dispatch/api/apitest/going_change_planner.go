//go:build testhooks

package apitest

import (
	"context"
)

type ScriptedDecisions struct {
	Yes   []string
	Picks map[string]string
	Held  chan struct{}
	Left  chan struct{}
}

type ScriptedTitles string

func (s ScriptedTitles) Write(context.Context, string, string) (string, int, error) {
	return string(s), 7, nil
}
