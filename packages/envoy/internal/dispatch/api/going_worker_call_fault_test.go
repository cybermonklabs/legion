package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestS7PrivateWorkerTLSIsolatedCallFault(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"eof", "transport-timeout"} {
		t.Run(fault, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, mux, "DEMO", "Isolated private call fixture", "").Key
			id, _ := s7SignedInQueue(t, mux, db, served, "What is the title of "+issue+"?")
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
			model := goingtest.NewModel(t, goingtest.Reply{Text: "Unexpected draft after a failed chat credential call."})
			ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
			defer cancel()

			cut := make(chan struct{})
			type heldChat struct {
				lease   string
				started time.Time
			}
			held := make(chan heldChat, 1)
			disconnected := make(chan time.Time, 1)
			renewed := make(chan struct{})
			renewSeen := sync.OnceFunc(func() { close(renewed) })
			continued := make(chan struct{})
			continueSeen := sync.OnceFunc(func() { close(continued) })
			var hit atomic.Bool
			client := workerTLSRelay(t, listener, roots, tokenFile,
				func(conn net.Conn, req agentwire.Request) bool {
					if req.Call == agentwire.CallClaim && hit.Load() {
						continueSeen()
					}
					if req.Call != agentwire.CallChat {
						return true
					}
					var lease agentwire.Lease
					if json.Unmarshal(req.Body, &lease) != nil || lease.Run != id {
						return true
					}
					if !hit.CompareAndSwap(false, true) {
						// A retry is allowed. Hold it at the wire so a successful
						// reply cannot race the readback of the first attempt.
						continueSeen()
						var b [1]byte
						_, _ = conn.Read(b[:])
						return false
					}
					held <- heldChat{lease: lease.LeaseToken, started: time.Now()}
					if fault == "eof" {
						select {
						case <-cut:
						case <-ctx.Done():
						}
					} else {
						// The relay writes nothing and does not close the socket.
						// The private client's own deadline ends this connection.
						var b [1]byte
						_, _ = conn.Read(b[:])
						disconnected <- time.Now()
					}
					return false
				},
				func(call string, payload []byte) {
					if call != agentwire.CallRenew {
						return
					}
					var envelope agentwire.Answer
					var answer agentwire.RenewAnswer
					if json.Unmarshal(payload, &envelope) == nil && envelope.Error == nil &&
						json.Unmarshal(envelope.Body, &answer) == nil &&
						slices.ContainsFunc(answer.Renewed, func(lease agentwire.RenewedLease) bool { return lease.Run == id }) {
						renewSeen()
					}
				})
			hello := agentwire.HelloRequest{Instance: "isolated-call-control"}
			if _, err := client.Hello(ctx, hello); err != nil {
				t.Fatalf("healthy private TLS traffic before the fault: %v", err)
			}
			exit := workerTLSStart(t, client, agent.Config{Slots: 1, Model: agentloop.Model{ID: "fixture-prose",
				Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: model.URL}}})
			var attempt heldChat
			select {
			case attempt = <-held:
			case <-ctx.Done():
				t.Fatal("worker never sent the named leased Chat request")
			}
			select {
			case <-renewed:
			case <-ctx.Done():
				t.Fatal("the real listener did not successfully answer Renew for the affected run")
			}
			if fault == "eof" {
				if elapsed := time.Since(attempt.started); elapsed >= 7*time.Second {
					t.Fatalf("would cut Chat after it was too close to its transport deadline: %v", elapsed)
				}
				close(cut)
			} else {
				select {
				case closed := <-disconnected:
					if elapsed := closed.Sub(attempt.started); elapsed < 7*time.Second {
						t.Fatalf("held Chat connection closed before its transport timeout: %v", elapsed)
					}
				case <-ctx.Done():
					t.Fatal("worker did not close the held Chat connection at its transport timeout")
				}
			}
			select {
			case <-continued:
			case <-exit.done:
			case <-ctx.Done():
				t.Fatal("worker did not release or retry the call after the isolated fault")
			}
			if _, err := client.Hello(ctx, hello); err != nil {
				t.Fatalf("healthy private TLS traffic after the fault: %v", err)
			}
			got := workerTLSReadRun(t, db, id)
			if got.state != "working" || got.ends != 0 || got.replies != 0 || model.Calls() != 0 {
				t.Fatalf("one private Chat %s under healthy Renew must not publish a terminal write: %+v, model calls=%d",
					fault, got, model.Calls())
			}
			answer, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: attempt.lease,
				Kind: agentwire.KindRoute, Tool: "dispatch_whoami"})
			if err != nil || answer.Status != http.StatusOK {
				t.Fatalf("the same lease could not read over the healthy route after the fault: status=%d, err=%v", answer.Status, err)
			}
		})
	}
}

func TestS7PrivateWorkerTLSWorkingBudget(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", "Elapsed private run budget fixture", "").Key
	id, _ := s7SignedInQueue(t, mux, db, served, "What is the title of "+issue+"?")
	// Start with a partly spent run, with less working time left than the
	// private Chat transport timeout. Keep the network healthy throughout.
	used := (agent.Levels["fast"].Time - 4*time.Second).Milliseconds()
	s7Exec(t, db, `update going_runs set level = 'fast',
		budget_used = budget_used || jsonb_build_object('working_ms', $2::bigint) where id = $1`, id, used)
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, served, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	model := goingtest.NewModel(t, goingtest.Reply{Silent: true})
	workerTLSStart(t, client, agent.Config{Model: agentloop.Model{ID: "fixture-prose",
		Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: model.URL}}})
	s7Wait(t, db, id)
	got := workerTLSReadRun(t, db, id)
	if got.state != "stopped" || got.ends != 1 || got.endState != "stopped" || got.reason != "TIME_BUDGET" ||
		got.offers != `["continue"]` || got.replies != 0 || model.Calls() != 1 {
		t.Fatalf("elapsed run budget must stop once with Continue after entering prose: %+v, model calls=%d", got, model.Calls())
	}
}

// The relay selects the fault by the decoded name and lease, not by connection
// order. All nonfaulted requests still reach the real TLS listener unchanged.
func workerTLSRelay(t *testing.T, target net.Listener, roots *x509.CertPool, tokenFile string,
	forward func(net.Conn, agentwire.Request) bool, answered func(string, []byte),
) agentwire.Client {
	t.Helper()
	raw, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	socket := &workerFaultListener{Listener: raw, connections: make(map[*workerFaultConn]struct{})}
	cert, frontRoots := workerTLSCertificate()
	front := tls.NewListener(socket, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}})
	testcleanup.Add(t, func() { _ = front.Close() })
	upstreamTLS := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: workerTLSName, RootCAs: roots}
	go func() {
		for {
			worker, err := front.Accept()
			if err != nil {
				return
			}
			go func() {
				defer worker.Close()
				deadline := time.Now().Add(20 * time.Second)
				_ = worker.SetDeadline(deadline)
				payload, err := agentwire.ReadFrame(worker, agentwire.MaxRequestLimit)
				var req agentwire.Request
				if err != nil || json.Unmarshal(payload, &req) != nil || !forward(worker, req) {
					return
				}
				upstream, err := tls.DialWithDialer(&net.Dialer{Deadline: deadline}, "tcp", target.Addr().String(), upstreamTLS)
				if err != nil {
					return
				}
				defer upstream.Close()
				_ = upstream.SetDeadline(deadline)
				go func() {
					var b [1]byte
					_, _ = worker.Read(b[:])
					_ = upstream.Close()
				}()
				if agentwire.WriteFrame(upstream, payload, agentwire.RequestLimit(req.Call)) != nil {
					return
				}
				answer, err := agentwire.ReadFrame(upstream, agentwire.AnswerLimit(req.Call))
				if err == nil && agentwire.WriteFrame(worker, answer, agentwire.AnswerLimit(req.Call)) == nil {
					answered(req.Call, answer)
				}
			}()
		}
	}()
	return newWorkerTLSClient(t, front.Addr().String(), workerTLSName, tokenFile, frontRoots)
}
