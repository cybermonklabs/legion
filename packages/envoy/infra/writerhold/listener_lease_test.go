package writerhold

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	leaseSession      = "ses_holdlease"
	leaseSessionToken = "holdlease-session-token"
	leaseAPIToken     = "holdlease-api-token"

	listenerReadyLine   = `"msg":"envoy-listener ready (NATS connected)"`
	leaseTakenLine      = `"msg":"listener lease acquired"`
	receivingLine       = `"msg":"durable receiving"`
	receivingUnleased   = `"lease":"unavailable"`
	leaseReleasedLine   = `"msg":"listener lease released: the receive connection is down"`
	leaseLapsedLine     = `"msg":"listener lease lapsed: its renewals failed for the lease's validity"`
	deliversWithoutLine = "delivering without a lease"

	// The bus package writes this line through slog's default handler, as text with no msg key.
	refusedAtStartLine = "envoy nats credential refused at start; trying again"
)

// leaseRig is a held stack with real listener processes of one machine and one session of it. The
// session holds its connection only while a test sends to it, so that during `hold set` the
// listeners alone connect again.
type leaseRig struct {
	*heldStack
	key        *ecdsa.PrivateKey
	credential string
}

func newLeaseRig(t *testing.T) *leaseRig {
	t.Helper()
	key, err := proof.NewKey()
	require.NoError(t, err)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	require.NoError(t, err)
	h := newHeldStackWith(t, holdtest.Options{Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) {
		if token != leaseSessionToken {
			return oauthwire.Introspection{}, nil
		}
		return oauthwire.Introspection{
			Active: true, Session: leaseSession, Person: "person@example.com",
			ClientID: oauthwire.ExchangeClientID, ProjectScope: oauthwire.ProjectScopePerson,
			Thumbprint: thumbprint, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(oauthwire.MaxValidFor / time.Second)),
		}, nil
	}})
	h.seedProtectedStreams()

	// A listener waits at its start until the selection bucket, which the seed leaves empty, holds its
	// marker. Only the operator may write the marker, and only in a hold.
	setup := h.prepared(holdrecord.WorkflowStreamsUpdate)
	h.heldWithoutTheSteps(setup)
	operator, err := h.s.ConnectOperator(t.Context())
	require.NoError(t, err)
	_, err = consumernames.NewKVStore(bus.ConnRequester{Conn: operator}).WriteSentinel(testwait.Context(t), consumernames.StoreState{}, 0)
	require.NoError(t, err, "write the selection bucket's marker")
	operator.Close()
	h.s.Release(t, setup)

	account := "system:serviceaccount:holdtest:listener-" + holdtest.ListenerMachines[0]
	token := holdtest.PlatformToken(account, []string{holdtest.ProbeAudience}, time.Now().Add(time.Hour))
	h.s.AdmitToken(token, account)
	credential := filepath.Join(t.TempDir(), "service-token")
	require.NoError(t, os.WriteFile(credential, []byte(token), 0o600))
	return &leaseRig{heldStack: h, key: key, credential: credential}
}

// startListener starts a listener process of the machine, and logs its lease lines when the test
// ends, or its whole output when the test failed.
func (r *leaseRig) startListener(name string) *listenertest.Listener {
	r.t.Helper()
	l := listenertest.Start(r.t, listenertest.Options{
		NATSURL: r.s.Cluster.URL(), MachineID: holdtest.ListenerMachines[0], Token: leaseAPIToken, Unprovisioned: true,
		Env: []string{bus.ServiceTokenFileEnvVar + "=" + r.credential, bus.AllowRemoteEnvVar + "=1",
			bus.ReplicasEnvVar + "=3", bus.StreamsOperatorMadeEnvVar + "=1"},
	})
	r.t.Cleanup(func() {
		if r.t.Failed() {
			r.t.Logf("%s:\n%s", name, l.Output.String())
			return
		}
		for line := range strings.SplitSeq(l.Output.String(), "\n") {
			for _, part := range []string{"listener lease", receivingLine, refusedAtStartLine, deliversWithoutLine} {
				if strings.Contains(line, part) {
					r.t.Logf("%s: %s", name, line)
					break
				}
			}
		}
	})
	return l
}

// deliver sends message to the session through l and waits until the session's own connection
// receives it, a redelivered earlier message passed over.
func (r *leaseRig) deliver(l *listenertest.Listener, epoch, message string) {
	r.t.Helper()
	conn, err := r.s.Connect(r.s.Cluster.URL(), nats.Name("the session"), nats.Token(leaseSessionToken),
		nats.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
			signed, err := cipherclient.ConnectionProof(r.key, leaseSessionToken, string(nonce))
			return []byte(signed), err
		}))
	require.NoError(r.t, err, "connect the session")
	defer conn.Close()
	standin := listenertest.StartStandIn(r.t, conn, leaseSession, listenertest.Done)
	defer standin.Close()
	r.s.Cluster.AwaitInterest(r.t, bus.DeliverSubject(leaseSession))

	l.WaitForOutput(r.t, listenerReadyLine)
	r.post(l, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: leaseSession, Dir: "/holdlease", Topics: []string{}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: epoch},
	})
	r.post(l, "/v1/messages/send", listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{Message: message}, TargetSession: leaseSession,
	})
	for {
		if frame := standin.Next(r.t); bytes.Contains(frame.Msg.Data, []byte(message)) {
			break
		}
	}
	require.NoError(r.t, standin.Flush(testwait.Context(r.t)), "send the session's answer")
}

// post sends body to l until l takes it: a listener answers 503 while a store that it reads has no
// leader, as after the servers' restarts.
func (r *leaseRig) post(l *listenertest.Listener, path string, body any) {
	r.t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(r.t, err)
	ctx := testwait.ReadingContext(r.t)
	testwait.Until(r.t, "the listener to take "+path, func() (string, bool) {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, l.URL+path, bytes.NewReader(raw))
		if err != nil {
			return err.Error(), false
		}
		request.Header.Set("Authorization", "Bearer "+leaseAPIToken)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err.Error(), false
		}
		defer func() { _ = response.Body.Close() }()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			return err.Error(), false
		}
		return response.Status + ": " + string(answer), response.StatusCode == http.StatusOK
	})
}

func receivingTerms(l *listenertest.Listener) []string {
	var terms []string
	for line := range strings.SplitSeq(l.Output.String(), "\n") {
		if strings.Contains(line, receivingLine) {
			terms = append(terms, line)
		}
	}
	return terms
}

// A hold ends the delivery of a running listener, and its release starts one delivery again. Two
// listener processes of one machine run: the first holds the machine's lease and delivers a message
// to a session before the hold. `hold set` then ends its term, and a second listener that starts
// during the hold is refused at its connect and receives nothing. After `hold release` exactly one
// of the two takes the lease, and delivers a second message to the session. Neither ever receives
// without the lease. It fails when the auth service admits a listener during the hold.
func TestHoldStopsAListenersLeaseAndOneListenerDeliversAfterTheRelease(t *testing.T) {
	r := newLeaseRig(t)
	first := r.startListener("the first listener")
	first.WaitForOutput(t, leaseTakenLine, receivingLine)
	r.deliver(first, "before-the-hold", "the message before the hold")

	code, _, _ := r.run(actionSet, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "the row's hold")
	require.Zero(t, code, "hold set")
	testwait.Eventually(t, "the first listener's term to end during the hold", func() bool {
		output := first.Output.String()
		return strings.Contains(output, leaseReleasedLine) || strings.Contains(output, leaseLapsedLine)
	})
	second := r.startListener("the second listener")
	second.WaitForOutput(t, refusedAtStartLine)
	require.Len(t, receivingTerms(first), 1, "the first listener received again during the hold")
	require.Empty(t, receivingTerms(second), "the second listener received during the hold")

	code, _, _ = r.run(actionRelease, "--hold", r.row().HoldID, "--reason", "nothing changed")
	require.Zero(t, code, "hold release")
	active := testwait.Until(t, "a listener to receive after the release", func() (*listenertest.Listener, bool) {
		switch {
		case len(receivingTerms(first)) > 1:
			return first, true
		case len(receivingTerms(second)) > 0:
			return second, true
		}
		return nil, false
	})
	r.deliver(active, "after-the-release", "the message after the release")

	terms := append(receivingTerms(first), receivingTerms(second)...)
	require.Len(t, terms, 2, "one term before the hold and one after the release")
	for _, l := range []*listenertest.Listener{first, second} {
		output := l.Output.String()
		require.NotContains(t, output, deliversWithoutLine)
		require.NotContains(t, output, receivingUnleased)
	}
}
