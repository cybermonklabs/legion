package main

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	signInOffOwner         = "owner@example.com"
	signInOffHumanSecret   = "OWNER_DEPLOY_KEY"
	signInOffAgentSecret   = "OWNER_READ_TOKEN"
	signInOffServiceSecret = "LAUNCHER_TOKEN"
	signInOffServiceValue  = "launcher-token-value"
	signInOffSharedSecret  = "SHARED_READ_TOKEN"
	signInOffSharedValue   = "shared-read-token-value"
)

func signInOffSecrets(t *testing.T) string {
	t.Helper()
	secret := func(slug, owner, tier, value string) string {
		return `{"name": "` + testSecretsPrefix + slug + `", "tags": {"owner": "` + owner + `", "tier": "` + tier + `"}, "value": "` + value + `"}`
	}
	content := `{"secrets": [` + strings.Join([]string{
		secret("owner-deploy-key", signInOffOwner, "human", "owner-deploy-key-value"),
		secret("owner-read-token", signInOffOwner, "agent", "owner-read-token-value"),
		secret("launcher-token", approvalLauncherService, "agent", signInOffServiceValue),
		secret("shared-read-token", "shared", "agent", signInOffSharedValue),
	}, ", ") + `]}`
	path := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func signInOffEnv() []string {
	return []string{
		"BROKER_SIGNIN=off",
		"BROKER_SIGNIN_ISSUER=", "BROKER_SIGNIN_CLIENT_ID=",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=", "BROKER_SIGNIN_DOMAIN=",
		"BROKER_SWEEP_SECONDS=1",
	}
}

const signInOnJudgeDetail = "none of BROKER_JUDGE_MODEL_URL, BROKER_JUDGE_MODEL, BROKER_JUDGE_MODEL_AUDIENCE is set, so every human-tier request waits for the person who decides it today"

func TestTheBinaryWithSignInOffServesNoApprovalPageAndRefusesWhatAPersonWouldApprove(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t)
	f.secrets = signInOffSecrets(t)
	databaseURL := storetest.URL(t)
	public := newFront(t)
	base := public.URL
	dispatchPending := func(t *testing.T) (int, string) {
		t.Helper()
		status, answer := accountCall(t, base, http.MethodGet, "/v1/pending?approver="+url.QueryEscape(signInOffOwner),
			map[string]string{"Authorization": "Bearer " + f.dispatchToken(t)}, nil)
		return status, string(answer)
	}

	on := f.start(t, databaseURL, base, f.signInEnv()...)
	public.route(t, on)
	pods := f.pods(t, base)
	pod := pods.Enroll(pods.LogIn(approvalLauncherService, approvalLauncherAccount), "pod-a", approvalPodAccount)
	var left podclient.RequestReply
	t.Run("control: with the switch unset a request waits on the owner's page", func(t *testing.T) {
		if len(recordsWith(on.Boot, "approval sign-in on", nil)) != 1 || len(recordsWith(on.Boot, "approval sign-in off", nil)) != 0 {
			t.Fatalf("the control's boot log does not say the approval sign-in is on:\n%s", on.Boot)
		}
		if detail, _ := on.AwaitRecord(t, "model judge", map[string]any{"state": "off"})["detail"].(string); detail != signInOnJudgeDetail {
			t.Fatalf("the control's model judge line reads %q, want main's %q", detail, signInOnJudgeDetail)
		}
		left = pods.Ask(pod, signInOffHumanSecret)
		if left.State != "pending" || left.RecordID == nil || left.ApproveURL != base+"/approve/"+*left.RecordID {
			t.Fatalf("the control's request for %s = %+v, want pending on the owner's record with its page", signInOffHumanSecret, left)
		}
		b := ciphertest.NewBrowser(t, base, http.DefaultTransport, f.issuer)
		requireSignInRedirect(t, f.issuer, b.Get(t, left.ApproveURL), "the control's GET "+left.ApproveURL)
		if res := b.Get(t, "/signin/status"); res.Status != http.StatusOK {
			t.Fatalf("the control's GET /signin/status = %d %s, want 200", res.Status, res.Body)
		}
		if status, answer := dispatchPending(t); status != http.StatusOK || !strings.Contains(answer, *left.RecordID) {
			t.Fatalf("the control's GET /v1/pending = %d %s, want the owner's record", status, answer)
		}
	})
	if left.RecordID == nil {
		t.FailNow()
	}
	on.stop(t)

	settings, offEnv := append(f.baseEnv(databaseURL, base), f.giveUp), append(signInOffEnv(), emptyProfilesAt(t, 1))
	// The broker that activates the generation stops before its first sweep under it, so the sweep
	// that denies the request left pending is the next broker's.
	raiseGeneration(t, f.served, slices.Concat(settings, f.signInEnv()), slices.Concat(settings, offEnv), "BROKER_SWEEP_SECONDS=30")
	off := f.start(t, databaseURL, base, offEnv...)
	public.route(t, off)
	if len(recordsWith(off.Boot, "approval sign-in off", nil)) != 1 || strings.Contains(off.Boot, "approval sign-in on") {
		t.Fatalf("the boot log does not say the approval sign-in is off, and that alone:\n%s", off.Boot)
	}
	if detail, _ := off.AwaitRecord(t, "model judge", map[string]any{"state": "off"})["detail"].(string); !strings.Contains(detail, "BROKER_SIGNIN=off") || strings.Contains(detail, "waits for the person") {
		t.Fatalf("the sign-in-off broker's model judge line reads %q, want it to say no request waits for a person under BROKER_SIGNIN=off", detail)
	}

	t.Run("no route of the approval page or its sign-in is served", func(t *testing.T) {
		b := ciphertest.NewBrowser(t, base, http.DefaultTransport, f.issuer)
		for _, call := range []struct{ method, path string }{
			{http.MethodGet, "/approve/" + *left.RecordID},
			{http.MethodPost, "/approve"},
			{http.MethodGet, "/approve/assets/approve.css"},
			{http.MethodGet, "/signin/callback?code=example-code&state=example-state"},
			{http.MethodPost, "/signin/logout"},
			{http.MethodGet, "/signin/status"},
		} {
			var res ciphertest.Response
			if call.method == http.MethodPost {
				res = b.FromPage(t, call.path, nil)
			} else {
				res = b.Get(t, call.path)
			}
			if res.Status != http.StatusNotFound {
				t.Errorf("%s %s = %d %s, want 404: a broker with sign-in off serves no approval page", call.method, call.path, res.Status, res.Body)
			}
		}
	})

	t.Run("the request the sign-in-on run left pending is denied by the sweep", func(t *testing.T) {
		reply := testwait.UntilPolling(t, 100*time.Millisecond, "the sweep of the sign-in-off broker to end the request the first run left pending", func() (podclient.RequestReply, bool) {
			reply := pods.State(pod, left.RequestID)
			return reply, reply.State != "pending"
		})
		if reply.State != "denied" || reply.GrantID != nil || reply.ApproveURL != "" || reply.Detail != policy.ReasonSignInOff {
			t.Fatalf("the request the first run left = %+v, want denied with no grant and no page, reading %q", reply, policy.ReasonSignInOff)
		}
		if status, answer := dispatchPending(t); status != http.StatusOK || !strings.Contains(answer, `"pending":[]`) {
			t.Fatalf("Dispatch's GET /v1/pending for the owner = %d %s, want 200 with nothing pending", status, answer)
		}
	})

	t.Run("a request a person would approve is denied at once, naming the setting", func(t *testing.T) {
		for _, ask := range []struct{ secret, reason string }{
			{signInOffHumanSecret, "pod-a needs " + signInOffHumanSecret},
			{signInOffAgentSecret, "pod-a needs " + signInOffAgentSecret},
			{signInOffHumanSecret, ""},
		} {
			reply := pods.AskWithReason(pod, ask.secret, ask.reason)
			t.Logf("pod-a's request for %s (reason %q) = %+v", ask.secret, ask.reason, reply)
			if reply.State != "denied" || reply.RecordID != nil || reply.GrantID != nil || reply.ApproveURL != "" {
				t.Fatalf("pod-a's request for %s (reason %q) = %+v, want denied with no record, no grant and no page", ask.secret, ask.reason, reply)
			}
			if want := ask.secret + ": " + policy.ReasonSignInOff; reply.Detail != want {
				t.Fatalf("pod-a's request for %s (reason %q) was denied %q, want %q", ask.secret, ask.reason, reply.Detail, want)
			}
		}
		if status, answer := dispatchPending(t); status != http.StatusOK || !strings.Contains(answer, `"pending":[]`) {
			t.Fatalf("Dispatch's GET /v1/pending for the owner = %d %s, want 200 with nothing pending", status, answer)
		}
	})

	t.Run("what the policy grants at once is granted and released as on any broker", func(t *testing.T) {
		for secret, value := range map[string]string{signInOffServiceSecret: signInOffServiceValue, signInOffSharedSecret: signInOffSharedValue} {
			reply := pods.Ask(pod, secret)
			if reply.State != "granted" || reply.GrantID == nil || reply.Detail != "" {
				t.Fatalf("pod-a's request for %s = %+v, want granted at once", secret, reply)
			}
			if values := pods.Values(pod, *reply.GrantID); values[secret] != value {
				t.Fatalf("pod-a's grant of %s released %v, want %s=%s", secret, values, secret, value)
			}
		}
	})
}
