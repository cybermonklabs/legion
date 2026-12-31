package daemon

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type liveTrees struct{ live claim.Token }

func (liveTrees) TreeLive(context.Context, string, string) (bool, error) { return true, nil }
func (liveTrees) IssueRunsElsewhere(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (liveTrees) IssueSandboxHome(context.Context, string, string) (string, error) {
	return "", nil
}
func (liveTrees) ReadIssueHome(context.Context, string, string, string, string) (runtime.IssueHome, error) {
	return runtime.IssueHome{}, nil
}

func (s liveTrees) ActOnIssueHome(ctx context.Context, project, issue, tree string, act func(context.Context, runtime.IssueHome) error) error {
	home, err := s.ReadIssueHome(ctx, project, issue, tree, "")
	if err != nil {
		return err
	}
	return act(ctx, home)
}
func (s liveTrees) ClaimLive(_ context.Context, token claim.Token) (bool, error) {
	return token != "" && token == s.live, nil
}
func (liveTrees) IssueClaims(context.Context, string, string) ([]supervise.Claim, error) {
	return nil, nil
}
func (liveTrees) IssuesClaims(context.Context, string, []string) ([]supervise.Claim, error) {
	return nil, nil
}
func (liveTrees) ReadClaim(context.Context, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}
func (liveTrees) LongClaimIssues(context.Context, string, string, time.Time, int) ([]string, error) {
	return nil, nil
}
func (liveTrees) PlanAgents(context.Context, string, string) (map[claim.Agent]claim.Role, error) {
	return nil, nil
}
func (liveTrees) RunningTaskBranches(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (liveTrees) OpenRetroClaims(context.Context, string) ([]claim.Token, error) { return nil, nil }
func (liveTrees) GatewayClass(context.Context, string, string) (runtime.GatewayClass, error) {
	return runtime.GatewayClass{}, nil
}
func (liveTrees) GatewayClasses(context.Context, string) (map[string]runtime.GatewayClass, error) {
	return nil, nil
}
func (liveTrees) RaiseGatewayClass(context.Context, string, string, int64, bool) (runtime.GatewayClass, error) {
	return runtime.GatewayClass{}, nil
}

func TestTheOrphanSweepKeepsAQueuedControllersSandboxAndDeletesAReleasedOnes(t *testing.T) {
	t.Parallel()
	controller := claim.ControllerToken("legion")
	queued := supervise.Claim{
		Token: controller, Project: "legion", Role: claim.RoleController, State: supervise.StateQueued, Generation: 4,
		Session: "ses_controller", SessionFile: "/home/legion/.omp/agent/sessions/--legion--/controller.jsonl",
	}
	for _, tc := range []struct {
		name   string
		claims []supervise.Claim
		stored bool
		known  []runtime.Known
		want   string
	}{
		{"queued", []supervise.Claim{queued}, true, []runtime.Known{{Claim: controller}}, "Running"},
		{"released", nil, false, []runtime.Known{}, "deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			api := newIssueSandboxAPI(map[string]any{
				"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
				"metadata": map[string]any{
					"name": "legion-legion-controller", "namespace": "legion", "uid": "sandbox-uid", "resourceVersion": "1",
					"creationTimestamp": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
					"labels":            map[string]any{"legion.dev/project": "legion", "legion.dev/role": "controller"},
				},
				"spec": map[string]any{"operatingMode": "Running"},
			})
			server := httptest.NewServer(api)
			t.Cleanup(func() { cancel(); server.Close() })
			trees := liveTrees{}
			if tc.stored {
				trees.live = controller
			}
			rt, err := sandbox.New(ctx, sandboxRESTConfig(server.URL), sandbox.Options{
				Namespace: "legion", Project: "legion", DispatchProject: "LEGION", Store: trees, Image: "ghcr.io/example/worker@sha256:" + strings.Repeat("a", 64),
				StorageClass: "standard", IssueVolume: resource.MustParse("1Gi"), StreamURL: "tcp://127.0.0.1:13371", Resources: defaultReservations(t),
				SessionStore: ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "SESSION_DSN"}, Contracts: sandboxContracts(),
				Tools:       sandbox.Tools{GH: "/usr/bin/gh", Git: "/usr/bin/git", JJ: "/usr/bin/jj", Legion: "/opt/legion/bin/legion", AgentSecrets: "/opt/legion/bin/agent-secrets"},
				BootTimeout: time.Second, RegistrationIntervals: 3, BusyBackoff: time.Millisecond, TerminationGrace: time.Second, ProbeInterval: time.Hour, SlowCommandTimeout: time.Second,
				Tokens: issueProvisionTokens{}, GitHubBundles: appauth.GitHubBundles(outboxTokens{}, servesLegion, ghrepo.Renames{}, legionInstalled, nil, appauth.RoleApps{}, quietLogger()),
				ControllerCredential: appauth.ControllerCredential(outboxTokens{}, servesLegion, ghrepo.Renames{}, legionInstalled, nil, quietLogger()),
				GitHubDirs:           legionDirs, Conns: fake.NewConns(), Log: quietLogger(),
				RepositoryCache: defaultRepositoryCache(t), CacheRepositories: noRepositories,
			})
			if err != nil {
				t.Fatal(err)
			}
			known := knownClaims(tc.claims, nil)
			if !reflect.DeepEqual(known, tc.known) {
				t.Fatalf("knownClaims tells the sweep %+v of the %s controller, want %+v", known, tc.name, tc.known)
			}
			if err := rt.ReconcileOrphans(ctx, known, orphanGrace); err != nil {
				t.Fatal(err)
			}
			if got := api.mode("legion-legion-controller"); got != tc.want {
				t.Fatalf("the %s controller's Sandbox after the sweep is %s, want %s", tc.name, got, tc.want)
			}
		})
	}
}
