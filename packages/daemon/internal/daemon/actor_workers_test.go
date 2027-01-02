package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/workers"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon reads the actors block's workers into the actor runtime's stop proof on the block's
// worker cluster, with the block's worker namespaces and crash subscription; a block with no workers
// gives the runtime no stop proof, and a block whose kubeconfig is missing is refused.
func TestTheDaemonGivesTheActorRuntimeTheWorkerClustersStopProof(t *testing.T) {
	t.Parallel()
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(operatorsKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgOf := func(block *config.ActorWorkers) config.Config {
		actorsBlock := testActorsBlock()
		actorsBlock.Workers = block
		return config.Config{Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13373, WorkerStopTimeout: 45 * time.Second,
			Runtime: config.Runtime{Name: config.RuntimeActors, Actors: actorsBlock}}
	}
	plainCfg := cfgOf(nil)
	plain, err := readActors(plainCfg)
	if err != nil || plain.workers != nil {
		t.Fatalf("control: a block with no workers: workers = %+v, %v, want none", plain.workers, err)
	}
	if opts := prepareActors(plainCfg, overrides{}, plain, quietLogger(), &plan{project: "legion"}).options(substrate.New(nil), nil, nil); opts.StopProof != nil {
		t.Fatalf("control: a block with no workers gives the runtime the stop proof %#v", opts.StopProof)
	}
	const subscription = "projects/theorem-agent-staging/subscriptions/legion-smoke-actor-crashes"
	cfg := cfgOf(&config.ActorWorkers{Kubeconfig: kubeconfig, Context: "ops", Namespaces: []string{"ate-workers"}, CrashSubscription: subscription})
	reads, err := readActors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	read := reads.workers
	if read == nil || read.kube == nil || !slices.Equal(read.namespaces, []string{"ate-workers"}) || read.subscription != subscription {
		t.Fatalf("workers = %+v, want the worker cluster's client, its namespaces and the crash subscription", read)
	}
	proof, ok := prepareActors(cfg, overrides{}, reads, quietLogger(), &plan{project: "legion"}).options(substrate.New(nil), nil, nil).StopProof.(workers.Proof)
	if !ok || proof.Kube != read.kube || proof.Instances == nil || proof.Workers == nil {
		t.Fatalf("the runtime's stop proof is %#v, want the worker cluster's proof with Compute Engine's instances and Agent Substrate's workers", proof)
	}
	missing := cfgOf(&config.ActorWorkers{Kubeconfig: filepath.Join(t.TempDir(), "missing"), Namespaces: []string{"ate-workers"}})
	if _, err := readActors(missing); err == nil {
		t.Fatal("a workers block whose kubeconfig is missing was taken")
	}
}

// Under `runtime: actors` the daemon starts an agent whose launches fail again, with backoff, for
// the 15 minutes after which the owner alerts, before launch_failure_limit can fail its claim.
func TestUnderActorsFailedLaunchesGoOnUntilTheFailedStartsAlert(t *testing.T) {
	t.Parallel()
	if got := launchFailuresFor(config.Config{Runtime: config.Runtime{Name: config.RuntimeActors}}); got != actors.FailedStartsAlertAfter {
		t.Fatalf("under runtime actors failed launches go on for %v, want %v", got, actors.FailedStartsAlertAfter)
	}
	if got := launchFailuresFor(config.Config{Runtime: config.Runtime{Name: "kubernetes"}}); got != 0 {
		t.Fatalf("under runtime kubernetes failed launches go on for %v, want the limit at once", got)
	}
}

// workerClusterFake serves a worker cluster's pods and nodes to client-go's informers, with the
// streamed initial list that client-go asks for and the plain list: each watch of the nodes then
// deletes the node named deletes, if any.
func workerClusterFake(t *testing.T, pods []corev1.Pod, nodes []corev1.Node, deletes string) *httptest.Server {
	t.Helper()
	encode := func(object any) json.RawMessage {
		raw, err := json.Marshal(object)
		if err != nil {
			t.Error(err)
		}
		return raw
	}
	serve := func(w http.ResponseWriter, r *http.Request, kind string, items []json.RawMessage, deleted json.RawMessage) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("watch") != "true" && r.URL.Query().Get("watch") != "1" {
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": kind + "List", "apiVersion": "v1", "metadata": map[string]string{"resourceVersion": "1"}, "items": items})
			return
		}
		flusher, _ := w.(http.Flusher)
		send := func(kind string, object json.RawMessage) {
			_ = json.NewEncoder(w).Encode(map[string]any{"type": kind, "object": object})
			flusher.Flush()
		}
		if r.URL.Query().Get("sendInitialEvents") == "true" {
			for _, item := range items {
				send("ADDED", item)
			}
			send("BOOKMARK", encode(map[string]any{"kind": kind, "apiVersion": "v1",
				"metadata": map[string]any{"resourceVersion": "2", "annotations": map[string]string{"k8s.io/initial-events-end": "true"}}}))
		}
		if deleted != nil {
			send("DELETED", deleted)
		}
		<-r.Context().Done()
	}
	var podItems, nodeItems []json.RawMessage
	for _, pod := range pods {
		pod.TypeMeta, pod.ResourceVersion = metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"}, "1"
		podItems = append(podItems, encode(pod))
	}
	var deleted json.RawMessage
	for _, node := range nodes {
		node.TypeMeta, node.ResourceVersion = metav1.TypeMeta{Kind: "Node", APIVersion: "v1"}, "1"
		nodeItems = append(nodeItems, encode(node))
		if node.Name == deletes {
			node.ResourceVersion = "3"
			deleted = encode(node)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/nodes":
			serve(w, r, "Node", nodeItems, deleted)
		case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/") && strings.HasSuffix(r.URL.Path, "/pods"):
			serve(w, r, "Pod", podItems, nil)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure,
				Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound})
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// The factory's build runs the watch of the worker cluster that the workers block's context names
// and the reader of its crash subscription, and gives both to the recovery: a deleted node of one
// actor's recorded worker, and a crash event of another actor, each record that actor's recovery,
// and the crash event is acknowledged. The kubeconfig's current context names another cluster,
// which deletes no node.
func TestTheActorFactoryGivesTheWorkerClusterAndTheCrashEventsToTheRecovery(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	owners := actorOwners{st: st, project: testpg.Project}
	started := time.Now().Add(-time.Hour).UTC()
	seed := func(key, uid string, worker actors.Worker) {
		putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testpg.Project, Tree: key, Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress"})
		reserved, _, err := owners.Reserve(ctx, actors.Owner{Atespace: "legion-test", Name: strings.ToLower(key) + "-aaaaaaaa", RequestID: uuid.NewString(),
			Kind: actors.OwnerIssue, Key: key, Template: "legion-issue"})
		if err != nil {
			t.Fatal(err)
		}
		bound, err := owners.Bind(ctx, "legion-test", reserved.Name, uid)
		if err != nil {
			t.Fatal(err)
		}
		worker.Started = started
		if _, err := owners.RecordRecovery(ctx, uid, bound.Revision, actors.Sleep{}, actors.Recovery{Template: "legion-issue", Worker: worker}); err != nil {
			t.Fatal(err)
		}
	}
	workerOn := func(activation, pod, podUID, node string) actors.Worker {
		return actors.Worker{Activation: activation, Placement: substrate.Placement{Namespace: "ate-workers", Pod: pod, PodUID: podUID, Node: node}, NodeUID: "uid-of-" + node}
	}
	seed("TEST-1", "uid-1", workerOn("act-1", "worker-a", "pod-a", "node-a"))
	seed("TEST-2", "uid-2", workerOn("act-2", "worker-b", "pod-b", "node-b"))

	running := func(name, uid, node string) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ate-workers", Name: name, UID: types.UID(uid)}, Spec: corev1.PodSpec{NodeName: node},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "ateworker", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
	}
	pods := []corev1.Pod{running("worker-a", "pod-a", "node-a"), running("worker-b", "pod-b", "node-b")}
	nodes := []corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{Name: "node-a", UID: "uid-of-node-a"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "node-b", UID: "uid-of-node-b"}},
	}
	named, current := workerClusterFake(t, pods, nodes, "node-a"), workerClusterFake(t, pods, nodes, "")
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
clusters:
- name: substrate
  cluster: {server: "`+named.URL+`"}
- name: other
  cluster: {server: "`+current.URL+`"}
users:
- name: daemon
  user: {token: daemon-token}
contexts:
- name: substrate
  context: {cluster: substrate, user: daemon}
- name: other
  context: {cluster: other, user: daemon}
current-context: other
`), 0o600); err != nil {
		t.Fatal(err)
	}

	crash, err := json.Marshal(map[string]any{"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"jsonPayload": map[string]string{"ate.actor.uid": "uid-2", "ate.actor.state": workers.CrashedState, "ate.actor.operation.name": "probe"}})
	if err != nil {
		t.Fatal(err)
	}
	var pulled atomic.Bool
	var acked sync.Map
	crashes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":pull"):
			if pulled.CompareAndSwap(false, true) {
				_ = json.NewEncoder(w).Encode(map[string]any{"receivedMessages": []any{map[string]any{"ackId": "ack-crash",
					"message": map[string]string{"messageId": "crash-1", "data": base64.StdEncoding.EncodeToString(crash)}}}})
				return
			}
			select {
			case <-r.Context().Done():
			case <-time.After(200 * time.Millisecond):
			}
			_, _ = io.WriteString(w, "{}")
		case strings.HasSuffix(r.URL.Path, ":acknowledge"):
			var request struct {
				AckIDs []string `json:"ackIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			for _, id := range request.AckIDs {
				acked.Store(id, true)
			}
			_, _ = io.WriteString(w, "{}")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(crashes.Close)

	block := testActorsBlock()
	block.Workers = &config.ActorWorkers{Kubeconfig: kubeconfig, Context: "substrate", Namespaces: []string{"ate-workers"},
		CrashSubscription: "projects/theorem-agent-staging/subscriptions/legion-smoke-actor-crashes"}
	cfg := config.Config{Project: testpg.Project, Bind: "127.0.0.1", WorkerStreamPort: 13373, WorkerStopTimeout: 45 * time.Second,
		Runtime: config.Runtime{Name: config.RuntimeActors, Actors: block}}
	reads, err := readActors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reads.workers.pubsub = []option.ClientOption{option.WithEndpoint(crashes.URL + "/"), option.WithoutAuthentication()}
	factory := prepareActors(cfg, overrides{}, reads, quietLogger(), &plan{project: "legion"})
	factory.dial = func(context.Context, string, string) (substrate.Client, io.Closer, error) {
		conn, err := grpc.NewClient("passthrough:///agent-substrate", grpc.WithTransportCredentials(insecure.NewCredentials()))
		return substrate.New(conn), conn, err
	}
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(string) (claim.Token, uint64, bool, bool, error) { return "", 0, false, false, nil },
		stream.Options{RPCTimeout: 10 * time.Second, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	var source appauth.Source
	if _, err := factory.build(ctx, listener, "", source, appauth.RoleApps{}, nil, st, nil, nil); err != nil {
		t.Fatal(err)
	}

	recovering := func(uid, cause string) func() (actors.Sleep, bool) {
		return func() (actors.Sleep, bool) {
			_, sleep, _, err := owners.Recovery(ctx, uid)
			return sleep, err == nil && sleep.Phase != "" && strings.HasPrefix(sleep.Transition, "recover/"+cause+"/")
		}
	}
	testwait.Until(t, "the recovery of the actor whose node the named cluster deleted", recovering("uid-1", string(actors.CauseWorkerGone)))
	testwait.Until(t, "the recovery of the actor of the crash event", recovering("uid-2", string(actors.CauseCrashed)))
	testwait.Until(t, "the acknowledgement of the crash event", func() (bool, bool) {
		_, ok := acked.Load("ack-crash")
		return ok, ok
	})
}
