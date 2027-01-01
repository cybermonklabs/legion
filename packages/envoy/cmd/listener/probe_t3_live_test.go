//go:build natslive

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

const probeOrigin = "http://listener.probe.test"

type probeT3 struct {
	t        *testing.T
	uri      string
	through  string
	proxy    *testnats.Proxy
	info     *testnats.UnansweredRelay
	gets     *testnats.UnansweredRelay
	known    *testnats.UnansweredRelay
	unread   *bustest.UnreadableReads
	records  *moveRecords
	binary   string
	env      []string
	broker   *ciphertokentest.StubBroker
	caller   *ciphertokentest.Caller
	sends    *bus.Client
	standIns map[string]*listenertest.StandIn
}

func newProbe(t *testing.T, binary string) *probeT3 {
	t.Helper()
	p := &probeT3{t: t, uri: testnats.URL(t), binary: binary, standIns: map[string]*listenertest.StandIn{}}
	p.records = openMoveRecords(t, p.uri)
	p.unread = bustest.StartUnreadableKeys(t, p.uri, native.TransfersBucket)
	p.info = testnats.StartUnansweredRelayOn(t, p.unread.URL(), "$JS.API.STREAM.INFO.KV_"+native.TransfersBucket)
	p.gets = testnats.StartUnansweredRelayOn(t, p.info.URL(), "$JS.API.STREAM.MSG.GET.KV_"+native.TransfersBucket)
	p.known = testnats.StartUnansweredRelayOn(t, p.gets.URL(), "$JS.API.STREAM.MSG.GET.KV_"+bus.KnownSessionBucket)
	p.proxy = testnats.StartProxy(t, p.known.URL())
	p.through = p.proxy.URL()
	p.broker, p.caller = ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	p.env = []string{EnvBrokerURL + "=" + p.broker.Server.URL, EnvBrokerAccountTokenFile + "=" + account, EnvPublicURL + "=" + probeOrigin}
	p.sends = connectPublisher(t, p.uri)
	return p
}

func (p *probeT3) failReads()   { p.info.Arm(1 << 30); p.gets.Arm(1 << 30) }
func (p *probeT3) answerReads() { p.info.Arm(0); p.gets.Arm(0) }

func (p *probeT3) listener(t *testing.T, machine string, env ...string) *listenerProcess {
	t.Helper()
	l := startListenerProcess(t, p.binary, p.through, machine, append(slices.Clone(p.env), env...)...)
	t.Cleanup(func() {
		if t.Failed() {
			lines := strings.Split(l.Output.String(), "\n")
			t.Logf("the last lines of %s:\n%s", machine, strings.Join(lines[max(0, len(lines)-25):], "\n"))
		}
	})
	return l
}

func (p *probeT3) scanned(t *testing.T, l *listenerProcess) {
	t.Helper()
	testwait.WithinPolling(t, time.Minute, 200*time.Millisecond, "a whole scan", func() bool {
		_, series := callListener(t, l.port, http.MethodGet, "/metrics", "")
		for line := range strings.Lines(series) {
			if value, is := strings.CutPrefix(strings.TrimSpace(line), "envoy_session_moves_last_complete_scan_timestamp_seconds "); is {
				at, _ := strconv.ParseFloat(value, 64)
				return at > 0
			}
		}
		return false
	})
}

type says = ciphertoken.Introspection

const noToken = "no token"

func placeOf(n int64) *int64 { return &n }

func (p *probeT3) registers(t *testing.T, l *listenerProcess, session string, word any, topics ...string) (int, string, string) {
	t.Helper()
	edit := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+listenerTestToken) }
	if told, is := word.(says); is {
		place := int64(-1)
		if told.StoredPathPlace != nil {
			place = *told.StoredPathPlace
		}
		token := strings.ReplaceAll(fmt.Sprintf("access-token-of-%s-%s-%s-%s-%d-%s", session, told.StoredPath, told.PathProblem, told.OnlyPath, place, told.PathInstall), " ", "_")
		answer := sessionAnswer(session, "outside-person@example.test", p.caller.JKT())
		answer.ExpiresAt = time.Now().Add(time.Hour).Unix()
		answer.StoredPath, answer.StoredPathPlace, answer.PathProblem = told.StoredPath, told.StoredPathPlace, told.PathProblem
		answer.PathInstall, answer.OnlyPath = told.PathInstall, told.OnlyPath
		p.broker.Says(token, answer)
		edit = dpop(t, p.caller, probeOrigin, token)
	}
	status, body := postRegistration(t, listenerOrigin(l.port), http.MethodPost, consumerRegistration(session, "epoch-1", topics...), edit)
	var refused listenerwire.DeliveryRefusal
	_ = json.Unmarshal([]byte(body), &refused)
	return status, refused.Reason, body
}

func (p *probeT3) wants(t *testing.T, what string, l *listenerProcess, session string, word any, status int, reasons string, topics ...string) string {
	t.Helper()
	began := time.Now()
	got, reason, body := p.registers(t, l, session, word, topics...)
	ok := got == status && (status == http.StatusOK || slices.Contains(strings.Split(reasons, "|"), reason))
	line := fmt.Sprintf("%-90s %d %s (%s)", what, got, reason, time.Since(began).Round(10*time.Millisecond))
	if !ok {
		t.Errorf("WRONG %s, want %d %s\n%s", line, status, reasons, body)
	} else {
		t.Log(line)
	}
	return body
}

func (p *probeT3) client(t *testing.T, session string) *listenertest.StandIn {
	t.Helper()
	p.standIns[session] = listenertest.StartStandIn(t, testnats.Connect(t, p.uri), session, listenertest.Done)
	return p.standIns[session]
}

func (p *probeT3) mail(t *testing.T, session, text string) {
	t.Helper()
	publish(t, p.sends, newEnvelope("agent", contracts.LegacyAgentSubject(session), text))
}

func (p *probeT3) hears(t *testing.T, session, text string) {
	t.Helper()
	began := time.Now()
	p.mail(t, session, text)
	p.awaits(t, session, text)
	t.Logf("%s got %q after %s", session, text, time.Since(began).Round(10*time.Millisecond))
}

func (p *probeT3) awaits(t *testing.T, session, text string) {
	t.Helper()
	for !strings.Contains(string(p.standIns[session].Next(t).Msg.Data), text) {
	}
}

func (p *probeT3) consumer(t *testing.T, session string) *jetstream.ConsumerInfo {
	t.Helper()
	stream, err := p.records.js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	list := stream.ListConsumers(testwait.Context(t))
	for info := range list.Info() {
		if slices.Contains(append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject), contracts.LegacyAgentSubject(session)) {
			return info
		}
	}
	if list.Err() != nil {
		t.Fatal(list.Err())
	}
	return nil
}

func (p *probeT3) none(t *testing.T, session string) {
	t.Helper()
	if info := p.consumer(t, session); info != nil {
		t.Errorf("WRONG %s has the consumer %s, made %s", session, info.Name, info.Created)
	}
}

func (p *probeT3) stops(t *testing.T, l *listenerProcess, session string, since time.Time) bool {
	t.Helper()
	line, other := relayHandOverLines(relayCancelPathElsewhere)
	where := map[string]any{"session_id": session, "reason": relayCancelPathElsewhere.String()}
	for time.Since(since) < 65*time.Second {
		if out := l.Output.String(); len(linesIn(out, line, where))+len(linesIn(out, other, where)) > 0 {
			t.Logf("the delivery of %s stopped within %s", session, time.Since(since).Round(100*time.Millisecond))
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (p *probeT3) silent(t *testing.T, session, witness, text string) {
	t.Helper()
	before := p.standIns[session].Frames()
	p.mail(t, session, text)
	p.hears(t, witness, "beside "+text)
	time.Sleep(3 * time.Second)
	if now := p.standIns[session].Frames(); now != before {
		t.Errorf("WRONG the old side sent %s %d frames: %s", session, now-before, text)
	} else {
		t.Logf("%s heard nothing: %s", session, text)
	}
}

var (
	never    = says{StoredPath: "none", StoredPathPlace: placeOf(0)}
	noNumber = says{StoredPath: "none"}
	onlyOld  = says{StoredPath: "unknown", PathProblem: "try_again", OnlyPath: "legacy"}
	isNative = says{StoredPath: "native", StoredPathPlace: placeOf(1)}
)

const probeMore = "notifications.slack.C0PROBE"

func closedWithoutAChange(r *native.Transfer) {
	r.State, r.Change, r.Request, r.Step, r.StepSince, r.PathLink, r.Kept = native.TransferClosed, nil, nil, "", time.Time{}, "", true
}

func TestProbeTheWordOfTheToken(t *testing.T) {
	t.Parallel()
	p := newProbe(t, listenertest.Binary(t, listenertest.Build{}))
	l := p.listener(t, "probe-a", "ENVOY_INSTANCE_ID=pod-first")
	l.waitHealthy(t)
	p.scanned(t, l)
	standby := p.listener(t, "probe-a", "ENVOY_INSTANCE_ID=pod-second")
	standby.waitStandby(t, "pod-first")
	p.client(t, "ses_p_stays")
	p.wants(t, "a session that stays", l, "ses_p_stays", never, 200, "")

	for name, end := range map[string]says{"native": {StoredPath: "native", StoredPathPlace: placeOf(0)}, "ended": {StoredPath: "ended"}} {
		for where, hears := range map[string]*listenerProcess{"active": l, "standby": standby} {
			t.Run(name+" at the "+where, func(t *testing.T) {
				session := "ses_p_" + name + "_" + where
				p.client(t, session)
				p.wants(t, "only the paths cannot be read: first registration", l, session, onlyOld, 200, "")
				p.hears(t, session, "first")
				p.wants(t, "the same, other topics", l, session, onlyOld, 200, "", probeMore)
				p.wants(t, "none with try_again: a heartbeat", l, session, says{StoredPath: "none", PathProblem: "try_again"}, 200, "", probeMore)
				p.wants(t, "none with try_again: other topics", l, session, says{StoredPath: "none", PathProblem: "try_again"}, 503, "path_unknown", probeMore, probeMore+"2")
				p.hears(t, session, "what stands goes on")
				p.wants(t, "none with the number 0: other topics", l, session, never, 200, "", probeMore, probeMore+"2")
				p.hears(t, session, "still")
				at := time.Now()
				p.wants(t, "a heartbeat at "+name+" at the "+where, hears, session, end, 503, "path_elsewhere", probeMore, probeMore+"2")
				if !p.stops(t, l, session, at) {
					t.Errorf("WRONG the delivery of %s still runs 65 s after a heartbeat at %s that the %s listener heard", session, name, where)
				}
				p.silent(t, session, "ses_p_stays", "after the heartbeat at "+name)
			})
		}
	}

	t.Run("unknown without the field", func(t *testing.T) {
		const session, fresh = "ses_p_unknown", "ses_p_unknown_new"
		unknown := says{StoredPath: "unknown"}
		p.client(t, session)
		p.client(t, fresh)
		p.wants(t, "number 0", l, session, never, 200, "")
		p.wants(t, "unknown: the same topics", l, session, unknown, 200, "")
		p.wants(t, "unknown: other topics", l, session, unknown, 503, "path_unknown", probeMore)
		p.hears(t, session, "goes on at unknown")
		p.wants(t, "unknown: a new session", l, fresh, unknown, 503, "path_unknown")
		p.none(t, fresh)
		p.wants(t, "then none with the number 0", l, fresh, never, 200, "")
		p.hears(t, fresh, "served now")
		p.wants(t, "a number and no record", l, "ses_p_three", says{StoredPath: "legacy", StoredPathPlace: placeOf(3)}, 503, "path_unknown")
		p.none(t, "ses_p_three")
	})
	t.Run("records beside the word", func(t *testing.T) {
		p.records.put(t, "ses_p_open", moveOpen)
		p.records.put(t, "ses_p_gone", moveEnded(native.SideNative, false))
		p.records.put(t, "ses_p_back", moveEnded(native.SideLegacy, true))
		p.records.put(t, "ses_p_given_up", closedWithoutAChange)
		for _, topics := range [][]string{nil, {probeMore}} {
			p.wants(t, "only the paths cannot be read: an open record", l, "ses_p_open", onlyOld, 503, "path_elsewhere", topics...)
			p.wants(t, "only the paths cannot be read: a record that names the new side", l, "ses_p_gone", onlyOld, 503, "path_elsewhere", topics...)
			p.wants(t, "only the paths cannot be read: a record without a change", l, "ses_p_given_up", onlyOld, 200, "", topics...)
		}
		p.records.put(t, "ses_p_given_up_plain", closedWithoutAChange)
		p.wants(t, "unknown: a record without a change", l, "ses_p_given_up_plain", says{StoredPath: "unknown"}, 503, "path_unknown")
		p.none(t, "ses_p_given_up_plain")
		p.wants(t, "unknown: the record names the old side", l, "ses_p_back", says{StoredPath: "unknown"}, 200, "")
		p.wants(t, "unknown: the record names the new side", l, "ses_p_gone", says{StoredPath: "unknown"}, 503, "path_elsewhere")
		p.wants(t, "no token: the record names the new side", l, "ses_p_gone", noToken, 503, "path_elsewhere")
		p.wants(t, "too old for the new path", l, "ses_p_gone", says{StoredPath: "native", StoredPathPlace: placeOf(1), PathInstall: "install 9.9.9"}, 409, "path_too_old")
		p.none(t, "ses_p_open")
		p.none(t, "ses_p_gone")
	})
	t.Run("a record that the leader lists and does not return", func(t *testing.T) {
		const session, fresh = "ses_p_listed", "ses_p_listed_new"
		p.client(t, session)
		p.records.put(t, session, moveEnded(native.SideLegacy, true))
		p.records.put(t, fresh, moveEnded(native.SideNative, false))
		word := says{StoredPath: "legacy", StoredPathPlace: placeOf(2)}
		p.wants(t, "moved there and back", l, session, word, 200, "")
		for _, id := range []string{session, fresh} {
			p.unread.Fail(bustest.LastRead, testnats.KVSubject(native.TransfersBucket, id), -1)
		}
		p.wants(t, "its record is not returned: other topics", l, session, word, 503, "path_unknown", probeMore)
		p.hears(t, session, "goes on")
		p.wants(t, "its record is not returned: on the new path, a registration", l, fresh, isNative, 503, "path_unknown|path_elsewhere")
		p.none(t, fresh)
		const anonymous = "ses_p_listed_anonymous"
		p.records.put(t, anonymous, moveEnded(native.SideNative, false))
		p.unread.Fail(bustest.LastRead, testnats.KVSubject(native.TransfersBucket, anonymous), -1)
		p.wants(t, "its record is not returned: on the new path, a registration without a token", l, anonymous, noToken, 503, "path_unknown")
		p.none(t, anonymous)
		p.unread.Heal()
	})
	t.Run("a record that cannot be decoded, with a delivery running", func(t *testing.T) {
		for name, spoil := range map[string]func(*testing.T, string){"damaged": p.records.damage, "says_unknown": p.records.sayUnknown} {
			session := "ses_p_" + name
			p.client(t, session)
			p.wants(t, name+": served", l, session, never, 200, "")
			before := p.consumer(t, session)
			spoil(t, session)
			time.Sleep(25 * time.Second)
			p.hears(t, session, "goes on: "+name)
			p.wants(t, name+": the same topics", l, session, never, 200, "")
			p.wants(t, name+": other topics", l, session, never, 503, "path_unknown", probeMore)
			p.proxy.ForgetClients()
			p.hears(t, session, "over a new connection: "+name)
			if after := p.consumer(t, session); before == nil || after == nil || !after.Created.Equal(before.Created) {
				t.Errorf("WRONG the consumer was %v and is %v", before, after)
			}
		}
	})
}

func TestProbeTheReadsFail(t *testing.T) {
	t.Parallel()
	p := newProbe(t, listenertest.Binary(t, listenertest.Build{}))
	whole := p.listener(t, "probe-whole")
	stands := p.listener(t, "probe-stands")
	for _, l := range []*listenerProcess{whole, stands} {
		l.waitHealthy(t)
		p.scanned(t, l)
	}
	identity := "n7Kd2pQwZr9xLmTa"
	stream, err := p.records.js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if of := stream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]; of != "" {
		identity = of
	}
	note := func(session string) {
		p.mail(t, session, "before the note")
		raw, _ := json.Marshal(bus.SessionResumeRecord{Floor: 1, StreamID: identity})
		if _, err := p.records.js.Publish(testwait.Context(t), bus.SessionResumeSubject(session), raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, session := range []string{"ses_p_b", "ses_p_b2", "ses_p_c", "ses_p_g", "ses_p_g2", "ses_p_i", "ses_p_witness"} {
		p.client(t, session)
	}
	back := says{StoredPath: "legacy", StoredPathPlace: placeOf(2)}
	p.records.put(t, "ses_p_c", moveEnded(native.SideLegacy, true))
	p.records.put(t, "ses_p_i", closedWithoutAChange)
	for session, word := range map[string]any{"ses_p_b": never, "ses_p_b2": never, "ses_p_c": back, "ses_p_g": never, "ses_p_g2": never, "ses_p_i": never, "ses_p_witness": never} {
		p.wants(t, "before the reads fail: "+session, whole, session, word, 200, "")
		p.hears(t, session, "before the reads fail")
	}
	p.client(t, "ses_p_stands")
	p.wants(t, "before the reads fail: ses_p_stands", stands, "ses_p_stands", never, 200, "")
	p.hears(t, "ses_p_stands", "before the reads fail")
	stood := map[string]*jetstream.ConsumerInfo{}
	for session := range p.standIns {
		stood[session] = p.consumer(t, session)
	}
	note("ses_p_d")
	note("ses_p_e")
	p.records.put(t, "ses_p_e", moveOpen)
	p.wants(t, "(e) no token, and the record is read singly", whole, "ses_p_e", noToken, 503, "path_elsewhere")
	if _, err := p.records.js.Publish(testwait.Context(t), "$KV."+bus.KnownSessionBucket+".ses_p_h_known", []byte(fmt.Sprintf(`{"session_id":"ses_p_h_known","last_seen":%d}`, time.Now().Add(-time.Hour).UnixMilli()))); err != nil {
		t.Fatal(err)
	}

	p.failReads()
	p.records.put(t, "ses_p_b", moveEnded(native.SideNative, false))
	p.records.put(t, "ses_p_b2", moveEnded(native.SideNative, false))
	p.records.put(t, "ses_p_d", moveOpen)
	p.records.put(t, "ses_p_moved", moveEnded(native.SideNative, false))
	stands.Terminate(t)
	stands.WaitExit(t, "SIGTERM")
	began := time.Now()
	next := p.listener(t, "probe-stands")
	next.waitHealthy(t)
	t.Logf("a listener that starts while each read times out serves after %s", time.Since(began).Round(100*time.Millisecond))

	for where, l := range map[string]*listenerProcess{"whole": whole, "none": next} {
		t.Run("(a) at a listener with the scan "+where, func(t *testing.T) {
			zero, without, bare, only := "ses_p_a_zero_"+where, "ses_p_a_without_"+where, "ses_p_a_bare_"+where, "ses_p_a_only_"+where
			for _, session := range []string{zero, without, bare, only} {
				p.client(t, session)
			}
			status, reasons := 200, ""
			if where == "none" {
				status, reasons = 503, "path_unknown"
			}
			for _, topics := range [][]string{nil, {probeMore}} {
				p.wants(t, "number 0, topics "+fmt.Sprint(topics), l, zero, never, 200, "", topics...)
				p.wants(t, "no number, topics "+fmt.Sprint(topics), l, without, noNumber, status, reasons, topics...)
				p.wants(t, "no token, topics "+fmt.Sprint(topics), l, bare, noToken, status, reasons, topics...)
				p.wants(t, "only the paths cannot be read, topics "+fmt.Sprint(topics), l, only, onlyOld, status, reasons, topics...)
			}
			p.hears(t, zero, "while the reads fail")
			for _, session := range []string{without, bare, only} {
				if status == 200 {
					p.hears(t, session, "while the reads fail")
				} else {
					p.none(t, session)
				}
			}
		})
	}
	t.Run("(b)", func(t *testing.T) {
		p.wants(t, "(b) other topics, with a number", whole, "ses_p_b", isNative, 503, "path_unknown|path_elsewhere", probeMore)
		p.wants(t, "(b) other topics, without a number", whole, "ses_p_b2", says{StoredPath: "native"}, 503, "path_unknown|path_elsewhere", probeMore)
		p.wants(t, "(b) without a number at a listener that has seen no record", next, "ses_p_b2", says{StoredPath: "native"}, 503, "path_unknown|path_elsewhere", probeMore)
		for _, session := range []string{"ses_p_b", "ses_p_b2"} {
			if now := p.consumer(t, session); now == nil || !now.Created.Equal(stood[session].Created) || slices.Contains(now.Config.FilterSubjects, probeMore) {
				t.Errorf("WRONG (b) the consumer was %+v and is %+v", stood[session], now)
			}
			before := p.standIns[session].Frames()
			p.mail(t, session, "(b) while the reads fail")
			time.Sleep(2 * time.Second)
			t.Logf("(b) what stands: %s got %d frames", session, p.standIns[session].Frames()-before)
		}
	})
	t.Run("(c) to (i)", func(t *testing.T) {
		p.wants(t, "(c) the same topics", whole, "ses_p_c", back, 200, "")
		p.wants(t, "(c) other topics", whole, "ses_p_c", back, 503, "path_unknown", probeMore)
		p.hears(t, "ses_p_c", "(c) goes on")
		p.wants(t, "(d)", whole, "ses_p_d", back, 503, "path_unknown|path_elsewhere")
		p.none(t, "ses_p_d")
		p.wants(t, "(e)", whole, "ses_p_e", noToken, 503, "path_unknown|path_elsewhere")
		p.none(t, "ses_p_e")
		p.wants(t, "(f) unknown", whole, "ses_p_f1", says{StoredPath: "unknown"}, 503, "path_unknown")
		p.wants(t, "(f) none with try_again", whole, "ses_p_f2", says{StoredPath: "none", PathProblem: "try_again"}, 503, "path_unknown")
		p.none(t, "ses_p_f1")
		p.none(t, "ses_p_f2")
		p.wants(t, "(h) known to the 30-day record", whole, "ses_p_h_known", never, 503, "path_unknown")
		p.none(t, "ses_p_h_known")
		p.known.Arm(1 << 30)
		p.wants(t, "(h) the 30-day record cannot be read", whole, "ses_p_h_unread", never, 503, "path_unknown|")
		p.known.Arm(0)
		p.none(t, "ses_p_h_unread")
		p.wants(t, "(i) other topics", whole, "ses_p_i", never, 503, "path_unknown", probeMore)
		p.hears(t, "ses_p_i", "(i) goes on")
		p.wants(t, "a moved session without a token at the listener that just started", next, "ses_p_moved", noToken, 503, "path_unknown")
		p.none(t, "ses_p_moved")
	})
	t.Run("what stands at the listener that just started", func(t *testing.T) {
		p.hears(t, "ses_p_stands", "by the new listener, before any heartbeat")
		p.wants(t, "its heartbeat", next, "ses_p_stands", never, 200, "")
		p.hears(t, "ses_p_stands", "after its heartbeat")
		if now := p.consumer(t, "ses_p_stands"); now == nil || !now.Created.Equal(stood["ses_p_stands"].Created) {
			t.Errorf("WRONG the consumer was %+v and is %+v", stood["ses_p_stands"], now)
		}
	})
	t.Run("one read hangs while another session gets mail", func(t *testing.T) {
		done := make(chan time.Duration, 1)
		go func() {
			at := time.Now()
			p.registers(t, whole, "ses_p_hangs", noNumber)
			done <- time.Since(at)
		}()
		for i := range 5 {
			p.hears(t, "ses_p_witness", "beside a read that hangs "+strconv.Itoa(i))
		}
		t.Logf("the registration whose read hung took %s", (<-done).Round(10*time.Millisecond))
	})
	t.Run("(g) a restart that has to delete", func(t *testing.T) {
		at := time.Now()
		p.proxy.ForgetClients()
		p.hears(t, "ses_p_g", "(g) after the listener's connection ended")
		took := time.Since(at)
		if now := p.consumer(t, "ses_p_g"); now == nil || !now.Created.Equal(stood["ses_p_g"].Created) || took > 75*time.Second {
			t.Errorf("WRONG (g) after %s the consumer was %+v and is %+v", took, stood["ses_p_g"], now)
		}
	})
	t.Run("(g) a repair of a consumer that is gone", func(t *testing.T) {
		if err := p.records.js.DeleteConsumer(testwait.Context(t), bus.Stream, stood["ses_p_g2"].Name); err != nil {
			t.Fatal(err)
		}
		until := time.Now().Add(75 * time.Second)
		for time.Now().Before(until) {
			if info := p.consumer(t, "ses_p_g2"); info != nil {
				t.Errorf("WRONG (g) the repair made the consumer %s at %s", info.Name, info.Created)
				break
			}
			time.Sleep(time.Second)
		}
		p.answerReads()
		p.mail(t, "ses_p_g2", "(g) while the consumer was gone")
		p.wants(t, "(g) a registration once the records can be read", whole, "ses_p_g2", never, 200, "")
		p.awaits(t, "ses_p_g2", "(g) while the consumer was gone")
	})
	t.Run("once the records can be read", func(t *testing.T) {
		p.answerReads()
		for _, session := range []string{"ses_p_b", "ses_p_b2"} {
			if !p.stops(t, whole, session, time.Now()) {
				t.Errorf("WRONG %s is on the new path, and its old delivery still runs 65 s after the records can be read", session)
			}
			p.silent(t, session, "ses_p_witness", "once the records can be read")
		}
	})
}

func TestProbeCreatesThatGetNoAnswer(t *testing.T) {
	t.Parallel()
	p := newProbe(t, listenertest.Binary(t, listenertest.Build{}))
	l := p.listener(t, "probe-creates")
	l.waitHealthy(t)
	p.scanned(t, l)
	p.client(t, "ses_p_witness")
	p.wants(t, "the witness", l, "ses_p_witness", never, 200, "")

	t.Run("the note names the place", func(t *testing.T) {
		const session = "ses_p_noted"
		p.client(t, session)
		p.wants(t, "served", l, session, never, 200, "")
		p.hears(t, session, "first")
		name := p.consumer(t, session).Name
		var floor uint64
		testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, "the confirmation", func() bool {
			info := p.consumer(t, session)
			floor = info.AckFloor.Stream
			return info.NumAckPending == 0 && info.AckFloor.Consumer > 0
		})
		create := p.proxy.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name, "")
		filtered := p.proxy.Withhold("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name+"."+contracts.LegacyAgentSubject(session), "")
		durable := p.proxy.Withhold("$JS.API.CONSUMER.DURABLE.CREATE."+bus.Stream+"."+name, "")
		p.proxy.ForgetClients()
		held := func() bool { return create.Count()+filtered.Count()+durable.Count() > 0 }
		for range 300 {
			if held() {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if !held() {
			t.Fatal("no restart made the consumer anew")
		}
		t.Logf("a create is held; the consumer now: %v", p.consumer(t, session) != nil)
		p.records.put(t, session, moveEnded(native.SideNative, false))
		time.Sleep(15 * time.Second)
		for _, w := range []*testnats.Withheld{create, filtered, durable} {
			w.Drop()
		}
		refusedAt := time.Now()
		p.wants(t, "after the move", l, session, isNative, 503, "path_elsewhere")
		time.Sleep(time.Until(refusedAt.Add(40 * time.Second)))
		p.none(t, session)
		stream, err := p.records.js.Stream(testwait.Context(t), bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		note, err := stream.GetLastMsgForSubject(testwait.Context(t), bus.SessionResumeSubject(session))
		if err != nil {
			t.Fatalf("WRONG no note of the place, which was %d: %v", floor, err)
		}
		t.Logf("the place was %d, and the note is %s", floor, note.Data)
		if !strings.Contains(string(note.Data), fmt.Sprintf(`"floor":%d`, floor)) {
			t.Errorf("WRONG the note %s does not name the place %d", note.Data, floor)
		}
		if strings.Contains(string(note.Data), "restart") {
			t.Errorf("WRONG the note %s is the one that the restart wrote before its delete, and not the one of the move", note.Data)
		}
		p.silent(t, session, "ses_p_witness", "after the move")
	})

	t.Run("a process that is stopped right before it makes a consumer", func(t *testing.T) {
		const session = "ses_p_stopped"
		own := p.listener(t, "probe-stopped")
		own.waitHealthy(t)
		p.scanned(t, own)
		p.client(t, session)
		p.mail(t, session, "waits for the session")
		name, _ := bus.SessionConsumerName(session)
		var held []*testnats.Withheld
		for _, subject := range []string{"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name, "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name + "." + contracts.LegacyAgentSubject(session), "$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + name} {
			held = append(held, p.proxy.Withhold(subject, ""))
		}
		answered := make(chan string, 1)
		go func() {
			status, reason, _ := p.registers(t, own, session, never)
			answered <- fmt.Sprint(status, " ", reason)
		}()
		testwait.WithinPolling(t, time.Minute, 20*time.Millisecond, "the create to leave the listener", func() bool {
			return slices.ContainsFunc(held, func(w *testnats.Withheld) bool { return w.Count() > 0 })
		})
		if err := own.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		p.records.put(t, session, moveEnded(native.SideNative, false))
		for _, w := range held {
			w.Release()
		}
		testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "the consumer of the stopped process", func() bool { return p.consumer(t, session) != nil })
		if err := own.Cmd.Process.Signal(syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		t.Logf("its registration was answered %s", <-answered)
		until := time.Now().Add(70 * time.Second)
		for i := 0; time.Now().Before(until); i++ {
			if i == 5 {
				p.wants(t, "the next heartbeat", own, session, isNative, 503, "path_elsewhere")
				p.mail(t, session, "after the move")
			}
			if n := p.standIns[session].Frames(); n > 0 {
				t.Fatalf("WRONG the consumer of the stopped process sent %d frames", n)
			}
			time.Sleep(time.Second)
		}
		t.Logf("no frame in 70 s; the consumer stands: %t", p.consumer(t, session) != nil)
	})

	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("a first create that fails after the answer, and the reads fail: %t", fails), func(t *testing.T) {
			session := fmt.Sprintf("ses_p_first_fails_%t", fails)
			p.client(t, session)
			p.hears(t, "ses_p_witness", "mail of another session before")
			name, _ := bus.SessionConsumerName(session)
			var held []*testnats.Withheld
			for _, subject := range []string{"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name, "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name + "." + contracts.LegacyAgentSubject(session), "$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + name} {
				held = append(held, p.proxy.Withhold(subject, ""))
			}
			status, reason, body := p.registers(t, l, session, never)
			t.Logf("the registration whose create gets no answer: %d %s %s", status, reason, body)
			p.mail(t, session, "after the answer")
			if fails {
				p.failReads()
				defer p.answerReads()
			}
			for _, w := range held {
				t.Logf("held %d", w.Requests())
				w.Drop()
			}
			began := time.Now()
			for p.standIns[session].Frames() == 0 && time.Since(began) < 3*time.Minute {
				at := time.Now()
				status, reason, body := p.registers(t, l, session, never)
				t.Logf("after %s a registration: %d %s (%s) %s", at.Sub(began).Round(100*time.Millisecond), status, reason, time.Since(at).Round(10*time.Millisecond), body)
				for i := 0; i < 25 && p.standIns[session].Frames() == 0; i++ {
					time.Sleep(200 * time.Millisecond)
				}
			}
			info := p.consumer(t, session)
			if p.standIns[session].Frames() == 0 {
				t.Errorf("WRONG in 3 minutes of heartbeats nothing came; the consumer is %+v", info)
				for line := range strings.Lines(l.Output.String()) {
					if strings.Contains(line, session) {
						t.Log(strings.TrimSpace(line))
					}
				}
				return
			}
			p.awaits(t, session, "after the answer")
			t.Logf("its mail came after %s; the consumer begins at %d", time.Since(began).Round(100*time.Millisecond), info.Config.OptStartSeq)
			p.hears(t, session, "and the next message")
		})
	}
}

func TestProbeTheRightIsMissingOrTakenAway(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{})
	const machine = "moves-a"
	t.Run("from the start", func(t *testing.T) {
		admin, uri := listenerWithout(t, machine, append(natsgrant.TransferReads(), bus.TransferReplyPrefix+">")...)
		p := &probeT3{t: t, uri: admin, through: uri, binary: binary, standIns: map[string]*listenertest.StandIn{}, records: openMoveRecords(t, admin)}
		p.broker, p.caller = ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
		account := filepath.Join(t.TempDir(), "account-token")
		if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
			t.Fatal(err)
		}
		p.sends = connectPublisher(t, admin)
		l := startListenerProcessAsIs(t, binary, uri, machine, EnvBrokerURL+"="+p.broker.Server.URL, EnvBrokerAccountTokenFile+"="+account, EnvPublicURL+"="+probeOrigin)
		l.waitHealthy(t)
		for _, session := range []string{"ses_p_moved", "ses_p_native"} {
			p.client(t, session)
			p.records.put(t, session, moveEnded(native.SideNative, false))
		}
		p.wants(t, "a moved session without a token", l, "ses_p_moved", noToken, 200, "")
		p.hears(t, "ses_p_moved", "as one without a record")
		p.wants(t, "a moved session with the path native", l, "ses_p_native", isNative, 503, "path_elsewhere")
		p.none(t, "ses_p_native")
		_, series := callListener(t, l.port, http.MethodGet, "/metrics", "")
		for line := range strings.Lines(series) {
			if strings.HasPrefix(line, "envoy_session_moves_") {
				t.Log(strings.TrimSpace(line))
			}
		}
	})
	for name, allowed := range map[string]bool{"an empty bucket with the read": true, "an empty bucket with the info and without the read": false} {
		t.Run(name, func(t *testing.T) {
			var without []string
			for _, subject := range natsgrant.TransferReads() {
				if !allowed && !strings.Contains(subject, "STREAM.INFO") {
					without = append(without, subject)
				}
			}
			t.Logf("the grant holds %q and lacks %q", natsgrant.TransferReads(), without)
			if !allowed && (len(without) == 0 || len(without) == len(natsgrant.TransferReads())) {
				t.Fatal("precondition: the read and the info are not apart")
			}
			admin, uri := listenerWithout(t, machine, without...)
			openMoveRecords(t, admin)
			l := startListenerProcessAsIs(t, binary, uri, machine)
			l.waitHealthy(t)
			p := &probeT3{t: t}
			if allowed {
				p.scanned(t, l)
				return
			}
			for range 9 {
				time.Sleep(5 * time.Second)
				_, series := callListener(t, l.port, http.MethodGet, "/metrics", "")
				for line := range strings.Lines(series) {
					if value, is := strings.CutPrefix(strings.TrimSpace(line), "envoy_session_moves_last_complete_scan_timestamp_seconds "); is {
						if at, _ := strconv.ParseFloat(value, 64); at > 0 {
							t.Fatalf("WRONG: it shows a complete scan at %s", value)
						}
					}
				}
			}
			t.Log("no complete scan in 45 seconds")
		})
	}
	t.Run("after a good read", func(t *testing.T) {
		grant := natsgrant.Listener(machine, storeWords)
		configured := func(grant natsgrant.Permissions) string {
			return fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: admin, password: admin },\n    { user: listener, password: listener, permissions: %s }\n  ]\n}\n", grantPermissions(grant))
		}
		server, uri := testnats.StartConfig(t, configured(grant), []string{"-js"}, false)
		admin := asUser(t, uri, "admin")
		listenertest.Provision(t, admin, nil)
		p := &probeT3{t: t, uri: admin, through: asUser(t, uri, "listener"), binary: binary, standIns: map[string]*listenertest.StandIn{}, records: openMoveRecords(t, admin)}
		p.broker, p.caller = ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
		account := filepath.Join(t.TempDir(), "account-token")
		if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
			t.Fatal(err)
		}
		p.sends = connectPublisher(t, admin)
		back := says{StoredPath: "legacy", StoredPathPlace: placeOf(2)}
		p.records.put(t, "ses_p_i", closedWithoutAChange)
		p.records.put(t, "ses_p_back", moveEnded(native.SideLegacy, true))
		p.records.put(t, "ses_p_native", moveEnded(native.SideNative, false))
		l := startListenerProcessAsIs(t, binary, p.through, machine, EnvBrokerURL+"="+p.broker.Server.URL, EnvBrokerAccountTokenFile+"="+account, EnvPublicURL+"="+probeOrigin)
		l.waitHealthy(t)
		p.scanned(t, l)
		for session, word := range map[string]any{"ses_p_i": never, "ses_p_back": back, "ses_p_never": never} {
			p.client(t, session)
			p.wants(t, "with the right: "+session, l, session, word, 200, "")
			p.hears(t, session, "with the right")
		}
		taken := append(natsgrant.TransferReads(), bus.TransferReplyPrefix+">")
		gone := func(subject string) bool { return slices.Contains(taken, subject) }
		less := natsgrant.Listener(machine, storeWords)
		less.Publish, less.Subscribe = slices.DeleteFunc(less.Publish, gone), slices.DeleteFunc(less.Subscribe, gone)
		if err := server.Reload(t, configured(less)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Second)
		p.wants(t, "(i) other topics", l, "ses_p_i", never, 503, "path_unknown", probeMore)
		p.wants(t, "moved there and back: other topics", l, "ses_p_back", back, 503, "path_unknown", probeMore)
		p.wants(t, "on the new path", l, "ses_p_native", isNative, 503, "path_unknown|path_elsewhere", probeMore)
		p.wants(t, "never moved: other topics", l, "ses_p_never", never, 200, "", probeMore)
		for _, session := range []string{"ses_p_i", "ses_p_back", "ses_p_never"} {
			p.hears(t, session, "what stands goes on")
		}
	})
}

func TestProbeTheSocketsOfAnEdge(t *testing.T) {
	t.Parallel()
	const moves, stays = "ses_p_edge_moves", "ses_p_edge_stays"
	broker, caller := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	uri := testnats.URL(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	records := openMoveRecords(t, uri)
	started := listenertest.Start(t, listenertest.Options{
		Binary: listenertest.Binary(t, listenertest.Build{}), NATSURL: uri, MachineID: "edge-probe", PublicURL: true,
		Env: []string{config.EdgeProjectsEnvVar + "=" + relayLiveProject, EnvBrokerURL + "=" + broker.Server.URL, EnvBrokerAccountTokenFile + "=" + account},
	})
	edge := &listenerProcess{Process: started.Process, port: started.Port}
	t.Cleanup(func() {
		if t.Failed() {
			lines := strings.Split(edge.Output.String(), "\n")
			t.Logf("the edge's last lines:\n%s", strings.Join(lines[max(0, len(lines)-30):], "\n"))
		}
	})
	edge.waitHealthy(t)
	origin := "127.0.0.1:" + strconv.Itoa(edge.port)
	dial := func(session string) (*relaySocketClient, *http.Response, error) {
		token := "access-token-of-" + session
		broker.Says(token, relaySocketAnswer(session, caller.JKT(), time.Hour, relayLiveProject))
		signed := caller.Signed(t, http.MethodGet, "http://"+origin+relaySocketPath(session), token)
		header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
		dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)}
		conn, response, err := dialer.DialContext(testwait.Context(t), "ws://"+origin+relaySocketPath(session), header)
		if err != nil {
			return nil, response, err
		}
		client := startRelaySocketClient(t, conn)
		client.subscribeOwn(session)
		return client, response, nil
	}
	opened := map[string]*relaySocketClient{}
	for _, session := range []string{moves, stays} {
		client, response, err := dial(session)
		if err != nil {
			t.Fatalf("open the socket of %s: %v (%s)", session, err, describeUpgrade(response))
		}
		opened[session] = client
	}
	time.Sleep(25 * time.Second)
	records.put(t, moves, moveOpen)
	at := time.Now()
	code, reason := opened[moves].closeCode(90 * time.Second)
	t.Logf("the open socket closed %d %q %s after the move began, with nothing else asked", code, reason, time.Since(at).Round(100*time.Millisecond))
	if code != websocket.CloseTryAgainLater || reason != "path_elsewhere" || time.Since(at) > time.Minute {
		t.Error("WRONG")
	}
	refused := func(when string) {
		t.Helper()
		if _, response, err := dial(moves); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("WRONG a new socket %s: %v (%s)", when, err, describeUpgrade(response))
		}
	}
	refused("while the move is open")
	records.put(t, moves, moveEnded(native.SideNative, false))
	refused("after the move")
	time.Sleep(25 * time.Second)
	refused("after the move, once the scan has read it")
	opened[stays].stillOpen(time.Second, "the session that stays")
	records.put(t, moves, moveEnded(native.SideLegacy, true))
	if _, response, err := dial(moves); err != nil {
		t.Errorf("WRONG a new socket after the way back: %v (%s)", err, describeUpgrade(response))
	}
}

func TestProbeAHeartbeatThatChangesNothingHearsOfTheMove(t *testing.T) {
	t.Parallel()
	p := newProbe(t, listenertest.Binary(t, listenertest.Build{}))
	l := p.listener(t, "moves-a")
	p.scanned(t, l)
	const session = "ses_p_beats"
	p.client(t, session)
	for range 3 {
		p.wants(t, "before the move", l, session, never, 200, "")
	}
	p.hears(t, session, "before the move")
	p.records.put(t, session, moveOpen)
	began, accepted := time.Now(), 0
	for time.Since(began) < time.Minute {
		status, reason, _ := p.registers(t, l, session, never)
		if status == http.StatusServiceUnavailable && reason == "path_elsewhere" {
			t.Logf("refused %s after the record was opened; accepted from memory %d times before", time.Since(began).Round(100*time.Millisecond), accepted)
			return
		}
		if status != http.StatusOK {
			t.Fatalf("WRONG answer %d %s", status, reason)
		}
		accepted++
		time.Sleep(500 * time.Millisecond)
	}
	t.Errorf("WRONG: a minute after the record was opened a heartbeat that changes nothing is still accepted, %d times", accepted)
}
