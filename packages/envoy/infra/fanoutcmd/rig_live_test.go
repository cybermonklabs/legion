//go:build natslive

package fanoutcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const (
	messageText = "the text that no output holds"
	logID       = "log.one"
	mailboxID   = "mail.one"
	subject     = "notifications.envoy.issue.one"
	notesStream = "KV_" + native.FanoutBucket
	stepDowns   = "$JS.API.STREAM.LEADER.STEPDOWN."
	byDay       = "2026-12-30T10:00:00Z"
	byNight     = "2026-12-30T04:00:00Z"

	operatorsToken, moversToken = "operators-token", "movers-token"
)

// kubeAPI is the Kubernetes API of one namespace: its StatefulSets and its one ConfigMap. between is another
// writer's change, which lands once, between the command's next read and its write.
type kubeAPI struct {
	namespace    string
	mu           sync.Mutex
	statefulSets map[string]int32
	version      int
	data         map[string]string
	written      []map[string]string
	between      func(data map[string]string)
}

func (k *kubeAPI) set(data map[string]string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.version++
	k.data, k.written, k.between = data, nil, nil
}

func (k *kubeAPI) record() (data map[string]string, written []map[string]string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return maps.Clone(k.data), slices.Clone(k.written)
}

func (k *kubeAPI) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	refuse := func(code int, reason metav1.StatusReason) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Reason: reason, Message: string(reason), Code: int32(code)})
	}
	if name, is := strings.CutPrefix(request.URL.Path, "/apis/apps/v1/namespaces/"+k.namespace+"/statefulsets/"); is {
		replicas, declared := k.statefulSets[name]
		if !declared {
			refuse(http.StatusNotFound, metav1.StatusReasonNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(appsv1.StatefulSet{TypeMeta: metav1.TypeMeta{Kind: "StatefulSet", APIVersion: "apps/v1"}, Spec: appsv1.StatefulSetSpec{Replicas: &replicas}})
		return
	}
	if k.data == nil || request.URL.Path != "/api/v1/namespaces/"+k.namespace+"/configmaps/"+topology.LackingServers {
		refuse(http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	}
	if request.Method == http.MethodPut {
		var sent corev1.ConfigMap
		body, err := io.ReadAll(request.Body)
		if err == nil {
			err = runtime.DecodeInto(scheme.Codecs.UniversalDeserializer(), body, &sent)
		}
		if err != nil {
			refuse(http.StatusBadRequest, metav1.StatusReasonBadRequest)
			return
		}
		if k.between != nil {
			k.between(k.data)
			k.between = nil
			k.version++
		}
		if sent.ResourceVersion != strconv.Itoa(k.version) {
			refuse(http.StatusConflict, metav1.StatusReasonConflict)
			return
		}
		k.version++
		k.data = maps.Clone(sent.Data)
		if k.data == nil {
			k.data = map[string]string{}
		}
		k.written = append(k.written, maps.Clone(k.data))
	}
	_ = json.NewEncoder(w).Encode(corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{Kind: "ConfigMap", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: topology.LackingServers, Namespace: k.namespace, ResourceVersion: strconv.Itoa(k.version)},
		Data:       k.data,
	})
}

// rig is a hub with one or two sets of three servers, or with one server that stands alone, where the operator
// signs in with its released grant. On the second set it has the grant of the layout native, and the login
// stepdown moves the leads.
// Each set has the namespace of its own name. kube is that of the log's set, and mailKube that of the
// mailboxes' set where it is another.
type rig struct {
	kube     *kubeAPI
	mailKube *kubeAPI
	clusters []*testnats.Cluster
	env      map[string]string
	args     []string
}

func quoted(subjects []string) string {
	var list []string
	for _, subject := range subjects {
		list = append(list, strconv.Quote(subject))
	}
	return "[ " + strings.Join(list, ", ") + " ]"
}

func user(name, token string, grant natsgrant.Permissions) string {
	return fmt.Sprintf("	{ user: %q, password: %q, permissions: { publish: { allow: %s, deny: %s }, subscribe: { allow: %s } } }\n",
		name, token, quoted(grant.Publish), quoted(grant.PublishDeny), quoted(grant.Subscribe))
}

func logins(users ...string) string {
	return fmt.Sprintf(`
no_auth_user: admin
authorization { users: [
	{ user: admin, password: admin }
%s] }
`, strings.Join(users, ""))
}

func fileOf(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

// startLoneRig starts a hub outside Kubernetes whose one server stands alone.
func startLoneRig(t *testing.T, name string) *rig {
	t.Helper()
	operator := user(natscred.ServiceUser, operatorsToken, natsgrant.Operator(natsgrant.OperatorPhaseReleased))
	server, url := testnats.StartConfig(t, fmt.Sprintf("server_name: %q\njetstream {}\n", name)+logins(operator), nil, true)
	r := &rig{
		clusters: []*testnats.Cluster{{Servers: []*testnats.Server{server}}},
		env:      map[string]string{logURLsSetting: url},
		args:     []string{"--token-file", fileOf(t, operatorsToken)},
	}
	r.createStores(t)
	return r.outsideKubernetes(name)
}

// outsideKubernetes is the hub of r for runs that name its servers and no Kubernetes.
func (r *rig) outsideKubernetes(servers ...string) *rig {
	return &rig{clusters: r.clusters, env: r.env, args: []string{r.args[0], r.args[1], "--servers", strings.Join(servers, ",")}}
}

// behindOn is the hub of r, which has one set of servers, for a run whose reads of slice's note are answered by a
// server that has no such note: times reads, after the first pass of them.
func (r *rig) behindOn(t *testing.T, slice, pass, times int) *rig {
	t.Helper()
	const direct = "$JS.API.DIRECT.GET." + notesStream + "."
	return r.misdirected(t, direct+noteSubject(slice), direct+noteSubject(native.FanoutSlices), pass, times)
}

// lostToLeader is the hub of r, which has one set of servers, for a run to which the leader says of slice that it
// has no such note.
func (r *rig) lostToLeader(t *testing.T, slice int) *rig {
	t.Helper()
	return r.misdirected(t, noteSubject(slice), noteSubject(native.FanoutSlices), 0, math.MaxInt)
}

func (r *rig) misdirected(t *testing.T, subject, target string, pass, times int) *rig {
	t.Helper()
	url, _, _ := strings.Cut(r.env[logURLsSetting], ",")
	relay := testnats.StartUnansweredRelayOn(t, url, subject)
	relay.Misdirect(pass, times, target)
	t.Cleanup(func() { require.Greater(t, relay.Sent(), pass, "no request on %s went astray", subject) })
	astray := *r
	astray.env = map[string]string{logURLsSetting: relay.URL()}
	return &astray
}

func startRig(t *testing.T, statefulSets ...string) *rig {
	t.Helper()
	r := &rig{}
	namespaces := http.NewServeMux()
	for _, name := range statefulSets {
		kube := &kubeAPI{namespace: name, data: map[string]string{}, statefulSets: map[string]int32{"lone": 1, name: 3}}
		namespaces.Handle("/api/v1/namespaces/"+name+"/", kube)
		namespaces.Handle("/apis/apps/v1/namespaces/"+name+"/", kube)
		grant, mover := natsgrant.Operator(natsgrant.OperatorPhaseReleased), ""
		if r.kube == nil {
			r.kube = kube
		} else {
			r.mailKube = kube
			grant, mover = natslayout.OperatorAtNative(), user(natscred.StepDownUser, moversToken, natsgrant.StepDown())
		}
		r.clusters = append(r.clusters, testnats.StartStatefulSetCluster(t, name, 3, logins(user(natscred.ServiceUser, operatorsToken, grant), mover)))
	}
	r.createStores(t)

	api := httptest.NewServer(namespaces)
	t.Cleanup(api.Close)
	kubeconfig := fileOf(t, fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"hub",
"clusters":[{"name":"hub","cluster":{"server":%q}}],"users":[{"name":"operator","user":{"token":"x"}}],
"contexts":[{"name":"hub","context":{"cluster":"hub","user":"operator"}}]}`, api.URL))
	r.args = []string{"--token-file", fileOf(t, operatorsToken), "--kubeconfig", kubeconfig, "--namespace", statefulSets[0], "--statefulset", statefulSets[0]}
	r.env = map[string]string{logURLsSetting: r.clusters[0].URL()}
	if len(statefulSets) == 2 {
		r.args = append(r.args, "--native-namespace", statefulSets[1], "--native-statefulset", statefulSets[1], "--native-stepdown-token-file", fileOf(t, moversToken))
		r.env[nativeURLsSetting] = r.clusters[1].URL()
	}
	return r
}

func (r *rig) createStores(t *testing.T) {
	t.Helper()
	log, mail := r.on(bus.Stream), r.on(native.MailboxStream)
	log.CreateStream(t, nats.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.envoy.issue.>", native.SessionListPrefix + ">"}, Replicas: len(log.Servers),
		Metadata: map[string]string{bus.StreamIDMetadataKey: "log"},
	})
	mail.CreateStream(t, nats.StreamConfig{Name: native.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.>"}, Replicas: len(mail.Servers)})
	conn := testnats.Connect(t, mail.Servers[0].URL())
	defer conn.Close()
	mail.CreateKeyValue(t, conn, &nats.KeyValueConfig{Bucket: native.FanoutBucket, Replicas: len(mail.Servers)})
}

func (r *rig) on(stream string) *testnats.Cluster {
	if stream == bus.Stream {
		return r.clusters[0]
	}
	return r.clusters[len(r.clusters)-1]
}

func (r *rig) jetStream(t *testing.T, stream string) nats.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, r.on(stream).URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return js
}

// store publishes msg, waits until every server has it and returns its number and stored time.
func (r *rig) store(t *testing.T, stream string, msg *nats.Msg) (seq, storedAt uint64) {
	t.Helper()
	js := r.jetStream(t, stream)
	ack, err := js.PublishMsg(msg)
	require.NoError(t, err)
	r.on(stream).AwaitStreamStored(t, "$G", stream, len(r.on(stream).Servers), ack.Sequence)
	stored, err := js.GetMsg(stream, ack.Sequence)
	require.NoError(t, err)
	return ack.Sequence, uint64(stored.Time.UnixMilli())
}

func envelope(msgID string) []byte {
	return fmt.Appendf(nil, `{"event_id":"e","source":"agent","source_event_id":"e","topic":"notifications.envoy.issue.one","dedupe_key":"e","issued_at":1,"payload_summary":%q,"trace_id":"t","sender":{"session_id":"ses_1"}}`, msgID+" "+messageText)
}

func digestOf(t *testing.T, msgID string) string {
	t.Helper()
	digest, err := native.ComputePublicationDigest("ses_1", native.MsgIDPublicationID(msgID), subject)
	require.NoError(t, err)
	return digest.String()
}

func (r *rig) message(t *testing.T, msgID string) native.FanoutSign {
	t.Helper()
	seq, storedAt := r.store(t, bus.Stream, &nats.Msg{Subject: subject, Header: nats.Header{native.HeaderNatsMsgID: {msgID}}, Data: envelope(msgID)})
	return native.FanoutSign{Store: logID, Bucket: "bucket", Seq: seq, PublicationDigest: digestOf(t, msgID), StoredAt: storedAt}
}

func (r *rig) listEntry(t *testing.T, writeID string) native.FanoutSign {
	t.Helper()
	seq, storedAt := r.store(t, bus.Stream, &nats.Msg{Subject: native.SessionListPrefix + "ses_1", Header: nats.Header{"Envoy-List-Write": {writeID}}, Data: []byte(`{}`)})
	return native.FanoutSign{Store: logID, Bucket: "bucket", Seq: seq, WriteID: writeID, StoredAt: storedAt}
}

// place stores three messages and notes the stretch above the first of them.
func (r *rig) place(t *testing.T, msgID string) native.FanoutSign {
	t.Helper()
	start, second, last := r.message(t, msgID+" 1"), r.message(t, msgID+" 2"), r.message(t, msgID+" 3")
	sum := signkey.Sum(0)
	for _, read := range []native.FanoutSign{second, last} {
		sum = sum.With(read.Seq, int64(read.StoredAt)*1e6)
	}
	return native.FanoutSign{Store: logID, Bucket: "bucket", Seq: last.Seq, StoredAt: last.StoredAt, LookSum: sum.String(), LookSeq: start.Seq, LookAt: start.StoredAt}
}

func (r *rig) mail(t *testing.T, msgID string) (sign native.FanoutSign, body []byte) {
	t.Helper()
	header, err := native.CopyHeader{
		MailboxID: mailboxID, LogSeq: 1, LogID: logID, ListSeq: 1, MessageID: digestOf(t, msgID), Kind: native.SessionMailCopyKindMessage, LogTime: 1,
	}.Encode()
	require.NoError(t, err)
	body, err = native.CopyBody{FirstAt: 1, PublicationDigest: digestOf(t, msgID), Publisher: "agent", OriginSubject: subject, Body: string(envelope(msgID))}.Encode(native.SessionMailCopyKindMessage)
	require.NoError(t, err)
	seq, storedAt := r.store(t, native.MailboxStream, &nats.Msg{Subject: native.SessionMailboxPrefix + "ses_1", Header: header, Data: body})
	return native.FanoutSign{Store: mailboxID, Bucket: "bucket", Seq: seq, PublicationDigest: digestOf(t, msgID), StoredAt: storedAt}, body
}

func noteSubject(slice int) string {
	return fmt.Sprintf("$KV.%s.sign.%d", native.FanoutBucket, slice)
}

func (r *rig) note(t *testing.T, slice int, sign native.FanoutSign) (revision uint64) {
	t.Helper()
	value, err := sign.Encode()
	require.NoError(t, err)
	revision, _ = r.store(t, notesStream, &nats.Msg{Subject: noteSubject(slice), Data: value})
	return revision
}

func (r *rig) endNote(t *testing.T, slice int) {
	t.Helper()
	r.store(t, notesStream, &nats.Msg{Subject: noteSubject(slice), Header: nats.Header{"KV-Operation": {"DEL"}}})
}

// standing gives the revision of the note of slice, and 0 where none stands.
func (r *rig) standing(t *testing.T, slice int) uint64 {
	t.Helper()
	stored, err := r.jetStream(t, notesStream).GetLastMsg(notesStream, noteSubject(slice))
	require.NoError(t, err)
	if stored.Header.Get("KV-Operation") != "" {
		return 0
	}
	return stored.Sequence
}

func (r *rig) leader(t *testing.T, stream string) string {
	t.Helper()
	r.on(stream).AwaitAgreedStreamLeader(t, stream)
	info, err := r.jetStream(t, stream).StreamInfo(stream)
	require.NoError(t, err)
	return info.Cluster.Leader
}

// awaitLead waits until stream has a leader again after a server went away.
func (r *rig) awaitLead(t *testing.T, stream string) {
	t.Helper()
	js := r.jetStream(t, stream)
	testwait.Until(t, stream+" to have a leader", func() (error, bool) {
		_, err := js.StreamInfo(stream, nats.MaxWait(time.Second))
		return err, err == nil
	})
}

// outcome is what a run printed, and by stream the servers that it asked to lead, in each set of servers.
type outcome struct {
	code           int
	stdout, stderr string
	asked          []map[string][]string
}

type actingOutput struct {
	bytes.Buffer
	at  string
	act func()
}

func (o *actingOutput) Write(p []byte) (int, error) {
	if o.act != nil && bytes.Contains(p, []byte(o.at)) {
		act := o.act
		o.act = nil
		act()
	}
	return o.Buffer.Write(p)
}

func (r *rig) run(t *testing.T, now string, args ...string) outcome {
	t.Helper()
	return r.runActing(t, "", nil, now, args...)
}

// runActing calls act once, as the command prints the first line that holds at.
func (r *rig) runActing(t *testing.T, atLine string, act func(interrupt func()), now string, args ...string) outcome {
	t.Helper()
	var asks []*nats.Subscription
	for _, cluster := range r.clusters {
		watch := testnats.Connect(t, cluster.URL())
		defer watch.Close()
		sub, err := watch.SubscribeSync(stepDowns + ">")
		require.NoError(t, err)
		require.NoError(t, watch.Flush())
		cluster.AwaitInterest(t, stepDowns+"X")
		asks = append(asks, sub)
	}
	ctx, interrupt := context.WithCancel(testwait.Context(t))
	defer interrupt()
	stdout, stderr := actingOutput{at: atLine}, bytes.Buffer{}
	if act != nil {
		stdout.act = func() { act(interrupt) }
	}
	var got outcome
	got.code = sign(ctx, append(slices.Clone(r.args), args...), func(name string) string { return r.env[name] }, func() time.Time { return at(t, now) }, &stdout, &stderr)
	got.stdout, got.stderr = stdout.String(), stderr.String()
	t.Logf("exit %d\n%s%s", got.code, got.stdout, got.stderr)
	require.NotContains(t, got.stdout+got.stderr, messageText)
	for _, sub := range asks {
		asked := map[string][]string{}
		for {
			ask, err := sub.NextMsg(200 * time.Millisecond)
			if err != nil {
				break
			}
			var request struct {
				Placement struct{ Preferred string }
			}
			require.NoError(t, json.Unmarshal(ask.Data, &request))
			stream := strings.TrimPrefix(ask.Subject, stepDowns)
			if !slices.Contains(asked[stream], request.Placement.Preferred) {
				asked[stream] = append(asked[stream], request.Placement.Preferred)
			}
		}
		got.asked = append(got.asked, asked)
	}
	return got
}
