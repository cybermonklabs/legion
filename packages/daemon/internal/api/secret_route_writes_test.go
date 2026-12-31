package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAReadyWhoseGenerationEndsAfterItsSecretCheckPublishesNothing(t *testing.T) {
	t.Parallel()
	const session = "ses_implementer"
	h := newHarnessUnrelaunchable(t)
	token, boot := h.launch("LEGION-209", claim.RoleImplementer)
	old := h.registerContract(boot, session, DaemonAPIVersion()-1, false)
	advanced := false
	var published []supervise.Claim
	h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PluginRelaunchable: true,
		NoPluginInstall: func(supervise.Claim) bool {
			if !advanced {
				advanced = true
				if current := h.registered(h.relaunch(token), session); current.Generation != old.Generation+1 {
					t.Fatalf("the relaunch registered generation %d, want %d", current.Generation, old.Generation+1)
				}
			}
			return true
		},
		RoleHoldersChanged: func(_ context.Context, c supervise.Claim) error {
			published = append(published, c)
			return nil
		},
	})

	response := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: old.Secret, Generation: old.Generation,
	}, nil)

	if !advanced {
		t.Fatal("the claim did not begin its next generation between the secret check and the decision; the test proves nothing")
	}
	if len(published) != 0 {
		t.Fatalf("the ready of generation %d, which ended during the request, queued the role publication of %+v, want none",
			old.Generation, published)
	}
	wantRefusal(t, response, claim.StaleGeneration.Status, claim.StaleGeneration.Message)
}

type relaunchedDuringAFact struct {
	happened bool
	next     claim.RegisterResponse
}

func relaunchBeforeTheFact(t *testing.T, worker liveClaim, matches func(intake.Fact) bool) *relaunchedDuringAFact {
	t.Helper()
	relaunched := &relaunchedDuringAFact{}
	restore := intake.UseTestHooks(intake.TestHooks{
		BeforeTransaction: func(_ context.Context, _, _ string, fact intake.Fact) error {
			if relaunched.happened || !matches(fact) {
				return nil
			}
			relaunched.happened = true
			held := worker.claimNow(t)
			relaunched.next = worker.h.registered(worker.h.relaunch(worker.token), worker.session)
			if relaunched.next.Generation != held.Generation+1 {
				t.Fatalf("the relaunch registered generation %d, want %d", relaunched.next.Generation, held.Generation+1)
			}
			return nil
		},
	})
	t.Cleanup(restore)
	return relaunched
}

func TestAWaitWhoseGenerationEndsAfterItsSecretCheckRecordsNothing(t *testing.T) {
	t.Run("a declaration", func(t *testing.T) {
		h, _, worker := newWaitWorker(t)
		seedIssueAt(t, h, "LEGION-209", phase.Implementing)
		other := newLiveClaim(t, h, "LEGION-209", claim.RoleImplementer)
		otherWait := declareWorkerWait(t, other, "the other worker's check")
		before := apiProcessedEvents(t, h)
		advanced := relaunchBeforeTheFact(t, worker, func(fact intake.Fact) bool {
			declared, ok := fact.(intake.WaitDeclared)
			return ok && declared.Claim == worker.token
		})

		response := worker.h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitingOn: "the check result",
			WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		}, nil)

		if !advanced.happened {
			t.Fatal("the claim did not begin its next generation between the secret check and the fact; the test proves nothing")
		}
		if run := storedWorkerRun(t, worker); run.Wait != nil {
			t.Fatalf("the declaration of the generation that ended during the request stored the wait %+v, want none", *run.Wait)
		}
		if run := storedWorkerRun(t, other); run.Wait == nil || run.Wait.ID != otherWait.ID || run.Wait.EndedAt != nil {
			t.Fatalf("the refused declaration left the other worker's wait %+v, want %s open: the fact settled waits it should not have reached",
				run.Wait, otherWait.ID)
		}
		if after := apiProcessedEvents(t, h); after != before {
			t.Fatalf("the refused declaration left %d of the api's processed events, want the %d it found: it is refused before intake records that it read the call, so nothing it would settle runs",
				after, before)
		}
		if response.Code != http.StatusConflict {
			t.Fatalf("the declaration of the generation that ended during the request = %d %s, want 409", response.Code, response.Body)
		}
	})
	t.Run("news", func(t *testing.T) {
		h, _, worker := newWaitWorker(t)
		wait := declareWorkerWait(t, worker, "the check result")
		before := apiProcessedEvents(t, h)
		advanced := relaunchBeforeTheFact(t, worker, func(fact intake.Fact) bool {
			news, ok := fact.(intake.WaitNews)
			return ok && news.Claim == worker.token
		})

		response := worker.h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitID: wait.ID,
		}, nil)

		if !advanced.happened {
			t.Fatal("the claim did not begin its next generation between the secret check and the fact; the test proves nothing")
		}
		if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.ID != wait.ID || run.Wait.EndedAt != nil {
			t.Fatalf("the news of the generation that ended during the request left the wait %+v, want %s open", run.Wait, wait.ID)
		}
		if after := apiProcessedEvents(t, h); after != before {
			t.Fatalf("the news of the generation that ended during the request left %d of the api's processed events, want the %d it found", after, before)
		}
		var answer WaitNewsResponse
		decodeInto(t, response, &answer)
		if response.Code != http.StatusOK || answer.Ended {
			t.Fatalf("the news of the generation that ended during the request = %d %+v, want 200 and the wait not ended", response.Code, answer)
		}
	})
	t.Run("the next generation's news still ends the wait", func(t *testing.T) {
		_, _, worker := newWaitWorker(t)
		wait := declareWorkerWait(t, worker, "the check result")
		advanced := relaunchBeforeTheFact(t, worker, func(fact intake.Fact) bool {
			news, ok := fact.(intake.WaitNews)
			return ok && news.Claim == worker.token
		})
		worker.h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitID: wait.ID,
		}, nil)
		if !advanced.happened {
			t.Fatal("the claim did not begin its next generation during the first news; the test proves nothing")
		}

		response := worker.h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: advanced.next.Secret, WaitID: wait.ID,
		}, nil)

		var answer WaitNewsResponse
		decodeInto(t, response, &answer)
		if response.Code != http.StatusOK || !answer.Ended {
			t.Fatalf("the news of generation %d after the refused news of %d = %d %+v, want 200 and the wait ended",
				advanced.next.Generation, advanced.next.Generation-1, response.Code, answer)
		}
		if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.EndedAt == nil {
			t.Fatalf("the wait after the news of generation %d = %+v, want it ended", advanced.next.Generation, run.Wait)
		}
	})
}

func apiProcessedEvents(t *testing.T, h *harness) int {
	t.Helper()
	var rows int
	if err := h.store.Pool().QueryRow(t.Context(), "select count(*) from processed_events where source = 'api'").Scan(&rows); err != nil {
		t.Fatalf("count the api's processed events: %v", err)
	}
	return rows
}
