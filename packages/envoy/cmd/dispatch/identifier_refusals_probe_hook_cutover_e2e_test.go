//go:build e2e

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "probe-hook-cutover",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierProbeHookCutover,
	})
}

// runIdentifierProbeHookCutover is a never-merged probe of the keyed hook stacks' seed project wait:
// for each side a W stack with NATS disabled creates a project on an empty database and stops, as
// W's keyed hook stack does, and the side's build then boots on that database, B and H with NATS
// disabled as the keyed hook stacks, and H with NATS as the control. It logs each one's /healthz, its
// outbox lines, what the delivery rank cutover owes, and the seed project's 2-minute wait for the
// cutover with its events published and for the cutover alone.
func runIdentifierProbeHookCutover(t *testing.T, h *identifierRefusalsHarness) {
	for _, side := range []struct {
		name   string
		input  identifierRoleInput
		noNATS bool
	}{
		{"B-no-nats", h.Inputs.Base, true},
		{"H-no-nats", h.Inputs.Head, true},
		{"H-nats", h.Inputs.Head, false},
	} {
		t.Run(side.name, func(t *testing.T) {
			db := storetest.Empty(t)
			w := startIdentifierRoleStackWith(t, "W-"+side.name+"-probe-hook", h.Inputs.Warning, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: true})
			famKeyedCreateProject(t, w, famKeyedSeedProject)
			w.quiesce(t, "probe W seed")
			w.stop(t)
			s := startIdentifierRoleStackWith(t, side.name+"-probe-hook", side.input, h.Rig, identifierStackOptions{DatabaseURL: db, DisableNATS: side.noNATS})
			defer s.stop(t)
			ctx := context.Background()
			health := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Process.url("/healthz"), idRefCanonicalHost, http.Header{}, "")
			body := string(health.body)
			if at := strings.Index(body, `"outbox_publisher"`); at >= 0 {
				body = body[at:min(len(body), at+26)]
			}
			t.Logf("probe %s commit %s healthz status=%d %s nats_disabled=%v", side.name, s.Health.Commit, health.status, body, s.natsDisabled)
			owed, err := r4RankCutoverEventPending(ctx, s.Pool)
			t.Logf("probe %s at start: cutover owes %q (err %v)", side.name, owed, err)
			err = identifierAwaitRankCutover(ctx, s.Pool, 2*time.Minute, true)
			t.Logf("probe %s after the 2-minute wait for the cutover and its events' publication: %v", side.name, err)
			err = identifierAwaitRankCutover(ctx, s.Pool, 2*time.Minute, false)
			t.Logf("probe %s after the wait for the cutover alone: %v", side.name, err)
			lines := s.Process.Output.Lines("outbox")
			t.Logf("probe %s: %d process lines name the outbox", side.name, strings.Count(lines, "\n"))
			for i, line := range strings.SplitAfter(lines, "\n") {
				if i >= 4 || line == "" {
					break
				}
				t.Logf("probe %s outbox line: %s", side.name, strings.TrimSpace(line))
			}
		})
	}
}
