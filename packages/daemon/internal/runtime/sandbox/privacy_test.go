package sandbox

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestEverySandboxCreateOfTheRuntimeTakesTheGate(t *testing.T) {
	t.Parallel()
	want := map[string]int{"createSandbox": 1, "ensureCacheSandbox": 1, "createProbe": 1}
	seen := map[string]int{}
	running := map[string]bool{"reconcileCachePod": false, "relaunch": false}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			gated, creates, runs := false, 0, false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if method, ok := call.Fun.(*ast.SelectorExpr); ok {
						if method.Sel.Name == "podMakingGate" {
							gated = true
						}
						if method.Sel.Name == "Create" {
							if receiver, ok := method.X.(*ast.CallExpr); ok {
								if client, ok := receiver.Fun.(*ast.SelectorExpr); ok && client.Sel.Name == "sandboxClient" {
									creates++
								}
							}
						}
					}
				}
				if id, ok := node.(*ast.Ident); ok && id.Name == "modeRunning" {
					runs = true
				}
				return true
			})
			if creates > 0 {
				if _, listed := want[fn.Name.Name]; !listed {
					t.Errorf("unlisted Sandbox create in %s:%s", file, fn.Name.Name)
				}
				seen[fn.Name.Name] += creates
				if !gated {
					t.Errorf("Sandbox create in %s takes no privacy gate", fn.Name.Name)
				}
			}
			if _, listed := running[fn.Name.Name]; listed {
				running[fn.Name.Name] = runs && gated
			}
		}
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("Sandbox create inventory = %v, want %v", seen, want)
	}
	for fn, gated := range running {
		if !gated {
			t.Errorf("%s's Running patch takes no privacy gate", fn)
		}
	}
}

func TestPrivateOptionsPreserveOnlyThePrivatePodAndPrivateSessionStore(t *testing.T) {
	t.Parallel()
	public := testOptions()
	public.Dispatch = DispatchCredential{Broker: true, Transition: "transition"}
	public.SessionStore = ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM, Database: ompsessions.Database{Instance: "example:region:instance", Name: "public", User: "public"}}
	public.Pod = Pod{ServiceAccount: "public", Env: map[string]string{"PUBLIC_ONLY": "one"}}
	public.RepositoryCache.Bucket, public.RepositoryCache.ServiceAccount = "public-bucket", "public-cache"
	public.LaunchSecrets = []string{"ENVOY_TOKEN", "NATS_NKEY_SEED", "PRIVATE_NAME_RULES"}
	public.ProvidersSecrets = slices.Clone(public.LaunchSecrets)
	public.ControllerSlackChannels = []string{"C123"}
	public.ExperimentVariants = []runtime.Variant{{Name: "shared"}}
	pod := Pod{ServiceAccount: "private", ControllerServiceAccount: "private-controller", Env: map[string]string{"PRIVATE_ONLY": "two", "OTEL_RESOURCE_ATTRIBUTES": "public-owner"}}
	got := PrivateOptions(public, "legion-acme", pod)
	if got.Namespace != "legion-acme" || got.Pod.ServiceAccount != "private" || got.Pod.ControllerServiceAccount != "private-controller" || got.Pod.Env["PRIVATE_ONLY"] != "two" || got.Pod.Env["PUBLIC_ONLY"] != "" {
		t.Fatalf("private pod = %+v", got.Pod)
	}
	if got.SessionStore != (ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "SESSION_DSN"}) {
		t.Fatalf("private session store = %+v", got.SessionStore)
	}
	if got.RepositoryCache.Bucket != "" || got.RepositoryCache.ServiceAccount != "" || got.RepositoryCache.Volume.Cmp(public.RepositoryCache.Volume) != 0 {
		t.Fatalf("private cache = %+v", got.RepositoryCache)
	}
	if got.Dispatch.Transition != "" || !got.Dispatch.Broker || len(got.ControllerSlackChannels) != 0 || len(got.ExperimentVariants) != 0 || got.Pod.Env["OTEL_RESOURCE_ATTRIBUTES"] != "" {
		t.Fatalf("private options retain shared sink settings: %+v", got)
	}
	if !slices.Equal(got.LaunchSecrets, []string{"PRIVATE_NAME_RULES"}) || !slices.Equal(got.ProvidersSecrets, got.LaunchSecrets) {
		t.Fatalf("private secret projections = %v/%v", got.LaunchSecrets, got.ProvidersSecrets)
	}
	if pod.Env["OTEL_RESOURCE_ATTRIBUTES"] != "public-owner" || !slices.Contains(public.LaunchSecrets, "ENVOY_TOKEN") {
		t.Fatal("filtering mutated the caller's configuration")
	}
	spec := runtime.SpawnSpec{Secrets: map[string]string{"ENVOY_TOKEN": "shared", "NATS_NKEY_SEED": "seed", "PRIVATE_NAME_RULES": "keep"}, Env: map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "public", "PRIVATE_ONLY": "keep"}, Variants: public.ExperimentVariants}
	filtered := privateSpec(spec)
	if len(filtered.Secrets) != 1 || filtered.Secrets["PRIVATE_NAME_RULES"] != "keep" || len(filtered.Env) != 1 || filtered.Env["PRIVATE_ONLY"] != "keep" || !reflect.DeepEqual(filtered.Variants, spec.Variants) {
		t.Fatalf("private spawn spec = %+v", filtered)
	}
	if len(spec.Secrets) != 3 || len(spec.Env) != 2 {
		t.Fatal("private filtering mutated a public spawn spec")
	}
}

type placementStateReader struct {
	mu    sync.Mutex
	state dispatch.Privacy
}

func (r *placementStateReader) ProjectPrivacy(context.Context, string) (dispatch.Privacy, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state, nil
}

func TestEveryPodMakingGateChecksTheCurrentFenceEpoch(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	reader := &placementStateReader{state: dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since}}
	gate := privacy.New("ACME", reader, privacy.Options{})
	gate.SetPrivatePlacement(true)
	gate.Refresh(context.Background())
	g := newRig(t, nil, withOptions(func(o *Options) { o.Privacy = gate; o.PrivatePlacement = true; o.PlacementLock = &sync.RWMutex{} }))
	if release, err := g.r.podMakingGate(g.ctx); err == nil {
		release()
		t.Fatal("a private create was permitted before the store fence")
	}
	reader.mu.Lock()
	reader.state.Confirmations = []dispatch.PrivacyConfirmation{{Stopper: "store-fence", ClosingSince: since.Add(-time.Second), ConfirmedAt: since}}
	reader.mu.Unlock()
	gate.Refresh(g.ctx)
	if release, err := g.r.podMakingGate(g.ctx); err == nil {
		release()
		t.Fatal("an earlier fence opened the current closing")
	}
	reader.mu.Lock()
	reader.state.Confirmations[0].ClosingSince = since
	reader.mu.Unlock()
	gate.Refresh(g.ctx)
	release, err := g.r.podMakingGate(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	reader.mu.Lock()
	reader.state = dispatch.Privacy{State: dispatch.PrivacyPublic}
	reader.mu.Unlock()
	gate.Refresh(g.ctx)
	if release, err := g.r.podMakingGate(g.ctx); err == nil {
		release()
		t.Fatal("the private runtime made a pod after return to public")
	}
}
