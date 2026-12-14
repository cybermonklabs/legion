package claudebridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"strings"
)

// anthropicDefault is where Claude Code sends its model calls when its environment names no
// ANTHROPIC_BASE_URL.
const anthropicDefault = "https://api.anthropic.com"

// recordingBacklogLimit bounds what the loop reads of Claude Code's stdout while a hand-over's
// record is made durable (bridge.backlog): the capture holds as much of one model answer
// (captureHoldDefault), so a hand-over waiting for Claude Code to read that answer finds its
// stdout read at least as far.
const recordingBacklogLimit = captureHoldDefault

// startCapture starts the capture (capture.go) on journal, open already, and answers what Claude
// Code's environment gains for it and how to stop it. Where it cannot start, Claude Code calls
// its model directly and the hand-overs name no capture, so no restart replays one
// (recoverAttempt): the bridge runs, and recovery stays closed.
func (b *bridge) startCapture(ctx context.Context, journal *Journal) (env []string, stop func()) {
	if journal == nil {
		b.log.Printf("Claude Code calls its model directly: the journal a capture records in is not open")
		return nil, func() {}
	}
	upstream, err := url.Parse(captureUpstream(b.cfg.Env))
	if err == nil {
		id, gate := newCaptureID(), &CaptureGate{}
		var base string
		var stopped func() error
		base, stopped, err = StartCapture(context.WithoutCancel(ctx), CaptureConfig{ID: id, Journal: journal, Gate: gate,
			Upstream: upstream, Log: b.log, Clock: b.cfg.clock()})
		if err == nil {
			b.captureID, b.captureGate = id, gate
			b.log.Printf("capture %s forwards Claude Code's model calls to %s", id, upstream.Redacted())
			return captureEnv(b.cfg.Env, base), func() { _ = stopped() }
		}
	}
	b.log.Printf("Claude Code calls its model directly: the capture cannot start: %v", err)
	return nil, func() {}
}

// captureUpstream is the provider Claude Code would call without the capture.
func captureUpstream(env []string) string {
	if upstream := envValue(env, "ANTHROPIC_BASE_URL"); upstream != "" {
		return upstream
	}
	return anthropicDefault
}

// captureEnv points Claude Code's model calls at the capture's base URL, and keeps any proxy its
// environment names from carrying them: the loopback address joins NO_PROXY and no_proxy.
func captureEnv(env []string, base string) []string {
	return []string{"ANTHROPIC_BASE_URL=" + base,
		"NO_PROXY=" + withLoopback(envValue(env, "NO_PROXY")),
		"no_proxy=" + withLoopback(envValue(env, "no_proxy"))}
}

func withLoopback(hosts string) string {
	for _, host := range strings.Split(hosts, ",") {
		if strings.TrimSpace(host) == "127.0.0.1" {
			return hosts
		}
	}
	if strings.TrimSpace(hosts) == "" {
		return "127.0.0.1"
	}
	return hosts + ",127.0.0.1"
}

func newCaptureID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // crypto/rand.Read always fills its buffer
	return hex.EncodeToString(id[:])
}
