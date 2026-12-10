package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// Startup is held before the durable binds, not for a quiet interval. The early durable check,
// marker checks, role/session connections and edge socket connection have completed at this
// barrier. A fresh-mode health read here still takes the starting client's selection path.
func TestTheListenerCountsEveryJetStreamAPIRequestTheServerSaw(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	for _, mode := range []string{"fixed", "fresh", "edge"} {
		t.Run(mode, func(t *testing.T) {
			_, uri := testnats.Start(t)
			machine := "jsapi-" + mode
			prefix := "_INBOX_jsapi_listener_" + mode
			env := []string{"ENVOY_INBOX_PREFIX=" + prefix}
			if mode == "fresh" {
				admin := testnats.Connect(t, uri)
				if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
					t.Fatal(err)
				}
				env = append(env, "ENVOY_CONSUMER_NAMES=fresh")
			}
			if mode == "edge" {
				// The owning listener makes the buckets the edge's grant cannot create.
				owner := listenertest.Start(t, listenertest.Options{NATSURL: uri, MachineID: "jsapi-owner", Token: listenerTestToken})
				owner.WaitForOutput(t, readyLine, "the census bucket is open")
				owner.Stopped(t)
				broker := ciphertokentest.NewStubBroker(t)
				account := filepath.Join(t.TempDir(), "account")
				if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
					t.Fatal(err)
				}
				prefix = natsgrant.EdgeInboxPrefix(machine) + ".recorder"
				env = []string{"ENVOY_INBOX_PREFIX=" + prefix, "ENVOY_EDGE_PROJECTS=" + edgeProject, EnvBrokerURL + "=" + broker.Server.URL, EnvBrokerAccountTokenFile + "=" + account}
			}
			recorder := testnats.RecordJSAPI(t, uri, prefix)
			token := listenerTestToken
			if mode == "edge" {
				token = ""
			}
			listener := listenertest.Start(t, listenertest.Options{
				Binary: binary, NATSURL: uri, MachineID: machine, Token: token,
				PublicURL: mode == "edge", Env: env, Observe: true,
				Holds: []string{listenertest.BarrierListenerBeforeBind, listenertest.BarrierListenerBeforeHealthCheck, listenertest.BarrierCensusBeforeFetch},
			})
			t.Logf("inbox prefix %s; served port %d", prefix, listener.Port)
			listener.Control.Await(t, 0, "startup before the durable bind", func(event listenertest.Event) bool {
				return event.Kind == listenertest.EventReached && event.Barrier == listenertest.BarrierListenerBeforeBind
			})
			if mode != "edge" {
				// The census opens and creates its own durable asynchronously. Its first
				// before-fetch barrier completes that setup before the startup endpoint.
				listener.Control.Await(t, 0, "the census's initial API requests to complete", func(event listenertest.Event) bool {
					return event.Kind == listenertest.EventReached && event.Barrier == listenertest.BarrierCensusBeforeFetch
				})
			}
			if mode == "fresh" {
				if status, body := listener.Call(t, http.MethodGet, "/healthz", ""); status != http.StatusOK {
					t.Fatalf("the starting health selection read answered %d: %s", status, body)
				}
			}
			startup, seen := listenerAPICut(t, listener, recorder, prefix)
			if seen == 0 || startup.attempts == 0 {
				t.Fatalf("startup before readiness recorded %d requests and %d attempts, want both nonzero", seen, startup.attempts)
			}
			selection := "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
			reads := 0
			for _, subject := range recorder.Subjects()[prefix] {
				if subject == selection {
					reads++
				}
			}
			if reads < 2 {
				t.Fatalf("startup recorded %d marker/selection reads under %s, want main/session reads (and fresh early durable/health reads)", reads, prefix)
			}
			if mode == "fresh" && reads < 4 {
				t.Fatalf("fresh startup recorded %d selection reads, want early durable, starting health and session checks", reads)
			}
			if mode == "edge" {
				// All three edge clients have completed their startup requests at the bind
				// barrier. Keep it held: readiness starts the independent repository scan.
				// The liveness answer is an explicit second process round trip.
				if status, body := listener.Call(t, http.MethodGet, "/livez", ""); status != http.StatusNoContent {
					t.Fatalf("the held edge's /livez answered %d: %s", status, body)
				}
				closing, end := listenerAPICut(t, listener, recorder, prefix)
				startup.requireInterval(t, closing, end-seen)
				listener.Stopped(t)
				return
			}
			for _, hold := range listener.Control.Holds(t) {
				if hold.Barrier == listenertest.BarrierListenerBeforeBind {
					listener.Control.Release(t, hold.ID)
				}
			}
			listener.WaitForOutput(t, readyLine)
			if mode != "edge" {
				pull := listener.Control.Arm(t, listenertest.BarrierRelayBeforePull, listenertest.Selector{SessionID: "ses_jsapi_recorder"})
				status, body := listener.Call(t, http.MethodPost, "/v1/interests/subscribe", `{"session_id":"ses_jsapi_recorder","topics":["notifications.team.jsapi"],"delivery":{"consumer":true}}`)
				if status/100 != 2 {
					t.Fatalf("the scripted session-consumer request answered %d: %s", status, body)
				}
				listener.Control.AwaitReached(t, 0, pull)
			}
			closing, end := listenerAPICut(t, listener, recorder, prefix)
			startup.requireInterval(t, closing, end-seen)
			listener.Stopped(t)
		})
	}
}

type listenerAPIReading struct {
	attempts, answers, refusals, balance int64
	at, start                            float64
	lifetime                             [4]uint64
}

func listenerAPICut(t *testing.T, listener *listenertest.Listener, recorder *jsapitap.Recorder, prefix string) (listenerAPIReading, int) {
	t.Helper()
	body := listener.Metrics(t)
	read := listenerAPIReading{}
	parts := 0
	valid := false
	for line := range strings.Lines(body) {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.HasPrefix(line, "#") {
			continue
		}
		name, _, _ := strings.Cut(fields[0], "{")
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			t.Fatal(err)
		}
		switch name {
		case bus.JetStreamAPIAttemptsMetric:
			read.attempts += int64(value)
		case bus.JetStreamAPIAnswersMetric:
			read.answers += int64(value)
		case bus.JetStreamAPIRawRefusalsMetric:
			read.refusals += int64(value)
		case bus.JetStreamAPIBalanceMetric:
			read.balance += int64(value)
		case bus.JetStreamAPICutTimestampMetric:
			read.at = value
		case bus.JetStreamAPICutValidMetric:
			valid = value == 1
		case "envoy_jetstream_api_lifetime_start_seconds":
			read.start = value
		case "envoy_jetstream_api_lifetime_id":
			for part := range read.lifetime {
				if strings.Contains(fields[0], fmt.Sprintf(`part="%d"`, part)) {
					read.lifetime[part] = uint64(value)
					parts++
				}
			}
		}
	}
	if !valid || parts != 4 || read.start <= 0 || read.at < read.start || read.balance != read.attempts-read.answers-read.refusals {
		t.Fatalf("invalid or missing program counter cut: %+v (valid %t, lifetime samples %d)", read, valid, parts)
	}
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	seen := recorder.Counts()[prefix]
	if read.answers > int64(seen) || int64(seen) > read.attempts-read.refusals {
		t.Fatalf("answers %d <= recorder requests %d <= A-F %d does not hold under %s", read.answers, seen, read.attempts-read.refusals, prefix)
	}
	return read, seen
}

func (opening listenerAPIReading) requireInterval(t *testing.T, closing listenerAPIReading, seen int) {
	t.Helper()
	if opening.lifetime != closing.lifetime || opening.start != closing.start || closing.at <= opening.at {
		t.Fatalf("incomplete endpoint lifetimes/timestamps: %+v -> %+v", opening, closing)
	}
	da, dr, df := closing.attempts-opening.attempts, closing.answers-opening.answers, closing.refusals-opening.refusals
	lower := max(int64(0), dr-opening.balance)
	upper := opening.balance + da - df
	if da < 0 || dr < 0 || df < 0 || int64(seen) < lower || int64(seen) > upper || upper != dr+closing.balance {
		t.Fatalf("endpoint bounds %d <= recorder delta %d <= %d failed; B0=%d B1=%d dA=%d dR=%d dF=%d", lower, seen, upper, opening.balance, closing.balance, da, dr, df)
	}
	t.Logf("B0=%d B1=%d dA=%d dR=%d dF=%d; %d <= recorder delta %d <= %d; elapsed %.6fs", opening.balance, closing.balance, da, dr, df, lower, seen, upper, closing.at-opening.at)
}
