package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const servingIdentity = "first-serving"

const servingListenerToken = "dispatch-test-account-token"

const servingTransfersStream = "KV_" + native.TransfersBucket

var servingClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

type servingBuild int

const (
	noCatchup servingBuild = iota
	shippedCatchup
	nativeCatchup
)

func (b servingBuild) binary(t *testing.T) (path string, environ []string) {
	t.Helper()
	command := cmdtest.Command{Name: "envoy-catchup", Dir: "../../../cmd/catchup"}
	if b == nativeCatchup {
		command.Flags = []string{"-tags", "natslive"}
		environ = []string{"ENVOY_CATCHUP_TEST_HISTORY=native"}
	}
	return cmdtest.BuildCommand(t, command), environ
}

const servingNoListener = "http://127.0.0.1:1"

type servingRig struct {
	cluster  *testnats.CatchupCluster
	dispatch testnats.CatchupUser
	catchup  *cmdtest.Process
	writer   *catchuptest.Writer
	recorder *removalRecorder
	listener *listenertest.Listener
	follows  *followRoute
	unfollow string
}

func startServingRig(t *testing.T, options servingOptions) *servingRig {
	t.Helper()
	started := time.Now()
	var listener *listenertest.Listener
	if !options.noListener {
		listener = startServingListener(t)
	}
	var cluster *testnats.CatchupCluster
	var process *cmdtest.Process
	if options.build == noCatchup {
		cluster = catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
			ResponseThreshold:  time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
			DispatchIdentities: []string{servingIdentity},
		})
	} else {
		binary, environ := options.build.binary(t)
		program := catchuptest.StartProgram(t, binary, []string{servingIdentity}, options.sessions, environ...)
		cluster, process = program.Cluster, program.Process
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("catch-up's output:\n%s", process.Output.String())
			}
		})
	}
	rig := newServingRig(t, cluster.URLs()[0], cluster.Dispatch(t, servingIdentity), listener)
	rig.cluster, rig.catchup, rig.writer = cluster, process, catchuptest.NewWriter(t, cluster)
	t.Logf("the servers took %s to start", time.Since(started).Round(time.Millisecond))
	return rig
}

func startServingRigOn(t *testing.T, natsURL string, dispatch testnats.CatchupUser) *servingRig {
	t.Helper()
	return newServingRig(t, natsURL, dispatch, startServingListener(t))
}

func startServingListener(t *testing.T) *listenertest.Listener {
	t.Helper()
	_, natsURL := testnats.Start(t)
	return listenertest.Start(t, listenertest.Options{NATSURL: natsURL, MachineID: "first-serving-listener", Token: servingListenerToken})
}

func newServingRig(t *testing.T, natsURL string, dispatch testnats.CatchupUser, listener *listenertest.Listener) *servingRig {
	t.Helper()
	unfollow, err := listenerwire.CatchupDispatchUnfollowSubject(servingIdentity)
	require.NoError(t, err)
	if dispatch.InboxPrefix == "" {
		dispatch.InboxPrefix, err = listenerwire.CatchupDispatchReplyPrefix(servingIdentity)
		require.NoError(t, err)
	}
	target := servingNoListener
	if listener != nil {
		listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
		target = listener.URL
	}
	return &servingRig{
		dispatch: dispatch, unfollow: unfollow, listener: listener,
		recorder: startRemovalRecorder(t, natsURL, servingIdentity),
		follows:  startFollowRoute(t, target),
	}
}

func (r *servingRig) stopCatchup(t *testing.T) {
	t.Helper()
	r.catchup.Terminate(t)
	r.catchup.WaitExit(t, "SIGTERM")
	operator := r.cluster.Connect(t, 0, r.cluster.Operator)
	testwait.Until(t, "the member Dispatch uses to hold no catch-up endpoint", func() (string, bool) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := operator.RequestWithContext(ctx, r.unfollow, nil)
		if err == nil {
			return "an endpoint answered", false
		}
		return err.Error(), errors.Is(err, nats.ErrNoResponders)
	})
}

func (r *servingRig) startCatchup(t *testing.T) {
	t.Helper()
	catchuptest.FanoutOwned(t, r.cluster)
	cmd := exec.Command(r.catchup.Cmd.Path)
	cmd.Env = r.catchup.Cmd.Env
	r.catchup = cmdtest.Start(t, "envoy-catchup", cmd)
	r.catchup.WaitForOutput(t, `"msg":"catch-up started"`)
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, r.unfollow)
}

func (r *servingRig) signalCatchup(t *testing.T, signal syscall.Signal) {
	t.Helper()
	require.NoError(t, r.catchup.Cmd.Process.Signal(signal))
}

func (r *servingRig) operatorJetStream(t *testing.T) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(r.cluster.Connect(t, 0, r.cluster.Operator), testnats.RequestTimeout(t))
	require.NoError(t, err)
	return js
}

func (r *servingRig) deleteTransfers(t *testing.T) {
	t.Helper()
	require.NoError(t, r.operatorJetStream(t).DeleteStream(testnats.Context(t), servingTransfersStream))
}

func (r *servingRig) createTransfers(t *testing.T) time.Time {
	t.Helper()
	js := r.operatorJetStream(t)
	_, err := js.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: native.TransfersBucket, Replicas: 3})
	require.NoError(t, err)
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, servingTransfersStream)
	stream, err := js.Stream(testnats.Context(t), servingTransfersStream)
	require.NoError(t, err)
	return stream.CachedInfo().Created
}

func (r *servingRig) transfer(t *testing.T, session string, state native.TransferState) {
	t.Helper()
	r.writer.Transfer(servingTransfer(session, state))
}

func servingTransfer(session string, state native.TransferState) native.Transfer {
	transfer := native.Transfer{
		State: state, SessionID: session, TransferID: strings.Repeat("1", 32), SourceStream: strings.Repeat("2", 64),
		Profile: native.TransferProfile{Name: native.TransferProfileNative, Version: strings.Repeat("3", 64)},
	}
	switch state {
	case native.TransferOpen, native.TransferActivated:
		transfer.RoleCut = "cut"
		fallthrough
	case native.TransferCommitted:
		transfer.Commit = &native.TransferCommit{
			Start: 1, Topics: []string{},
			Transition: native.TransitionIdentity{Place: 1, Link: strings.Repeat("4", 64), At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		}
	}
	return transfer
}

func servingContext(t *testing.T, session string, projects ...string) testnats.SessionContext {
	t.Helper()
	return testnats.SessionContext{SessionID: session, ContextID: catchuptest.ContextID(t, session, projects...)}
}

func (r *servingRig) register(t *testing.T, at testnats.SessionContext, projects []string, topics ...string) {
	t.Helper()
	conn := r.cluster.Connect(t, 0, r.cluster.Session(t, at.SessionID, at.ContextID))
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRegister), at.SessionID, at.ContextID)
	require.NoError(t, err)
	request := listenerwire.CatchupRegisterRequest{
		RequestID: id.New(), Change: id.New(), Scope: native.ProjectScopePerson, Projects: projects, Topics: append([]string{}, topics...),
	}
	const rounds = 6
	var last []byte
	for range rounds {
		body, err := listenerwire.EncodeCatchup(request)
		require.NoError(t, err)
		msg, err := conn.RequestWithContext(testnats.Context(t), subject, body)
		require.NoError(t, err)
		last = msg.Data
		if registered, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](msg.Data); err == nil {
			require.NotZero(t, registered.Commit.Seq)
			return
		}
		request.RequestID = id.New()
		if challenge, err := native.DecodeContextChallenge(msg.Data); err == nil {
			request.Change = id.New()
			request.Acknowledges = &challenge.Challenge
		}
	}
	t.Fatalf("catch-up did not register %s in %d rounds; its last answer is %s", at.SessionID, rounds, last)
}

func (r *servingRig) follow(t *testing.T, at testnats.SessionContext, topics ...string) {
	t.Helper()
	conn := r.cluster.Connect(t, 0, r.cluster.Session(t, at.SessionID, at.ContextID))
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbFollow), at.SessionID, at.ContextID)
	require.NoError(t, err)
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupFollowRequest{RequestID: id.New(), Change: id.New(), Topics: topics})
	require.NoError(t, err)
	msg, err := conn.RequestWithContext(testnats.Context(t), subject, body)
	require.NoError(t, err)
	require.True(t, r.holds(t, at, topics[0]), "catch-up answered the follow of %v with %s", topics, msg.Data)
}

func (r *servingRig) holds(t *testing.T, at testnats.SessionContext, topic string) bool {
	t.Helper()
	head := r.writer.Head(at.SessionID, at.ContextID)
	require.NotNil(t, head.Value, "the head key of %s holds no registration", at.SessionID)
	return slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool {
		digest, err := native.TopicDigest(form)
		require.NoError(t, err)
		return slices.Contains(head.Value.Follows, digest)
	})
}

func (r *servingRig) callListener(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(testwait.Context(t), method, r.listener.URL+path, bytes.NewReader(encoded))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+servingListenerToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := servingClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, answer
}

func (r *servingRig) heartbeat(t *testing.T, session string, topics ...string) {
	t.Helper()
	testwait.Until(t, "the listener to register "+session, func() (string, bool) {
		status, answer := r.callListener(t, http.MethodPost, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
			SessionID: session, Topics: append([]string{}, topics...), Capabilities: []string{}, SelfSubscribed: true,
			Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-" + session},
		})
		require.True(t, status == http.StatusOK || status == http.StatusServiceUnavailable, "the registration of %s answered %d %s", session, status, answer)
		return string(answer), status == http.StatusOK
	})
}

func (r *servingRig) lapse(t *testing.T, session string, topics ...string) {
	t.Helper()
	status, answer := r.callListener(t, http.MethodPost, "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{SessionID: session, Topics: topics})
	require.Equal(t, http.StatusOK, status, "%s", answer)
}

func (r *servingRig) legacyTopics(t *testing.T, session string) []string {
	t.Helper()
	status, answer := r.callListener(t, http.MethodGet, "/v1/interests/"+url.PathEscape(session), nil)
	if status == http.StatusNotFound {
		return nil
	}
	require.Equal(t, http.StatusOK, status, "%s", answer)
	var interest listenerwire.Interest
	require.NoError(t, json.Unmarshal(answer, &interest))
	return slices.DeleteFunc(interest.Topics, func(topic string) bool { return topic == contracts.LegacyAgentSubject(session) })
}

type followRoute struct {
	url string

	mu       sync.Mutex
	removals int
	before   func(ctx context.Context) (status int)
}

func startFollowRoute(t *testing.T, listener string) *followRoute {
	t.Helper()
	target, err := url.Parse(listener)
	require.NoError(t, err)
	forward := httputil.NewSingleHostReverseProxy(target)
	route := &followRoute{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/interests/unsubscribe" {
			route.mu.Lock()
			route.removals++
			before := route.before
			route.mu.Unlock()
			if before != nil {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				if status := before(r.Context()); status != 0 {
					w.WriteHeader(status)
					return
				}
			}
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	route.url = server.URL
	return route
}

func (f *followRoute) answering(before func(ctx context.Context) (status int)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.before = before
}

func (f *followRoute) refusing(refuse bool) {
	if !refuse {
		f.answering(nil)
		return
	}
	f.answering(func(context.Context) int { return http.StatusServiceUnavailable })
}

func (f *followRoute) asked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.removals
}
