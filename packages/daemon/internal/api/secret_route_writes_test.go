package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func relaunchBeforeTheFact(t *testing.T, worker liveClaim, matches func(intake.Fact) bool) *bool {
	t.Helper()
	advanced := new(bool)
	restore := intake.UseTestHooks(intake.TestHooks{
		BeforeTransaction: func(_ context.Context, _, _ string, fact intake.Fact) error {
			if *advanced || !matches(fact) {
				return nil
			}
			*advanced = true
			held := worker.claimNow(t)
			if current := worker.h.registered(worker.h.relaunch(worker.token), worker.session); current.Generation != held.Generation+1 {
				t.Fatalf("the relaunch registered generation %d, want %d", current.Generation, held.Generation+1)
			}
			return nil
		},
	})
	t.Cleanup(restore)
	return advanced
}

func TestAWaitWhoseGenerationEndsAfterItsSecretCheckRecordsNothing(t *testing.T) {
	t.Run("a declaration", func(t *testing.T) {
		_, _, worker := newWaitWorker(t)
		advanced := relaunchBeforeTheFact(t, worker, func(fact intake.Fact) bool {
			declared, ok := fact.(intake.WaitDeclared)
			return ok && declared.Claim == worker.token
		})

		response := worker.h.request(http.MethodPost, "/legion/v1/claims/wait", WaitRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitingOn: "the check result",
			WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		}, nil)

		if !*advanced {
			t.Fatal("the claim did not begin its next generation between the secret check and the fact; the test proves nothing")
		}
		if run := storedWorkerRun(t, worker); run.Wait != nil {
			t.Fatalf("the declaration of the generation that ended during the request stored the wait %+v, want none", *run.Wait)
		}
		if response.Code != http.StatusConflict {
			t.Fatalf("the declaration of the generation that ended during the request = %d %s, want 409", response.Code, response.Body)
		}
	})
	t.Run("news", func(t *testing.T) {
		_, _, worker := newWaitWorker(t)
		wait := declareWorkerWait(t, worker, "the check result")
		advanced := relaunchBeforeTheFact(t, worker, func(fact intake.Fact) bool {
			news, ok := fact.(intake.WaitNews)
			return ok && news.Claim == worker.token
		})

		response := worker.h.request(http.MethodPost, "/legion/v1/claims/wait-news", WaitNewsRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitID: wait.ID,
		}, nil)

		if !*advanced {
			t.Fatal("the claim did not begin its next generation between the secret check and the fact; the test proves nothing")
		}
		if run := storedWorkerRun(t, worker); run.Wait == nil || run.Wait.ID != wait.ID || run.Wait.EndedAt != nil {
			t.Fatalf("the news of the generation that ended during the request left the wait %+v, want %s open", run.Wait, wait.ID)
		}
		var answer WaitNewsResponse
		decodeInto(t, response, &answer)
		if response.Code != http.StatusOK || answer.Ended {
			t.Fatalf("the news of the generation that ended during the request = %d %+v, want 200 and the wait not ended", response.Code, answer)
		}
	})
}
