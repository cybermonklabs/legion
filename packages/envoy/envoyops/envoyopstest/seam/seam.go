// Package seam reads the test seams of an envoy command built with the testhooks tag: a fake
// process ancestry, a fake outcome of the session predicate, a bound on each socket call and the
// outcome of spec R15 for the broadcast preview. Each is named by a variable that the command
// reads through its own lookup, so a production build reads none.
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

// DetectionVar names a fake outcome of the session predicate: unknown-identity is UnknownIdentity.
// Empty means agentsession.Detect.
const DetectionVar = "ENVOY_TEST_DETECTION"

// PreviewWithoutReadVar set to 1 chooses spec R15 declined (envoyops.Config.PreviewWithoutRead):
// the broadcast preview makes no connection. Empty or any other value is R15's yes.
const PreviewWithoutReadVar = "ENVOY_TEST_PREVIEW_WITHOUT_READ"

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

// PreviewWithoutRead reports whether PreviewWithoutReadVar, read through lookup, chooses spec R15
// declined.
func PreviewWithoutRead(lookup func(string) (string, bool)) bool {
	value, _ := lookup(PreviewWithoutReadVar)
	return value == "1"
}

// Detect is the session predicate that DetectionVar names through lookup, or nil for
// agentsession.Detect.
func Detect(lookup func(string) (string, bool)) func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection {
	if name, _ := lookup(DetectionVar); name != "unknown-identity" {
		return nil
	}
	return UnknownIdentity
}

// UnknownIdentity is agentsession.Detect's outcome made an agent session whose identity cannot be
// read: Agent and UnknownIdentity true, no session and no reply address. With a socket it is
// Detect's outcome, since the socket names the session.
func UnknownIdentity(lookup agentsession.Lookup, ancestry agentsession.Ancestry) agentsession.Detection {
	d := agentsession.Detect(lookup, ancestry)
	if d.Socket != "" {
		return d
	}
	d.Agent, d.UnknownIdentity, d.Session, d.ReplyAddress = true, true, "", ""
	d.Reason += "; the identity of this agent session cannot be read"
	return d
}
