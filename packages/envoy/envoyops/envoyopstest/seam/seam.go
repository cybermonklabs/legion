// Package seam reads the test seams of an envoy command built with the testhooks tag: a fake
// process ancestry and a bound on each socket call. Each is named by a variable that the command
// reads through its own lookup, so a production build reads neither.
package seam

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

// AncestryVar names a fake ancestry: omp, claude, codex, timer, outlived, terminal or
// unreadable. Empty means the process's own ancestry.
const AncestryVar = "ENVOY_TEST_ANCESTRY"

// SocketTimeoutVar holds a Go duration that bounds each socket call; empty or unreadable means
// the production bound.
const SocketTimeoutVar = "ENVOY_TEST_SOCKET_TIMEOUT"

var ancestries = map[string][]agentsession.Process{
	"omp":      agentsessiontest.UnderOhMyPi,
	"claude":   agentsessiontest.UnderClaudeCode,
	"codex":    agentsessiontest.UnderCodex,
	"timer":    agentsessiontest.Timer,
	"outlived": agentsessiontest.Outlived,
	"terminal": agentsessiontest.Terminal,
}

// Ancestry is the ancestry that AncestryVar names through lookup, or the process's own.
func Ancestry(lookup func(string) (string, bool)) agentsession.Ancestry {
	name, _ := lookup(AncestryVar)
	if name == "" {
		return agentsession.ProcessAncestry
	}
	if name == "unreadable" {
		return func() ([]agentsession.Process, error) { return nil, agentsessiontest.ErrUnreadable }
	}
	processes, ok := ancestries[name]
	return func() ([]agentsession.Process, error) {
		if !ok {
			return nil, fmt.Errorf("%s names no fake ancestry %q", AncestryVar, name)
		}
		return slices.Clone(processes), nil
	}
}

// SocketTimeout is the bound that SocketTimeoutVar holds through lookup, or 0.
func SocketTimeout(lookup func(string) (string, bool)) time.Duration {
	value, _ := lookup(SocketTimeoutVar)
	bound, err := time.ParseDuration(value)
	if err != nil {
		return 0
	}
	return bound
}
