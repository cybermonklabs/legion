package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnIdentityTokenTheListenerCouldNotCheckIsNoRefusal(t *testing.T) {
	t.Parallel()
	warm, cold, sessionClock := stillRouteListeners(t)
	startListenerDelivery(t, warm)
	useDispatchPrincipal(cold, rigDispatchPrincipal)
	rig := &roleRouteRig{dispatchRig: &dispatchRig{warm: warm, cold: cold, sessionClock: sessionClock}, nats: testnats.URL(t)}

	for _, keysServed := range []bool{true, false} {
		name := "the issuer's key set cannot be read: the send is answered 503 and makes no unmarked copy"
		if keysServed {
			name = "control: the keys are served: the send is kept for the role, marked, and the next holder receives it"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tag := fmt.Sprintf("served-%t", keysServed)
			role := "issuer-unavailable-" + tag
			issuer := newClusterIssuer(t)
			if !keysServed {
				issuer.issuer.FailKeys(http.StatusServiceUnavailable)
			}
			var statusesMu sync.Mutex
			var statuses []int
			listener := apiAuth(listenerAPIAuth{
				token: rigSharedToken, verifier: issuer.verifier,
				accounts: []string{rigDispatchPrincipal},
				logger:   listenerRigLogger(t, "listener auth "+tag),
			}, v1Routes(t, cold))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recorder := httptest.NewRecorder()
				listener.ServeHTTP(recorder, r)
				if r.URL.Path == "/v1/messages/send" {
					statusesMu.Lock()
					statuses = append(statuses, recorder.Code)
					statusesMu.Unlock()
				}
				for key, values := range recorder.Header() {
					w.Header()[key] = values
				}
				w.WriteHeader(recorder.Code)
				_, _ = w.Write(recorder.Body.Bytes())
			}))
			t.Cleanup(server.Close)
			tries := clocktest.New(time.Now())
			tries.MoveAtEachArm(t)
			client := dispatchenvoy.New(server.URL,
				dispatchenvoy.WithAccountTokenFile(accountTokenFile(t, issuer.token(t, rigDispatchPrincipal))),
				dispatchenvoy.WithToken(rigSharedToken),
				dispatchenvoy.WithClock(tries), dispatchenvoy.WithCallDeadline(clock.DeadlineAt(time.Time{}, false)))

			a := rig.register(t, "ses_issuer_a_"+tag, "A")
			rig.claim(t, a.id, role)
			b := rig.register(t, "ses_issuer_b_"+tag, "B")
			rig.claim(t, b.id, role)
			text := "issuer message " + tag
			result, err := client.Send(testwait.Context(t), dispatchenvoy.SendInput{
				TargetSession: a.id, Message: text, Payload: json.RawMessage(`{}`),
				IdempotencyKey: "issuer-" + tag, Role: role,
			})

			if keysServed {
				if err != nil || result.EnvelopeID == "" || result.State != "" {
					t.Fatalf("control: the send = %+v, %v; want kept for role %s", result, err, role)
				}
				frames := rig.heard(t, b, []string{text})[text]
				if len(frames) != 1 || frames[0].item.Role != role {
					t.Fatalf("control: B received %d copies, the first marked %q; want one marked %s", len(frames), roleOf(frames), role)
				}
				return
			}
			if !errors.Is(err, dispatchenvoy.ErrUnavailable) {
				t.Fatalf("the send while the key set cannot be read = %+v, %v; want unavailable, to be retried", result, err)
			}
			statusesMu.Lock()
			answers := slices.Clone(statuses)
			statusesMu.Unlock()
			if len(answers) < 2 || slices.ContainsFunc(answers, func(status int) bool { return status != http.StatusServiceUnavailable }) {
				t.Fatalf("the listener answered the sends %v; want at least two, each a 503", answers)
			}
			for _, subject := range []string{contracts.LegacyAgentSubject(a.id), contracts.LegacyAgentSubject(b.id), bus.KeptRoleSubject(role)} {
				if stored := rig.storedWith(t, subject, text); stored != 0 {
					t.Fatalf("the stream holds %d copies of a send the listener could not check on %s, want none", stored, subject)
				}
			}
		})
	}
}
