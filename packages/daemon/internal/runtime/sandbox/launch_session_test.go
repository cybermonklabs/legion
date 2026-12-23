package sandbox

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// exchangeKeyed is a rig option for a deployment that names
// runtime.kubernetes.agent_secrets.exchange_audience: the only one whose daemon registers a
// role's session, and so the only one whose runtime names a Claude Code launch's session.
func exchangeKeyed() rigOption {
	return withOptions(func(o *Options) {
		o.AgentSecrets = &AgentSecrets{URL: keptBrokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour, ExchangeAudience: testExchangeAudience}
	})
}

// launchSessions is the runtime's record of named launch sessions, by claim, as it stands now.
func launchSessions(r *Runtime) map[claim.Token]launchedSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.sessions)
}

// TestAClaudeLaunchNamesItsSessionToTheDaemon: under a deployment with exchange_audience set, the
// runtime chose a Claude Code launch's session before the role started (claudeInputs), and it
// answers that session for the incarnation the launch started as — the very id the role's start
// command names — so the daemon can register it for the pod at the shim's hello
// (runtime.LaunchSessionNamer). It answers nothing for any incarnation but the launch's own. An
// Oh My Pi launch beside it, whose pod trades, is answered the id its own start command names
// (ompInputs, TestAnOhMyPiRoleStartsUnderTheIdItsDaemonChose), never the Claude launch's.
func TestAClaudeLaunchNamesItsSessionToTheDaemon(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, exchangeKeyed())
	loc := g.spawn(claudeWorkerSpec(t))
	started := startEnv(lastStart(t, g, workerToken))[claudelaunch.SessionVariable]
	if started == "" {
		t.Fatalf("the Claude launch's start command names no %s", claudelaunch.SessionVariable)
	}
	if session, named := g.r.LaunchSession(loc); !named || session != started {
		t.Errorf("LaunchSession(%s) = %q, %t; want the session the start names, %q", loc.Incarnation, session, named, started)
	}
	earlier := loc
	earlier.Incarnation = runtime.SandboxIncarnation(loc.Sandbox.PodUID, loc.Sandbox.Generation+1)
	if session, named := g.r.LaunchSession(earlier); named {
		t.Errorf("LaunchSession of an incarnation the launch did not start as = %q, want none", session)
	}

	omp := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	ompStart := lastStart(t, g, otherToken)
	if session, named := g.r.LaunchSession(omp); !named || session == started || !slices.Equal(sessionWords(ompStart.Argv), []string{"--session-id", session}) {
		t.Errorf("LaunchSession of an Oh My Pi launch whose pod trades = %q, %t; want the id its start's %q names", session, named, sessionWords(ompStart.Argv))
	}
}

// TestTheLaunchSessionRecordFollowsTheKeyAndTheProcess: the runtime keeps a Claude Code launch's
// session only for a deployment whose daemon registers it — one with exchange_audience set — and
// only while that launch's process is the claim's: a deployment without the key records nothing
// however many Claude launches it makes, and with the key the record goes when the process is let
// go, by a suspension or by the claim's release, as the watch's record of the process goes.
func TestTheLaunchSessionRecordFollowsTheKeyAndTheProcess(t *testing.T) {
	t.Parallel()
	t.Run("without the key", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(claudeWorkerSpec(t))
		if named := launchSessions(g.r); len(named) != 0 {
			t.Errorf("with exchange_audience unset the runtime recorded %+v after a Claude launch, want nothing", named)
		}
		if session, named := g.r.LaunchSession(loc); named {
			t.Errorf("with exchange_audience unset LaunchSession(%s) = %q, want none", loc.Incarnation, session)
		}
	})
	for name, letGo := range map[string]func(g *rig, loc runtime.Locator) error{
		"suspended": func(g *rig, loc runtime.Locator) error { return g.r.Suspend(g.ctx, loc) },
		"released": func(g *rig, loc runtime.Locator) error {
			return g.r.Release(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc})
		},
	} {
		t.Run("with the key, "+name, func(t *testing.T) {
			g := newRig(t, nil, exchangeKeyed())
			loc := g.spawn(claudeWorkerSpec(t))
			if named, ok := launchSessions(g.r)[workerToken]; !ok || named.incarnation != loc.Incarnation {
				t.Fatalf("with exchange_audience set the runtime recorded %+v for %s after its Claude launch, want its incarnation %s", named, workerToken, loc.Incarnation)
			}
			if err := letGo(g, loc); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if named, ok := launchSessions(g.r)[workerToken]; ok {
				t.Errorf("after the process was %s the runtime still records %+v for %s, want no entry", name, named, workerToken)
			}
		})
	}
}

func TestSandboxReviewerLaunchUsesAuthenticatedReviewRound(t *testing.T) {
	t.Parallel()
	const token = "runtime-fixture-credential"
	const requestID = "e115361e-9b32-48bd-a1d2-15ffe72d7132"
	const runtimeHandle = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	const reviewRound = "f2475550-bfd9-4c92-a8e6-de899967c20a"
	spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	spec.Session = runtime.SessionStart{Issue: spec.Issue, Role: "reviewer", Mode: "a2", RunEpoch: 1, ModeEpoch: 1, RequestID: requestID, RuntimeHandle: runtimeHandle}
	var superseded atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/runtime-handles/"+runtimeHandle ||
			r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
			http.Error(w, "unexpected runtime handle read", http.StatusForbidden)
			return
		}
		state := "open"
		if superseded.Load() {
			state = "stale"
		}
		fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":%q,"request_id":%q,"role":"reviewer","state":%q,"run_epoch":1,"mode_epoch":1,"review_round":{"round_id":%q,"pull_requests":[{"repo":"sjawhar/legion-smoke","number":41,"head":"1111111111111111111111111111111111111111"}]}}`,
			runtimeHandle, testTree, requestID, state, reviewRound)
	}))
	t.Cleanup(server.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := json.Marshal(map[string]string{"access_token": token, "dpop_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(path, credential, 0o600); err != nil {
		t.Fatal(err)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.SessionWork = handle.NewSessionWork(server.URL, path, composer)
	}))
	checkStart := func(start shimwire.LauncherStart) {
		t.Helper()
		var got []string
		for _, pair := range start.Env {
			if value, ok := strings.CutPrefix(pair, "LEGION_REVIEW_ROUND_ID="); ok {
				got = append(got, value)
			}
		}
		if !slices.Equal(got, []string{reviewRound}) {
			t.Errorf("generation %d start set LEGION_REVIEW_ROUND_ID to %q, want [%q]", start.Generation, got, reviewRound)
		}
	}
	first := g.spawn(spec)
	checkStart(lastStart(t, g, spec.Claim))
	next := g.resumeNext(first, &spec)
	start := lastStart(t, g, spec.Claim)
	if next.Sandbox.PodUID != first.Sandbox.PodUID || start.Generation != 2 || start.ResumeFile != resumeSession {
		t.Fatalf("want a generation 2 resume in the same pod: pod=%s initial=%s generation=%d file=%q",
			next.Sandbox.PodUID, first.Sandbox.PodUID, start.Generation, start.ResumeFile)
	}
	checkStart(start)
	superseded.Store(true)
	commands := len(g.sent(spec.Claim))
	spec = nextGeneration(spec, 3)
	spec.ResumeSessionFile = resumeSession
	if _, err := g.r.Resume(g.ctx, &next, spec); !errors.Is(err, runtime.ErrStaleHandle) {
		t.Errorf("resume of a superseded round = %v, want stale_handle", err)
	}
	if len(startsSent(g, spec.Claim, commands)) != 0 {
		t.Error("a superseded round sent a start command to the launcher")
	}
}
