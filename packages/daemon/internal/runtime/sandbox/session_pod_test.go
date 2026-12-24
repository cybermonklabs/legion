package sandbox

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestPodKeyPlacesOnePod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	place := func(spec runtime.SpawnSpec, key string) *sandbox {
		t.Helper()
		l, err := g.r.prepareCheckout(spec, workspace.Checkout{}, key)
		if err != nil {
			t.Fatal(err)
		}
		s, err := g.r.ensureSandbox(g.ctx, l)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	plain := place(rootSpec(t), "")
	first := place(rootSpec(t), "review")
	second := place(workerSpec(t), "review")
	other := place(workerSpec(t), "test")
	if first.Name == plain.Name || first.Name == other.Name {
		t.Fatalf("pod placement collapsed separate keys: default %q, review %q, test %q", plain.Name, first.Name, other.Name)
	}
	if first.Name != second.Name || first.UID != second.UID {
		t.Fatalf("same pod key used different Sandboxes: %q (%s) and %q (%s)", first.Name, first.UID, second.Name, second.UID)
	}
	for _, pod := range []*sandbox{first, other} {
		if got := pod.Labels[labelIssue]; got != plain.Labels[labelIssue] {
			t.Fatalf("keyed Sandbox %s left the issue's ownership: %s", pod.Name, got)
		}
	}
}

func TestKeyedPodLaunchersKeepBothConnections(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	connect := func(uid string) *launcherSession {
		return g.r.launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: uid})
	}
	first, second := connect("isolated-a"), connect("isolated-b")
	defer first.close()
	defer second.close()
	if !g.r.launchers.current(first) || !g.r.launchers.current(second) {
		t.Fatal("connecting a role in another pod displaced the first pod's launcher")
	}
	replacement := connect("isolated-b")
	defer replacement.close()
	if !g.r.launchers.current(first) || g.r.launchers.current(second) || !g.r.launchers.current(replacement) {
		t.Fatal("reconnecting a launcher did not replace just that pod's connection")
	}
}

func TestKeyedPodCredentialRefreshUsesRecordedSlot(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	spec.Role = claim.RoleImplementer
	l, err := g.r.prepareCheckout(spec, workspace.Checkout{}, "write")
	if err != nil {
		t.Fatal(err)
	}
	loc := g.r.locatorForPod(l, "keyed-uid")
	g.store.mu.Lock()
	g.store.claims = []supervise.Claim{{
		Project: spec.Project, Issue: spec.Issue, Token: spec.Claim, Role: spec.Role, Generation: spec.Generation, Locator: &loc,
	}}
	g.store.mu.Unlock()
	holders, err := g.r.slotHolders(g.ctx, []string{spec.Issue})
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 {
		t.Fatalf("expected exactly one recorded holder in the issue, got %v", holders)
	}
	if got := g.r.slotAppRole(holders, SandboxName(spec.Claim), l.slot(), ""); got != claim.RoleTester {
		t.Fatalf("shared pod inherited key pod's credential role: %s", got)
	}
	if got := g.r.slotAppRole(holders, l.name, l.slot(), ""); got != claim.RoleImplementer {
		t.Fatalf("keyed pod lost its recorded credential role: %s", got)
	}
}

func TestPodKeyFallsBackForKeptIssueVolume(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
	spec := workerSpec(t)
	l, err := g.r.prepareCheckout(spec, workspace.Checkout{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if l.name != SandboxName(spec.Claim) || l.podKey != "test" {
		t.Fatalf("kept issue volume did not fall back to the issue pod and retain the requested key: %q, %q", l.name, l.podKey)
	}
}

func TestSandboxLaunchKeepsReservedSessionID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		configure func(*Options)
	}{
		{"without broker", func(*Options) {}},
		{"with broker", dispatchBroker(testTransitionToken)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			spec := rootSpec(t)
			const token = "runtime-test"
			runtimeToken := runtimeTestCredential(t, token)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+spec.Issue+"/work-record" ||
					r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
					t.Errorf("unexpected work record request: %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected work record request", http.StatusBadRequest)
					return
				}
				fmt.Fprintf(w, `{"issue_key":%q,"mode":"a2","architect_kind":"root","run_epoch":1,"mode_epoch":1}`, spec.Issue)
			}))
			t.Cleanup(server.Close)
			g := newRig(t, nil, withOptions(func(opts *Options) {
				row.configure(opts)
				opts.SessionWork = handle.NewSessionWork(server.URL, runtimeToken, composer)
			}))
			const reserved = "c8278004-bdd9-4fd8-880b-62611dcaf49a"
			spec.Session = runtime.SessionStart{Issue: spec.Issue, Role: string(spec.Role), Mode: "a2",
				Architect: true, RunEpoch: 1, ModeEpoch: 1, SessionID: reserved}
			g.spawn(spec)
			argv := lastStart(t, g, spec.Claim).Argv
			at := slices.Index(argv, "--session-id")
			if at < 0 || at+1 >= len(argv) || argv[at+1] != reserved {
				t.Fatalf("Sandbox launch did not pass its reserved session ID %s: %q", reserved, argv)
			}
		})
	}
}
