package placement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const routerTestImage = "ghcr.io/example/worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type routerKubeEvent struct {
	Type   string         `json:"type"`
	Object map[string]any `json:"object"`
}
type routerKubeAPI struct {
	mu       sync.Mutex
	rv       int64
	objects  map[string]map[string]map[string]map[string]any
	watches  map[string][]chan routerKubeEvent
	requests []string
}

func newRouterKubeAPI() *routerKubeAPI {
	return &routerKubeAPI{objects: map[string]map[string]map[string]map[string]any{}, watches: map[string][]chan routerKubeEvent{}}
}
func (a *routerKubeAPI) put(ns, resource, name string, object map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.objects[ns] == nil {
		a.objects[ns] = map[string]map[string]map[string]any{}
	}
	if a.objects[ns][resource] == nil {
		a.objects[ns][resource] = map[string]map[string]any{}
	}
	a.rv++
	meta := object["metadata"].(map[string]any)
	meta["namespace"], meta["name"], meta["resourceVersion"] = ns, name, fmt.Sprint(a.rv)
	a.objects[ns][resource][name] = object
	for _, ch := range a.watches[ns+"/"+resource] {
		select {
		case ch <- routerKubeEvent{Type: "MODIFIED", Object: object}:
		default:
		}
	}
}
func (a *routerKubeAPI) has(ns, resource, name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.objects[ns][resource][name] != nil
}
func (a *routerKubeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	var ns, resource, name string
	for i, p := range parts {
		if p == "namespaces" && i+2 < len(parts) {
			ns = parts[i+1]
			resource = parts[i+2]
			if i+3 < len(parts) {
				name = parts[i+3]
			}
			break
		}
	}
	if ns == "" {
		w.WriteHeader(404)
		return
	}
	a.mu.Lock()
	a.requests = append(a.requests, r.Method+" "+r.URL.Path)
	a.mu.Unlock()
	apiVersion, kind := "v1", "Pod"
	switch resource {
	case "sandboxes":
		apiVersion, kind = "agents.x-k8s.io/v1beta1", "Sandbox"
	case "services":
		kind = "Service"
	case "secrets":
		kind = "Secret"
	}
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Query().Get("watch") == "true" {
		events := make(chan routerKubeEvent, 32)
		a.mu.Lock()
		var initial []map[string]any
		for _, o := range a.objects[ns][resource] {
			if routerSelected(o, r.URL.Query().Get("labelSelector")) {
				initial = append(initial, o)
			}
		}
		rv := fmt.Sprint(a.rv)
		a.watches[ns+"/"+resource] = append(a.watches[ns+"/"+resource], events)
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			kept := a.watches[ns+"/"+resource][:0]
			for _, c := range a.watches[ns+"/"+resource] {
				if c != events {
					kept = append(kept, c)
				}
			}
			a.watches[ns+"/"+resource] = kept
			a.mu.Unlock()
		}()
		w.WriteHeader(200)
		enc := json.NewEncoder(w)
		flusher, _ := w.(http.Flusher)
		for _, o := range initial {
			_ = enc.Encode(routerKubeEvent{Type: "ADDED", Object: o})
		}
		_ = enc.Encode(routerKubeEvent{Type: "BOOKMARK", Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"resourceVersion": rv, "annotations": map[string]any{"k8s.io/initial-events-end": "true"}}}})
		if flusher != nil {
			flusher.Flush()
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case e := <-events:
				if !routerSelected(e.Object, r.URL.Query().Get("labelSelector")) {
					continue
				}
				_ = enc.Encode(e)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && name == "":
		items := []any{}
		for _, o := range a.objects[ns][resource] {
			if routerSelected(o, r.URL.Query().Get("labelSelector")) {
				items = append(items, o)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": apiVersion, "kind": kind + "List", "metadata": map[string]any{"resourceVersion": fmt.Sprint(a.rv)}, "items": items})
	case r.Method == http.MethodGet:
		if o := a.objects[ns][resource][name]; o != nil {
			_ = json.NewEncoder(w).Encode(o)
		} else {
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
		}
	case r.Method == http.MethodPatch:
		o := a.objects[ns][resource][name]
		if o == nil {
			w.WriteHeader(404)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "Suspended") {
			o["spec"].(map[string]any)["operatingMode"] = "Suspended"
			delete(a.objects[ns]["pods"], name)
		}
		a.rv++
		o["metadata"].(map[string]any)["resourceVersion"] = fmt.Sprint(a.rv)
		_ = json.NewEncoder(w).Encode(o)
	case r.Method == http.MethodDelete:
		if o := a.objects[ns][resource][name]; o != nil {
			delete(a.objects[ns][resource], name)
			if resource == "sandboxes" {
				delete(a.objects[ns]["pods"], name)
			}
			for _, ch := range a.watches[ns+"/"+resource] {
				select {
				case ch <- routerKubeEvent{Type: "DELETED", Object: o}:
				default:
				}
			}
		}
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: "Success"})
	default:
		w.WriteHeader(404)
	}
}

func routerSelected(object map[string]any, selector string) bool {
	meta, _ := object["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	for _, term := range strings.Split(selector, ",") {
		if term == "" {
			continue
		}
		key, value, _ := strings.Cut(term, "=")
		if labels[key] != value {
			return false
		}
	}
	return true
}

type routerPrivacyReader struct{}

func (routerPrivacyReader) ProjectPrivacy(_ context.Context, project string) (dispatch.Privacy, error) {
	return dispatch.Privacy{Project: project, State: dispatch.PrivacyPrivate}, nil
}

type routerTokens struct{}

func (routerTokens) Token(context.Context, ghrepo.Repository) (string, error) { return "token", nil }

type routerStore struct{ live bool }

func (s routerStore) TreeLive(context.Context, string, string) (bool, error) { return s.live, nil }
func (routerStore) IssueRunsElsewhere(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (s routerStore) IssueSandboxHome(_ context.Context, _ string, issue string) (string, error) {
	if s.live {
		return issue, nil
	}
	return "", nil
}
func (s routerStore) ClaimUnretired(context.Context, claim.Token) (bool, error) { return s.live, nil }
func (routerStore) Claims(context.Context) ([]supervise.Claim, error)           { return nil, nil }
func (routerStore) PlanAgents(context.Context, string, string) (map[claim.Agent]claim.Role, error) {
	return map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}, nil
}

func seedRouterIssue(api *routerKubeAPI, ns, issue, uid, podUID, ip string, kept bool) {
	name := "legion-legion-" + strings.ToLower(issue)
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	spec := map[string]any{"operatingMode": "Running", "podTemplate": map[string]any{"metadata": map[string]any{"annotations": map[string]any{"legion.dev/daemon-api-version": "10"}},
		"spec": map[string]any{"volumes": []any{map[string]any{"name": "providers", "secret": map[string]any{"secretName": "legion-legion-providers", "items": []any{map[string]any{"key": "SESSION_DSN", "path": "OMP_SESSION_SQL_DSN"}}}}}}}}
	if kept {
		spec["volumeClaimTemplates"] = []any{map[string]any{"metadata": map[string]any{"name": "issue", "labels": map[string]any{"legion.dev/project": "legion", "legion.dev/issue": issue, "legion.dev/volume": "kept"}},
			"spec": map[string]any{"accessModes": []any{"ReadWriteOnce"}, "storageClassName": "microvm-disk", "resources": map[string]any{"requests": map[string]any{"storage": "1Gi"}}}}}
	}
	api.put(ns, "sandboxes", name, map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"uid": uid, "creationTimestamp": created, "labels": map[string]any{"legion.dev/project": "legion", "legion.dev/tree": issue, "legion.dev/issue": issue}}, "spec": spec})
	api.put(ns, "pods", name, map[string]any{"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"uid": podUID, "creationTimestamp": created, "labels": map[string]any{"legion.dev/project": "legion", "legion.dev/tree": issue, "legion.dev/issue": issue},
			"ownerReferences": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": uid, "controller": true}}},
		"spec": map[string]any{"nodeName": "node-1", "initContainers": []any{map[string]any{"name": "workspace-init", "image": routerTestImage, "command": []any{"legion", "workspace-init", "provision", "--repo", "acme/widgets"}}},
			"containers": []any{map[string]any{"name": "roles", "image": routerTestImage, "command": []any{"legion", "launcher", "--role", "reviewer"}}}},
		"status": map[string]any{"phase": "Running", "podIP": ip, "podIPs": []any{map[string]any{"ip": ip}},
			"initContainerStatuses": []any{map[string]any{"name": "workspace-init", "state": map[string]any{"terminated": map[string]any{"exitCode": float64(0)}}}},
			"containerStatuses":     []any{map[string]any{"name": "roles", "ready": true, "state": map[string]any{"running": map[string]any{"startedAt": created}}}}}})
}

func newRouterPair(t *testing.T, api *routerKubeAPI, live bool) (*Runtime, *fake.Conns) {
	t.Helper()
	gate := privacy.New("LEGION", routerPrivacyReader{}, privacy.Options{})
	gate.SetPrivatePlacement(true)
	gate.Refresh(testwait.Context(t))
	return newRouterPairWith(t, api, live, gate)
}

// newRouterPairWith is newRouterPair over gate, which both runtimes and the router read.
func newRouterPairWith(t *testing.T, api *routerKubeAPI, live bool, gate *privacy.Gate) (*Runtime, *fake.Conns) {
	t.Helper()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	res := corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("1Gi")}, Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("1Gi")}}
	conns := fake.NewConns()
	opts := sandbox.Options{Namespace: "legion", Project: "legion", Store: routerStore{live: live}, Image: routerTestImage, StorageClass: "standard", IssueVolume: resource.MustParse("1Gi"),
		Sandbox:   sandbox.SandboxConfig{Type: sandbox.SandboxMicroVM, MicroVM: &sandbox.MicroVM{ComputeClass: "c", StorageClass: "microvm-disk", RuntimeClass: "r", DefaultMemory: 1024, KeepVolume: true}},
		Resources: sandbox.PodResources{Issue: res, Controller: res}, StreamURL: "tcp://127.0.0.1:13371", SessionStore: ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "SESSION_DSN"},
		Tools:       sandbox.Tools{GH: "/usr/bin/gh", Git: "/usr/bin/git", JJ: "/usr/bin/jj", Legion: "/opt/legion/bin/legion", AgentSecrets: "/opt/legion/bin/agent-secrets"},
		BootTimeout: testwait.Remaining(t), RegistrationIntervals: 2, BusyBackoff: time.Millisecond, TerminationGrace: time.Second, ProbeInterval: time.Hour, SlowCommandTimeout: testwait.Remaining(t), GitHubRefreshInterval: time.Hour,
		Tokens: routerTokens{}, GitHubBundles: appauth.BundlesOf(func(context.Context, claim.Role, ghrepo.Repository) (ghconfig.Bundle, error) {
			return ghconfig.Bundle{}, nil
		}),
		ControllerCredential: func(context.Context, string) (ghconfig.Bundle, error) { return ghconfig.Bundle{}, nil }, GitHubDirs: func(ghrepo.Repository, []appauth.AppRole) []string { return nil },
		Conns: conns, Contracts: sandbox.Contracts{Daemon: 100, Floor: 50, FirstFloor: 10, TaskBranch: 50},
		RepositoryCache: sandbox.RepositoryCache{Volume: resource.MustParse("1Gi"), Refresh: time.Minute, Retain: time.Hour, Resources: res}, CacheRepositories: func() []ghrepo.Repository { return nil }}
	rc := &rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json", AcceptContentTypes: "application/json"}}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	opts.Privacy, opts.PlacementLock = gate, &sync.RWMutex{}
	pub, err := sandbox.New(ctx, rc, opts)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := sandbox.New(ctx, rc, sandbox.PrivateOptions(opts, "legion-legion", sandbox.Pod{ServiceAccount: "priv", ControllerServiceAccount: "priv-c"}))
	if err != nil {
		t.Fatal(err)
	}
	router, err := New(pub, priv, gate)
	if err != nil {
		t.Fatal(err)
	}
	return router, conns
}

type routerAdmittedReader struct{}

func (routerAdmittedReader) ProjectPrivacy(_ context.Context, project string) (dispatch.Privacy, error) {
	return dispatch.Privacy{Project: project, State: dispatch.PrivacyPrivate, AdmittedRepositories: []dispatch.AdmittedRepository{{Repository: "acme/widgets", RepositoryID: 7}}}, nil
}

type routerIssues func(context.Context, string) (dispatch.Issue, error)

func (f routerIssues) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	return f(ctx, key)
}

// The router asks the gate's start rule of an issue's claim immediately before it creates or
// resumes a pod (Spawn and Resume), and a hold writes nothing: while the project is private, a
// start of an issue that resolves to a repository the project has not admitted answers the hold,
// reads the issue afresh for each start and never reaches GitHub or the API server's writes.
func TestTheRouterStartsNoPodOnARepositoryItsProjectHasNotAdmitted(t *testing.T) {
	t.Parallel()
	api := newRouterKubeAPI()
	gate := privacy.New("LEGION", routerAdmittedReader{}, privacy.Options{})
	gate.SetPrivatePlacement(true)
	gate.Refresh(testwait.Context(t))
	var issueReads atomic.Int64
	gate.SetRepositoryReads(privacy.RepositoryReads{
		Issues: routerIssues(func(_ context.Context, key string) (dispatch.Issue, error) {
			issueReads.Add(1)
			return dispatch.Issue{Key: key, ResolvedRepo: "acme/other"}, nil
		}),
		Recorded: func(context.Context, string) (ghrepo.Repository, error) { return ghrepo.MustParse("acme/other"), nil },
		GitHub: func(context.Context, ghrepo.Repository) (githubrest.Client, error) {
			t.Error("a repository no admitted entry names was read on GitHub")
			return githubrest.Client{}, errors.New("no GitHub read is due")
		},
	})
	router, _ := newRouterPairWith(t, api, true, gate)
	ctx := testwait.Context(t)
	spec := runtime.SpawnSpec{Claim: claim.Token("legion-legion-legion-30-reviewer"), Project: "legion", Issue: "LEGION-30", Tree: "LEGION-30", Role: claim.RoleReviewer,
		Generation: 1, BootToken: "boot-reviewer-1", Repository: ghrepo.MustParse("acme/other"), DefaultBranch: "main"}
	if _, err := router.Spawn(ctx, spec); err == nil || !strings.Contains(err.Error(), string(privacy.RepositoryNotAdmitted)) {
		t.Fatalf("Spawn on an unadmitted repository = %v, want the hold %s", err, privacy.RepositoryNotAdmitted)
	}
	if _, err := router.Resume(ctx, nil, spec); err == nil || !strings.Contains(err.Error(), string(privacy.RepositoryNotAdmitted)) {
		t.Fatalf("Resume on an unadmitted repository = %v, want the hold %s", err, privacy.RepositoryNotAdmitted)
	}
	if got := issueReads.Load(); got != 2 {
		t.Fatalf("two starts read the issue %d times, want once each", got)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	for _, request := range api.requests {
		if !strings.HasPrefix(request, http.MethodGet+" ") {
			t.Fatalf("a held start wrote %s to the API server", request)
		}
	}
}

func TestTheRouterAsksBothPlacementsForAnIssue(t *testing.T) {
	t.Parallel()
	api := newRouterKubeAPI()
	seedRouterIssue(api, "legion", "LEGION-1", "sb-pub", "pod-pub", "10.0.0.1", true)
	seedRouterIssue(api, "legion-legion", "LEGION-2", "sb-priv", "pod-priv", "10.0.0.2", true)
	router, _ := newRouterPair(t, api, true)
	ctx := context.Background()
	for _, tc := range []struct{ ns, issue, sbUID, podUID, ip string }{{"legion", "LEGION-1", "sb-pub", "pod-pub", "10.0.0.1"}, {"legion-legion", "LEGION-2", "sb-priv", "pod-priv", "10.0.0.2"}} {
		t.Run(tc.ns, func(t *testing.T) {
			if pod, read := router.IssuePod(tc.issue); !read || pod != tc.podUID {
				t.Fatalf("IssuePod = %q,%t", pod, read)
			}
			if name, present := router.IssueSandbox(tc.issue); !present || name != "legion-legion-"+strings.ToLower(tc.issue) {
				t.Fatalf("IssueSandbox = %q,%t", name, present)
			}
			if image := router.IssuePodImage(tc.issue); image != runtime.PodImageConfigured {
				t.Fatalf("IssuePodImage = %v", image)
			}
			if !router.IssueKeepsVolume(tc.issue, time.Now()) {
				t.Fatal("IssueKeepsVolume missed the namespace's kept volume")
			}
			if contract, ok := router.IssuePodContract(tc.issue); !ok || contract.Pod != tc.podUID || contract.Recorded != "10" {
				t.Fatalf("IssuePodContract = %+v,%t", contract, ok)
			}
			if pod, lacks := router.PodLacksTaskBranch(tc.issue); !lacks || pod != tc.podUID {
				t.Fatalf("PodLacksTaskBranch = %q,%t", pod, lacks)
			}
			if pod, lack := router.PodLacks(tc.issue, "implementer", claim.RoleImplementer); pod != tc.podUID || !lack.Any() {
				t.Fatalf("PodLacks = %q,%+v", pod, lack)
			}
			if reasons, err := router.PodSlotsDrift(ctx, tc.issue, tc.podUID); err != nil || len(reasons) == 0 {
				t.Fatalf("PodSlotsDrift = %v,%v", reasons, err)
			}
			if _, err := router.IssuePodDrift(ctx, tc.issue, tc.podUID, []claim.Role{claim.RoleReviewer}); err != nil {
				t.Fatalf("IssuePodDrift = %v", err)
			}
			if pod, ok := router.PodAt(netip.MustParseAddr(tc.ip)); !ok || pod != tc.podUID {
				t.Fatalf("PodAt = %q,%t", pod, ok)
			}
			var seen runtime.ActState
			if err := router.ReadAct(ctx, tc.issue, runtime.PodAct(tc.podUID), func(_ context.Context, s runtime.ActState) error { seen = s; return nil }); err != nil || seen != runtime.ActNotMade {
				t.Fatalf("ReadAct = %v,%v", seen, err)
			}
			if _, err := router.PodWorkspaceWork(ctx, tc.issue, false); err == nil || !strings.Contains(err.Error(), tc.podUID) {
				t.Fatalf("PodWorkspaceWork routed wrong: %v", err)
			}
			if _, err := router.WorkspaceWork(ctx, tc.issue, claim.RoleReviewer); err == nil || !strings.Contains(err.Error(), tc.podUID) {
				t.Fatalf("WorkspaceWork routed wrong: %v", err)
			}
			if err := router.ReplaceIssuePod(ctx, tc.issue, tc.podUID, func(context.Context) error { return errors.New("not due") }); err == nil || err.Error() != "not due" {
				t.Fatalf("ReplaceIssuePod = %v", err)
			}
			if _, err := router.ReleaseIssue(ctx, tc.issue, tc.issue, func(context.Context) (bool, error) { return false, nil }, nil); err != nil {
				t.Fatalf("ReleaseIssue = %v", err)
			}
			if err := router.SuspendIssue(ctx, tc.issue, tc.issue, func(context.Context) (bool, error) { return false, nil }); err != nil {
				t.Fatalf("SuspendIssue = %v", err)
			}
		})
	}
	if err := router.CleanupTree(ctx, "LEGION-2"); err != nil || api.has("legion-legion", "sandboxes", "legion-legion-legion-2") || !api.has("legion", "sandboxes", "legion-legion-legion-1") {
		t.Fatalf("CleanupTree cross-namespace result: %v", err)
	}
}

func TestTheRouterSendsEachLocatorToItsNamespace(t *testing.T) {
	t.Parallel()
	api := newRouterKubeAPI()
	seedRouterIssue(api, "legion", "LEGION-10", "sb-10", "pod-10", "10.0.1.1", false)
	seedRouterIssue(api, "legion-legion", "LEGION-10", "sb-10-priv", "pod-10-priv", "10.0.1.2", false)
	api.put("legion-legion", "sandboxes", "legion-legion-controller", map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"uid": "sb-c", "creationTimestamp": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "labels": map[string]any{"legion.dev/project": "legion", "legion.dev/role": "controller"}}, "spec": map[string]any{"operatingMode": "Running"}})
	router, _ := newRouterPair(t, api, false)
	ctx := context.Background()
	tok := claim.Token("legion-legion-legion-10-reviewer")
	pubLoc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: tok, Incarnation: "pod-10/1", Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-legion-10", PodUID: "pod-10", Container: runtime.IssuePodContainer, Generation: 1}}
	privLoc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: tok, Incarnation: "pod-10-priv/1", Sandbox: &runtime.SandboxLocator{Namespace: "legion-legion", Name: "legion-legion-legion-10", PodUID: "pod-10-priv", Container: runtime.IssuePodContainer, Generation: 1}}
	if repo, err := router.PodRepository(ctx, runtime.Known{Claim: tok, Locator: &pubLoc}); err != nil || repo != "acme/widgets" {
		t.Fatalf("public PodRepository = %q,%v", repo, err)
	}
	if repo, err := router.PodRepository(ctx, runtime.Known{Claim: tok, Locator: &privLoc}); err != nil || repo != "acme/widgets" {
		t.Fatalf("private PodRepository = %q,%v", repo, err)
	}
	want, err := router.private.Probe(ctx, privLoc)
	if err != nil {
		t.Fatal(err)
	}
	if obs, err := router.Probe(ctx, privLoc); err != nil || obs.Kind != want.Kind || obs.Locator.Sandbox.PodUID != privLoc.Sandbox.PodUID {
		t.Fatalf("private Probe = %+v,%v; want its namespace runtime's %+v", obs, err, want)
	}
	if _, err := router.PodDrift(ctx, runtime.Known{Claim: tok, Locator: &privLoc}); err != nil {
		t.Fatalf("private PodDrift = %v", err)
	}
	if err := router.ReplacePod(ctx, runtime.Known{Claim: tok, Locator: &privLoc}, func(context.Context) error { return errors.New("checked") }); err == nil || err.Error() != "checked" {
		t.Fatalf("private ReplacePod = %v", err)
	}
	bad := pubLoc
	bad.Sandbox = &runtime.SandboxLocator{Namespace: "foreign", Name: pubLoc.Sandbox.Name, PodUID: "x", Container: runtime.IssuePodContainer, Generation: 1}
	if _, err := router.Probe(ctx, bad); err == nil {
		t.Fatal("foreign namespace locator was accepted")
	}
	if err := router.ReconcileOrphans(ctx, []runtime.Known{{Claim: claim.Token("legion-legion-controller")}}, 0); err != nil {
		t.Fatalf("ReconcileOrphans = %v", err)
	}
	if !api.has("legion-legion", "sandboxes", "legion-legion-controller") {
		t.Fatal("locatorless controller claim was orphaned in its private namespace")
	}
	obsCtx, cancel := context.WithCancel(ctx)
	ch, err := router.Observe(obsCtx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	for range ch {
	}
	if got := router.DispatchTokens(); got.LiveLaunches != 0 || got.TransitionLaunches != 0 {
		t.Fatalf("DispatchTokens = %+v", got)
	}
}
