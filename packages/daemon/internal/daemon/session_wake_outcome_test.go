package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestSessionWakeOutcomeSettlesDaemonOutbox(t *testing.T) {
	for _, scenario := range []struct {
		name             string
		abandoned        bool
		refused          bool
		old              bool
		fallback         bool
		reservationFails bool
	}{
		{name: "fallback first", abandoned: true, fallback: true},
		{name: "original response lost"},
		{name: "permanent refusal", refused: true, fallback: true},
		{name: "old listener", abandoned: true, old: true},
		{name: "first reservation fails", reservationFails: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Setenv("LEGION_SESSION_WAKE_OUTCOMES", "1")
			r := newPauseDaemonRig(t, nil)
			proof := ""
			if binary := os.Getenv("LEGION_TEST_SESSION_WAKE_LISTENER_TEST"); binary != "" && !scenario.refused {
				proof = startSessionWakeListenerProof(t, binary, r.cfg.Project)
			}
			var published, fallbacks atomic.Int32
			var mu sync.Mutex
			var frozen listenerwire.SessionWakeDelivery
			const guardStream = "notification-stream-creation"
			guard := listenerwire.SessionWakeGuard{Stream: guardStream, Sequence: 20}
			var winner listenerwire.SessionWakeResponse
			old := scenario.old
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != listenerwire.SessionWakeRoute {
					r.envoy.serve(w, req)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if old {
					http.NotFound(w, req)
					return
				}
				var got listenerwire.SessionWakeRequest
				if json.NewDecoder(req.Body).Decode(&got) != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if proof != "" {
					status, body, err := forwardWakeProof(req.Context(), proof, got)
					if err != nil {
						http.Error(w, err.Error(), http.StatusBadGateway)
						return
					}
					if status == http.StatusOK {
						var observed listenerwire.SessionWakeResponse
						if err := json.Unmarshal(body, &observed); err != nil {
							http.Error(w, err.Error(), http.StatusBadGateway)
							return
						}
						if got.Action == listenerwire.WakePrepare {
							frozen = got.Delivery
						}
						if winner.State != observed.State {
							switch observed.State {
							case listenerwire.WakeOriginal:
								published.Add(1)
							case listenerwire.WakeFallback:
								fallbacks.Add(1)
							}
						}
						winner = observed
						if got.Action == listenerwire.WakeOriginal && winner.State == listenerwire.WakeOriginal && !scenario.reservationFails {
							if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
								_ = conn.Close()
								return
							}
						}
					}
					w.WriteHeader(status)
					_, _ = w.Write(body)
					return
				}
				if got.Action == listenerwire.WakePrepare && frozen.Key == "" {
					frozen = got.Delivery
					winner = listenerwire.SessionWakeResponse{DeliveryDigest: got.DeliveryDigest, Guard: guard, State: listenerwire.WakeOpen}
				}
				identity := got.Delivery
				identity.Text = ""
				if identity != frozen || winner.DeliveryDigest != got.DeliveryDigest ||
					(got.Action != listenerwire.WakePrepare && got.Guard != guard) {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if winner.State == listenerwire.WakeOpen {
					switch got.Action {
					case listenerwire.WakeOriginal:
						if scenario.refused {
							w.WriteHeader(http.StatusUnprocessableEntity)
							_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeWakeRefused})
							return
						}
						published.Add(1)
						winner.State, winner.EventID = listenerwire.WakeOriginal, "the-original-event"
						if !scenario.reservationFails {
							if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
								_ = conn.Close()
								return
							}
						}
					case listenerwire.WakeFallback:
						fallbacks.Add(1)
						winner.State = listenerwire.WakeFallback
					}
				}
				_ = json.NewEncoder(w).Encode(winner)
			}))
			t.Cleanup(server.Close)
			r.cfg.EnvoyURL = server.URL
			issue := r.issue(1)
			worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
			if proof != "" {
				worker.Session, worker.SessionFile = "ses_gate_replaced", "/sessions/ses_gate_replaced.jsonl"
			}
			target := worker.Session
			if scenario.abandoned {
				worker.Abandoned = supervise.AbandonedSession{Session: target, SessionFile: worker.SessionFile, At: r.clock.Now(), Why: "fresh session requested"}
				worker.Session, worker.SessionFile = "replacement-session", "/sessions/replacement-session.jsonl"
			}
			r.seed(r.root(issue, phase.Implementing), worker)
			r.envoy.registered(worker.Token, worker.Session)
			r.boot()
			r.controllerUp()
			r.envoy.registered(r.controller(), r.claim(r.controller()).Session)
			if scenario.reservationFails {
				if _, err := r.pool.Exec(r.ctx, `alter table outbox add constraint first_wake_control
					check (first_publish->>'message' is distinct from 'Apply the saved decision.') not valid`); err != nil {
					t.Fatal(err)
				}
			}
			decision := &record.AgentMessageDecision{ID: "dispatch:protected-decision", Asker: "user:person@example.com", Text: "Proceed with B.", Ref: "dispatch://" + issue + "/ask/protected"}
			id := r.enqueue(issue, record.AgentMessage{Claim: worker.Token, Role: worker.Role, Session: target, Text: "Apply the saved decision.", Decision: decision})
			attempts := heldRowAttempts(t, r, id)
			if scenario.reservationFails {
				r.eventually("the reservation error to be recorded with no publication", func() bool {
					return r.count(`select count(*) from outbox where id = $1 and first_publish is null
						and lease_token = '' and last_error like '%first_wake_control%'`, id) == 1
				})
				if tries := attempts(); tries != 0 || published.Load() != 0 || fallbacks.Load() != 0 {
					t.Fatalf("reservation failure recorded a delivery attempt: attempts=%d original=%d fallback=%d", tries, published.Load(), fallbacks.Load())
				}
				if _, err := r.pool.Exec(r.ctx, `alter table outbox drop constraint first_wake_control`); err != nil {
					t.Fatal(err)
				}
				r.makeDue(record.OutboxKindAgentMessage, issue)
			} else if scenario.old || !scenario.fallback {
				r.eventually("one failed HTTP attempt before daemon restart", func() bool { return attempts() > 0 })
				if r.count(`select count(*) from processed_events where source = 'agent-decision' and event_id = $1`, decision.ID) != 0 {
					t.Fatal("uncertain wake settled as fallback")
				}
				mu.Lock()
				old = false
				mu.Unlock()
				r.d.stop()
				if !scenario.abandoned {
					worker.Abandoned = supervise.AbandonedSession{Session: target, SessionFile: worker.SessionFile, At: r.clock.Now(), Why: "fresh session requested"}
					worker.Session, worker.SessionFile = "replacement-session", "/sessions/replacement-session.jsonl"
					if _, err := r.st.PutClaim(r.ctx, worker); err != nil {
						t.Fatal(err)
					}
					r.envoy.registered(worker.Token, worker.Session)
				}
				rebindHeldPorts(t, &r.cfg)
				r.boot()
				r.makeDue(record.OutboxKindAgentMessage, issue)
			}
			r.eventually("outbox row to settle from the listener's outcome", func() bool { return attempts() == -1 })
			if len(r.envoy.sentDirect()) != 0 {
				t.Fatal("protected row used the prior listener interface")
			}
			if scenario.fallback || scenario.old {
				if got := r.count(`select count(*) from processed_events where source = 'agent-decision' and event_id = $1`, decision.ID); got != 1 || published.Load() != 0 || fallbacks.Load() != 1 {
					t.Fatalf("fallback application count %d, original calls %d, fallback claims %d", got, published.Load(), fallbacks.Load())
				}
				r.eventually("controller publication of the exact saved decision", func() bool {
					n := 0
					for _, write := range r.envoy.publishedTo(r.controller()) {
						var notice record.Notice
						if json.Unmarshal([]byte(write.payload), &notice) == nil && notice.AgentDecision != nil && notice.AgentDecision.ID == decision.ID && notice.AgentDecision.Session == target && notice.AgentDecision.Ref == decision.Ref && strings.Contains(notice.AgentDecision.Text, decision.Text) {
							n++
						}
					}
					return n == 1
				})
			} else if published.Load() != 1 || fallbacks.Load() != 0 || r.count(`select count(*) from processed_events where source = 'agent-decision' and event_id = $1`, decision.ID) != 0 {
				t.Fatal("the original outcome did not suppress controller fallback after restart")
			}
			if proof != "" {
				mu.Lock()
				outcome, delivery := winner, frozen
				mu.Unlock()
				delivery.Text = "Apply the saved decision."
				assertSessionWakeProof(t, r, proof, outcome, delivery, scenario.fallback || scenario.old)
			}
		})
	}
}

func startSessionWakeListenerProof(t *testing.T, binary, project string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 90*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestSessionWakeOutcomeThroughListener$", "-test.v")
	cmd.Env = append(os.Environ(), "LEGION_WAKE_PROOF_PROJECT="+project)
	cmd.Dir = os.Getenv("LEGION_TEST_SESSION_WAKE_LISTENER_DIR")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready, done := make(chan string, 1), make(chan error, 1)
	go func() {
		scan := bufio.NewScanner(stdout)
		for scan.Scan() {
			line := scan.Text()
			t.Log(line)
			if url, ok := strings.CutPrefix(line, "session-wake-listener "); ok {
				ready <- url
			}
		}
		done <- cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		if err := <-done; err != nil {
			t.Errorf("the listener proof process exited: %v", err)
		}
	})
	select {
	case url := <-ready:
		if !strings.HasPrefix(url, "http://127.0.0.1:") {
			t.Fatalf("the listener proof announced a non-loopback endpoint: %q", url)
		}
		return url
	case err := <-done:
		t.Fatalf("the listener proof exited before serving: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return ""
}

var wakeProofHTTP = &http.Client{Timeout: 8 * time.Second}

func forwardWakeProof(ctx context.Context, url string, wake listenerwire.SessionWakeRequest) (int, []byte, error) {
	body, err := json.Marshal(wake)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+listenerwire.SessionWakeRoute, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := wakeProofHTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err = io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func assertSessionWakeProof(t *testing.T, r *pauseDaemonRig, url string, winner listenerwire.SessionWakeResponse, delivery listenerwire.SessionWakeDelivery, fallback bool) {
	t.Helper()
	loser := listenerwire.WakeFallback
	want := listenerwire.WakeOriginal
	if fallback {
		loser, want = listenerwire.WakeOriginal, listenerwire.WakeFallback
	}
	replay := listenerwire.SessionWakeRequest{Action: loser, Delivery: delivery, Guard: winner.Guard}
	status, body, err := forwardWakeProof(r.ctx, url, replay.ForHTTP())
	var repeated listenerwire.SessionWakeResponse
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &repeated) != nil || repeated.State != want || repeated != winner {
		t.Fatalf("the losing %s attempted another effect: HTTP %d %s, error %v, winner %+v", loser, status, body, err, winner)
	}
	read := func(path string) (int, listenerwire.Envelope, error) {
		var envelope listenerwire.Envelope
		response, err := wakeProofHTTP.Get(url + path)
		if err != nil {
			return 0, envelope, err
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusOK {
			err = json.NewDecoder(response.Body).Decode(&envelope)
		}
		return response.StatusCode, envelope, err
	}
	status, last, err := read("/wake-proof/inbox")
	if fallback {
		if err != nil || status != http.StatusNotFound {
			t.Fatalf("fallback left an original session message: HTTP %d, %+v, %v", status, last, err)
		}
		return
	}
	if err != nil || status != http.StatusOK || last.EventID != winner.EventID || last.Topic != "notifications.agent."+delivery.Session ||
		last.DedupeKey != "agent."+delivery.Session+"."+delivery.Key || last.PayloadSummary != delivery.Text {
		t.Fatalf("the original effect has HTTP %d, %+v, %v, wanted the saved delivery %+v", status, last, err, winner)
	}
	r.eventually("the original recipient to actually take the listener's stored wake", func() bool {
		status, item, err := read("/wake-proof/delivered")
		if status == http.StatusNotFound && err == nil {
			return false
		}
		if err != nil || status != http.StatusOK || item.EventID != last.EventID || item.DedupeKey != last.DedupeKey {
			t.Fatalf("unexpected original delivery: HTTP %d, %+v, %v", status, item, err)
		}
		return true
	})
}

func TestSessionWakeGenericRefusalCannotFinishAnUncertainLegacyRow(t *testing.T) {
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(issue, phase.Implementing), worker)
	id := r.enqueue(issue, record.AgentMessage{Role: worker.Role, Claim: worker.Token, Session: worker.Session, Text: "Apply the saved decision."})
	var row record.OutboxRow
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		leased, found, err := r.records.ClaimRow(ctx, tx, id, r.dueNow(), time.Minute)
		if err != nil {
			return err
		}
		if !found {
			t.Fatal("the legacy wake was not available to lease")
		}
		row = leased
		known, err := r.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, record.FirstPublish{
			DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt), Message: "Apply the saved decision.",
		}, nil)
		row.FirstPublish = &known
		return err
	}); err != nil {
		t.Fatal(err)
	}
	box := &outbox{pool: r.pool, records: r.records, project: r.project, sessionWakeOutcomes: true, log: quietLogger(), now: r.clock.Now}
	if err := box.finishRefused(r.ctx, row, notify.ErrRefused); err == nil {
		t.Fatal("generic refusal settled a delivery whose legacy write may have landed")
	}
	if count := r.count(`select count(*) from outbox where id = $1 and first_publish is not null`, id); count != 1 {
		t.Fatalf("legacy refusal left %d durable pending rows, want 1", count)
	}
}
