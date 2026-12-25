package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTurnOutcomeAfterIssueCloseNamesTheRetiredClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	request := claim.TurnOutcomeRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Generation: registered.Generation, Sequence: 1, Outcome: claim.TurnClean,
	}
	wrong := request
	wrong.Secret = "wrong secret"
	recorder, _ := h.turnOutcome(wrong)
	wantRefusal(t, recorder, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("close claim: %v", err)
	}
	if got := h.stored(token); got.State != supervise.StateRetired || len(got.CapabilityHash) != 0 {
		t.Fatalf("claim after close = %+v, want retired without a capability", got)
	}
	recorder, _ = h.turnOutcome(request)
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
	recorder, _ = h.turnOutcome(wrong)
	wantRefusal(t, recorder, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, token)
	h.supervisor.mu.Unlock()
	recorder, _ = h.turnOutcome(request)
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
	unknown := request
	unknown.ClaimToken = "legion-legion-legion-999-implementer"
	recorder, _ = h.turnOutcome(unknown)
	wantRefusal(t, recorder, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	if got := h.stored(token).TurnOutcomes; len(got) != 0 {
		t.Fatalf("retired claim recorded outcomes: %+v", got)
	}
}

func TestRetiredClaimReplaysACommittedTurnOutcomeToTheOriginalLaunch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	report := claim.TurnOutcomeRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Generation: registered.Generation, Sequence: 1, Outcome: claim.TurnRefused}
	want := claim.TurnOutcomeResponse{RefusedRun: 1}
	if got, answer := h.turnOutcome(report); got.Code != http.StatusOK || answer != want {
		t.Fatalf("the initial report received HTTP %d and %+v, want HTTP 200 and %+v", got.Code, answer, want)
	}
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("close claim: %v", err)
	}
	bootReport := claim.TurnOutcomeRequest{BootToken: boot, Generation: report.Generation, Sequence: report.Sequence, Outcome: report.Outcome}
	check := func() {
		t.Helper()
		for _, retry := range []claim.TurnOutcomeRequest{report, bootReport} {
			if got, answer := h.turnOutcome(retry); got.Code != http.StatusOK || answer != want {
				t.Fatalf("the retired replay received HTTP %d and %+v, want HTTP 200 and %+v", got.Code, answer, want)
			}
		}
	}
	check()
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, token)
	h.supervisor.mu.Unlock()
	check()
	if receipts := h.stored(token).TurnReceipts; len(receipts) != 1 {
		t.Fatalf("the replays left %d receipts, want the original receipt", len(receipts))
	}
}

type outcomeRetireLog struct {
	slog.Handler
	retire func()
}

func (l outcomeRetireLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "api: a turn outcome named an HTTP status outside 100 to 599; it is taken as no status" {
		l.retire()
	}
	return l.Handler.Handle(ctx, record)
}

func TestTurnOutcomeRetiredAfterAuthenticationNamesTheRetiredClaim(t *testing.T) {
	t.Parallel()
	for _, byBoot := range []bool{false, true} {
		name := "secret"
		if byBoot {
			name = "boot token"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			token, boot := h.launch("LEGION-208", claim.RoleImplementer)
			registered := h.registered(boot, "ses_implementer")
			machine, ok := h.supervisor.Machine(token)
			if !ok {
				t.Fatal("claim has no machine")
			}
			retired := false
			log := slog.New(outcomeRetireLog{
				Handler: slog.NewTextHandler(io.Discard, nil),
				retire: func() {
					if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
						t.Fatalf("retire claim: %v", err)
					}
					retired = true
				},
			})
			h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, Log: log})
			request := claim.TurnOutcomeRequest{
				ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
				Generation: registered.Generation, Sequence: 1, Outcome: claim.TurnClean, HTTPStatus: 1400,
			}
			if byBoot {
				request.ClaimToken, request.SessionID, request.Secret = "", "", ""
				request.BootToken = boot
			}
			recorder, _ := h.turnOutcome(request)
			if !retired {
				t.Fatal("the claim did not retire between authentication and the decision")
			}
			refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
			if got := h.stored(token).TurnOutcomes; len(got) != 0 {
				t.Fatalf("retired claim recorded outcomes: %+v", got)
			}
		})
	}
}

func TestBootOutcomeOfAnInMemoryRetiredClaimNamesTheRetirement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.registered(boot, "ses_implementer")
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("retire claim: %v", err)
	}
	recorder, _ := h.turnOutcome(claim.TurnOutcomeRequest{
		BootToken: boot, Generation: 1, Sequence: 1, Outcome: claim.TurnClean,
	})
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
}
