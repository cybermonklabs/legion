package daemon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
)

// workerEnvoyBearer stands for the listener bearer that workers hold. The test hands it to the
// daemon's boot as its envoyToken, the one way a bearer reaches the daemon's listener credential,
// so a fallback to it would show on the wire.
const workerEnvoyBearer = "worker-envoy-bearer-7f3a"

type noticeTap struct {
	*httptest.Server
	notActive atomic.Bool

	mu       sync.Mutex
	requests []listenerRequest
}

func newNoticeTap(t *testing.T) *noticeTap {
	t.Helper()
	tap := &noticeTap{}
	tap.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		tap.mu.Lock()
		tap.requests = append(tap.requests, listenerRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone()})
		tap.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no claim","reason":"unclaimed"}`)
		case tap.notActive.CompareAndSwap(true, false):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
		default:
			_, _ = io.WriteString(w, `{"holder":"ses-architect"}`)
		}
	}))
	t.Cleanup(tap.Close)
	return tap
}

func (tap *noticeTap) received() []listenerRequest {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	return append([]listenerRequest(nil), tap.requests...)
}

func publishesIn(requests []listenerRequest) []listenerRequest {
	var publishes []listenerRequest
	for _, request := range requests {
		if request.method == http.MethodPost && request.path == "/v1/messages/publish" {
			publishes = append(publishes, request)
		}
	}
	return publishes
}

// TestTheDaemonsNoticesNeverFallBackWhenItsBrokerCredentialFails sends both of the daemon's
// publishes, Publish and PublishKept, through the listener credential its boot settled, after its
// broker credential fails in each way it can: the listener says the token is no longer active, the
// token expires and the broker refuses the next trade, the broker's answer cannot be read, the
// pod's identity token is gone, or the broker cannot be reached. Each failure must give an error
// and leave the listener without a publish; no request may carry the worker bearer the boot was
// handed, or no credential at all.
func TestTheDaemonsNoticesNeverFallBackWhenItsBrokerCredentialFails(t *testing.T) {
	t.Parallel()
	minted := func(lifetime int) func(n int64) (int, map[string]any) {
		return func(n int64) (int, map[string]any) {
			return http.StatusOK, map[string]any{
				"access_token": "daemon-token-" + strconv.FormatInt(n, 10), "token_type": "DPoP", "expires_in": lifetime,
				"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
			}
		}
	}
	refused := func(int64) (int, map[string]any) {
		return http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": "the daemon's exchange entry is gone"}
	}
	unreadable := func(int64) (int, map[string]any) {
		return http.StatusOK, map[string]any{"access_token": 7, "token_type": "DPoP", "expires_in": "soon"}
	}
	for name, tc := range map[string]struct {
		lifetime    int
		notActive   bool
		after       func(n int64) (int, map[string]any)
		noPodID     bool
		unreachable bool
		stored      bool
		says        string
	}{
		"the listener says the token is not active, and the broker refuses the next trade": {lifetime: 3600, notActive: true, after: refused, says: "invalid_grant"},
		"the token expired, and the broker refuses the next trade":                         {lifetime: 1, after: refused, says: "invalid_grant"},
		"the token expired, and the broker's answer cannot be read":                        {lifetime: 1, after: unreadable},
		"the token expired, and the pod's identity token is gone":                          {lifetime: 1, after: minted(3600), noPodID: true},
		"the token expired, and the broker cannot be reached":                              {lifetime: 1, after: refused, unreachable: true, says: "connection refused"},
		"control: the token expired, and the broker trades again":                          {lifetime: 1, after: minted(3600), stored: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var broken atomic.Bool
			boot := minted(tc.lifetime)
			broker := newCredentialBroker(t, func(n int64) (int, map[string]any) {
				if broken.Load() {
					return tc.after(n)
				}
				return boot(n)
			})
			if tc.unreachable {
				// The broker closes each connection after its answer, so the daemon's client holds no
				// connection to it open: each trade after the close below must dial. A held connection
				// that the close shut would fail the trade with EOF instead of the refused dial.
				broker.server.Config.SetKeepAlivesEnabled(false)
			}
			listener := newNoticeTap(t)
			pod := podIdentity(t, broker.url)
			credentials, err := settleCredentials(t.Context(), listenerBrokerConfig(listener.URL), workerEnvoyBearer, "",
				contractDeclarationEvery, getenvOf(pod), quietLogger())
			if err != nil {
				t.Fatalf("settleCredentials: %v", err)
			}
			broken.Store(true)
			if tc.noPodID {
				if err := os.Remove(pod["AGENT_SECRETS_MACHINE_TOKEN_FILE"]); err != nil {
					t.Fatal(err)
				}
			}
			if tc.lifetime < 10 {
				// The boot's token, and any its renewal traded before the break, lives tc.lifetime seconds.
				time.Sleep(time.Duration(tc.lifetime)*time.Second + 200*time.Millisecond)
			}
			if tc.unreachable {
				// Nothing listens at the broker's address from here on, so the next trade's dial is
				// refused. It closes just before the publishes, which leaves the freed port the least
				// time for another listener to take. A broker that was reached would refuse the trade
				// (after is refused), and the error would then say invalid_grant, not the refused dial.
				broker.server.Close()
			}
			publisher := credentials.listener.publisher(listener.URL)
			topic := notify.RoleTopicPrefix + "legion-example-architect"
			if tc.notActive {
				listener.notActive.Store(true)
				if _, err := publisher.Publish(t.Context(), topic, "a notice", map[string]any{}, "legion-outbox:1:1"); err == nil {
					t.Fatal("the publish the listener answered 401 BROKER_TOKEN_NOT_ACTIVE succeeded")
				}
				if listener.notActive.Load() {
					t.Fatal("the publish meant to get 401 BROKER_TOKEN_NOT_ACTIVE never reached the listener")
				}
			}
			before := len(publishesIn(listener.received()))
			_, publishErr := publisher.Publish(t.Context(), topic, "a notice", map[string]any{}, "legion-outbox:2:2")
			_, keptErr := publisher.PublishKept(t.Context(), topic, "an ask", map[string]any{}, "legion-update-ask:legion-example-architect:3:3")
			requests := listener.received()
			sent := publishesIn(requests)[before:]
			if tc.stored {
				if publishErr != nil || keptErr != nil || len(sent) != 2 {
					t.Fatalf("Publish = %v, PublishKept = %v, %d publishes reached the listener; want both stored once the broker trades again", publishErr, keptErr, len(sent))
				}
			} else {
				for what, err := range map[string]error{"Publish": publishErr, "PublishKept": keptErr} {
					if err == nil {
						t.Errorf("%s succeeded after the broker credential failed, want an error", what)
					} else if tc.says != "" && !strings.Contains(err.Error(), tc.says) {
						t.Errorf("%s = %v, want the broker's refusal %q", what, err, tc.says)
					}
				}
				if len(sent) != 0 {
					t.Errorf("%d publishes reached the listener after the broker credential failed, want none", len(sent))
				}
			}
			if len(requests) == 0 {
				t.Fatal("the listener recorded no request, not even the boot's role lookup: the tap saw nothing to judge")
			}
			for _, request := range requests {
				what := request.method + " " + request.path
				authorization := request.header.Get("Authorization")
				switch {
				case authorization == "":
					t.Errorf("%s carried no credential: the daemon fell back to no identity", what)
				case strings.Contains(authorization, workerEnvoyBearer):
					t.Errorf("%s carried the worker bearer: the daemon fell back to it", what)
				case !strings.HasPrefix(authorization, "DPoP daemon-token-") || request.header.Get("DPoP") == "":
					t.Errorf("%s carried Authorization %q, want a daemon token under DPoP with its proof", what, authorization)
				}
			}
		})
	}
}
