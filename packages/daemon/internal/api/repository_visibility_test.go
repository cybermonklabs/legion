package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestRepositoryVisibilityRequiresCurrentLaunch(t *testing.T) {
	h := newHarness(t)
	token, first := h.launch("LEGION-209", claim.RoleImplementer)
	current := h.relaunch(token)
	reads := 0
	failRead := false
	h.serveWith(Options{
		Supervisor: h.supervisor,
		BootTokens: h.tokens,
		Log:        slog.New(slog.NewTextHandler(h.serverLog, nil)),
		Served:     func(repo ghrepo.Repository) bool { return repo.String() == "acme/widgets" },
		RepositoryVisibility: func(_ context.Context, repo ghrepo.Repository) (string, time.Time, error) {
			reads++
			if failRead {
				return "", time.Time{}, errors.New("visibility upstream failed")
			}
			if repo.String() != "acme/widgets" {
				t.Errorf("repository = %q", repo.String())
			}
			return "private", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil
		},
	})
	const route = "/legion/v1/repositories/visibility"
	for _, req := range []RepositoryVisibilityRequest{
		{BootToken: "not-a-token", Generation: 2, Repository: "acme/widgets"},
		{BootToken: first, Generation: 1, Repository: "acme/widgets"},
		{BootToken: current, Generation: 1, Repository: "acme/widgets"},
	} {
		res := h.requestUnsettled(http.MethodPost, route, req, nil)
		if res.Code == http.StatusOK {
			t.Fatal("unauthorized request succeeded")
		}
	}
	if logged := h.serverLog.String(); !strings.Contains(logged, "repository visibility") || strings.Contains(logged, "turn outcome") {
		t.Errorf("stale generation log = %q; want repository visibility, not turn outcome", logged)
	}
	unserved := h.requestUnsettled(http.MethodPost, route, RepositoryVisibilityRequest{BootToken: current, Generation: 2, Repository: "other/private"}, nil)
	if unserved.Code == http.StatusOK {
		t.Fatal("unserved repository was disclosed")
	}
	if reads != 0 {
		t.Fatalf("unauthorized requests made %d GitHub reads", reads)
	}
	res := h.requestUnsettled(http.MethodPost, route, RepositoryVisibilityRequest{BootToken: current, Generation: 2, Repository: "acme/widgets"}, nil)
	var answer RepositoryVisibilityResponse
	if res.Code != http.StatusOK {
		t.Fatalf("current launch: status %d: %s", res.Code, res.Body)
	}
	decodeInto(t, res, &answer)
	golden(t, "repository-visibility.json", answer)
	if answer.Visibility != "private" || reads != 1 {
		t.Fatalf("answer = %+v, reads = %d; want private and one read", answer, reads)
	}
	failRead = true
	res = h.requestUnsettled(http.MethodPost, route, RepositoryVisibilityRequest{BootToken: current, Generation: 2, Repository: "acme/widgets"}, nil)
	if res.Code != http.StatusServiceUnavailable || !strings.Contains(h.serverLog.String(), "visibility upstream failed") {
		t.Errorf("failed read: status %d, log %q; want 503 and logged cause", res.Code, h.serverLog.String())
	}
}

// The current boot token of a claim whose session has ended is refused CLAIM_RETIRED on both
// boot-token routes, and the sentence names what was refused: the turn outcome's report, the
// visibility route's read.
func TestARetiredClaimsRefusalNamesTheBootTokenOperation(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.registered(boot, "ses_implementer")
	h.retire(token)
	h.evict(token)
	report, _ := h.turnOutcome(claim.TurnOutcomeRequest{BootToken: boot, Generation: 1, Sequence: 1, Outcome: claim.TurnClean})
	if got := refused(t, report, http.StatusConflict, "CLAIM_RETIRED"); got != "the claim's session has ended; the report was not recorded" {
		t.Errorf("turn outcome refusal = %q, want the report's words", got)
	}
	h.serveWith(Options{
		Supervisor: h.supervisor,
		BootTokens: h.tokens,
		Served:     func(ghrepo.Repository) bool { return true },
		RepositoryVisibility: func(context.Context, ghrepo.Repository) (string, time.Time, error) {
			t.Error("a request of a claim whose session ended read GitHub")
			return "public", time.Now(), nil
		},
	})
	read := h.requestUnsettled(http.MethodPost, "/legion/v1/repositories/visibility",
		RepositoryVisibilityRequest{BootToken: boot, Generation: 1, Repository: "acme/widgets"}, nil)
	if got := refused(t, read, http.StatusConflict, "CLAIM_RETIRED"); got != "the claim's session has ended; the read was refused" {
		t.Errorf("repository visibility refusal = %q, want the read's words", got)
	}
}
