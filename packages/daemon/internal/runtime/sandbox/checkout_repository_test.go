package sandbox

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var checkoutElsewhere = ghrepo.MustParse("sjawhar/legion-elsewhere")

func checkoutSessionWork(t *testing.T, issue string, repo ghrepo.Repository, podKey string) (handle.SessionWork, runtime.SessionStart) {
	t.Helper()
	const token = "runtime-fixture-credential"
	const requestID = "4f0d7c62-8f4e-4f43-9f7e-3d7b5a3c1e20"
	const runtimeHandle = "rh_7c3e1b52-6a0d-4d8e-9b8f-0f2a6c4d9e11"
	key := "null"
	if podKey != "" {
		key = strconv.Quote(podKey)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/runtime-handles/"+runtimeHandle ||
			r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
			http.Error(w, "unexpected runtime handle read", http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":%q,"request_id":%q,"role":"reviewer","state":"open","run_epoch":1,"mode_epoch":1,`+
			`"checkout":{"repo":%q,"ref":"refs/heads/feature","commit":null,"base":null,"copy_key":null,"pod_key":%s}}`,
			runtimeHandle, issue, requestID, repo.String(), key)
	}))
	t.Cleanup(server.Close)
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(signer)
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
	start := runtime.SessionStart{Issue: issue, Role: "reviewer", Mode: "a2", RunEpoch: 1, ModeEpoch: 1, RequestID: requestID, RuntimeHandle: runtimeHandle}
	work := handle.NewSessionWork(server.URL, path, composer)
	work.ReadDefaultBranch = func(context.Context, ghrepo.Repository) (string, error) { return "main", nil }
	return work, start
}

func checkoutReasons(drift runtime.DriftReasons) runtime.DriftReasons {
	return slices.DeleteFunc(slices.Clone(drift), func(r runtime.DriftReason) bool { return r.Kind != runtime.DriftCheckoutRepository })
}

func TestACheckoutOfAnotherRepositoryWaitsForTheRoundOfAPodWhoseLaunchersStarted(t *testing.T) {
	t.Parallel()
	tester := workerSpec(t)
	work, start := checkoutSessionWork(t, tester.Issue, checkoutElsewhere, "")
	g := newRig(t, nil, withOptions(func(o *Options) { o.SessionWork = work }))
	name := SandboxName(tester.Claim)
	running := g.spawn(tester)

	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewer.Session = start
	g.launcher(reviewer.Claim)
	_, err := g.r.Spawn(g.ctx, reviewer)
	var wait *runtime.AwaitingPodRound
	if !errors.As(err, &wait) {
		t.Fatalf("the checkout's launch = %v, want the wait for its pod's update round", err)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != running.Sandbox.PodUID {
		t.Fatalf("the pod after the checkout's launch is %v, want the tester's pod %s still running", pod, running.Sandbox.PodUID)
	}
	if s := g.sandbox(name); s.mode() == modeSuspended {
		t.Fatalf("the checkout's launch suspended the Sandbox %s, want it kept running for the round", name)
	}
	if wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != running.Sandbox.PodUID || wait.Pod.Sandbox.Name != name {
		t.Fatalf("the wait names the pod %+v, want the running pod %s of %s", wait.Pod.Sandbox, running.Sandbox.PodUID, name)
	}
	for _, want := range []string{running.Sandbox.PodUID, tester.Repository.String(), checkoutElsewhere.String()} {
		if !strings.Contains(wait.Reason, want) {
			t.Errorf("the wait's reason %q does not name %q", wait.Reason, want)
		}
	}

	drift, err := g.r.PodDrift(g.ctx, runtime.Known{Claim: reviewer.Claim, Locator: &wait.Pod})
	if err != nil {
		t.Fatalf("the drift read through the waiting reviewer: %v", err)
	}
	named := checkoutReasons(drift)
	if len(named) != 1 || !strings.Contains(named[0].Text, checkoutElsewhere.String()) || !strings.Contains(named[0].Text, tester.Repository.String()) {
		t.Fatalf("the drift read through the waiting reviewer = %+v, want one reason of the kind %s naming %s and %s",
			drift, runtime.DriftCheckoutRepository, tester.Repository, checkoutElsewhere)
	}
	if !runtime.DriftCheckoutRepository.StartWaits() || !runtime.DriftCheckoutRepository.Drains() {
		t.Errorf("the kind %s drains %t and makes a start wait %t, want both: the roles in the pod keep working",
			runtime.DriftCheckoutRepository, runtime.DriftCheckoutRepository.Drains(), runtime.DriftCheckoutRepository.StartWaits())
	}
	if drift, err := g.r.PodDrift(g.ctx, runtime.Known{Claim: tester.Claim, Locator: &running}); err != nil || len(checkoutReasons(drift)) != 0 {
		t.Errorf("the drift read through the running tester = %+v, %v, want no checkout reason: it waits for nothing", drift, err)
	}
	if drift, err := g.r.IssuePodDrift(g.ctx, tester.Issue, running.Sandbox.PodUID, []claim.Role{claim.RoleTester}); err != nil || len(checkoutReasons(drift)) != 0 {
		t.Errorf("the drift read by the issue = %+v, %v, want no checkout reason: no claim names the wait there", drift, err)
	}
}

func TestACheckoutOfAnotherRepositoryReplacesAPodStillInWorkspaceInitAtOnce(t *testing.T) {
	t.Parallel()
	tester := workerSpec(t)
	work, start := checkoutSessionWork(t, tester.Issue, checkoutElsewhere, "")
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.SessionWork = work
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	}), withTestBootTimeout())
	name := SandboxName(tester.Claim)
	g.autoStart.Store(false)
	g.r.provisionBound = time.Second
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, tester, g.r.bootTimeout)
	g.provisions(l.name, initializing)
	g.stepTo(fc, l.began.Add(g.r.bootTimeout+g.r.provisionBound+recheckInterval), l.ended)
	if err := testwait.Receive(t, "the tester's try", l.result); err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after") {
		t.Fatalf("Spawn = %v, want the launcher wait's timeout on a pod still in workspace-init", err)
	}
	g.r.clock = clock.Real()
	g.autoStart.Store(true)
	before := g.pod(name).UID

	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewer.Session = start
	loc := g.spawn(reviewer)
	if loc.Sandbox.PodUID == string(before) {
		t.Fatalf("the checkout's launch started in the pod %s still in workspace-init, want a new pod", before)
	}
	if repo, ok := fetchRepository(g.pod(name)); !ok || repo != checkoutElsewhere {
		t.Errorf("the new pod's workspace-init fills %s (%t), want %s", repo, ok, checkoutElsewhere)
	}
	if !strings.Contains(logs.String(), stillInitAnotherRepositoryWarning) {
		t.Errorf("the checkout's launch logged %q, want the warning %q", logs.String(), stillInitAnotherRepositoryWarning)
	}
}
