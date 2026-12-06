package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An implementer's completion whose implement App token GitHub refuses to mint for good is applied
// with GitHub unread (implementationPullRequest), and the per-issue read the completion queues
// mints and reads again, so the refusal stops nothing and is told to nobody, however often a
// completion meets it: neither the App manager's teller (appauth.TellStopped) nor the server's
// hears of it. A launch that stops on the same refusal writes the notice of that key (the daemon's
// TestARetriedGitHubReadWritesNoNoticeAndTheLaunchStopWritesOne holds that stop to its one
// notice), so a notice a completion wrote would leave that stop nothing to write.
func TestACompletionAppliedUnreadOnARefusedMintTellsNobody(t *testing.T) {
	var exchanges, told atomic.Int32
	apps := refusingImplementApp(t, &exchanges, func(context.Context, *fault.Error) { told.Add(1) })
	github := newHandoffGitHub(t)
	h := newHarness(t)
	facts := &factRecorder{}
	h.handoffs = &statusRecorder{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{facts}, Dispatch: h.handoffs, PluginRelaunchable: true,
		Tokens: apps, GitHubAPI: github.url, HandoffCompleted: facts.completed,
		TellRefusal: func(context.Context, string, *fault.Error) { told.Add(1) },
	}).Handler
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	// Two handoff records, so each completion is a fact of its own that reads GitHub again.
	for version := 1; version <= 2; version++ {
		completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
			HandoffID: implementer.writeHandoff("implement", version), HandoffVersion: version}))
		if fact := lastCompletion(t, facts); fact.HandoffVersion != version || !fact.GitHubUnread {
			t.Fatalf("completion %d = %+v, want version %d applied with GitHub unread", version, fact, version)
		}
	}
	if got := exchanges.Load(); got != 2 {
		t.Fatalf("GitHub was asked to mint %d implement App tokens, want one for each completion", got)
	}
	if served := github.serves(); len(served) != 0 {
		t.Fatalf("GitHub's repository was asked for %v, want nothing: neither completion had a token to read it with", served)
	}
	if got := told.Load(); got != 0 {
		t.Fatalf("the refused mints were told %d times, want none: each completion went on unread", got)
	}
}

// refusingImplementApp is a real App token manager (appauth.New) whose GitHub stand-in lists both
// Apps installed on acme as installation 77, grants that installation every permission a role asks
// for, and refuses every token exchange on it for good (403), counting each in exchanges. tell is
// the manager's teller (appauth.Options.TellRefusal), which hears each refusal a caller stops on.
func refusingImplementApp(t *testing.T, exchanges *atomic.Int32, tell func(context.Context, *fault.Error)) *appauth.Manager {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			fmt.Fprint(w, `[{"id":77,"account":{"login":"acme"}}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations/77":
			fmt.Fprint(w, `{"id":77,"permissions":{"actions":"write","attestations":"read","checks":"write","contents":"write","issues":"write","metadata":"read","pull_requests":"write","security_events":"write","statuses":"write","workflows":"write"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/77/access_tokens":
			exchanges.Add(1)
			http.Error(w, `{"message":"installation cannot mint a token"}`, http.StatusForbidden)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	privateKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return appauth.New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: privateKey},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: privateKey},
	}, appauth.Options{BaseURL: github.URL, HTTPClient: github.Client(), Log: slog.New(slog.DiscardHandler), TellRefusal: tell})
}
