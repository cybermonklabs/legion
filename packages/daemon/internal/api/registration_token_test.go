package api

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func TestARegistrationResolvesItsTokenOnce(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]int{
		"database error":      http.StatusInternalServerError,
		"unknown token":       claim.InvalidBootToken.Status,
		"the token of a role": claim.InvalidBootToken.Status,
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			_, boot := h.launch("LEGION-208", claim.RoleImplementer)
			read := &registrationBootRead{BootTokenStore: h.store, unknown: name == "unknown token"}
			if name == "database error" {
				read.err = errors.New("the database did not answer")
			}
			h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: NewBootTokens(read),
				Project: testProject, Controller: h.store}).Handler
			if answer := h.register(boot, "ses_registers"); answer.Code != want || read.reads != 1 {
				t.Fatalf("registration = %d, %s; token reads %d, want %d and one read", answer.Code, answer.Body, read.reads, want)
			}
		})
	}
}
