package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type registrationBootRead struct {
	BootTokenStore
	reads   int
	err     error
	unknown bool
}

func (r *registrationBootRead) ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error) {
	r.reads++
	if r.err != nil || r.unknown {
		return supervise.Claim{}, false, r.err
	}
	return r.BootTokenStore.ClaimByBootTokenHash(ctx, hash)
}

func TestRegistrationResolvesItsTokenOnceBeforeCheckingTheTranscript(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"database error", "unknown token", "agent without transcript", "legacy without transcript"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			token, boot := h.launch("LEGION-208", claim.RoleImplementer)
			read := &registrationBootRead{BootTokenStore: h.store}
			if name == "database error" {
				read.err = errors.New("the database did not answer")
			}
			read.unknown = name == "unknown token"
			var agentRun func(claim.Token, uint64) bool
			if name != "legacy without transcript" {
				agentRun = func(got claim.Token, generation uint64) bool {
					return got == token && generation == 1
				}
			}
			h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: NewBootTokens(read),
				Project: testProject, Controller: h.store, ControllerLaunched: true, AgentRun: agentRun}).Handler
			answer := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
				BootToken: boot, SessionID: "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f", AgentID: "agent-1", PluginContract: DaemonAPIVersion(),
			}, nil)
			want := http.StatusOK
			switch name {
			case "database error":
				want = http.StatusInternalServerError
			case "unknown token":
				want = claim.InvalidBootToken.Status
			case "legacy without transcript":
				want = http.StatusBadRequest
			}
			if answer.Code != want || read.reads != 1 {
				t.Fatalf("registration = %d, %s; token reads %d, want %d and one read", answer.Code, answer.Body, read.reads, want)
			}
			if missing := strings.Contains(answer.Body.String(), "ompSessionFile is required"); missing != (name == "legacy without transcript") {
				t.Fatalf("the token's outcome was described as a missing transcript: %s", answer.Body)
			}
		})
	}
}

func TestARegistrationOfAnUnheldGenerationNamesTheRunInsteadOfATranscript(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: NewBootTokens(h.store),
		Project: testProject, Controller: h.store, ControllerLaunched: true,
		AgentRun: func(claim.Token, uint64) bool { return false }}).Handler
	answer := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f", AgentID: "agent-1", PluginContract: DaemonAPIVersion(),
	}, nil)
	if answer.Code < 400 || strings.Contains(answer.Body.String(), "ompSessionFile") ||
		!strings.Contains(answer.Body.String(), "generation") || !strings.Contains(answer.Body.String(), "hold") {
		t.Fatalf("unheld registration=%d %s, want its missing run generation", answer.Code, answer.Body)
	}
}
