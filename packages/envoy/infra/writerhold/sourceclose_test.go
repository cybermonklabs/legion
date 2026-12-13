package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The streams of the source-closure rows: an origin, and a destination that sources it.
const (
	closureOriginStream = "CLOSURE_ORIGIN"
	closureDestStream   = "CLOSURE_DESTINATION"
)

// closureAnswer is one monitoring answer on its way back to the proof: the member's pod, the
// request, which read of that request from that pod it is (1 for the first), and the status and
// body the member answered, which a plant may change.
type closureAnswer struct {
	pod, request string
	read, status int
	body         []byte
}

// closureTestHost is the in-process hub the source-closure rows read: kube's KubeHub, each member's
// monitoring port reached through a proxy of this host's that passes each answer through plant on
// its way back, and each member's incarnation the monitoring URL of its own process, which every
// start of the member changes. It is a closureHost through its own methods, the explicit seam the
// proof admits beside KubeHub's in-cluster reach.
type closureTestHost struct {
	KubeHub
	kube   *holdtest.Kube
	t      *testing.T
	client *http.Client

	mu               sync.Mutex
	proxies          map[string]string
	plant            func(*closureAnswer) bool
	moved            string
	planted          int
	reads            map[string]int
	requests         map[string][]string
	incarnationReads map[string]int
}

func newClosureTestHost(t *testing.T, kube *holdtest.Kube) *closureTestHost {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &closureTestHost{
		KubeHub: kubeHubOf(kube), kube: kube, t: t, client: &http.Client{Transport: transport},
		proxies: map[string]string{}, reads: map[string]int{}, requests: map[string][]string{}, incarnationReads: map[string]int{},
	}
}

// Reach opens pod's monitoring port as this host's proxy of it, one for the test's life, and any
// other port as kube's KubeHub does.
func (h *closureTestHost) Reach(ctx context.Context, pod string, port int) (string, func(), error) {
	if port != MonitorPort {
		return h.KubeHub.Reach(ctx, pod, port)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if address, ok := h.proxies[pod]; ok {
		return address, func() {}, nil
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		return "", nil, err
	}
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.answer(w, r, pod) }))
	_ = proxy.Listener.Close()
	proxy.Listener = listener
	proxy.Start()
	h.t.Cleanup(proxy.Close)
	h.proxies[pod] = listener.Addr().String()
	return h.proxies[pod], func() {}, nil
}

// answer sends r on to pod's member's own monitoring port, reached again at each request since a
// restart moves it, and writes back what plant makes of the member's answer.
func (h *closureTestHost) answer(w http.ResponseWriter, r *http.Request, pod string) {
	address, stop, err := h.KubeHub.Reach(r.Context(), pod, MonitorPort)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer stop()
	request := r.URL.RequestURI()
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://"+address+request, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	resp, err := h.client.Do(upstream)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	a := &closureAnswer{pod: pod, request: request, status: resp.StatusCode, body: body}
	h.mu.Lock()
	h.reads[pod+" "+request]++
	a.read = h.reads[pod+" "+request]
	h.requests[pod] = append(h.requests[pod], request)
	plant := h.plant
	h.mu.Unlock()
	if plant != nil && plant(a) {
		h.mu.Lock()
		h.planted++
		h.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body)
}

func (h *closureTestHost) operatorIdentity() error { return nil }

// incarnation is pod's member's process: the pod, and the member's monitoring URL, which each start
// of its nats-server moves. The moved pod's answers another from its second read on.
func (h *closureTestHost) incarnation(_ context.Context, pod string) (serverIncarnation, error) {
	for i, server := range h.kube.Cluster.Servers {
		if holdtest.Pod(i) != pod {
			continue
		}
		monitor := server.MonitorURL()
		if monitor == "" {
			return serverIncarnation{}, fmt.Errorf("pod %s's member is not running", pod)
		}
		h.mu.Lock()
		h.incarnationReads[pod]++
		moved := h.moved == pod && h.incarnationReads[pod] > 1
		if moved {
			h.planted++
		}
		h.mu.Unlock()
		incarnation := serverIncarnation{PodUID: pod + "-in-process", ContainerID: monitor}
		if moved {
			incarnation.ContainerID += "/moved"
		}
		return incarnation, nil
	}
	return serverIncarnation{}, fmt.Errorf("no member runs pod %s", pod)
}

// reset forgets every count, puts plant (nil for none) on every later answer, and moves pod moved's
// incarnation (none for "") from its second read on.
func (h *closureTestHost) reset(plant func(*closureAnswer) bool, moved string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.plant, h.moved, h.planted = plant, moved, 0
	clear(h.reads)
	clear(h.requests)
	clear(h.incarnationReads)
}

// plantedCount is how many answers and incarnations the row's plant changed since its reset.
func (h *closureTestHost) plantedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.planted
}

// requestsOf are the requests pod's proxy answered since the last reset, in order.
func (h *closureTestHost) requestsOf(pod string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.requests[pod])
}

// onRequest is a plant of change on pod's answers to request: its read'th, or every one for 0.
func onRequest(pod, request string, read int, change func(*closureAnswer) bool) func(*closureAnswer) bool {
	return func(a *closureAnswer) bool {
		if a.pod != pod || a.request != request || (read > 0 && a.read != read) {
			return false
		}
		return change(a)
	}
}

// answerWith is a plant that answers status with body in place of the member's answer.
func answerWith(status int, body string) func(*closureAnswer) bool {
	return func(a *closureAnswer) bool {
		a.status, a.body = status, []byte(body)
		return true
	}
}

// edited is a plant that changes the member's JSON answer by edit, its numbers kept as written; it
// plants nothing where edit finds nothing to change.
func edited(edit func(doc map[string]any) bool) func(*closureAnswer) bool {
	return func(a *closureAnswer) bool {
		decoder := json.NewDecoder(bytes.NewReader(a.body))
		decoder.UseNumber()
		var doc map[string]any
		if err := decoder.Decode(&doc); err != nil || !edit(doc) {
			return false
		}
		body, err := json.Marshal(doc)
		if err != nil {
			return false
		}
		a.body = body
		return true
	}
}

// object is the object at path in doc, each step a key, or nil.
func object(doc map[string]any, path ...string) map[string]any {
	for _, key := range path {
		next, ok := doc[key].(map[string]any)
		if !ok {
			return nil
		}
		doc = next
	}
	return doc
}

// jszDetail is stream's stream_detail entry of account in doc, a /jsz answer, or nil.
func jszDetail(doc map[string]any, account, stream string) map[string]any {
	accounts, _ := doc["account_details"].([]any)
	for _, entry := range accounts {
		details, _ := entry.(map[string]any)
		if details["name"] != account {
			continue
		}
		streams, _ := details["stream_detail"].([]any)
		for _, s := range streams {
			if detail, _ := s.(map[string]any); detail["name"] == stream {
				return detail
			}
		}
	}
	return nil
}

// closureHub is a three-member hub read through a closureTestHost, holding closureOriginStream and
// closureDestStream, three copies each, the destination sourcing the origin and holding the copy
// of its one record.
type closureHub struct {
	cluster *testnats.Cluster
	host    *closureTestHost
	hub     Hub
	js      natsgo.JetStreamContext
	row     streamset.Stream
}

func newClosureHub(t *testing.T) *closureHub {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	host := newClosureTestHost(t, holdtest.NewKube(t, cluster))
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	nc, _ := admin(t, cluster)
	js, err := nc.JetStream()
	require.NoError(t, err)
	cluster.CreateStream(t, natsgo.StreamConfig{Name: closureOriginStream, Subjects: []string{"closure.origin.>"}, Storage: natsgo.FileStorage, Replicas: 3})
	cluster.CreateStream(t, closureDestConfig(&natsgo.StreamSource{Name: closureOriginStream}))
	cluster.AwaitStreamApplied(t, "$G", closureOriginStream)
	cluster.AwaitStreamApplied(t, "$G", closureDestStream)
	_, err = js.Publish("closure.origin.first", []byte("first"))
	require.NoError(t, err)
	testwait.Eventually(t, "the destination to store the copy of the origin's record", func() bool {
		info, err := js.StreamInfo(closureDestStream)
		return err == nil && info.State.Msgs == 1
	})
	return &closureHub{cluster: cluster, host: host, hub: Hub{Host: host, HTTP: &http.Client{Transport: transport}}, js: js,
		row: streamset.Stream{Name: closureDestStream}}
}

// closureDestConfig is closureDestStream's configuration, with sources.
func closureDestConfig(sources ...*natsgo.StreamSource) natsgo.StreamConfig {
	return natsgo.StreamConfig{Name: closureDestStream, Storage: natsgo.FileStorage, Replicas: 3, Sources: sources}
}

// recorded is the destination as a source-removal step records it before its removal: its group,
// its leader and its replicas, from its STREAM.INFO, each member by the pod of the member that
// answers its name, in pod order.
func (h *closureHub) recorded(t *testing.T) closureDestination {
	t.Helper()
	info := testwait.Until(t, "the destination's STREAM.INFO to name its group, its leader and two replicas", func() (*natsgo.StreamInfo, bool) {
		info, err := h.js.StreamInfo(closureDestStream)
		return info, err == nil && info.Cluster != nil && info.Cluster.RaftGroup != "" && info.Cluster.Leader != "" && len(info.Cluster.Replicas) == 2
	})
	destination := closureDestination{Group: info.Cluster.RaftGroup}
	names := []string{info.Cluster.Leader}
	for _, replica := range info.Cluster.Replicas {
		names = append(names, replica.Name)
	}
	for _, name := range names {
		i := h.cluster.Member(name)
		require.GreaterOrEqual(t, i, 0, "no member answers as the destination's member %s", name)
		destination.Members = append(destination.Members, closureMember{Pod: holdtest.Pod(i), Name: name})
	}
	slices.SortFunc(destination.Members, func(a, b closureMember) int { return strings.Compare(a.Pod, b.Pod) })
	return destination
}

// leaderPod is the pod of the member that leads the destination now.
func (h *closureHub) leaderPod(t *testing.T) string {
	t.Helper()
	info, err := h.js.StreamInfo(closureDestStream)
	require.NoError(t, err)
	require.NotNil(t, info.Cluster)
	i := h.cluster.Member(info.Cluster.Leader)
	require.GreaterOrEqual(t, i, 0, "no member answers as the destination's leader %s", info.Cluster.Leader)
	return holdtest.Pod(i)
}

// queuesOf is pod's /ipqueuesz?all=true.
func (h *closureHub) queuesOf(ctx context.Context, pod string) (IPQueuez, error) {
	monitor, stop, err := h.hub.Monitor(ctx, pod)
	if err != nil {
		return nil, err
	}
	defer stop()
	var queues IPQueuez
	err = monitor.Get(ctx, closureQueuesRead, &queues)
	return queues, err
}

// metaCurrent reports whether pod's /healthz?js-meta-only=true answers ok.
func (h *closureHub) metaCurrent(ctx context.Context, pod string) bool {
	monitor, stop, err := h.hub.Monitor(ctx, pod)
	if err != nil {
		return false
	}
	defer stop()
	var health Healthz
	return monitor.Get(ctx, closureHealthRead, &health) == nil && health.Status == "ok"
}

// TestSourceClosureProof runs the source-closure proof on a three-member hub's real answers, with a
// destination that sources an origin, read through closureTestHost:
//
//   - While the destination runs its source, the proof refuses on the first member's /jsz, which
//     still shows the source.
//   - With every member's /jsz planted to show no source, it refuses on the leader's real
//     /ipqueuesz?all=true, which holds the source queue by its exact name.
//   - Once the source is removed and every member has unregistered the queue, it passes, and its
//     certificate holds every member's readings; each member's one queue read is the unfiltered
//     /ipqueuesz?all=true, and two /varz bracket it.
//
// Then each row plants one fault in the last member's real answers and must refuse, or be UNKNOWN
// where the answer is not whole, naming that member: its meta committed index raised past every
// member's applied index (which names the first member, the first whose applied index falls short
// of it; a boundary taken from an applied index passes it); its queue answer missing (404), idle
// (the stream's own queues stripped, as an answer without all=true leaves them out), filtered (only
// the names holding "stream sources") or an error (500); a source still in its /jsz configuration;
// a changed start or server id at its closing /varz; a renamed Raft group in its /jsz; a renamed
// peer at its closing read of the group; a changed incarnation at its closing read; and its
// /healthz answering the meta layer still recovering. The last row leaves the last member out of
// the record, which the first member's view of the group refuses. It runs linked to 2.15.3 in
// writerhold_test and to 2.15.1 through run_2151_race.sh. It fails when the proof skips a member, a
// reading or a comparison, sends a filtered or idle queue read, reads a queue answer that is not
// whole as absence, or takes the boundary from an applied index.
func TestSourceClosureProof(t *testing.T) {
	h := newClosureHub(t)
	ctx := rowContext(t)
	destination := h.recorded(t)
	require.Len(t, destination.Members, 3)
	source := sourceQueue(closureAccount, closureDestStream)
	leader := h.leaderPod(t)
	testwait.Eventually(t, "the destination's leader "+leader+" to register the source queue "+source+", and every member to answer its meta layer current", func() bool {
		queues, err := h.queuesOf(ctx, leader)
		if _, held := queues[source]; err != nil || !held {
			return false
		}
		for _, m := range destination.Members {
			if !h.metaCurrent(ctx, m.Pod) {
				return false
			}
		}
		return true
	})
	h.cluster.AwaitMetaApplied(t)

	t.Run("a destination that still runs its source refuses", func(t *testing.T) {
		h.host.reset(nil, "")
		_, err := proveSourceClosed(ctx, h.hub, h.row, destination)
		requireRefusal(t, err, stepSourceClosure, destination.Members[0].Pod, "still runs stream "+closureDestStream+" with sources "+closureOriginStream)
	})

	t.Run("the leader's real source queue refuses where every /jsz shows no source", func(t *testing.T) {
		h.host.reset(onEveryJsz(func(doc map[string]any) bool {
			config := object(jszDetail(doc, closureAccount, closureDestStream), "config")
			if config == nil || config["sources"] == nil {
				return false
			}
			delete(config, "sources")
			return true
		}), "")
		_, err := proveSourceClosed(ctx, h.hub, h.row, destination)
		requireRefusal(t, err, stepSourceClosure, leader, fmt.Sprintf("still holds stream %s's source queue %q", closureDestStream, source))
		require.Equal(t, len(destination.Members), h.host.plantedCount(), "every member's /jsz was planted to show no source")
	})

	config := closureDestConfig()
	_, err := h.js.UpdateStream(&config)
	require.NoError(t, err, "the source's removal")
	h.cluster.AwaitMetaApplied(t)
	testwait.Eventually(t, "every member to hold no source queue and answer its meta layer current", func() bool {
		for _, m := range destination.Members {
			queues, err := h.queuesOf(ctx, m.Pod)
			if _, held := queues[source]; err != nil || held || !h.metaCurrent(ctx, m.Pod) {
				return false
			}
		}
		return true
	})

	t.Run("a removed source passes with a certificate of every reading", func(t *testing.T) {
		h.host.reset(nil, "")
		certificate, err := proveSourceClosed(ctx, h.hub, h.row, destination)
		require.NoError(t, err)
		require.Equal(t, closureDestStream, certificate.Stream)
		require.Equal(t, destination.Group, certificate.Group)
		require.Equal(t, source, certificate.SourceQueue)
		require.Equal(t, streamQueues(closureAccount, closureDestStream, destination.Group), certificate.OwnQueues)
		require.Positive(t, certificate.Boundary)
		require.Len(t, certificate.Members, len(destination.Members))
		for i, m := range destination.Members {
			reading := certificate.Members[i]
			require.Equal(t, m.Pod, reading.Pod)
			require.Equal(t, m.Name, reading.Varz.ServerName)
			require.NotEmpty(t, reading.Varz.ServerID)
			require.Equal(t, natsserver.VERSION, reading.Varz.Version, "the linked nats-server's version")
			require.False(t, reading.Varz.Start.IsZero(), "%s's start", m.Pod)
			require.Equal(t, serverIncarnation{PodUID: m.Pod + "-in-process", ContainerID: h.cluster.Servers[h.cluster.Member(m.Name)].MonitorURL()}, reading.Incarnation)
			require.LessOrEqual(t, reading.MetaCommitted, certificate.Boundary)
			require.GreaterOrEqual(t, reading.MetaApplied, certificate.Boundary)
			require.NotEmpty(t, reading.Meta.Node)
			require.NotEmpty(t, reading.Stream.Node)
			require.Len(t, reading.Stream.Peers, len(destination.Members)-1, "%s's peers in the destination's group", m.Pod)
			var queueReads []string
			varzReads := 0
			for _, request := range h.host.requestsOf(m.Pod) {
				if strings.HasPrefix(request, "/ipqueuesz") {
					queueReads = append(queueReads, request)
				}
				if request == "/varz" {
					varzReads++
				}
			}
			require.Equal(t, []string{closureQueuesRead}, queueReads, "%s's queue reads: one answer with every idle queue and no filter", m.Pod)
			require.Equal(t, 2, varzReads, "%s's /varz before and after the proof's other reads", m.Pod)
		}
	})

	first, last := destination.Members[0].Pod, destination.Members[len(destination.Members)-1].Pod
	groupRead := "/raftz?acc=%24G&group=" + url.QueryEscape(destination.Group)
	for _, row := range []struct {
		name    string
		plant   func(*closureAnswer) bool
		moved   string
		unknown bool
		names   []string
	}{
		{name: "an applied-only boundary: one member's committed index past every applied index",
			plant: onRequest(last, closureMetaRead, 0, edited(func(doc map[string]any) bool {
				var meta map[string]any
				for account := range doc {
					if group := object(doc, account, metaGroupName); group != nil {
						meta = group
					}
				}
				committed, ok := meta["committed"].(json.Number)
				n, err := committed.Int64()
				if !ok || err != nil {
					return false
				}
				meta["committed"] = json.Number(strconv.FormatInt(n+1000, 10))
				return true
			})),
			names: []string{first, "applied through", "short of"}},
		{name: "one member's queue answer missing",
			plant:   onRequest(last, closureQueuesRead, 0, answerWith(http.StatusNotFound, "")),
			unknown: true, names: []string{last, closureQueuesRead, "404"}},
		{name: "an idle answer: the stream's own queues left out",
			plant: onRequest(last, closureQueuesRead, 0, edited(func(doc map[string]any) bool {
				for _, name := range streamQueues(closureAccount, closureDestStream, destination.Group) {
					if _, ok := doc[name]; !ok {
						return false
					}
					delete(doc, name)
				}
				return true
			})),
			unknown: true, names: []string{last, "holds no queue"}},
		{name: "a filtered answer: only the names holding the source queue's text",
			plant: onRequest(last, closureQueuesRead, 0, edited(func(doc map[string]any) bool {
				for name := range doc {
					if !strings.Contains(name, "stream sources") {
						delete(doc, name)
					}
				}
				return true
			})),
			unknown: true, names: []string{last, "holds no queue"}},
		{name: "an error answer",
			plant:   onRequest(last, closureQueuesRead, 0, answerWith(http.StatusInternalServerError, "internal error")),
			unknown: true, names: []string{last, closureQueuesRead, "500"}},
		{name: "a source still in one member's running configuration",
			plant: onRequest(last, closureJszRead, 0, edited(func(doc map[string]any) bool {
				config := object(jszDetail(doc, closureAccount, closureDestStream), "config")
				if config == nil {
					return false
				}
				config["sources"] = []any{map[string]any{"name": closureOriginStream}}
				return true
			})),
			names: []string{last, "still runs stream " + closureDestStream + " with sources " + closureOriginStream}},
		{name: "a changed start between the bracketing /varz reads",
			plant: onRequest(last, "/varz", 2, edited(func(doc map[string]any) bool {
				start, ok := doc["start"].(string)
				parsed, err := time.Parse(time.RFC3339Nano, start)
				if !ok || err != nil {
					return false
				}
				doc["start"] = parsed.Add(time.Second).Format(time.RFC3339Nano)
				return true
			})),
			names: []string{last, "changed process", "start"}},
		{name: "a changed server id between the bracketing /varz reads",
			plant: onRequest(last, "/varz", 2, edited(func(doc map[string]any) bool {
				doc["server_id"] = "NCHANGEDSERVER"
				return true
			})),
			names: []string{last, "changed process", "server_id", "NCHANGEDSERVER"}},
		{name: "a renamed Raft group",
			plant: onRequest(last, closureJszRead, 0, edited(func(doc map[string]any) bool {
				detail := jszDetail(doc, closureAccount, closureDestStream)
				if detail == nil {
					return false
				}
				detail["stream_raft_group"] = "S-R3F-renamed"
				return true
			})),
			names: []string{last, `"S-R3F-renamed"`, destination.Group}},
		{name: "a renamed peer between the group's readings",
			plant: onRequest(last, groupRead, 2, edited(func(doc map[string]any) bool {
				peers := object(doc, closureAccount, destination.Group, "peers")
				ids := slices.Sorted(maps.Keys(peers))
				if len(ids) == 0 {
					return false
				}
				peer, _ := peers[ids[0]].(map[string]any)
				if peer == nil {
					return false
				}
				peer["name"] = "n9"
				return true
			})),
			names: []string{last, "changed during the proof", "n9"}},
		{name: "a changed incarnation between the bracketing reads",
			moved: last, names: []string{last, "incarnation changed"}},
		{name: "a meta layer still recovering",
			plant:   onRequest(last, closureHealthRead, 0, answerWith(http.StatusServiceUnavailable, `{"status":"unavailable","error":"JetStream is still recovering meta layer"}`)),
			unknown: true, names: []string{last, closureHealthRead, "still recovering"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.host.reset(row.plant, row.moved)
			_, err := proveSourceClosed(ctx, h.hub, h.row, destination)
			if row.unknown {
				requireUnknown(t, err, stepSourceClosure, row.names...)
			} else {
				requireRefusal(t, err, stepSourceClosure, row.names...)
			}
			require.Positive(t, h.host.plantedCount(), "the row's fault reached the proof")
		})
	}

	t.Run("a member left out of the record refuses", func(t *testing.T) {
		h.host.reset(nil, "")
		partial := closureDestination{Group: destination.Group, Members: destination.Members[:2]}
		_, err := proveSourceClosed(ctx, h.hub, h.row, partial)
		requireRefusal(t, err, stepSourceClosure, first, destination.Members[2].Name, "not the recorded")
	})
}

// onEveryJsz is a plant of edit on every member's /jsz answers.
func onEveryJsz(edit func(doc map[string]any) bool) func(*closureAnswer) bool {
	change := edited(edit)
	return func(a *closureAnswer) bool {
		return a.request == closureJszRead && change(a)
	}
}

// countingForwarder is a Forwarder that opens no port and counts each forward asked of it.
type countingForwarder struct{ forwards atomic.Int32 }

func (f *countingForwarder) Forward(context.Context, string, string, int) (string, func(), error) {
	f.forwards.Add(1)
	return "", nil, errors.New("this row's hub opens no port")
}

// TestSourceClosureReadsOnlyThroughTheInClusterIdentity: outside a cluster, operatorConfig reads
// KUBECONFIG's configuration, a person's own login, and says it is not the in-cluster one; a
// KubeHub made with it gives the source-closure proof no route, UNKNOWN naming KUBECONFIG before
// the proof asks the API server or forwards a port. Control: the same KubeHub made with the
// in-cluster configuration goes on to its first read, a forward. It fails when the proof reads
// under KUBECONFIG's identity, or operatorConfig reads that identity as the in-cluster one.
func TestSourceClosureReadsOnlyThroughTheInClusterIdentity(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	kubeconfig := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(kubeconfig, []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: personal
  cluster:
    server: https://%s
users:
- name: person
  user:
    token: a-person-s-own-login
contexts:
- name: personal
  context:
    cluster: personal
    user: person
current-context: personal
`, testport.Refused(t))), 0o600))
	t.Setenv("KUBECONFIG", kubeconfig)
	config, inCluster, err := operatorConfig()
	require.NoError(t, err)
	require.False(t, inCluster, "KUBECONFIG's configuration read as the in-cluster one")
	require.Equal(t, "a-person-s-own-login", config.BearerToken)

	row := streamset.Stream{Name: closureDestStream}
	destination := closureDestination{Group: "S-R3F-identity", Members: []closureMember{{Pod: holdtest.Pod(0), Name: "n1"}}}
	hubOver := func(inCluster bool) (Hub, *fake.Clientset, *countingForwarder) {
		client, forwarder := fake.NewClientset(), &countingForwarder{}
		return Hub{Host: KubeHub{Client: client, Namespace: DefaultNamespace, StatefulSet: DefaultStatefulSet, ConfigMap: DefaultConfigMap,
			Forward: forwarder, inCluster: inCluster}}, client, forwarder
	}

	hub, client, forwarder := hubOver(inCluster)
	_, err = proveSourceClosed(rowContext(t), hub, row, destination)
	requireUnknown(t, err, stepSourceClosure, "no read route", "KUBECONFIG")
	require.Zero(t, forwarder.forwards.Load(), "the proof forwarded a port under KUBECONFIG's identity")
	require.Empty(t, client.Actions(), "the proof asked the API server under KUBECONFIG's identity")

	hub, _, forwarder = hubOver(true)
	_, err = proveSourceClosed(rowContext(t), hub, row, destination)
	requireUnknown(t, err, stepSourceClosure, holdtest.Pod(0)+"'s monitoring port")
	require.EqualValues(t, 1, forwarder.forwards.Load(), "control: the in-cluster KubeHub goes on to its first read")
}

// TestKubeHubIncarnation: KubeHub reads a server's incarnation from its pod, with the get on the
// hub's pods: the pod's UID and its nats container's id and restart count, whatever container runs
// beside it. A pod it cannot read, a nats container that is not running or reports no container
// id, and a pod with no status of its nats container are each its error, never an incarnation. It
// fails when the read takes another container's id or restarts, or reads an unstarted container as
// an incarnation.
func TestKubeHubIncarnation(t *testing.T) {
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}
	sidecar := corev1.ContainerStatus{Name: "reloader", ContainerID: "containerd://reloader", RestartCount: 9, State: running}
	pod := func(statuses ...corev1.ContainerStatus) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: holdtest.Pod(1), Namespace: DefaultNamespace, UID: "uid-7"},
			Status: corev1.PodStatus{ContainerStatuses: statuses}}
	}
	for _, row := range []struct {
		name  string
		pod   *corev1.Pod
		want  serverIncarnation
		error string
	}{
		{name: "the nats container's id and restarts, beside a sidecar",
			pod:  pod(sidecar, corev1.ContainerStatus{Name: natsContainer, ContainerID: "containerd://nats", RestartCount: 2, State: running}),
			want: serverIncarnation{PodUID: "uid-7", ContainerID: "containerd://nats", RestartCount: 2}},
		{name: "a nats container that has not started",
			pod:   pod(corev1.ContainerStatus{Name: natsContainer, State: waiting}),
			error: "is not running with a container id"},
		{name: "a running nats container with no container id",
			pod:   pod(corev1.ContainerStatus{Name: natsContainer, State: running}),
			error: "is not running with a container id"},
		{name: "no status of the nats container",
			pod:   pod(sidecar),
			error: "no status of its nats container"},
		{name: "no pod",
			error: "read pod " + DefaultNamespace + "/" + holdtest.Pod(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := fake.NewClientset()
			if row.pod != nil {
				client = fake.NewClientset(row.pod)
			}
			got, err := KubeHub{Client: client, Namespace: DefaultNamespace}.incarnation(t.Context(), holdtest.Pod(1))
			if row.error != "" {
				require.ErrorContains(t, err, row.error)
				require.Zero(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.want, got)
		})
	}
}
