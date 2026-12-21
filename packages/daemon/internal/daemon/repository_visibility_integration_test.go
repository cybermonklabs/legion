package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type visibilityBootStore struct{}

func (visibilityBootStore) ClaimByBootTokenHash(_ context.Context, hash []byte) (supervise.Claim, bool, error) {
	for _, token := range []string{"pod-one", "pod-two"} {
		if bytes.Equal(hash, supervise.HashBootToken(token)) {
			return supervise.Claim{Token: claim.Token(token), Generation: 1}, true, nil
		}
	}
	return supervise.Claim{}, false, nil
}

func (visibilityBootStore) ClaimByPriorBootTokenHash(context.Context, []byte) (supervise.Claim, uint64, bool, error) {
	return supervise.Claim{}, 0, false, nil
}

// visibilitySupervisor holds a queued machine for each pod's claim, as a daemon that supervises
// the claim does: the visibility route reads the machine's view before it answers.
type visibilitySupervisor struct {
	api.Supervisor
	machines map[claim.Token]*supervise.Machine
}

func newVisibilitySupervisor(t *testing.T) visibilitySupervisor {
	t.Helper()
	deps := supervise.Deps{Clock: supervise.RealClock{}, Runtime: fake.NewRuntime(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion()}
	s := visibilitySupervisor{machines: map[claim.Token]*supervise.Machine{}}
	for _, token := range []claim.Token{"pod-one", "pod-two"} {
		m, err := supervise.NewMachine(context.Background(), deps, supervise.Claim{Token: token, Generation: 1, State: supervise.StateQueued})
		if err != nil {
			t.Fatalf("build the machine of %s: %v", token, err)
		}
		s.machines[token] = m
	}
	return s
}

func (s visibilitySupervisor) Machine(token claim.Token) (*supervise.Machine, bool) {
	m, ok := s.machines[token]
	return m, ok
}

func TestTwoPodsShareDaemonVisibilityAndFallBack(t *testing.T) {
	t.Parallel()
	var githubReads, podReads atomic.Int32
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets" {
			githubtest.Unexpected(t, w, r)
			return
		}
		githubReads.Add(1)
		_, _ = fmt.Fprint(w, `{"visibility":"private"}`)
	}})
	cache := newProjectVisibility(roleTokens{}, github, time.Now)
	daemon := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: newVisibilitySupervisor(t), BootTokens: api.NewBootTokens(visibilityBootStore{}), RepositoryVisibility: cache.read,
		Served: func(repo ghrepo.Repository) bool { return repo.String() == "acme/widgets" },
	}).Handler)
	defer daemon.Close()
	address := daemon.URL
	guard := func(token string) *leakguard.Guard {
		path := filepath.Join(t.TempDir(), "boot-token")
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		return leakguard.New(leakguard.Options{
			RoleState: t.TempDir(),
			Env:       append(fixtureenv.Isolated(t.TempDir()), "LEGION_DAEMON_URL="+address, "LEGION_BOOT_TOKEN_FILE="+path, "LEGION_GENERATION=1", "XDG_STATE_HOME="+t.TempDir()),
			Visibility: func(context.Context, string) (leakguard.Visibility, error) {
				podReads.Add(1)
				return leakguard.Private, nil
			},
		})
	}
	for _, token := range []string{"pod-one", "pod-two"} {
		got, err := guard(token).Visibility(context.Background(), "acme/widgets")
		if err != nil || got != leakguard.Private {
			t.Fatalf("pod visibility = %q, %v", got, err)
		}
	}
	if githubReads.Load() != 1 || podReads.Load() != 0 {
		t.Fatalf("GitHub reads = %d, pod reads = %d; want 1 and 0", githubReads.Load(), podReads.Load())
	}
	daemon.Close()
	got, err := guard("pod-two").Visibility(context.Background(), "acme/widgets")
	if err != nil || got != leakguard.Private || podReads.Load() != 1 {
		t.Fatalf("fallback = %q, %v, pod reads %d", got, err, podReads.Load())
	}
}
