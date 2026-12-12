package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// testRecoveryID is the recovery id the rows run the recovery mode under, in the form the hub's
// runbooks choose (docs/nats-hub.md, "The recovery id").
const testRecoveryID = "storage-quorum-20261208T004612Z"

// recoveryNATS is the hub client URL the rows pass with the hold's flags. The recovery mode dials
// none, and the rig's operator refuses every connect until the test lets it reach the hub
// (reachHub).
const recoveryNATS = "nats://hub.recovery.invalid:4222"

// recoveryPods are the pods of the rig's hub, in order: the chart's render declares them.
var recoveryPods = []string{"envoy-nats-0", "envoy-nats-1", "envoy-nats-2"}

// recoveryPodsResource is the pods resource, as the fake API server's tracker names it.
var recoveryPodsResource = corev1.SchemeGroupVersion.WithResource("pods")

// recoveryServerID is the server id pod's nats-server answers after starts deletes of its pod.
func recoveryServerID(pod string, starts int) string { return fmt.Sprintf("%s-start-%d", pod, starts) }

// recoveryPod is one pod of a recoveryHub. While running, its nats-server answers its monitoring
// port as serverID, naming its meta leader (metaLeader, "" for none), the leader of each stream it
// holds a copy of (streams), and its open connections (conns). After a delete, downFor more opens
// of its monitoring port fail before its new nats-server listens. gate is its start gate.
type recoveryPod struct {
	running    bool
	serverID   string
	starts     int
	metaLeader string
	streams    map[string]string
	conns      []ConnInfo
	downFor    int
	gate       GateState
}

// recoveryHub is the clustered hub held in memory, as the recovery mode reaches it: its render is
// the chart's on a fake API server (renderHub, its Source), its pods are recoveryPods, and each
// running pod answers /varz, /routez (a route to every other running pod), /leafz, /gatewayz, /jsz
// and /connz through Reach and the hub's HTTP transport (RoundTrip); a pod that does not run
// answers nothing. It is a Host and a RecoveryHost, and records each gate read, pod delete, gate
// release, /connz read and eviction, in order (calls).
type recoveryHub struct {
	kube  KubeHub
	mu    sync.Mutex
	pods  map[string]*recoveryPod
	calls []string
	// afterDelete, when set, changes the hub as a pod's delete brings that pod back, under the
	// hub's lock.
	afterDelete func(pod string, p *recoveryPod)
}

var (
	_ Host         = (*recoveryHub)(nil)
	_ RecoveryHost = (*recoveryHub)(nil)
)

func (h *recoveryHub) Servers(context.Context) ([]string, error) {
	return append([]string(nil), recoveryPods...), nil
}

func (h *recoveryHub) Reach(_ context.Context, server string, port int) (string, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.pods[server]
	switch {
	case port != MonitorPort:
		return "", nil, fmt.Errorf("recoveryHub reaches %s's monitoring port alone, not port %d", server, port)
	case p == nil || !p.running:
		return "", nil, fmt.Errorf("forward %s's monitoring port: its nats container is not running", server)
	case p.downFor > 0:
		p.downFor--
		return "", nil, fmt.Errorf("forward %s's monitoring port: its new nats-server does not listen yet", server)
	}
	return server, func() {}, nil
}

func (h *recoveryHub) Source(ctx context.Context) (*Source, error) { return h.kube.Source(ctx) }

func (h *recoveryHub) Store(context.Context, *Render, string, string) (ClaimBinding, string, error) {
	return ClaimBinding{}, "", errors.New("the recovery mode reads no claim")
}

func (h *recoveryHub) Verify(context.Context, *Render, string) ([]string, error) {
	return nil, errors.New("the recovery mode proves no binding")
}

func (h *recoveryHub) Restart(_ context.Context, server string, _ time.Duration) (Exit, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "evict "+server)
	return Exit{}, errors.New("recoveryHub refuses an eviction: the recovery mode restarts a server by a pod delete")
}

func (h *recoveryHub) GateState(_ context.Context, server string) (GateState, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "gate "+server)
	return h.pods[server].gate, nil
}

func (h *recoveryHub) DeletePod(_ context.Context, server string, _ time.Duration) (Exit, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "delete "+server)
	p := h.pods[server]
	if !p.running {
		return Exit{}, fmt.Errorf("recoveryHub deletes a running pod alone, and %s's nats-server does not run", server)
	}
	p.starts++
	p.serverID = recoveryServerID(server, p.starts)
	if h.afterDelete != nil {
		h.afterDelete(server, p)
	}
	return Exit{Seen: true, Reason: "Completed"}, nil
}

func (h *recoveryHub) ReleaseGate(_ context.Context, server, recoveryID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "release "+server+" "+recoveryID)
	h.pods[server].gate.Release = recoveryID
	return nil
}

// RoundTrip answers a read of a running pod's monitoring port, the pod its URL's host names.
func (h *recoveryHub) RoundTrip(req *http.Request) (*http.Response, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pod := req.URL.Hostname()
	p := h.pods[pod]
	if p == nil || !p.running {
		return nil, fmt.Errorf("read %s: its nats-server is not running", req.URL)
	}
	var answer any
	switch req.URL.Path {
	case "/varz":
		answer = Varz{ServerID: p.serverID, ServerName: pod, Version: "2.15.3", AuthTimeout: 2}
	case "/routez":
		routez := Routez{ServerID: p.serverID}
		for i, other := range recoveryPods {
			if q := h.pods[other]; other != pod && q.running {
				routez.Routes = append(routez.Routes, Route{RID: uint64(i + 1), RemoteID: q.serverID, RemoteName: other})
			}
		}
		answer = routez
	case "/leafz":
		answer = Leafz{}
	case "/gatewayz":
		answer = Gatewayz{}
	case "/jsz":
		account := JszAccount{Name: "$G"}
		for _, name := range sortedKeys(p.streams) {
			account.Streams = append(account.Streams, JszStream{Name: name, Cluster: JszCluster{Leader: p.streams[name]}})
		}
		answer = Jsz{ServerID: p.serverID, Meta: &JszMeta{Leader: p.metaLeader}, Accounts: []JszAccount{account}}
	case "/connz":
		h.calls = append(h.calls, "connz "+pod)
		answer = Connz{ServerID: p.serverID, Total: len(p.conns), Limit: connzLimit, Connections: p.conns}
	default:
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("no page " + req.URL.Path)), Request: req}, nil
	}
	body, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
}

// callsOf are the hub's calls of the kinds named (gate, delete, release, connz, evict), in order.
func (h *recoveryHub) callsOf(kinds ...string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, call := range h.calls {
		if kind, _, _ := strings.Cut(call, " "); slices.Contains(kinds, kind) {
			out = append(out, call)
		}
	}
	return out
}

// recoveryRig is the recovery mode's surrounding: the broker's real hold routes on a test Postgres
// (holdrecordtest), with the row bootstrapped released, the serving broker's cluster at the
// checked digest, and the hub held in memory (recoveryHub), which a run of `envoy-infra hold`
// reaches through the rig's Deps. Its operator dials no probe, and connects to no server until the
// test lets it reach the hub (reachHub), so a row passes only where the mode needs neither, and
// its waits return at once.
type recoveryRig struct {
	t       *testing.T
	records *holdrecord.Client
	hub     *recoveryHub
	op      *Operator
	d       Deps
	// authUser is the auth service's user in the render, as /connz?auth=1 shows its connection's.
	authUser string
	// hubURL is the client URL of the server standing in for the hub the operator reaches
	// (reachHub), "" while it reaches none.
	hubURL string
}

func newRecoveryRig(t *testing.T) *recoveryRig {
	t.Helper()
	requireHoldDatabase(t)
	broker := holdrecordtest.Start(t)
	records := broker.Client(t)
	require.NoError(t, records.Bootstrap(context.Background()), "bootstrap the hold row")
	keys := testnats.NewCalloutKeys(t)
	kube, _ := renderHub(holdtest.RenderConfigMap(holdtest.ChartNatsConf, holdtest.AuthConf(t, keys)), chartStatefulSet(renderImage, holdtest.ChartEnv(len(recoveryPods))))
	render, err := Precondition(t.Context(), kube)
	require.NoError(t, err, "the chart's render")
	require.Equal(t, recoveryPods, render.Servers)
	hub := &recoveryHub{kube: kube, pods: map[string]*recoveryPod{}}
	r := &recoveryRig{t: t, records: records, hub: hub, authUser: render.AuthUser}
	op := &Operator{
		Hub:  Hub{Host: hub, HTTP: &http.Client{Transport: hub}},
		URLs: []string{recoveryNATS},
		Connect: func(context.Context) (*nats.Conn, error) {
			if r.hubURL == "" {
				return nil, errors.New("the recovery mode connects to no server")
			}
			return testnats.Connect(t, r.hubURL), nil
		},
		ProbeToken:   func() (string, error) { return "", errors.New("the recovery mode dials no probe") },
		Wait:         func(context.Context, time.Duration) error { return nil },
		RestartLimit: 30 * time.Second,
	}
	brokers := twoBrokerClusters([]string{checkedDigest, checkedDigest}, []string{checkedDigest, checkedDigest})
	r.op = op
	r.d = Deps{
		Records:       func(context.Context, HubFlags, bool) (*holdrecord.Client, error) { return broker.Client(t), nil },
		Operator:      func(context.Context, HubFlags) (*Operator, error) { return op, nil },
		ServingBroker: brokers.route(brokerClusterA).Read,
	}
	return r
}

// set gives the hub's pods, in recoveryPods' order, and leaves the operator reaching no server
// until the test lets it reach the hub (reachHub).
func (r *recoveryRig) set(pods ...*recoveryPod) {
	r.hubURL = ""
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	r.hub.pods = map[string]*recoveryPod{}
	for i, p := range pods {
		r.hub.pods[recoveryPods[i]] = p
	}
}

// reachHub stands a provisioned JetStream server in for the hub, which the operator's connection
// reaches from then until the next set: a release or an abort of a held row removes the barrier
// key on the hub (removeBarriers), while the recovery mode's own set dials no server.
func (r *recoveryRig) reachHub() {
	r.t.Helper()
	_, r.hubURL = testnats.Start(r.t)
	testnats.Provisioned(r.t, r.hubURL, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
}

// authConn is the auth service's own connection, as /connz?auth=1 lists it: its user, its
// hold-aware name, in $G.
func (r *recoveryRig) authConn() ConnInfo {
	return ConnInfo{CID: 1, Name: "envoy-auth 1.0.0 hold-aware", AuthorizedUser: r.authUser}
}

// listenerConn is a listener's connection, which the auth service should have refused.
func listenerConn() ConnInfo {
	return ConnInfo{CID: 7, Name: "envoy-listener hub-a", AuthorizedUser: "ULISTENERHUBA"}
}

// runningPod is a pod whose nats-server runs, as recoveryServerID(pod, 0), naming metaLeader and
// streams' leaders, its connections the auth service's and extra.
func (r *recoveryRig) runningPod(pod, metaLeader string, streams map[string]string, extra ...ConnInfo) *recoveryPod {
	return &recoveryPod{running: true, serverID: recoveryServerID(pod, 0), metaLeader: metaLeader, streams: streams,
		conns: append([]ConnInfo{r.authConn()}, extra...)}
}

// gatedPod is a pod whose server waits at its start gate with no release.
func gatedPod() *recoveryPod {
	return &recoveryPod{gate: GateState{Running: true, Found: "its init container start-gate is running"}}
}

// ledStreams are every protected stream, each with leader as its group's leader ("" for none).
func ledStreams(leader string) map[string]string {
	streams := map[string]string{}
	for _, name := range streamset.HoldStreams() {
		streams[name] = leader
	}
	return streams
}

// run runs `envoy-infra hold <args>` with the common flags, set's hub and serving broker flags and
// abort's and release's --nats, and returns its exit code and output.
func (r *recoveryRig) run(args ...string) (int, string, string) {
	r.t.Helper()
	full := append(append([]string{}, args...), commonArgs...)
	switch args[0] {
	case actionSet:
		full = append(append(full, "--probe-token-file", "/dev/null", "--nats", recoveryNATS), brokerArgs(selected(brokerClusterA, oldBroker))...)
	case actionAbort, actionRelease:
		full = append(full, "--nats", recoveryNATS)
	}
	var stdout, stderr bytes.Buffer
	code := Command(context.Background(), full, &stdout, &stderr, r.d)
	r.t.Logf("envoy-infra hold %s: exit %d\n%s%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

// recoveryMode runs `hold set --recovery testRecoveryID` with args after it.
func (r *recoveryRig) recoveryMode(args ...string) (int, string, string) {
	r.t.Helper()
	return r.run(append([]string{actionSet, "--recovery", testRecoveryID, "--reason", "two servers lost their stores"}, args...)...)
}

// row reads the hold row.
func (r *recoveryRig) row() holdrecord.Row {
	r.t.Helper()
	row, err := r.records.Row(context.Background())
	require.NoError(r.t, err)
	return row
}

// journal reads hold id's journal.
func (r *recoveryRig) journal(id string) holdrecord.Done {
	r.t.Helper()
	d, _, err := r.records.Journal(context.Background(), id)
	require.NoError(r.t, err)
	return d
}

// journalEntries are d's entries, each "<command> <state>".
func journalEntries(d holdrecord.Done) []string {
	var out []string
	for _, op := range d.Ops {
		out = append(out, op.Command+" "+op.State)
	}
	return out
}

// setOutputs are the outputs of hold set's done entry in d.
func setOutputs(t *testing.T, d holdrecord.Done) map[string]string {
	t.Helper()
	done, ok := d.Latest(holdrecord.CommandSet, holdrecord.StateDone)
	require.True(t, ok, "hold set's done entry")
	return done.Outputs
}

// The recovery mode refuses a healthy hub: every server runs, names a JetStream meta leader, and
// every protected stream exists and has a leader. Such a hub takes `hold set` without --recovery,
// whose evictions under the disruption budget and proofs the mode skips: it exits 1, naming the
// meta leader and the ordinary set, before its intent, so the journal holds no entry, the row stays
// prepare under the hold it prepared, and no pod is deleted, evicted or released. The control is
// the same hold with one protected stream that has no leader, which the mode takes. It fails when
// the mode takes a hub with a meta leader and led protected streams.
func TestRecoveryModeRefusesAHubWithAMetaLeaderAndLedStreams(t *testing.T) {
	r := newRecoveryRig(t)
	led := ledStreams("envoy-nats-0")
	r.set(r.runningPod("envoy-nats-0", "envoy-nats-0", led), r.runningPod("envoy-nats-1", "envoy-nats-0", led), r.runningPod("envoy-nats-2", "envoy-nats-0", led))

	code, stdout, stderr := r.recoveryMode()
	require.Equal(t, 1, code, "the recovery mode on a healthy hub: %s", stderr)
	require.Contains(t, stderr, "the hub has a JetStream meta leader, envoy-nats-0, and every protected stream exists and has a leader")
	require.Contains(t, stderr, "hold set without --recovery")
	require.Contains(t, stdout, "prepared hold")
	row := r.row()
	require.Equal(t, natsgrant.OperatorPhasePrepare, row.Phase, "the refusal moved the row")
	require.Empty(t, journalEntries(r.journal(row.HoldID)), "the refusal wrote an entry")
	require.Empty(t, r.hub.callsOf("delete", "evict", "release", "connz"), "the refusal acted on the hub")

	// The control: one protected stream has no leader, and the same hold is taken.
	unled := streamset.HoldStreams()[1]
	led[unled] = ""
	code, stdout, stderr = r.recoveryMode("--hold", row.HoldID)
	require.Zero(t, code, "control: the same hub with %s leaderless: %s", unled, stderr)
	require.Contains(t, stdout, unled+" has no leader")
	require.Equal(t, []string{"hold set intent", "hold set done"}, journalEntries(r.journal(row.HoldID)))
	require.Equal(t, natsgrant.OperatorPhaseHeld, r.row().Phase)
}

// A hub whose three servers have formed, with a JetStream meta leader, and that holds no protected
// stream (a new hub in a region's restore, or one whose stores were all lost and that formed
// again) is held: an absent protected stream reads as one with no leader. The mode prepares a
// store-recovery hold, writes its intent with the recovery id, moves the row to held, restarts
// each server by a pod delete in order, reads every server's connection list, which holds the
// auth service's alone, releases nothing (no server is gated), and writes its done entry with
// each server's new id and its old container's exit. It fails when an absent protected stream
// reads as a led one, so the mode refuses the hub a region's restore must hold.
func TestRecoveryModeTakesAFormedHubWithNoProtectedStream(t *testing.T) {
	r := newRecoveryRig(t)
	r.set(r.runningPod("envoy-nats-0", "envoy-nats-1", nil), r.runningPod("envoy-nats-1", "envoy-nats-1", nil), r.runningPod("envoy-nats-2", "envoy-nats-1", nil))

	code, stdout, stderr := r.recoveryMode()
	require.Zero(t, code, "the recovery mode on a formed hub with no protected stream: %s", stderr)
	require.Contains(t, stdout, "recovery id "+testRecoveryID+": the JetStream meta leader is envoy-nats-1, and "+streamset.HoldStreams()[0]+" is absent")
	row := r.row()
	require.Equal(t, natsgrant.OperatorPhaseHeld, row.Phase)
	d := r.journal(row.HoldID)
	require.Equal(t, holdrecord.WorkflowStoreRecovery, d.Workflow)
	require.Equal(t, []string{"hold set intent", "hold set done"}, journalEntries(d))
	intent, _ := d.Latest(holdrecord.CommandSet, holdrecord.StateIntent)
	require.Equal(t, map[string]string{recoveryInput: testRecoveryID}, intent.Inputs, "set's intent records the recovery id alone")
	outputs := setOutputs(t, d)
	for _, pod := range recoveryPods {
		require.Equal(t, recoveryServerID(pod, 1), outputs["server_id."+pod], "%s's new id", pod)
		require.Equal(t, "exit 0 (Completed), graceful", outputs["exit."+pod], "%s's old container", pod)
	}
	require.Equal(t, []string{"delete envoy-nats-0", "delete envoy-nats-1", "delete envoy-nats-2"}, r.hub.callsOf("delete", "evict", "release"))
	require.Equal(t, []string{"connz envoy-nats-0", "connz envoy-nats-1", "connz envoy-nats-2"}, r.hub.callsOf("connz"))
}

// The recovery mode restarts a running server by a pod delete, never an eviction, whose
// disruption budget a hub that lost its quorum admits none of. KubeHub's DeletePod deletes the pod
// with its UID as the precondition and no eviction, records the old container's exit, and returns
// once the StatefulSet has made the pod again, though the new pod is not Ready: a survivor
// restarted with no meta leader fails /healthz until the release. The mode deletes the survivor's
// pod through its RecoveryHost, and reads the new nats-server's /varz, through two opens of its
// monitoring port that fail while it starts, until it answers a new server_id; a new nats-server
// that answers the old id is no restart, which the mode refuses, writing set's stop and releasing
// no gated server, and its rerun takes the restart. It fails when the restart evicts, waits for the
// new pod to be Ready, or takes the old id for a restart.
func TestRecoveryModeRestartsARunningServerByAPodDelete(t *testing.T) {
	t.Run("KubeHub deletes the pod and waits for the new one, not for its readiness", func(t *testing.T) {
		client := fake.NewClientset(recoveryKubePod("envoy-nats-0", "uid-old", true, nil, ""))
		evictions := 0
		client.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			if action.GetSubresource() != "eviction" {
				return false, nil, nil
			}
			evictions++
			return true, nil, apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", 10)
		})
		var deletes []metav1.DeleteOptions
		client.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
			del := action.(k8stesting.DeleteAction)
			deletes = append(deletes, del.GetDeleteOptions())
			tracker := client.Tracker()
			object, err := tracker.Get(recoveryPodsResource, DefaultNamespace, del.GetName())
			if err != nil {
				return true, nil, err
			}
			old := object.(*corev1.Pod).DeepCopy()
			old.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}
			if err := tracker.Update(recoveryPodsResource, old, DefaultNamespace); err != nil {
				return true, nil, err
			}
			if err := tracker.Delete(recoveryPodsResource, DefaultNamespace, del.GetName()); err != nil {
				return true, nil, err
			}
			// The StatefulSet makes the pod again; its nats-server, with no meta leader, fails
			// /healthz, so the new pod is not Ready.
			return true, nil, tracker.Create(recoveryPodsResource, recoveryKubePod(del.GetName(), "uid-new", false, nil, ""), DefaultNamespace)
		})
		hub := KubeHub{Client: client, Namespace: DefaultNamespace, StatefulSet: DefaultStatefulSet, ConfigMap: DefaultConfigMap}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		exit, err := hub.DeletePod(ctx, "envoy-nats-0", 20*time.Second)
		require.NoError(t, err, "DeletePod")
		require.Equal(t, Exit{Seen: true, Reason: "Completed"}, exit, "the old container's exit")
		require.Zero(t, evictions, "DeletePod evicted the pod")
		require.Len(t, deletes, 1, "DeletePod's deletes")
		require.NotNil(t, deletes[0].Preconditions, "the delete's precondition")
		require.Equal(t, types.UID("uid-old"), *deletes[0].Preconditions.UID, "the delete's UID precondition")
		now, err := client.CoreV1().Pods(DefaultNamespace).Get(ctx, "envoy-nats-0", metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, types.UID("uid-new"), now.UID)
		require.False(t, podReady(now), "control: the new pod is not Ready, which DeletePod did not wait for")
	})

	t.Run("the mode", func(t *testing.T) {
		r := newRecoveryRig(t)
		r.set(r.runningPod("envoy-nats-0", "", nil), gatedPod(), gatedPod())
		// The new nats-server answers its old id: no restart.
		r.hub.afterDelete = func(pod string, p *recoveryPod) { p.serverID = recoveryServerID(pod, 0) }
		code, _, stderr := r.recoveryMode()
		require.Equal(t, 1, code, "a new nats-server that answers the old id: %s", stderr)
		require.Contains(t, stderr, "kept its preflight id across its pod's delete")
		id := r.row().HoldID
		require.Equal(t, []string{"hold set intent", "hold set stop"}, journalEntries(r.journal(id)), "the refusal after the intent wrote set's stop")
		require.Equal(t, []string{"delete envoy-nats-0"}, r.hub.callsOf("delete", "evict", "release"), "the refusal released a gated server")

		// The rerun: the new nats-server takes two opens of its monitoring port to listen.
		r.hub.afterDelete = func(_ string, p *recoveryPod) { p.downFor = 2 }
		code, stdout, stderr := r.recoveryMode("--hold", id)
		require.Zero(t, code, "the rerun: %s", stderr)
		require.Equal(t, []string{"delete envoy-nats-0", "delete envoy-nats-0", "release envoy-nats-1 " + testRecoveryID, "release envoy-nats-2 " + testRecoveryID},
			r.hub.callsOf("delete", "evict", "release"), "a pod delete, never an eviction")
		outputs := setOutputs(t, r.journal(id))
		require.Equal(t, recoveryServerID("envoy-nats-0", 2), outputs["server_id.envoy-nats-0"])
		require.Equal(t, "exit 0 (Completed), graceful", outputs["exit.envoy-nats-0"])
		require.Contains(t, stdout, "envoy-nats-0 restarted by a pod delete: now server "+recoveryServerID("envoy-nats-0", 2))
	})
}

// A server that waits at its start gate with no release is recorded gated by its gate's state, in
// place of a restart: KubeHub reads it as gated only while the pod's init container start-gate
// runs and neither the pod's envoy-start-gate-release annotation nor the hub's bootstrap-release
// key holds a release, and ReleaseGate sets that annotation. The mode proves each gated server by
// its gate's state again once the row is held, never deletes its pod, and records the state and
// the release in its done entry. A gated server whose gate is released by anyone else between the
// preflight and that proof may have started under the earlier row, so the mode stops UNKNOWN,
// writing set's stop, and releases nothing; the rerun with the gate holding again records it. It
// fails when a gate with a release reads gated, or the mode restarts or skips proving a gated
// server.
func TestRecoveryModeRecordsAGatedServerByItsGateState(t *testing.T) {
	t.Run("KubeHub reads and releases the gate", func(t *testing.T) {
		ctx := t.Context()
		waiting := corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(time.Date(2026, 12, 8, 0, 46, 12, 0, time.UTC))}}
		ended := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}
		client := fake.NewClientset(holdtest.RenderConfigMap("nats.conf", "auth.conf"),
			recoveryKubePod("envoy-nats-0", "uid-0", true, &ended, ""),
			recoveryKubePod("envoy-nats-1", "uid-1", false, &waiting, ""),
			recoveryKubePod("envoy-nats-2", "uid-2", false, &waiting, "storage-earlier"))
		hub := KubeHub{Client: client, Namespace: DefaultNamespace, StatefulSet: DefaultStatefulSet, ConfigMap: DefaultConfigMap}
		for _, row := range []struct {
			pod   string
			gated bool
			names string
		}{
			{"envoy-nats-0", false, "its init container start-gate ended with exit 0"},
			{"envoy-nats-1", true, "its init container start-gate has run since 2026-12-08T00:46:12Z; no release of its own; no bootstrap release"},
			{"envoy-nats-2", false, `its own release "storage-earlier"`},
		} {
			state, err := hub.GateState(ctx, row.pod)
			require.NoError(t, err, row.pod)
			require.Equal(t, row.gated, state.Gated(), "%s: %s", row.pod, state)
			require.Contains(t, state.String(), row.names, row.pod)
		}

		// The hub's bootstrap release passes every gate, so a waiting server is not gated under one.
		bootstrap := holdtest.RenderConfigMap("nats.conf", "auth.conf")
		bootstrap.Data[bootstrapReleaseKey] = "bootstrap-2026-12-08T00:46:12Z"
		state, err := KubeHub{Client: fake.NewClientset(bootstrap, recoveryKubePod("envoy-nats-1", "uid-1", false, &waiting, "")), Namespace: DefaultNamespace,
			ConfigMap: DefaultConfigMap}.GateState(ctx, "envoy-nats-1")
		require.NoError(t, err)
		require.False(t, state.Gated(), "a waiting server under the bootstrap release: %s", state)
		require.Contains(t, state.String(), `the bootstrap release "bootstrap-2026-12-08T00:46:12Z"`)

		require.NoError(t, hub.ReleaseGate(ctx, "envoy-nats-1", testRecoveryID))
		pod, err := client.CoreV1().Pods(DefaultNamespace).Get(ctx, "envoy-nats-1", metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, testRecoveryID, pod.Annotations[startGateRelease], "the release annotation")
		state, err = hub.GateState(ctx, "envoy-nats-1")
		require.NoError(t, err)
		require.Equal(t, testRecoveryID, state.Release)
		require.False(t, state.Gated(), "a released gate: %s", state)
	})

	t.Run("the mode", func(t *testing.T) {
		r := newRecoveryRig(t)
		r.set(r.runningPod("envoy-nats-0", "envoy-nats-0", nil), r.runningPod("envoy-nats-1", "envoy-nats-0", nil), gatedPod())
		// Someone releases envoy-nats-2's gate once the row is held, before the mode proves it.
		r.hub.afterDelete = func(pod string, _ *recoveryPod) {
			if pod == "envoy-nats-1" {
				r.hub.pods["envoy-nats-2"].gate.Release = "storage-someone-else"
			}
		}
		code, _, stderr := r.recoveryMode()
		require.Equal(t, 2, code, "a gate released between the preflight and its proof: %s", stderr)
		require.Contains(t, stderr, "UNKNOWN start gate: server envoy-nats-2 was gated at the preflight")
		id := r.row().HoldID
		require.Equal(t, []string{"hold set intent", "hold set stop"}, journalEntries(r.journal(id)))
		require.Empty(t, r.hub.callsOf("release", "evict"), "the mode released a server after an UNKNOWN")

		// The rerun, with the gate holding again.
		r.hub.afterDelete = nil
		r.hub.pods["envoy-nats-2"].gate.Release = ""
		code, stdout, stderr := r.recoveryMode("--hold", id)
		require.Zero(t, code, "the rerun: %s", stderr)
		require.Contains(t, stdout, "envoy-nats-2 gated (its init container start-gate is running; no release of its own; no bootstrap release): released with recovery id "+testRecoveryID)
		outputs := setOutputs(t, r.journal(id))
		require.Equal(t, "its init container start-gate is running; no release of its own; no bootstrap release", outputs["gated.envoy-nats-2"])
		require.Equal(t, testRecoveryID, outputs["released.envoy-nats-2"])
		require.NotContains(t, outputs, "server_id.envoy-nats-2", "the gated server is recorded as restarted")
		require.NotContains(t, r.hub.callsOf("delete"), "delete envoy-nats-2", "the mode deleted a gated server's pod")
		calls := r.hub.callsOf("gate", "delete", "release")
		lastDelete := -1
		for i, call := range calls {
			if call == "delete envoy-nats-1" {
				lastDelete = i
			}
		}
		require.Contains(t, calls[lastDelete+1:], "gate envoy-nats-2", "the rerun proved the gated server once the row was held")
	})
}

// The recovery mode releases no gated server while a client other than the auth service stays
// connected to a running server: the connection list after the restart, read again one
// authorization timeout and a second later, still lists a listener's connection, so the mode
// refuses (exit 1), naming it, writes set's stop, and releases neither gated server. The control
// is the rerun once the listener's connection is gone, which releases both with the recovery id,
// each after the last connection list it read. It fails when the mode releases a gate before the
// list is clean, or reads a client's connection as the auth service's.
func TestRecoveryModeReleasesNoServerWhileAnotherClientIsConnected(t *testing.T) {
	r := newRecoveryRig(t)
	r.set(r.runningPod("envoy-nats-0", "", nil, listenerConn()), gatedPod(), gatedPod())

	code, _, stderr := r.recoveryMode()
	require.Equal(t, 1, code, "a listener's connection stays: %s", stderr)
	require.Contains(t, stderr, "a connection other than the auth service's stayed listed across two readings")
	require.Contains(t, stderr, `cid 7 name "envoy-listener hub-a"`)
	id := r.row().HoldID
	require.Equal(t, natsgrant.OperatorPhaseHeld, r.row().Phase)
	require.Equal(t, []string{"hold set intent", "hold set stop"}, journalEntries(r.journal(id)))
	require.Empty(t, r.hub.callsOf("release"), "the mode released a gate with another client connected")
	require.Equal(t, []string{"connz envoy-nats-0", "connz envoy-nats-0"}, r.hub.callsOf("connz"), "the connection list, read twice")

	// The control: the listener's connection is gone.
	r.hub.pods["envoy-nats-0"].conns = []ConnInfo{r.authConn()}
	code, _, stderr = r.recoveryMode("--hold", id)
	require.Zero(t, code, "control: the rerun with the listener gone: %s", stderr)
	calls := r.hub.callsOf("connz", "release")
	require.Equal(t, []string{"release envoy-nats-1 " + testRecoveryID, "release envoy-nats-2 " + testRecoveryID}, calls[len(calls)-2:],
		"the releases follow the last connection list")
	require.Equal(t, "connz envoy-nats-0", calls[len(calls)-3])
	require.Equal(t, []string{"hold set intent", "hold set stop", "hold set intent", "hold set done"}, journalEntries(r.journal(id)))
}

// A declared server that neither answers /varz nor is proved gated by its start gate's state stops
// the recovery mode UNKNOWN (exit 2) at its preflight, naming the server: whether it holds a
// connection is unknown. Each row is such a server: its gate has ended but its nats-server does
// not answer; its gate runs but its pod holds a release; its gate runs but the hub holds a
// bootstrap release. Each leaves the row prepare and the journal empty, and deletes, evicts and
// releases nothing. The control is the same hold with that server gated, which the mode takes. It
// fails when such a server is taken for gated or skipped.
func TestRecoveryModeStopsOnAServerThatIsNeitherRunningNorGated(t *testing.T) {
	r := newRecoveryRig(t)
	id := ""
	for _, row := range []struct {
		name  string
		gate  GateState
		names string
	}{
		{"its gate ended and its nats-server does not answer", GateState{Found: "its init container start-gate ended with exit 0"}, "start-gate ended with exit 0"},
		{"its gate runs and its pod holds a release", GateState{Running: true, Release: "storage-earlier", Found: "its init container start-gate is running"}, `its own release "storage-earlier"`},
		{"its gate runs under the bootstrap release", GateState{Running: true, Bootstrap: "bootstrap-2026-12-08T00:46:12Z", Found: "its init container start-gate is running"}, `the bootstrap release "bootstrap-2026-12-08T00:46:12Z"`},
	} {
		r.set(r.runningPod("envoy-nats-0", "", nil), gatedPod(), &recoveryPod{gate: row.gate})
		args := []string{}
		if id != "" {
			args = []string{"--hold", id}
		}
		code, _, stderr := r.recoveryMode(args...)
		require.Equal(t, 2, code, "%s: %s", row.name, stderr)
		require.Contains(t, stderr, "UNKNOWN preflight: declared server envoy-nats-2 neither runs nor is gated", row.name)
		require.Contains(t, stderr, row.names, row.name)
		id = r.row().HoldID
		require.Equal(t, natsgrant.OperatorPhasePrepare, r.row().Phase, "%s: the UNKNOWN moved the row", row.name)
		require.Empty(t, journalEntries(r.journal(id)), "%s: the UNKNOWN wrote an entry", row.name)
		require.Empty(t, r.hub.callsOf("delete", "evict", "release", "connz"), "%s: the UNKNOWN acted on the hub", row.name)
	}

	r.set(r.runningPod("envoy-nats-0", "", nil), gatedPod(), gatedPod())
	code, _, stderr := r.recoveryMode("--hold", id)
	require.Zero(t, code, "control: the same hold with envoy-nats-2 gated: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseHeld, r.row().Phase)
}

// On a Host with no recovery-mode operations (no RecoveryHost) the mode is UNKNOWN before it reads
// the hub or writes an entry: it could read no gate, delete no pod and release no gate. The
// control is the same hold on the hub's own Host, which the mode takes. It fails when the mode
// runs on a Host that cannot release what it gates.
func TestRecoveryModeIsUnknownOnAHostWithNoRecoveryOperations(t *testing.T) {
	r := newRecoveryRig(t)
	r.set(r.runningPod("envoy-nats-0", "", nil), gatedPod(), gatedPod())
	r.op.Hub.Host = diskless{r.hub}

	code, _, stderr := r.recoveryMode()
	require.Equal(t, 2, code, "the mode on a host with no recovery-mode operations: %s", stderr)
	require.Contains(t, stderr, "the hub's host has no recovery-mode operations")
	row := r.row()
	require.Equal(t, natsgrant.OperatorPhasePrepare, row.Phase)
	require.Empty(t, journalEntries(r.journal(row.HoldID)))
	require.Empty(t, r.hub.callsOf("gate", "delete", "evict", "release", "connz"))

	r.op.Hub.Host = r.hub
	code, _, stderr = r.recoveryMode("--hold", row.HoldID)
	require.Zero(t, code, "control: the hub's own host: %s", stderr)
}

// No server runs: the three servers of a hub whose store or region was lost all start empty and
// wait at their start gates. The mode records all three gated, restarts none, reads an empty
// connection list (no server runs, so no connection can remain), and then releases all three
// with the recovery id, its done entry recording each gate and release. It fails when the mode
// needs a running server, a meta leader or a connection list it cannot read to set the hold.
func TestRecoveryModeRunsOnAHubWhoseThreeServersAreGated(t *testing.T) {
	r := newRecoveryRig(t)
	r.set(gatedPod(), gatedPod(), gatedPod())

	code, stdout, stderr := r.recoveryMode()
	require.Zero(t, code, "the mode on three gated servers: %s", stderr)
	require.Contains(t, stdout, "no running server names a JetStream meta leader")
	require.Contains(t, stdout, "no server runs, so no connection remains")
	require.Equal(t, []string{
		"gate envoy-nats-0", "gate envoy-nats-1", "gate envoy-nats-2",
		"gate envoy-nats-0", "gate envoy-nats-1", "gate envoy-nats-2",
		"release envoy-nats-0 " + testRecoveryID, "release envoy-nats-1 " + testRecoveryID, "release envoy-nats-2 " + testRecoveryID,
	}, r.hub.callsOf("gate", "delete", "evict", "release", "connz"))
	row := r.row()
	require.Equal(t, natsgrant.OperatorPhaseHeld, row.Phase)
	outputs := setOutputs(t, r.journal(row.HoldID))
	for _, pod := range recoveryPods {
		require.Equal(t, testRecoveryID, outputs["released."+pod], pod)
		require.Contains(t, outputs["gated."+pod], "start-gate is running", pod)
		require.NotContains(t, outputs, "server_id."+pod, pod)
	}
}

// The end-to-end case of a lost quorum: one survivor answers /varz with no JetStream meta leader
// and its protected streams leaderless, and two pods wait at their start gates. The mode reads the
// two gates, deletes the survivor's pod, reads the gates again once the row is held, reads the
// survivor's connection list, which holds the auth service's alone, and only then releases the
// two gated servers with the recovery id. Its journal holds set's intent with the recovery id and
// its done entry with the survivor's new id and old exit and each gated server's gate and release;
// the row stays held for the store's recovery. It fails when any step runs out of that order, or
// the mode needs a meta leader, a Ready survivor or a led group.
func TestRecoveryModeRunsOnASurvivorWithNoMetaLeaderAndTwoGatedPods(t *testing.T) {
	r := newRecoveryRig(t)
	r.set(r.runningPod("envoy-nats-0", "", ledStreams("")), gatedPod(), gatedPod())

	code, stdout, stderr := r.recoveryMode()
	require.Zero(t, code, "the mode on a survivor and two gated pods: %s", stderr)
	require.Equal(t, []string{
		"gate envoy-nats-1", "gate envoy-nats-2",
		"delete envoy-nats-0",
		"gate envoy-nats-1", "gate envoy-nats-2",
		"connz envoy-nats-0",
		"release envoy-nats-1 " + testRecoveryID, "release envoy-nats-2 " + testRecoveryID,
	}, r.hub.callsOf("gate", "delete", "evict", "release", "connz"), "the mode's steps, in order")
	for _, line := range []string{
		"recovery mode, recovery id " + testRecoveryID + ": no running server names a JetStream meta leader",
		"envoy-nats-0 restarted by a pod delete: now server " + recoveryServerID("envoy-nats-0", 1),
		"only the auth service remains on the 1 running servers, read 1 times",
		"envoy-nats-1 gated (its init container start-gate is running; no release of its own; no bootstrap release): released with recovery id " + testRecoveryID,
	} {
		require.Contains(t, stdout, line)
	}
	row := r.row()
	require.Equal(t, natsgrant.OperatorPhaseHeld, row.Phase, "the row stays held for the store's recovery")
	d := r.journal(row.HoldID)
	require.Equal(t, []string{"hold set intent", "hold set done"}, journalEntries(d))
	intent, _ := d.Latest(holdrecord.CommandSet, holdrecord.StateIntent)
	require.Equal(t, testRecoveryID, intent.Inputs[recoveryInput])
	require.Equal(t, map[string]string{
		"server_id.envoy-nats-0": recoveryServerID("envoy-nats-0", 1),
		"exit.envoy-nats-0":      "exit 0 (Completed), graceful",
		"gated.envoy-nats-1":     "its init container start-gate is running; no release of its own; no bootstrap release",
		"released.envoy-nats-1":  testRecoveryID,
		"gated.envoy-nats-2":     "its init container start-gate is running; no release of its own; no bootstrap release",
		"released.envoy-nats-2":  testRecoveryID,
	}, setOutputs(t, d))
}

// The recovery mode's hold is a store-recovery hold, whose journal takes the mode's commands in
// order: `hold set` with the recovery id, then `store new-epoch` (a lost quorum) or `store restore`
// (a lost store or region, one complete backup run per operation, repeatable), then `hold release`.
// A mode that stops after its intent writes set's stop, after which `hold abort` ends the hold.
// The mode sets only a store-recovery hold: --recovery beside another --workflow, an empty or
// spaced recovery id, and --recovery on another word are usage errors (2), and --hold of a hold of
// another workflow is refused (1) before anything reaches the hub. It fails when the mode writes
// its intent in another workflow, or leaves an intent pending that refuses the way out.
func TestRecoveryModesJournalTakesTheStoreRecoveryCommands(t *testing.T) {
	r := newRecoveryRig(t)
	ctx := context.Background()
	for _, row := range []struct {
		args  []string
		names string
	}{
		{[]string{actionSet, "--recovery", testRecoveryID, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "r"}, "--recovery sets a store-recovery hold, not a buckets-create one"},
		{[]string{actionSet, "--recovery", "", "--reason", "r"}, "--recovery names no recovery id"},
		{[]string{actionSet, "--recovery", "storage quorum", "--reason", "r"}, "is no recovery id"},
		{[]string{actionRelease, "--hold", "h", "--recovery", testRecoveryID, "--reason", "r"}, "--recovery is set's alone"},
	} {
		code, _, stderr := r.run(row.args...)
		require.Equal(t, 2, code, "%v: %s", row.args, stderr)
		require.Contains(t, stderr, row.names, "%v", row.args)
	}
	code, stdout, stderr := r.run(actionPrepare, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "another workflow's hold")
	require.Zero(t, code, "prepare: %s", stderr)
	other := strings.TrimSpace(stdout)
	code, _, stderr = r.recoveryMode("--hold", other)
	require.Equal(t, 1, code, "the mode on a buckets-create hold: %s", stderr)
	require.Contains(t, stderr, "is a buckets-create hold: the recovery mode sets only a store-recovery hold")
	require.Empty(t, journalEntries(r.journal(other)), "the refusal wrote an entry")
	require.Empty(t, r.hub.callsOf("gate", "delete", "evict", "release", "connz"), "the refusal reached the hub")
	code, _, stderr = r.run(actionAbort, "--hold", other, "--reason", "end the other workflow's hold")
	require.Zero(t, code, "abort the prepared hold: %s", stderr)

	// A lost quorum: the mode, then the new epoch, then the release.
	r.set(r.runningPod("envoy-nats-0", "", nil), gatedPod(), gatedPod())
	code, _, stderr = r.recoveryMode()
	require.Zero(t, code, "the mode for a lost quorum: %s", stderr)
	quorum := r.row().HoldID
	_, err := r.records.Admit(ctx, quorum, holdrecord.Request{Command: "store new-epoch"}, nil)
	require.NoError(t, err, "store new-epoch after the mode's set")
	require.NoError(t, r.records.AppendDone(ctx, quorum, "store new-epoch", map[string]string{"stream_id": "new"}))
	r.reachHub()
	code, _, stderr = r.run(actionRelease, "--hold", quorum, "--reason", "quorum recovered")
	require.Zero(t, code, "release after the new epoch: %s", stderr)
	require.Equal(t, []string{"hold set intent", "hold set done", "store new-epoch intent", "store new-epoch done", "hold release intent", "hold release done"},
		journalEntries(r.journal(quorum)))

	// A lost store: the mode on three gated servers, one complete-run restore, then release.
	r.set(gatedPod(), gatedPod(), gatedPod())
	code, _, stderr = r.recoveryMode()
	require.Zero(t, code, "the mode for a lost store: %s", stderr)
	store := r.row().HoldID
	require.Equal(t, holdrecord.WorkflowStoreRecovery, r.journal(store).Workflow)
	inputs := map[string]string{
		"run_id": "complete-run", "bucket": "recovery-backup",
		"manifest": "envoy-store/manifests/complete-run.json", "manifest_generation": "1796886923481029012",
		"lost_at": "2026-12-08T00:46:12Z", "recovery_point": "2026-12-08T00:16:12Z", "age": "30m0s",
	}
	outputs := map[string]string{"run_id": "complete-run"}
	_, err = r.records.Admit(ctx, store, holdrecord.Request{Command: "store restore"}, inputs)
	require.NoError(t, err, "complete-run store restore after the mode's set")
	require.NoError(t, r.records.AppendDone(ctx, store, "store restore", outputs))
	recovered := r.journal(store)
	require.True(t, recovered.Complete, "one done complete-run restore completes the record")
	require.Len(t, recovered.Ops, 4, "hold set and one complete-run restore, each intent and done")
	r.reachHub()
	code, _, stderr = r.run(actionRelease, "--hold", store, "--reason", "the store is restored")
	require.Zero(t, code, "release after the complete-run restore: %s", stderr)
	require.Equal(t, []string{"hold set intent", "hold set done", "store restore intent", "store restore done", "hold release intent", "hold release done"},
		journalEntries(r.journal(store)))

	// A mode that stops after its intent: set's stop, then hold abort.
	r.set(r.runningPod("envoy-nats-0", "", nil, listenerConn()), gatedPod(), gatedPod())
	code, _, stderr = r.recoveryMode()
	require.Equal(t, 1, code, "the mode with another client connected: %s", stderr)
	stopped := r.row().HoldID
	r.reachHub()
	code, _, stderr = r.run(actionAbort, "--hold", stopped, "--reason", "end the hold the mode could not set")
	require.Zero(t, code, "abort after set's stop: %s", stderr)
	require.Equal(t, []string{"hold set intent", "hold set stop", "hold abort intent", "hold abort done"}, journalEntries(r.journal(stopped)))
	require.Equal(t, natsgrant.OperatorPhaseReleased, r.row().Phase)
}

// recoveryKubePod is hub pod name of uid on the fake API server: its nats container running, the
// pod Ready when ready; its init container start-gate in gate's state when gate is set; and its
// envoy-start-gate-release annotation release, when set.
func recoveryKubePod(name string, uid types.UID, ready bool, gate *corev1.ContainerState, release string) *corev1.Pod {
	condition := corev1.ConditionFalse
	if ready {
		condition = corev1.ConditionTrue
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: DefaultNamespace, UID: uid},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: condition}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  natsContainer,
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))}},
			}},
		},
	}
	if gate != nil {
		pod.Status.Phase = corev1.PodPending
		pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: startGateContainer, State: *gate}}
		if gate.Terminated != nil {
			pod.Status.Phase = corev1.PodRunning
		}
	}
	if release != "" {
		pod.Annotations = map[string]string{startGateRelease: release}
	}
	return pod
}
