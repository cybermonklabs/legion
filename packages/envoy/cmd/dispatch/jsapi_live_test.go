package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	liveAPIReady              = `"msg":"envoy-listener ready (NATS connected)"`
	liveAPIToken              = "jsapi-process-fixture"
	orderedResetIdleHeartbeat = 5 * time.Second
	orderedResetBound         = 30 * time.Second
)

type liveAPIRig struct {
	listener          *listenertest.Listener
	binary            string
	uri, seed, prefix string
	recorder          *jsapitap.Recorder
	prefixes          []string
	// background carries the listener's own work on prefixes[0] from window to window.
	background backgroundLedger
	// outcomesOf is the listener whose control stream outcomes holds the outcome reports of, read
	// up to its event read, and epoch the latest cut's number that stream reported.
	outcomesOf *listenertest.Listener
	outcomes   []settledOperation
	read       uint64
	epoch      uint64
}

func startLiveAPIListener(t *testing.T, binary, uri, machineID, prefix string) *listenertest.Listener {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{
		Binary:    binary,
		NATSURL:   uri,
		MachineID: machineID,
		Token:     liveAPIToken,
		Observe:   true,
		Env:       []string{"ENVOY_INBOX_PREFIX=" + prefix},
		Holds:     []string{listenertest.BarrierAPIPeriodicBeforeWork, listenertest.BarrierCensusBeforeFetch},
	})
	listener.WaitForOutput(t, liveAPIReady)
	listener.Control.Await(t, 0, "startup requests to settle before measurement", func(e listenertest.Event) bool {
		return e.Barrier == listenertest.BarrierAPIStartupComplete
	})
	listener.Control.Await(t, 0, "the census's startup requests to settle", func(e listenertest.Event) bool {
		return e.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	return listener
}

func (r *liveAPIRig) openWithPrefix(t *testing.T, id, uri, seed, prefix string) {
	t.Helper()
	if uri == "" {
		uri = r.uri
	}
	if prefix == "" {
		prefix = r.prefix + "_fixture." + id
	}
	r.listener.Control.API(t, listenertest.APICommand{
		Action: "open",
		Client: id,
		URL:    uri,
		Seed:   seed,
		Prefix: prefix,
	})
}

func (r *liveAPIRig) open(t *testing.T, id, uri, seed string) {
	t.Helper()
	r.openWithPrefix(t, id, uri, seed, "")
}

func (r *liveAPIRig) call(t *testing.T, id, method, stream, name string, oversized bool) listenertest.APIResult {
	t.Helper()
	call := fmt.Sprintf("%s-%s-%s-%d", id, method, name, time.Now().UnixNano())
	seq := r.listener.Control.Seq(t)
	result := r.listener.Control.API(t, listenertest.APICommand{
		Action:    "call",
		Client:    id,
		Call:      call,
		Method:    method,
		Stream:    stream,
		Name:      name,
		Oversized: oversized,
		Timeout:   "10s",
	})
	r.listener.Control.Await(t, seq, "native call "+call+" to settle", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventAPINativeCallSettled && e.Reason == call
	})
	apiProofOf(t).native(listenertest.APICommand{Action: "call", Client: id, Call: call, Method: method, Stream: stream, Name: name, Oversized: oversized, Timeout: "10s"}, result)
	return result
}

func (r *liveAPIRig) recorded(t *testing.T) map[string]uint64 {
	t.Helper()
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]uint64)
	for prefix, subjects := range r.recorder.Subjects() {
		if !slices.Contains(r.prefixes, prefix) {
			continue
		}
		for _, subject := range subjects {
			counts[bus.JetStreamAPIFamily(subject)]++
		}
	}
	return counts
}

func (r *liveAPIRig) recordedPrefix(t *testing.T, prefix string) int {
	t.Helper()
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return r.recorder.Counts()[prefix]
}

// bracketedLiveCut is a bank cut read between two flushes of the recorder: bgBefore and bgAfter count
// the requests on the listener's own prefix the recorder held before and after the scrape, by
// family, and totalBefore and totalAfter those on every prefix of the rig. epoch is the cut's number
// among the bank's cuts, and outcomes every operation outcome the control stream reported up to it.
type bracketedLiveCut struct {
	cut                     listenertest.APICut
	bgBefore, bgAfter       map[string]uint64
	totalBefore, totalAfter map[string]uint64
	epoch                   uint64
	outcomes                []settledOperation
	// ledger is the background ledger of the rig that took the cut.
	ledger *backgroundLedger
}

func (r *liveAPIRig) recordedSnapshot(t *testing.T) (total map[string]uint64, bg map[string]uint64) {
	t.Helper()
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	total = make(map[string]uint64)
	bg = make(map[string]uint64)
	bgPrefix := r.prefixes[0]
	for prefix, subjects := range r.recorder.Subjects() {
		if !slices.Contains(r.prefixes, prefix) {
			continue
		}
		for _, subject := range subjects {
			fam := bus.JetStreamAPIFamily(subject)
			total[fam]++
			if prefix == bgPrefix {
				bg[fam]++
			}
		}
	}
	return total, bg
}

// readRecordedAPICut never returns an invalid cut. On rejection, the parser's
// partial raw answer counts can also diagnose a recorder inequality; they are
// not used as complete endpoint evidence or to compute an interval.
func readRecordedAPICut(t *testing.T, body string, recorded map[string]uint64) listenertest.APICut {
	t.Helper()
	cut, err := listenertest.ReadAPICut(body)
	if err != nil {
		problems := []string{fmt.Sprintf("incomplete JetStream API cut: %v", err)}
		for family, total := range cut.Families {
			if total.R > recorded[family] {
				problems = append(problems, fmt.Sprintf("%s answers exceed recorder requests: %d > %d", family, total.R, recorded[family]))
			}
		}
		t.Fatalf("%s", strings.Join(problems, "; "))
	}
	return cut
}

func (r *liveAPIRig) cutBracketed(t *testing.T) bracketedLiveCut {
	t.Helper()
	before, bgBefore := r.recordedSnapshot(t)
	body := r.listener.Metrics(t)
	after, bgAfter := r.recordedSnapshot(t)
	apiProofOf(t).cut(r.listener.URL, before, after, bgBefore, bgAfter)
	cut := readRecordedAPICut(t, body, after)
	for family, total := range cut.Families {
		if total.R > after[family] || before[family] > total.A-total.F {
			t.Fatalf("%s: answers %d <= recorder [%d,%d] <= A-F %d failed", family, total.R, before[family], after[family], total.A-total.F)
		}
	}
	epoch := r.readOutcomes(t, cut)
	return bracketedLiveCut{cut: cut, bgBefore: bgBefore, bgAfter: bgAfter, totalBefore: before, totalAfter: after,
		epoch: epoch, outcomes: r.outcomes, ledger: &r.background}
}

// settledOperation is one operation outcome as the listener's control stream reported it: its key,
// the number of the bank's cuts copied before the outcome was counted, and the number copied before
// its operation's latest answer since its last outcome, nil for none.
type settledOperation struct {
	key      string
	epoch    uint64
	answered *uint64
}

// readOutcomes reads the control stream of the listener whose cut was just scraped. It returns that
// cut's number, from its api-cut-copied report, and adds every operation outcome report to the
// rig's until they hold, for each outcome key, as many outcomes counted before the cut as the cut
// counts: an outcome's report follows its count by moments, so it waits on no clock.
func (r *liveAPIRig) readOutcomes(t *testing.T, cut listenertest.APICut) uint64 {
	t.Helper()
	control := r.listener.Control
	if r.outcomesOf != r.listener {
		r.outcomesOf, r.outcomes, r.read, r.epoch = r.listener, nil, 0, 0
	}
	for {
		for _, event := range control.Events(t, r.read) {
			r.read = event.Seq
			switch {
			case event.API == nil:
			case event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierAPICutCopied:
				r.epoch = event.API.Epoch
			case event.Barrier == listenertest.BarrierAPIOperationSettled && (event.Kind == listenertest.EventPassed || event.Kind == listenertest.EventReached):
				api := event.API
				r.outcomes = append(r.outcomes, settledOperation{
					key:      "O " + api.Caller + " " + api.Kind + " " + api.Outcome + " " + api.Code,
					epoch:    api.Epoch,
					answered: api.AnsweredEpoch,
				})
			}
		}
		reported := make(map[string]uint64)
		for _, outcome := range r.outcomes {
			if outcome.epoch < r.epoch {
				reported[outcome.key]++
			}
		}
		complete := true
		for key, n := range cut.Events {
			if !strings.HasPrefix(key, "O ") || reported[key] == n {
				continue
			}
			if reported[key] > n {
				t.Fatalf("the control stream reported %d outcomes %q before the cut numbered %d, which counts %d", reported[key], key, r.epoch, n)
			}
			complete = false
		}
		if complete {
			return r.epoch
		}
		control.Await(t, r.read, "the report of each outcome the cut counted", func(event listenertest.Event) bool {
			return event.Barrier == listenertest.BarrierAPIOperationSettled
		})
	}
}

func (r *liveAPIRig) cut(t *testing.T) listenertest.APICut {
	t.Helper()
	return r.cutBracketed(t).cut
}

func requireLiveAPIBounds(t *testing.T, opening, closing listenertest.APICut, accepted map[string]uint64) {
	t.Helper()
	bounds, err := listenertest.APIInterval(opening, closing)
	if err != nil {
		t.Fatalf("incomplete API interval: %v", err)
	}
	for family, b := range bounds {
		s := accepted[family]
		if s < b.Lower || s > b.Upper {
			t.Fatalf("%s: max(0,dR-B0)=%d <= accepted S=%d <= dR+B1=%d = B0+dA-dF failed: %+v", family, b.Lower, s, b.Upper, b)
		}
		if b.DA+b.DR+b.DF+b.B0+b.B1 != 0 {
			t.Logf("%s: expected/observed B0=%d B1=%d dA=%d dR=%d dF=%d; %d <= accepted S=%d <= %d",
				family, b.B0, b.B1, b.DA, b.DR, b.DF, b.Lower, s, b.Upper)
		}
	}
}

func (r *liveAPIRig) row(t *testing.T, what string, want map[string]uint64, accepted map[string]uint64, work func()) {
	t.Helper()
	apiProofOf(t).sEvidence("fixture_accepted_publish", what, accepted)
	apiProofOf(t).assertion(what + ": opening cut")
	opening := r.cutBracketed(t)
	apiProofOf(t).assertion(what + ": native actions")
	work()
	apiProofOf(t).assertion(what + ": closing cut")
	closing := r.cutBracketed(t)
	apiProofOf(t).assertion(what + ": exact delta")
	wantAll := maps.Clone(want)
	acceptedAll := maps.Clone(accepted)
	reconcileBackground(t, what, r.prefixes[0], opening, closing, wantAll, acceptedAll)
	listenertest.RequireExactAPIDelta(t, what, opening.cut, closing.cut, wantAll)
	apiProofOf(t).assertion(what + ": S bounds")
	requireLiveAPIBounds(t, opening.cut, closing.cut, acceptedAll)
	apiProofOf(t).settled()
}

// reconcileBackground adds to want the listener's own background work that the window from opening
// to closing counted on bgPrefix, the listener's own main prefix, disjoint from every fixture client
// prefix, and to accepted its attempts, which lie within the independent recorder bracket. Each
// attempt, answer and operation outcome of that work counts in this window only when it happened in
// it: the ledger the cuts carry ties the windows of one listener lifetime together
// (backgroundLedger).
func reconcileBackground(t *testing.T, what, bgPrefix string, opening, closing bracketedLiveCut, want, accepted map[string]uint64) {
	t.Helper()
	if opening.ledger == nil || opening.ledger != closing.ledger {
		t.Fatalf("%s: the window's cuts carry no one background ledger", what)
	}
	lines, err := opening.ledger.reconcile(bgPrefix, opening, closing, want, accepted)
	for _, line := range lines {
		t.Logf("%s: %s", what, line)
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// backgroundLane is one kind of request the listener sends on its own inbox prefix while a fixture
// works. attempt and answer are the keys of its attempts and of their answers with no code;
// resolved, the key prefixes of every answer and refusal of its attempts, whatever their code or
// cause; outcomes, the operation outcomes one of its answers can end in; family, the family the
// recorder counts its requests under.
type backgroundLane struct {
	name, family    string
	attempt, answer string
	resolved        []string
	outcomes        []string
}

// backgroundLanes are the listener's own requests a window can hold: its KV watchers' reads of their
// buckets' streams (kvwatch's stream probe, every streamProbeInterval, and the self-health's Check),
// the kept lane's reads, the self-health's durable probe, the session sweep's consumer list, and the
// role-claims watcher's scheduled re-read. That watcher (store.newRoleWatcher) reads its bucket whole
// again a minute after each read that completed (kvwatch.WithScheduledRead(roleClaimRepairInterval),
// internal/store/role_claim_repair.go:26): it installs a new watch, whose ordered consumer nats.go
// creates, and retires the old one, whose consumer nats.go deletes. The re-read's check of the
// bucket's stream before it completes is the STREAM.INFO lane's.
var backgroundLanes = []backgroundLane{
	{name: "STREAM.INFO", family: "STREAM.INFO", attempt: "A STREAM.INFO sdk none", answer: "R STREAM.INFO sdk none none",
		resolved: []string{"R STREAM.INFO sdk none "}},
	{name: "kept-lane STREAM.INFO", family: "STREAM.INFO", attempt: "A STREAM.INFO raw kept_lane", answer: "R STREAM.INFO raw kept_lane none",
		resolved: []string{"R STREAM.INFO raw kept_lane ", "F STREAM.INFO kept_lane "},
		outcomes: []string{"O kept_lane api success none", "O stream_subjects api success none"}},
	{name: "self-health CONSUMER.INFO", family: "CONSUMER.INFO", attempt: "A CONSUMER.INFO sdk none", answer: "R CONSUMER.INFO sdk none none",
		resolved: []string{"R CONSUMER.INFO sdk none "},
		outcomes: []string{"O durable api success none"}},
	{name: "session-sweep CONSUMER.LIST", family: "CONSUMER.LIST", attempt: "A CONSUMER.LIST raw session_consumers", answer: "R CONSUMER.LIST raw session_consumers none",
		resolved: []string{"R CONSUMER.LIST raw session_consumers ", "F CONSUMER.LIST session_consumers "},
		outcomes: []string{"O session_consumers api success none"}},
	{name: "role-claims CONSUMER.CREATE", family: "CONSUMER.CREATE", attempt: "A CONSUMER.CREATE sdk none", answer: "R CONSUMER.CREATE sdk none none",
		resolved: []string{"R CONSUMER.CREATE sdk none "}},
	{name: "role-claims CONSUMER.DELETE", family: "CONSUMER.DELETE", attempt: "A CONSUMER.DELETE sdk none", answer: "R CONSUMER.DELETE sdk none none",
		resolved: []string{"R CONSUMER.DELETE sdk none "}},
}

// resolvedDelta is the count of every answer and refusal of lane's attempts from one cut to a later
// one.
func (lane backgroundLane) resolvedDelta(from, to listenertest.APICut) uint64 {
	var n uint64
	for key := range to.Events {
		for _, prefix := range lane.resolved {
			if strings.HasPrefix(key, prefix) {
				n += eventDelta(from, to, key)
			}
		}
	}
	return n
}

// unresolvedAt is lane's own balance at cut: its attempts that no answer or refusal resolved.
func (lane backgroundLane) unresolvedAt(cut listenertest.APICut) (uint64, error) {
	resolved := lane.resolvedDelta(listenertest.APICut{}, cut)
	if attempts := cut.Events[lane.attempt]; resolved <= attempts {
		return attempts - resolved, nil
	}
	return 0, fmt.Errorf("the cut at %.9f resolved %d %s attempts of %d", cut.At, resolved, lane.name, cut.Events[lane.attempt])
}

// eventDelta is the count of key from one cut to a later one, and 0 where it fell, which the
// window's own interval refuses.
func eventDelta(from, to listenertest.APICut, key string) uint64 {
	if to.Events[key] < from.Events[key] {
		return 0
	}
	return to.Events[key] - from.Events[key]
}

// backgroundLedger carries the listener's own background work across the windows of one listener
// lifetime, so each attempt, answer, request and operation outcome of it counts in the window where
// it happened. An attempt the bank counted before a window's closing cut and answered after it stays
// unanswered at that cut, and its answer counts in the window, or the gap between windows, where it
// landed, never in the window of its attempt.
//
// Over consecutive windows a lane's attempts and answers balance exactly: the attempts it carries
// unanswered out of a window are those it carried into it, plus the window's attempts, less the
// window's answers; no window counts an answer beyond those; and what it carries is part of the
// lane's own balance A-R-F at every cut. The first window of a lifetime carries in every attempt
// unresolved at its opening, since the fixture's work before it has settled. A gap between windows
// carries the lane's attempts less its answers and refusals: the fixture's settled work there
// cancels, and a fixture attempt that the next window answers is named with beforeOpening.
//
// The bank's background attempts and the recorder's background requests balance the same way, by
// family: the ledger carries the background attempts the bank counted by a cut's scrape that the
// server had not received when the cut's second recorder flush ended, less those it received by
// then that were attempted after the scrape. A window adds its background attempts and takes off the
// requests the recorder received on the listener's prefix in it. A gap adds the family's attempts
// less its refusals and takes off the requests the recorder received on every prefix of the rig in
// it, since the fixture's own requests in a gap reach the server within the gap. The first window of
// a lifetime carries in the family's attempts less refusals less every request the recorder holds.
// At every cut what it carries is no more than the family's unresolved attempts that are not the
// fixture's, since the server answers no request it has not received; and the requests the recorder
// held before the cut's scrape are no more than the attempts the bank had counted by it. At the last
// cut of a lifetime (end) every request it carries must be one that a hold of the step keeps unsent.
//
// An operation outcome ends one answer: a window counts an outcome only for an answer counted in it
// or before it that no window counted that outcome for. A gap's answers are owed their outcomes and
// a gap's outcomes pay none, since the fixture's work in a gap can count the same outcome. An outcome
// whose operation counted its last answer before the lifetime's first window, as the control
// stream's epochs say (settledOperation), is carried in to the window where it lands.
type backgroundLedger struct {
	lifetime [4]uint32
	start    float64
	// last is the closing cut of the last window reconciled, nil before the first.
	last *bracketedLiveCut
	// anchor is the epoch of the opening cut of the lifetime's first window.
	anchor uint64
	// unanswered is, by lane, the background attempts that no answer or refusal resolved at last.
	unanswered map[string]uint64
	// answered is, by lane, the background answers the last window counted.
	answered map[string]uint64
	// owed is, by outcome key, the background answers whose outcome no window counted yet.
	owed map[string]uint64
	// carriedIn is, by outcome key, the outcomes the last window counted whose operation counted
	// its last answer before the lifetime's first window.
	carriedIn map[string]uint64
	// unreceived is, by family, the background requests the server had not received at last.
	unreceived map[string]int64
	// fixtureUnresolved is, by family, the fixture's own attempts unresolved at last.
	fixtureUnresolved map[string]int64
	// fixture is, by attempt key, the fixture's attempts since last that the next window answers.
	fixture map[string]uint64
}

// beforeOpening names n attempts of attempt that the fixture made after the last window and before
// the next window's opening cut, and whose answers that window expects.
func (l *backgroundLedger) beforeOpening(attempt string, n uint64) {
	if l.fixture == nil {
		l.fixture = make(map[string]uint64)
	}
	l.fixture[attempt] += n
}

// backgroundFamilies are the families of backgroundLanes, each once, in their order.
func backgroundFamilies() []string {
	var families []string
	for _, lane := range backgroundLanes {
		if !slices.Contains(families, lane.family) {
			families = append(families, lane.family)
		}
	}
	return families
}

// keyFamily is the family a counter key of the bank names, "" for an operation outcome's.
func keyFamily(key string) string {
	if fields := strings.Fields(key); len(fields) > 1 && fields[0] != "O" {
		return fields[1]
	}
	return ""
}

// backgroundCarry is what the ledger carries to a cut: by lane, the background attempts unanswered
// there; by outcome key, the background answers owed an outcome; and by family, the background
// requests the server had not received and the fixture's own unresolved attempts.
type backgroundCarry struct {
	unanswered        map[string]uint64
	owed              map[string]uint64
	unreceived        map[string]int64
	fixtureUnresolved map[string]int64
}

// carryTo carries the ledger to cut, through the gap after the last window or, where cut is the
// first of its lifetime the ledger reaches, from the cut alone, and checks what it carries there. It
// reports whether cut is that first one, and changes nothing of the ledger.
func (l *backgroundLedger) carryTo(bgPrefix string, cut bracketedLiveCut) (backgroundCarry, bool, error) {
	o := cut.cut
	first := l.last == nil || l.lifetime != o.Lifetime || l.start != o.Start
	carry := backgroundCarry{
		unanswered:        make(map[string]uint64, len(backgroundLanes)),
		owed:              make(map[string]uint64),
		unreceived:        make(map[string]int64),
		fixtureUnresolved: make(map[string]int64),
	}
	if !first {
		maps.Copy(carry.owed, l.owed)
		maps.Copy(carry.fixtureUnresolved, l.fixtureUnresolved)
	}
	for _, lane := range backgroundLanes {
		named := l.fixture[lane.attempt]
		carry.fixtureUnresolved[lane.family] += int64(named)
		open, err := lane.unresolvedAt(o)
		if err != nil {
			return carry, first, err
		}
		if first {
			if named > open {
				return carry, first, fmt.Errorf("%d fixture %s attempts named before the lifetime's first window, with %d unresolved at its opening", named, lane.name, open)
			}
			carry.unanswered[lane.name] = open - named
			continue
		}
		attempts, resolved := eventDelta(l.last.cut, o, lane.attempt), lane.resolvedDelta(l.last.cut, o)
		if named > attempts {
			return carry, first, fmt.Errorf("%d fixture %s attempts named before the opening, of %d the gap before it counted", named, lane.name, attempts)
		}
		gap := l.unanswered[lane.name] + attempts - named
		if resolved > gap {
			return carry, first, fmt.Errorf("the gap before the opening resolved %d %s attempts, of %d background attempts carried into it or made in it", resolved, lane.name, gap)
		}
		carry.unanswered[lane.name] = gap - resolved
		if carry.unanswered[lane.name] > open {
			return carry, first, fmt.Errorf("%d background %s attempts carried unanswered to the opening, beyond the %d the lane holds unresolved there", carry.unanswered[lane.name], lane.name, open)
		}
		for _, key := range lane.outcomes {
			carry.owed[key] += eventDelta(l.last.cut, o, lane.answer)
		}
	}
	for _, family := range backgroundFamilies() {
		sent := func(c listenertest.APICut) int64 { return int64(c.Families[family].A) - int64(c.Families[family].F) }
		if first {
			carry.unreceived[family] = sent(o) - int64(cut.totalAfter[family])
		} else {
			carry.unreceived[family] = l.unreceived[family] + sent(o) - sent(l.last.cut) - (int64(cut.totalAfter[family]) - int64(l.last.totalAfter[family]))
		}
		if err := requestsAt("opening", bgPrefix, family, cut, carry.unreceived[family], carry.fixtureUnresolved[family]); err != nil {
			return carry, first, err
		}
	}
	return carry, first, nil
}

// requestsAt checks the background requests of family on bgPrefix that the server had not received
// at cut, unreceived, against the family's own unresolved attempts there less the fixture's, fixture,
// and against the requests the recorder held before the cut's scrape.
func requestsAt(where, bgPrefix, family string, cut bracketedLiveCut, unreceived, fixture int64) error {
	unresolved := cut.cut.Families[family].B - fixture
	if unresolved < 0 {
		return fmt.Errorf("the %s holds %d %s attempts unresolved, fewer than the fixture's %d", where, cut.cut.Families[family].B, family, fixture)
	}
	if unreceived > unresolved {
		return fmt.Errorf("%d background %s requests on %s the server had not received at the %s, beyond the %d background attempts unresolved there", unreceived, family, bgPrefix, where, unresolved)
	}
	if early := unreceived + int64(cut.bgAfter[family]) - int64(cut.bgBefore[family]); early < 0 {
		return fmt.Errorf("the recorder held %d background %s requests on %s before the %s's scrape that the bank had not counted by it", -early, family, bgPrefix, where)
	}
	return nil
}

// carryRequests carries the background requests of each family that the server had not received
// through the window from opening to closing: those carried to the opening, plus the window's
// background attempts, less the requests the recorder received on bgPrefix in the window. It checks
// them at the closing against fixture, the fixture's own unresolved attempts there.
func carryRequests(bgPrefix string, opening, closing bracketedLiveCut, carried map[string]int64, attempts map[string]uint64, fixture map[string]int64) (map[string]int64, error) {
	unreceived := make(map[string]int64, len(carried))
	for _, family := range backgroundFamilies() {
		received := int64(closing.bgAfter[family]) - int64(opening.bgAfter[family])
		unreceived[family] = carried[family] + int64(attempts[family]) - received
		if err := requestsAt("closing", bgPrefix, family, closing, unreceived[family], fixture[family]); err != nil {
			return nil, err
		}
	}
	return unreceived, nil
}

// carriedInOutcomes counts, by outcome key, the outcomes counted in the window from opening to
// closing whose operation counted its last answer before anchor, the opening cut of the lifetime's
// first window.
func carriedInOutcomes(anchor uint64, opening, closing bracketedLiveCut) map[string]uint64 {
	in := make(map[string]uint64)
	for _, outcome := range closing.outcomes {
		if outcome.epoch >= opening.epoch && outcome.epoch < closing.epoch && outcome.answered != nil && *outcome.answered < anchor {
			in[outcome.key]++
		}
	}
	return in
}

// reconcile carries the ledger to opening, through the gap after the last window or into the
// lifetime's first window, and then through the window to closing, adding the window's own
// background counts to want and its background attempts to accepted. It returns, for the log, what
// each lane and family carried, and an error, with neither map and the ledger unchanged, where a
// count breaks a balance.
func (l *backgroundLedger) reconcile(bgPrefix string, opening, closing bracketedLiveCut, want, accepted map[string]uint64) ([]string, error) {
	o, c := opening.cut, closing.cut
	if o.Lifetime != c.Lifetime || o.Start != c.Start {
		return nil, fmt.Errorf("the window's cuts are of different lifetimes")
	}
	carry, first, err := l.carryTo(bgPrefix, opening)
	if err != nil {
		return nil, err
	}
	anchor := l.anchor
	if first {
		anchor = opening.epoch
	}
	fixture := maps.Clone(carry.fixtureUnresolved)
	for key, n := range want {
		switch family := keyFamily(key); {
		case !slices.Contains(backgroundFamilies(), family):
		case strings.HasPrefix(key, "A "):
			fixture[family] += int64(n)
		default:
			fixture[family] -= int64(n)
		}
	}

	// beyond is the window's count of key beyond what the fixture's work expects of it.
	beyond := func(key string) uint64 { return max(eventDelta(o, c, key), want[key]) - want[key] }
	carriedIn := carriedInOutcomes(anchor, opening, closing)
	type laneWindow struct{ attempts, answers, unanswered uint64 }
	windows := make([]laneWindow, len(backgroundLanes))
	owed := carry.owed
	outcomes := make(map[string]uint64)
	credited := make(map[string]uint64)
	attempts := make(map[string]uint64)
	for i, lane := range backgroundLanes {
		w := laneWindow{attempts: beyond(lane.attempt), answers: beyond(lane.answer)}
		if w.answers > carry.unanswered[lane.name]+w.attempts {
			return nil, fmt.Errorf("the window counted %d background %s answers, with %d background attempts unanswered at its opening and %d made in it", w.answers, lane.name, carry.unanswered[lane.name], w.attempts)
		}
		w.unanswered = carry.unanswered[lane.name] + w.attempts - w.answers
		closed, err := lane.unresolvedAt(c)
		if err != nil {
			return nil, err
		}
		if w.unanswered > closed {
			return nil, fmt.Errorf("%d background %s attempts unanswered at the closing, beyond the %d the lane holds unresolved there", w.unanswered, lane.name, closed)
		}
		for _, key := range lane.outcomes {
			n := beyond(key)
			credited[key] = min(n, carriedIn[key])
			if n-credited[key] > owed[key]+w.answers {
				return nil, fmt.Errorf("the window counted %d background outcomes %q, %d of them carried in, with %d background %s answers owing one", n, key, credited[key], owed[key]+w.answers, lane.name)
			}
			owed[key] = owed[key] + w.answers - (n - credited[key])
			outcomes[key] = n
		}
		attempts[lane.family] += w.attempts
		windows[i] = w
	}
	unreceived, err := carryRequests(bgPrefix, opening, closing, carry.unreceived, attempts, fixture)
	if err != nil {
		return nil, err
	}

	var lines []string
	unanswered := make(map[string]uint64, len(backgroundLanes))
	answered := make(map[string]uint64, len(backgroundLanes))
	for i, lane := range backgroundLanes {
		w := windows[i]
		unanswered[lane.name], answered[lane.name] = w.unanswered, w.answers
		line := fmt.Sprintf("background %s on %s: %d unanswered at the opening + %d attempted - %d answered = %d unanswered at the closing",
			lane.name, bgPrefix, carry.unanswered[lane.name], w.attempts, w.answers, w.unanswered)
		shown := carry.unanswered[lane.name]+w.attempts+w.answers > 0
		if w.attempts > 0 {
			want[lane.attempt] += w.attempts
		}
		if w.answers > 0 {
			want[lane.answer] += w.answers
		}
		for _, key := range lane.outcomes {
			if n := outcomes[key]; n > 0 {
				want[key] += n
				line += fmt.Sprintf("; %d outcomes %q, %d of them carried in from answers before the lifetime's first window", n, key, credited[key])
				shown = true
			}
		}
		if shown {
			lines = append(lines, line)
		}
	}
	for _, family := range backgroundFamilies() {
		received := closing.bgAfter[family] - opening.bgAfter[family]
		if carry.unreceived[family] != 0 || unreceived[family] != 0 || attempts[family]+received > 0 {
			lines = append(lines, fmt.Sprintf("background %s requests on %s: %d unreceived at the opening + %d attempted - %d received = %d unreceived at the closing, of %d background attempts unresolved there",
				family, bgPrefix, carry.unreceived[family], attempts[family], received, unreceived[family], c.Families[family].B-fixture[family]))
		}
		if attempts[family] > 0 {
			accepted[family] += attempts[family]
		}
	}
	l.lifetime, l.start, l.last, l.anchor = c.Lifetime, c.Start, &closing, anchor
	l.unanswered, l.answered, l.owed, l.carriedIn = unanswered, answered, owed, credited
	l.unreceived, l.fixtureUnresolved = unreceived, fixture
	clear(l.fixture)
	return lines, nil
}

// end carries the ledger to final, the last cut of its lifetime, through the gap after the last
// window, and requires every background request of each family that the server never received to
// be one that the step's holds keep unsent: the family's unresolved background attempts at final, no
// more than held, the attempts those holds took, are exactly the requests the server had not
// received there. It returns, for the log, what each family carried.
func (l *backgroundLedger) end(bgPrefix string, final bracketedLiveCut, held map[string]uint64) ([]string, error) {
	carry, first, err := l.carryTo(bgPrefix, final)
	if err != nil {
		return nil, err
	}
	if first {
		return nil, fmt.Errorf("no window of the lifetime that the last cut ends was reconciled")
	}
	var lines []string
	for _, family := range backgroundFamilies() {
		unresolved := final.cut.Families[family].B - carry.fixtureUnresolved[family]
		unreceived := carry.unreceived[family]
		if unreceived != unresolved || unresolved > int64(held[family]) {
			return nil, fmt.Errorf("at the lifetime's last cut, %d background %s requests on %s the server never received, and %d background attempts unresolved, of which the step's holds took %d: every unresolved attempt must be one the step holds unsent", unreceived, family, bgPrefix, unresolved, held[family])
		}
		lines = append(lines, fmt.Sprintf("background %s requests on %s at the lifetime's last cut: %d the server never received, each held unsent by the step (its holds took %d)", family, bgPrefix, unreceived, held[family]))
	}
	return lines, nil
}

// syntheticLiveCut is a bracketed cut of ledger holding the counts events names, at at and numbered
// epoch, each family's totals summed from them. The recorder holds bg[family][0] and
// bg[family][1] requests on the listener's prefix before and after the scrape, and fixture[family]
// more on the fixture's; outcomes are the outcome reports read up to the cut.
func syntheticLiveCut(ledger *backgroundLedger, at float64, epoch uint64, events map[string]uint64, bg map[string][2]uint64, fixture map[string]uint64, outcomes []settledOperation) bracketedLiveCut {
	c := listenertest.APICut{
		Families: make(map[string]listenertest.APITotals),
		Events:   events,
		Lifetime: [4]uint32{1, 2, 3, 4}, Start: 1, At: at, Present: true,
	}
	for _, family := range listenertest.APIFamilies {
		c.Families[family] = listenertest.APITotals{}
	}
	for key, n := range events {
		family := keyFamily(key)
		if family == "" {
			continue
		}
		total := c.Families[family]
		switch key[0] {
		case 'A':
			total.A += n
		case 'R':
			total.R += n
		case 'F':
			total.F += n
		}
		c.Families[family] = total
	}
	for family, total := range c.Families {
		total.B = int64(total.A) - int64(total.R) - int64(total.F)
		c.Families[family] = total
	}
	cut := bracketedLiveCut{cut: c, bgBefore: map[string]uint64{}, bgAfter: map[string]uint64{}, totalBefore: map[string]uint64{}, totalAfter: map[string]uint64{},
		epoch: epoch, outcomes: outcomes, ledger: ledger}
	for family, recorded := range bg {
		cut.bgBefore[family], cut.bgAfter[family] = recorded[0], recorded[1]
		cut.totalBefore[family], cut.totalAfter[family] = recorded[0]+fixture[family], recorded[1]+fixture[family]
	}
	return cut
}

// syntheticWindow reconciles the window from opening to closing as a row does, and requires the
// background counts it adds to want to be expected.
func syntheticWindow(t *testing.T, what string, opening, closing bracketedLiveCut, expected map[string]uint64) {
	t.Helper()
	want, accepted := map[string]uint64{}, map[string]uint64{}
	reconcileBackground(t, what, "_INBOX_synthetic", opening, closing, want, accepted)
	listenertest.RequireExactAPIDelta(t, what, opening.cut, closing.cut, want)
	requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
	if !maps.Equal(want, expected) {
		t.Fatalf("%s: background counts %v, want %v", what, want, expected)
	}
}

// TestABackgroundAnswerCountsInTheWindowItLandsIn reconciles windows of synthetic cuts. The
// listener attempts a STREAM.INFO of its own in one window, its request reaches the server after the
// closing cut's scrape and the bank counts its answer after that cut; it attempts another in the gap
// after the window; the next window counts both answers and no attempt. Each window expects what it
// counted. The fixture's answer counted twice leaves the next window an answer that no background
// attempt is left for, which breaks the balance.
func TestABackgroundAnswerCountsInTheWindowItLandsIn(t *testing.T) {
	t.Parallel()
	ledger := &backgroundLedger{}
	cut := func(at float64, attempts, answers, recordedBefore, recordedAfter, fixture uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, at, 0, map[string]uint64{"A STREAM.INFO sdk none": attempts, "R STREAM.INFO sdk none none": answers},
			map[string][2]uint64{"STREAM.INFO": {recordedBefore, recordedAfter}}, map[string]uint64{"STREAM.INFO": fixture}, nil)
	}
	syntheticWindow(t, "the window of the attempt", cut(10, 3, 3, 3, 3, 0), cut(11, 4, 3, 3, 4, 0), map[string]uint64{"A STREAM.INFO sdk none": 1})
	syntheticWindow(t, "the window of the answers", cut(12, 5, 3, 5, 5, 0), cut(13, 5, 5, 5, 5, 0), map[string]uint64{"R STREAM.INFO sdk none none": 2})

	ledger.beforeOpening("A STREAM.INFO sdk none", 2)
	want := map[string]uint64{"R STREAM.INFO sdk none none": 1}
	if _, err := ledger.reconcile("_INBOX_synthetic", cut(14, 7, 5, 5, 5, 2), cut(15, 7, 7, 5, 5, 2), want, map[string]uint64{}); err == nil {
		t.Fatalf("the fixture's answer counted twice passed as a background answer: %v", want)
	}
}

// TestABackgroundRequestTheServerReceivesAfterACutIsCarriedToTheNextWindow reconciles windows of
// synthetic cuts. The bank counts the listener's STREAM.INFO attempt in one window and the server
// receives its request only after that window's second recorder flush: the window carries it out
// unreceived, and the next window, where the recorder holds it and another, takes it off. A
// request answered and never received breaks the balance. At the lifetime's last cut, a request
// the server never received passes only as one a hold of the step keeps unsent.
func TestABackgroundRequestTheServerReceivesAfterACutIsCarriedToTheNextWindow(t *testing.T) {
	t.Parallel()
	ledger := &backgroundLedger{}
	cut := func(at float64, attempts, answers, recordedBefore, recordedAfter uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, at, 0, map[string]uint64{"A STREAM.INFO sdk none": attempts, "R STREAM.INFO sdk none none": answers},
			map[string][2]uint64{"STREAM.INFO": {recordedBefore, recordedAfter}}, nil, nil)
	}
	syntheticWindow(t, "the window of the unreceived request", cut(10, 3, 3, 3, 3), cut(11, 4, 3, 3, 3), map[string]uint64{"A STREAM.INFO sdk none": 1})
	if ledger.unreceived["STREAM.INFO"] != 1 {
		t.Fatalf("the window carried %d STREAM.INFO requests out unreceived, want 1", ledger.unreceived["STREAM.INFO"])
	}
	syntheticWindow(t, "the window that receives it", cut(12, 4, 3, 3, 3), cut(13, 5, 5, 5, 5),
		map[string]uint64{"A STREAM.INFO sdk none": 1, "R STREAM.INFO sdk none none": 2})
	if ledger.unreceived["STREAM.INFO"] != 0 {
		t.Fatalf("the window carried %d STREAM.INFO requests out unreceived, want 0", ledger.unreceived["STREAM.INFO"])
	}

	want := map[string]uint64{}
	if _, err := ledger.reconcile("_INBOX_synthetic", cut(14, 5, 5, 5, 5), cut(15, 6, 6, 5, 5), want, map[string]uint64{}); err == nil {
		t.Fatalf("a request the bank answered and the server never received passed: %v", want)
	}
	held := cut(16, 6, 5, 5, 5)
	if _, err := ledger.end("_INBOX_synthetic", held, map[string]uint64{"STREAM.INFO": 1}); err != nil {
		t.Fatalf("a request a hold keeps unsent at the lifetime's last cut failed: %v", err)
	}
	if _, err := ledger.end("_INBOX_synthetic", held, map[string]uint64{}); err == nil {
		t.Fatal("a request the server never received and no hold keeps unsent passed at the lifetime's last cut")
	}
}

// TestAnOutcomeWhoseAnswerCameBeforeTheFirstWindowIsCarriedIn reconciles windows of synthetic cuts.
// The listener's durable probe counts its CONSUMER.INFO answer before the lifetime's first window
// opens and its outcome in that window: the control stream's epochs carry the outcome in. An outcome
// whose answer came after the first window's opening is carried in by no window, and one counted
// with no answer owing it breaks the balance.
func TestAnOutcomeWhoseAnswerCameBeforeTheFirstWindowIsCarriedIn(t *testing.T) {
	t.Parallel()
	ledger := &backgroundLedger{}
	answered := func(epoch uint64) *uint64 { return &epoch }
	outcomes := []settledOperation{
		{key: "O durable api success none", epoch: 5, answered: answered(4)},
		{key: "O durable api success none", epoch: 7, answered: answered(6)},
	}
	cut := func(at float64, epoch, settled uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, at, epoch, map[string]uint64{"A CONSUMER.INFO sdk none": 1, "R CONSUMER.INFO sdk none none": 1, "O durable api success none": settled},
			map[string][2]uint64{"CONSUMER.INFO": {1, 1}}, nil, outcomes)
	}
	syntheticWindow(t, "the lifetime's first window", cut(10, 5, 0), cut(11, 6, 1), map[string]uint64{"O durable api success none": 1})
	if ledger.carriedIn["O durable api success none"] != 1 {
		t.Fatalf("the first window carried in %d outcomes, want 1", ledger.carriedIn["O durable api success none"])
	}
	want := map[string]uint64{}
	if _, err := ledger.reconcile("_INBOX_synthetic", cut(12, 7, 1), cut(13, 8, 2), want, map[string]uint64{}); err == nil {
		t.Fatalf("an outcome no answer owes passed: %v", want)
	}
}

// TestARoleClaimsReReadCountsInTheWindowItHappensIn reconciles a window of synthetic cuts that holds
// the role-claims watcher's scheduled re-read: it creates the new watch's consumer and deletes the
// old watch's, each request on the listener's prefix and answered in the window, which counts all
// four. At the lifetime's last cut, a create of it that the server never received fails: no step
// holds it unsent.
func TestARoleClaimsReReadCountsInTheWindowItHappensIn(t *testing.T) {
	t.Parallel()
	ledger := &backgroundLedger{}
	cut := func(at float64, creates, created, deletes, deleted, recordedCreates, recordedDeletes uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, at, 0, map[string]uint64{
			"A CONSUMER.CREATE sdk none": creates, "R CONSUMER.CREATE sdk none none": created,
			"A CONSUMER.DELETE sdk none": deletes, "R CONSUMER.DELETE sdk none none": deleted,
		}, map[string][2]uint64{"CONSUMER.CREATE": {recordedCreates, recordedCreates}, "CONSUMER.DELETE": {recordedDeletes, recordedDeletes}}, nil, nil)
	}
	syntheticWindow(t, "the window of the re-read", cut(10, 2, 2, 1, 1, 2, 1), cut(11, 3, 3, 2, 2, 3, 2), map[string]uint64{
		"A CONSUMER.CREATE sdk none": 1, "R CONSUMER.CREATE sdk none none": 1,
		"A CONSUMER.DELETE sdk none": 1, "R CONSUMER.DELETE sdk none none": 1,
	})
	if _, err := ledger.end("_INBOX_synthetic", cut(12, 4, 3, 2, 2, 3, 2), map[string]uint64{}); err == nil {
		t.Fatal("a role-claims create that the server never received and no step holds passed at the lifetime's last cut")
	}
}

func liveAPICounts(parts ...map[string]uint64) map[string]uint64 {
	all := make(map[string]uint64)
	for _, part := range parts {
		for key, n := range part {
			all[key] += n
		}
	}
	return all
}

func liveSDK(family, code string, n uint64) map[string]uint64 {
	return map[string]uint64{"A " + family + " sdk none": n, "R " + family + " sdk none " + code: n}
}

func liveOperation(caller, outcome, code string, n uint64) map[string]uint64 {
	return map[string]uint64{"O " + caller + " api " + outcome + " " + code: n}
}

// drainFlushRelay passes normal NATS traffic and lets respMux's drain flush finish
// before holding the final DRAINING_PUBS FlushTimeout PONG, so J5 observes native
// DRAINING_PUBS without altering nats.go's DrainTimeout.
type drainFlushRelay struct {
	addr    string
	target  string
	mu      sync.Mutex
	armed   bool
	pass    int
	release chan struct{}
	closed  bool
	ln      net.Listener
	conns   []net.Conn
}

func startDrainFlushRelay(t testing.TB, targetURL string) *drainFlushRelay {
	t.Helper()
	parsed, err := url.Parse(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relay := &drainFlushRelay{
		addr:    ln.Addr().String(),
		target:  parsed.Host,
		release: make(chan struct{}),
		ln:      ln,
	}
	go relay.serve()
	t.Cleanup(relay.Close)
	return relay
}

func (d *drainFlushRelay) URL(baseURL string) string {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "nats://" + d.addr
	}
	parsed.Host = d.addr
	return parsed.String()
}

func (d *drainFlushRelay) Arm(passPongs int) {
	d.mu.Lock()
	d.armed = true
	d.pass = passPongs
	d.mu.Unlock()
}

func (d *drainFlushRelay) Release() {
	d.mu.Lock()
	if d.armed {
		d.armed = false
		close(d.release)
		d.release = make(chan struct{})
	}
	d.mu.Unlock()
}

func (d *drainFlushRelay) Close() {
	d.Release()
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	conns := slices.Clone(d.conns)
	d.mu.Unlock()
	_ = d.ln.Close()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (d *drainFlushRelay) serve() {
	for {
		clientConn, err := d.ln.Accept()
		if err != nil {
			return
		}
		serverConn, err := net.Dial("tcp", d.target)
		if err != nil {
			_ = clientConn.Close()
			continue
		}
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			_ = clientConn.Close()
			_ = serverConn.Close()
			return
		}
		d.conns = append(d.conns, clientConn, serverConn)
		d.mu.Unlock()
		go func() {
			defer clientConn.Close()
			defer serverConn.Close()
			_, _ = io.Copy(serverConn, clientConn)
		}()
		go func() {
			defer clientConn.Close()
			defer serverConn.Close()
			reader := bufio.NewReader(serverConn)
			for {
				line, err := reader.ReadBytes('\n')
				if len(line) > 0 {
					if bytes.Equal(line, []byte("PONG\r\n")) {
						d.mu.Lock()
						armed := d.armed
						var wait chan struct{}
						if armed {
							if d.pass > 0 {
								d.pass--
							} else {
								wait = d.release
							}
						}
						d.mu.Unlock()
						if wait != nil {
							<-wait
						}
					}
					if _, werr := clientConn.Write(line); werr != nil {
						return
					}
					upper := bytes.ToUpper(line)
					if bytes.HasPrefix(upper, []byte("MSG ")) || bytes.HasPrefix(upper, []byte("HMSG ")) {
						fields := strings.Fields(string(line))
						if len(fields) >= 4 {
							if size, perr := strconv.Atoi(fields[len(fields)-1]); perr == nil && size >= 0 {
								payload := make([]byte, size+2)
								if _, rerr := io.ReadFull(reader, payload); rerr != nil {
									return
								}
								if _, werr := clientConn.Write(payload); werr != nil {
									return
								}
							}
						}
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}
}

// This proof keeps SDK callbacks, raw send boundaries and repository operations
// separate, against real child processes, one recorder and private fixture state.
func TestJetStreamRequestObservationsKeepTheirSourcesAndCuts(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is required; this process proof must not skip")
	}
	startAPIProofExport(t)
	apiProofOf(t).entered()
	database := storetest.Open(t)
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, "jsapi-restricted")
	grant.Publish.Deny = append(grant.Publish.Deny,
		"$JS.API.CONSUMER.INFO."+bus.Stream+".denied",
		"notifications.team.jsapi_denied",
		"$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".denied",
	)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	const prefix = "_INBOX_jsapi_live"
	const dispatchPrefix = "_INBOX_jsapi_dispatch"
	const offPrefix = "_INBOX_jsapi_off"
	const restrictedPrefix = "_INBOX.jsapi_restricted"
	allPrefixes := []string{
		prefix, prefix + "_fixture", prefix + "_restart", prefix + "_ordered", prefix + "_ordered_gen2", restrictedPrefix,
		prefix + "_j5_draining", prefix + "_j5_max_payload", prefix + "_j5_reconnect_buffer", prefix + "_j5_validation",
		dispatchPrefix,
		offPrefix, offPrefix + "_fixture",
		offPrefix + "_j5_draining", offPrefix + "_j5_max_payload", offPrefix + "_j5_reconnect_buffer", offPrefix + "_j5_validation",
	}
	recorder := testnats.RecordJSAPI(t, server.AdminURL, allPrefixes...)
	apiProofOf(t).recorder(recorder)
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	apiProofOf(t).binary("listener", listenertest.ObservationTag, binary)
	listener := startLiveAPIListener(t, binary, server.AdminURL, "jsapi-live", prefix)
	dispatch := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: server.AdminURL,
		Env:     map[string]string{"DISPATCH_NATS_INBOX_PREFIX": dispatchPrefix},
	})
	apiProofOf(t).binary("dispatch", "normal", dispatch.Cmd.Path)
	dispatch.waitHealthy(t)
	t.Cleanup(func() {
		dispatch.Terminate(t)
		dispatch.WaitExit(t, "SIGTERM")
	})
	apiProofOf(t).assertion("setup: Dispatch readiness cut")
	dispatchBefore := make(map[string]uint64)
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, subject := range recorder.Subjects()[dispatchPrefix] {
		dispatchBefore[bus.JetStreamAPIFamily(subject)]++
	}
	dispatchBody := string(dispatch.call(t, "GET", "/metrics", "", 200))
	if err := recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	dispatchAfter := make(map[string]uint64)
	for _, subject := range recorder.Subjects()[dispatchPrefix] {
		dispatchAfter[bus.JetStreamAPIFamily(subject)]++
	}
	apiProofOf(t).cut(dispatch.url(""), dispatchBefore, dispatchAfter, nil, nil)
	dispatchCut := readRecordedAPICut(t, dispatchBody, dispatchAfter)
	apiProofOf(t).assertion("setup: Dispatch recorder bounds")
	var dispatchTotal uint64
	for family, total := range dispatchCut.Families {
		dispatchTotal += total.A
		if total.R > dispatchAfter[family] || dispatchBefore[family] > total.A-total.F {
			t.Fatalf("Dispatch %s: answers %d <= recorder [%d,%d] <= A-F %d failed", family, total.R, dispatchBefore[family], dispatchAfter[family], total.A-total.F)
		}
	}
	apiProofOf(t).assertion("setup: Dispatch attempts at readiness")
	if dispatchTotal == 0 {
		t.Fatal("Dispatch recorded zero JetStream API attempts at readiness")
	}
	apiProofOf(t).sEvidence("recorder_requests", "setup: Dispatch zero-start bounds", dispatchAfter)
	apiProofOf(t).assertion("setup: Dispatch zero-start bounds")
	requireLiveAPIBounds(t, listenertest.APIAtStart(dispatchCut), dispatchCut, dispatchAfter)
	apiProofOf(t).assertion("setup: fixtures")

	admin := testnats.Connect(t, server.AdminURL)
	adminJS, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	const directStream = "JSAPI_DIRECT"
	if _, err := adminJS.CreateStream(testwait.Context(t), jetstream.StreamConfig{
		Name:        directStream,
		Subjects:    []string{"jsapi.direct.>"},
		Storage:     jetstream.MemoryStorage,
		AllowDirect: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := adminJS.Publish(testwait.Context(t), "jsapi.direct.errbody", []byte(`{"error":{"code":404,"err_code":10037}}`)); err != nil {
		t.Fatal(err)
	}

	r := &liveAPIRig{
		listener: listener,
		binary:   binary,
		uri:      server.AdminURL,
		seed:     seed,
		prefix:   prefix,
		recorder: recorder,
		prefixes: []string{
			prefix, prefix + "_fixture", prefix + "_ordered", prefix + "_ordered_gen2", restrictedPrefix,
			prefix + "_j5_draining", prefix + "_j5_max_payload", prefix + "_j5_reconnect_buffer", prefix + "_j5_validation",
		},
	}
	apiProofOf(t).rig(r)
	t.Cleanup(func() {
		if r.listener != nil {
			if _, exited := r.listener.ExitCode(); !exited {
				r.listener.Stopped(t)
			}
		}
	})
	r.open(t, "foreground", "", "")
	r.open(t, "concurrent", "", "")
	apiProofOf(t).settled()

	t.Run("J1/coded_answers", func(t *testing.T) {
		apiProofOf(t).entered()
		want := liveAPICounts(
			liveSDK("STREAM.INFO", "none", 1),
			liveSDK("CONSUMER.INFO", "10014", 1),
			liveSDK("DIRECT.GET", "none", 1),
			liveSDK("DIRECT.GET", "404", 1),
			map[string]uint64{
				"A CONSUMER.CREATE raw durable":       1,
				"R CONSUMER.CREATE raw durable 10149": 1,
			},
			liveOperation("stream_subjects", "success", "none", 1),
			liveOperation("durable", "coded_error", "10014", 1),
			liveOperation("durable", "coded_error", "10149", 1),
			liveOperation("kv", "success", "none", 1),
			liveOperation("kv", "coded_error", "10037", 1),
		)
		accepted := map[string]uint64{"STREAM.INFO": 1, "CONSUMER.INFO": 1, "CONSUMER.CREATE": 1, "DIRECT.GET": 2}
		// The forced order of the first window's outcomes: the listener's durable probe counts its
		// answer before J1's opening cut, the lifetime's first, and its outcome waits at a hold until
		// the window releases it, so J1 counts an outcome whose answer came before it.
		probe := r.holdProbeAnswer(t)
		t.Cleanup(func() {
			if probe != nil {
				r.listener.Control.Release(t, probe.hold.ID)
			}
		})
		seq := r.listener.Control.Seq(t)
		r.row(t, "J1 native coded answers and direct-header fixtures", want, accepted, func() {
			released := probe
			probe = nil
			r.releaseProbeAnswer(t, released)
			if got := r.call(t, "foreground", "legacy_stream_info", bus.Stream, "", false); got.Error != "" {
				t.Fatal(got.Error)
			}
			if got := r.call(t, "foreground", "legacy_consumer_info", bus.Stream, "missing", false); got.Error == "" {
				t.Fatal("missing consumer was answered successfully")
			}
			if got := r.call(t, "foreground", "raw_update_consumer", bus.Stream, "missing", false); got.Error == "" {
				t.Fatal("raw missing consumer was answered successfully")
			}
			if got := r.call(t, "foreground", "direct_get", directStream, "jsapi.direct.errbody", false); got.Error != "" {
				t.Fatalf("direct_get on stored JSON error-shaped body failed: %s", got.Error)
			}
			if got := r.call(t, "foreground", "direct_get", directStream, "jsapi.direct.missing", false); got.Error == "" {
				t.Fatal("direct_get on missing subject returned success")
			}
			r.listener.Control.Await(t, seq, "J1 operation-settled report for direct-get 10037", func(e listenertest.Event) bool {
				return e.Barrier == listenertest.BarrierAPIOperationSettled && e.API != nil && e.API.Caller == "kv" && e.API.Code == "10037"
			})
		})
		apiProofOf(t).assertion("J1 carried-in outcome of the durable probe")
		if carried := r.background.carriedIn["O durable api success none"]; carried < 1 {
			t.Fatalf("J1 carried in %d outcomes of the durable probe whose answer the hold kept before its opening, want at least 1", carried)
		}
		apiProofOf(t).settled()
		apiProofOf(t).hookReports(r.listener)
	})

	t.Run("J2/compound_and_concurrent", func(t *testing.T) {
		apiProofOf(t).entered()
		want := liveAPICounts(
			liveSDK("CONSUMER.INFO", "10014", 1),
			liveSDK("CONSUMER.CREATE", "none", 1),
			liveSDK("STREAM.INFO", "none", 1),
			liveOperation("durable", "success", "none", 1),
			liveOperation("stream_subjects", "success", "none", 1),
		)
		seq := r.listener.Control.Seq(t)
		r.row(t, "J2 lookup/create with concurrent native SDK work", want, map[string]uint64{"CONSUMER.INFO": 1, "CONSUMER.CREATE": 1, "STREAM.INFO": 1}, func() {
			var calls sync.WaitGroup
			for _, id := range []string{"foreground", "concurrent"} {
				calls.Go(func() {
					method, name := "legacy_add_consumer", "jsapi-compound"
					if id == "concurrent" {
						method, name = "legacy_stream_info", ""
					}
					if got := r.call(t, id, method, bus.Stream, name, false); got.Error != "" {
						t.Error(got.Error)
					}
				})
			}
			calls.Wait()
			r.listener.Control.Await(t, seq, "J2 compound durable operation-settled report", func(e listenertest.Event) bool {
				return e.Barrier == listenertest.BarrierAPIOperationSettled && e.API != nil && e.API.Caller == "durable" && e.API.Outcome == "success"
			})
		})
		apiProofOf(t).hookReports(r.listener)
	})

	t.Run("J3/listing_pages", func(t *testing.T) { liveAPIListingPages(t, binary) })

	t.Run("J4/permission_sets", func(t *testing.T) {
		apiProofOf(t).entered()
		r.openWithPrefix(t, "restricted", server.URL(), seed, restrictedPrefix)
		denials := len(server.PermissionViolations())
		want := liveAPICounts(
			liveSDK("STREAM.INFO", "none", 2),
			map[string]uint64{"A CONSUMER.INFO sdk none": 2},
			liveOperation("stream_subjects", "success", "none", 2),
			liveOperation("durable", "returned_error", "none", 2),
		)
		r.row(t, "J4 accepted and denied API sets", want, map[string]uint64{"STREAM.INFO": 2, "CONSUMER.INFO": 2}, func() {
			for range 2 {
				if got := r.call(t, "restricted", "legacy_stream_info", bus.Stream, "", false); got.Error != "" {
					t.Fatal(got.Error)
				}
			}
			for range 2 {
				if got := r.call(t, "restricted", "legacy_consumer_info", bus.Stream, "denied", false); got.Error == "" {
					t.Fatal("denied API request returned success")
				}
			}
			testwait.Until(t, "two native API permission violations", func() (int, bool) {
				n := len(server.PermissionViolations()) - denials
				return n, n == 2
			})
		})
		denials = len(server.PermissionViolations())
		r.row(t, "J4 denied stream publications are not API requests", map[string]uint64{"O stored_publish publish returned_error none": 2}, map[string]uint64{}, func() {
			for range 2 {
				if got := r.call(t, "restricted", "publish", bus.Stream, "notifications.team.jsapi_denied", false); got.Error == "" {
					t.Fatal("denied stream publish returned success")
				}
			}
			testwait.Until(t, "two native stream publish violations", func() (int, bool) {
				n := len(server.PermissionViolations()) - denials
				return n, n == 2
			})
		})
		denials = len(server.PermissionViolations())
		r.row(t, "J4 denied NEXT requests are not API requests", map[string]uint64{}, map[string]uint64{}, func() {
			for range 2 {
				if got := r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "restricted", Call: fmt.Sprintf("j4-next-%d", time.Now().UnixNano()), Method: "next", Stream: bus.Stream, Name: "denied", Timeout: "1s"}); got.Error == "" {
					t.Fatal("denied NEXT returned success")
				}
			}
			testwait.Until(t, "two native NEXT permission violations", func() (int, bool) {
				n := len(server.PermissionViolations()) - denials
				return n, n == 2
			})
		})
		apiProofOf(t).hookReports(r.listener)
	})

	counted := make(map[string]liveAPINativeEvidence)
	t.Run("J5/local_refusals", func(t *testing.T) { maps.Copy(counted, r.nativeRefusals(t, true)) })
	t.Run("J6/unclear_ends", func(t *testing.T) {
		apiProofOf(t).entered()
		maps.Copy(counted, r.nativeUnclearEnds(t, true))
		apiProofOf(t).assertion("J6 no requests-in-flight series")
		requireNoInFlightBalanceSeries(t, r.listener.Metrics(t))
		apiProofOf(t).settled()
		apiProofOf(t).hookReports(r.listener)
	})
	t.Run("J5_J6/counts_off", func(t *testing.T) {
		apiProofOf(t).entered()
		offBinary := listenertest.Binary(t, listenertest.Build{
			Tags: []string{listenertest.ObservationTag},
			X:    []string{"github.com/sjawhar/envoy/internal/bus.apiObservationCountsBuild=off"},
		})
		apiProofOf(t).binary("listener", "counts_off", offBinary)
		off := &liveAPIRig{
			listener: startLiveAPIListener(t, offBinary, r.uri, "jsapi-off", offPrefix),
			binary:   offBinary,
			uri:      r.uri,
			prefix:   offPrefix,
			recorder: recorder,
			prefixes: []string{
				offPrefix, offPrefix + "_fixture",
				offPrefix + "_j5_draining", offPrefix + "_j5_max_payload", offPrefix + "_j5_reconnect_buffer", offPrefix + "_j5_validation",
			},
		}
		plain := off.nativeRefusals(t, false)
		maps.Copy(plain, off.nativeUnclearEnds(t, false))
		apiProofOf(t).countsOff(counted, plain)
		apiProofOf(t).assertion("J5_J6 counts-on/off native parity")
		if !maps.Equal(counted, plain) {
			t.Fatalf("counts-on/off native errors or recorded requests differ: counted=%v off=%v", counted, plain)
		}
		t.Logf("counts-on/off expected=%v observed=%v", counted, plain)
		apiProofOf(t).assertion("J5_J6 counts-off listener stopped")
		off.listener.Stopped(t)
		apiProofOf(t).settled()
	})

	t.Run("J7/late_answer", func(t *testing.T) { r.lateAnswer(t) })
	t.Run("J8/late_raw_refusal", func(t *testing.T) { r.lateRefusal(t) })
	parentT := t
	t.Run("J9/cuts_and_lifetimes", func(t *testing.T) {
		apiProofOf(t).entered()
		liveAPICoherentCuts(t)
		r.endLifetime(t, "J9 the first listener lifetime's end")
		r.restart(parentT, t)
		apiProofOf(t).settled()
		apiProofOf(t).hookReports(r.listener)
	})
	t.Run("J10/every_reset_request", func(t *testing.T) {
		r.everyResetRequest(t, adminJS)
		r.endLifetime(t, "J10 the restarted listener lifetime's end")
	})
}

func requireNoInFlightBalanceSeries(t *testing.T, metricsText string) {
	t.Helper()
	sawBalanceHelp := false
	for line := range strings.Lines(metricsText) {
		if strings.HasPrefix(line, "# HELP "+bus.JetStreamAPIBalanceMetric+" ") {
			sawBalanceHelp = true
			if !strings.Contains(line, "never requests in flight") {
				t.Fatalf("J6 unresolved balance HELP does not disclaim requests in flight: %s", line)
			}
			continue
		}
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		name, _, _ := strings.Cut(strings.Fields(line)[0], "{")
		lower := strings.ToLower(name)
		if strings.Contains(lower, "in_flight") || strings.Contains(lower, "inflight") {
			t.Fatalf("J6 found a requests-in-flight metric series %q: %s", name, line)
		}
	}
	if !sawBalanceHelp {
		t.Fatalf("J6 missing HELP line for %s", bus.JetStreamAPIBalanceMetric)
	}
}

// liveAPINativeEvidence compares native returned errors and server requests, not
// accounting-derived classifications, between separately linked builds.
type liveAPINativeEvidence struct {
	Error    string
	Requests int
}

// backgroundInfo selects the SDK STREAM.INFO requests, which name no caller. Once a J5 row's fixture
// call has settled, every one of them is the listener's own.
var backgroundInfo = listenertest.Selector{Family: "STREAM.INFO", Origin: "sdk", Caller: "none"}

// parkedHold is a hold a forced order arms, after the control stream's event seq.
type parkedHold struct {
	hold listenertest.Hold
	seq  uint64
}

// parkBackgroundAnswers holds every answer to backgroundInfo before the bank counts it. fixture is
// the fixture's own SDK STREAM.INFO attempts that no answer or refusal resolved. It returns once the
// bank has counted an attempt after the hold was armed, whose answer the hold takes, and the answer
// of every other attempt the bank holds unanswered waits at the hold: so each of those requests
// reached the server before the window's closing cut, and the window counts their attempts made in
// it and none of the held answers. It reads the bank and the hold alone, never the ledger.
func (r *liveAPIRig) parkBackgroundAnswers(t *testing.T, fixture uint64) *parkedHold {
	t.Helper()
	lane := backgroundLanes[0]
	control := r.listener.Control
	parked := &parkedHold{seq: control.Seq(t)}
	parked.hold = control.Arm(t, listenertest.BarrierAPIAnswerBeforeAccounting, backgroundInfo)
	read := func() (attempts, unanswered uint64) {
		cut := listenertest.MustAPICut(t, r.listener.Metrics(t))
		unresolved, err := lane.unresolvedAt(cut)
		if err != nil || unresolved < fixture {
			t.Fatalf("the lane holds %d %s attempts unresolved, with %d of the fixture's: %v", unresolved, lane.name, fixture, err)
		}
		return cut.Events[lane.attempt], unresolved - fixture
	}
	armed, _ := read()
	for after := parked.seq; ; {
		var waiting uint64
		for _, event := range control.Events(t, parked.seq) {
			if event.Kind == listenertest.EventReached && event.Hold == parked.hold.ID {
				waiting++
			}
			after = event.Seq
		}
		if attempts, unanswered := read(); attempts > armed && waiting == unanswered {
			return parked
		}
		control.Await(t, after, "a background STREAM.INFO attempt after the hold, and every unanswered one's answer at it", func(event listenertest.Event) bool {
			return event.Family == backgroundInfo.Family && event.Origin == backgroundInfo.Origin &&
				((event.Kind == listenertest.EventPassed && (event.Barrier == listenertest.BarrierAPIAttemptRecorded || event.Barrier == listenertest.BarrierAPIAnswerAccounted)) ||
					(event.Kind == listenertest.EventReached && event.Hold == parked.hold.ID))
		})
	}
}

// releaseBackgroundAnswers releases parked's hold and returns, once the bank has counted every answer
// the hold took, how many it took: the window it runs in counts them all.
func (r *liveAPIRig) releaseBackgroundAnswers(t *testing.T, parked *parkedHold) uint64 {
	t.Helper()
	control := r.listener.Control
	seq := control.Seq(t)
	control.Release(t, parked.hold.ID)
	var held uint64
	for _, event := range control.Events(t, parked.seq) {
		if event.Kind == listenertest.EventReached && event.Hold == parked.hold.ID {
			held++
		}
	}
	for after := seq; ; {
		// Each answer counted after the release was released by the hold or passed its barrier after
		// it, so once the counts cover both, the bank has counted every answer the hold took.
		var released, passed, counted uint64
		for _, event := range control.Events(t, seq) {
			after = event.Seq
			if event.Family != backgroundInfo.Family || event.Origin != backgroundInfo.Origin {
				continue
			}
			switch {
			case event.Kind == listenertest.EventReleased && event.Hold == parked.hold.ID:
				released++
			case event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierAPIAnswerBeforeAccounting:
				passed++
			case event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierAPIAnswerAccounted:
				counted++
			}
		}
		if released == held && counted >= released+passed {
			return held
		}
		control.Await(t, after, fmt.Sprintf("the %d answers the hold took to be counted", held), func(event listenertest.Event) bool {
			return event.Family == backgroundInfo.Family && event.Origin == backgroundInfo.Origin &&
				(event.Kind == listenertest.EventReleased || event.Barrier == listenertest.BarrierAPIAnswerAccounted)
		})
	}
}

// parkBackgroundRequests holds every SDK STREAM.INFO request after the bank counts its attempt and
// before nats.go sends it, and returns once one waits at the hold: the window it runs in counts that
// attempt, and the server receives none of the held requests before the hold's release.
func (r *liveAPIRig) parkBackgroundRequests(t *testing.T) *parkedHold {
	t.Helper()
	control := r.listener.Control
	parked := &parkedHold{seq: control.Seq(t)}
	parked.hold = control.Arm(t, listenertest.BarrierAPIAttemptRecorded, backgroundInfo)
	control.AwaitReached(t, parked.seq, parked.hold)
	return parked
}

// releaseBackgroundRequests releases parked's hold and returns, once every request it held went out
// and the bank counted an answer to every SDK STREAM.INFO attempt but the fixture's own unresolved
// ones, fixture, how many requests it held: the window it runs in receives and answers them all.
func (r *liveAPIRig) releaseBackgroundRequests(t *testing.T, parked *parkedHold, fixture uint64) uint64 {
	t.Helper()
	lane := backgroundLanes[0]
	control := r.listener.Control
	seq := control.Seq(t)
	control.Release(t, parked.hold.ID)
	var held uint64
	for _, event := range control.Events(t, parked.seq) {
		if event.Kind == listenertest.EventReached && event.Hold == parked.hold.ID {
			held++
		}
	}
	for after := seq; ; {
		var released uint64
		for _, event := range control.Events(t, seq) {
			after = event.Seq
			if event.Kind == listenertest.EventReleased && event.Hold == parked.hold.ID {
				released++
			}
		}
		unresolved, err := lane.unresolvedAt(listenertest.MustAPICut(t, r.listener.Metrics(t)))
		if err != nil {
			t.Fatal(err)
		}
		if released == held && unresolved == fixture {
			return held
		}
		control.Await(t, after, fmt.Sprintf("the %d requests the hold took to be answered", held), func(event listenertest.Event) bool {
			return event.Family == backgroundInfo.Family && event.Origin == backgroundInfo.Origin &&
				(event.Kind == listenertest.EventReleased || event.Barrier == listenertest.BarrierAPIAttemptRecorded || event.Barrier == listenertest.BarrierAPIAnswerAccounted)
		})
	}
}

// holdProbeAnswer arms a hold on every SDK CONSUMER.INFO answer once the bank has counted it, starts
// the listener's own durable probe, and returns once an answer waits at the hold: the probe's
// operation outcome stays uncounted until the hold's release.
func (r *liveAPIRig) holdProbeAnswer(t *testing.T) *parkedHold {
	t.Helper()
	control := r.listener.Control
	parked := &parkedHold{seq: control.Seq(t)}
	parked.hold = control.Arm(t, listenertest.BarrierAPIAnswerAccounted, listenertest.Selector{Family: "CONSUMER.INFO", Origin: "sdk", Caller: "none"})
	control.ProbeBinding(t)
	control.AwaitReached(t, parked.seq, parked.hold)
	return parked
}

// releaseProbeAnswer releases parked's hold and returns once the durable probe holdProbeAnswer started
// has returned, so the bank has counted its operation outcome.
func (r *liveAPIRig) releaseProbeAnswer(t *testing.T, parked *parkedHold) {
	t.Helper()
	control := r.listener.Control
	seq := control.Seq(t)
	control.Release(t, parked.hold.ID)
	control.Await(t, seq, "the durable probe whose answer was held to return", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventBindingProbeReturned
	})
}

// endLifetime takes the last cut of the listener's lifetime. It holds every new request of the
// background lanes' families after the bank counts its attempt and before its send, waits until
// every other background attempt of those families is resolved, cuts, and requires the requests the
// server never received to be exactly the held ones (backgroundLedger.end), naming each by its
// labels. It releases the holds.
func (r *liveAPIRig) endLifetime(t *testing.T, what string) {
	t.Helper()
	control := r.listener.Control
	seq := control.Seq(t)
	families := backgroundFamilies()
	holds := make(map[string]listenertest.Hold, len(families))
	for _, family := range families {
		holds[family] = control.Arm(t, listenertest.BarrierAPIAttemptRecorded, listenertest.Selector{Family: family})
	}
	defer func() {
		for _, hold := range holds {
			control.Release(t, hold.ID)
		}
	}()
	held := func() (map[string]uint64, map[string]uint64, uint64) {
		byFamily, byLabels := make(map[string]uint64), make(map[string]uint64)
		after := seq
		for _, event := range control.Events(t, seq) {
			after = event.Seq
			if event.Kind == listenertest.EventReached && event.Hold == holds[event.Family].ID {
				byFamily[event.Family]++
				byLabels[event.Family+" "+event.Origin+" "+event.Caller]++
			}
		}
		return byFamily, byLabels, after
	}
	fixture := r.background.fixtureUnresolved
	for {
		byFamily, _, after := held()
		cut := listenertest.MustAPICut(t, r.listener.Metrics(t))
		quiet := true
		for _, family := range families {
			quiet = quiet && cut.Families[family].B-fixture[family] == int64(byFamily[family])
		}
		if quiet {
			break
		}
		control.Await(t, after, "every background attempt of the lanes' families resolved or held", func(event listenertest.Event) bool {
			return slices.Contains(families, event.Family) && (event.Barrier == listenertest.BarrierAPIAttemptRecorded ||
				event.Barrier == listenertest.BarrierAPIAnswerAccounted || event.Barrier == "api-raw-refusal-accounted")
		})
	}
	final := r.cutBracketed(t)
	byFamily, byLabels, _ := held()
	lines, err := r.background.end(r.prefixes[0], final, byFamily)
	for _, line := range lines {
		t.Logf("%s: %s", what, line)
	}
	for _, labels := range slices.Sorted(maps.Keys(byLabels)) {
		t.Logf("%s: the step held %d %s requests unsent at the lifetime's last cut", what, byLabels[labels], labels)
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (r *liveAPIRig) nativeRefusals(t *testing.T, counted bool) map[string]liveAPINativeEvidence {
	t.Helper()
	apiProofOf(t).entered()
	evidence := make(map[string]liveAPINativeEvidence)
	// parked and requests are the holds of the forced orders below while what they took waits at them.
	var parked, requests *parkedHold
	t.Cleanup(func() {
		for _, hold := range []*parkedHold{parked, requests} {
			if hold != nil {
				r.listener.Control.Release(t, hold.hold.ID)
			}
		}
	})
	for _, cause := range []string{"draining", "max_payload", "reconnect_buffer"} {
		clientPrefix := r.prefix + "_j5_" + cause
		id := "refusal-" + cause
		var proxy *testnats.Proxy
		var drainRelay *drainFlushRelay
		dialURL := r.uri
		switch cause {
		case "draining":
			drainRelay = startDrainFlushRelay(t, r.uri)
			dialURL = drainRelay.URL(r.uri)
		case "reconnect_buffer":
			proxy = testnats.StartProxy(t, r.uri)
			dialURL = proxy.URL()
		}
		apiProofOf(t).assertion("J5 " + cause + ": client setup")
		r.openWithPrefix(t, id, dialURL, "", clientPrefix)
		if cause == "draining" {
			// Pass the PONG(s) that finish draining active subscriptions (respMux), then hold
			// the final DRAINING_PUBS FlushTimeout PONG so the connection genuinely enters DRAINING_PUBS.
			subs := r.listener.Control.API(t, listenertest.APICommand{Action: "status", Client: id}).NumSubscriptions
			drainRelay.Arm(subs)
			r.listener.Control.API(t, listenertest.APICommand{Action: "drain", Client: id})
			testwait.Until(t, "the native connection to enter DRAINING_PUBS with its final flush held", func() (string, bool) {
				status := r.listener.Control.API(t, listenertest.APICommand{Action: "status", Client: id}).Status
				return status, status == "DRAINING_PUBS"
			})
		}
		if cause == "reconnect_buffer" {
			proxy.Cut()
			testwait.Until(t, "the native connection to reconnect with no reconnect buffer", func() (string, bool) {
				status := r.listener.Control.API(t, listenertest.APICommand{Action: "status", Client: id}).Status
				return status, status == "RECONNECTING"
			})
		}
		before := r.recordedPrefix(t, clientPrefix)
		for _, path := range []string{"raw", "legacy", "typed"} {
			method, family, caller := "raw_consumer_names", "CONSUMER.NAMES", "stream_subjects"
			if path == "raw" && cause == "max_payload" {
				method, family, caller = "raw_update_consumer", "CONSUMER.CREATE", "durable"
			}
			if path == "legacy" {
				method, family, caller = "legacy_add_stream", "STREAM.CREATE", "stream_subjects"
			}
			if path == "typed" {
				method, family, caller = "typed_create_stream", "STREAM.CREATE", ""
			}
			want := map[string]uint64{"A " + family + " sdk none": 1}
			if path == "raw" {
				want = map[string]uint64{
					"A " + family + " raw " + caller:           1,
					"F " + family + " " + caller + " " + cause: 1,
				}
			}
			if caller != "" {
				maps.Copy(want, liveOperation(caller, "returned_error", "none", 1))
			}
			var result listenertest.APIResult
			work := func() { result = r.call(t, id, method, "JSAPI_REFUSAL", "missing", cause == "max_payload") }
			switch {
			case !counted:
				apiProofOf(t).assertion("J5 " + cause + " " + path + ": native call")
				work()
			case cause == "max_payload" && path == "legacy":
				// The forced order: the listener attempts one of its own STREAM.INFO in this window and its
				// answer waits at a hold past the closing cut, so the window counts the attempt alone.
				// Every SDK STREAM.INFO of the fixture so far, in J1, J2, J4 and each client's open, was answered.
				r.row(t, "J5 "+cause+" "+path, want, map[string]uint64{}, func() {
					work()
					parked = r.parkBackgroundAnswers(t, 0)
				})
				if r.background.unanswered["STREAM.INFO"] == 0 {
					t.Fatalf("J5 %s %s closed with no background STREAM.INFO attempt unanswered", cause, path)
				}
			case cause == "max_payload" && path == "typed":
				// The next window releases the answers and counts them, against the attempts carried into it.
				var held uint64
				r.row(t, "J5 "+cause+" "+path, want, map[string]uint64{}, func() {
					work()
					released := parked
					parked = nil
					held = r.releaseBackgroundAnswers(t, released)
				})
				if answered := r.background.answered["STREAM.INFO"]; answered < held {
					t.Fatalf("J5 %s %s counted %d background STREAM.INFO answers, with %d held answers released in it", cause, path, answered, held)
				}
			case cause == "reconnect_buffer" && path == "legacy":
				// The forced order of the requests: one of the listener's own STREAM.INFO waits after the
				// bank counted its attempt and before its send, past this window's closing cut, so the
				// window counts an attempt whose request the server receives only in a later window.
				r.row(t, "J5 "+cause+" "+path, want, map[string]uint64{}, func() {
					work()
					requests = r.parkBackgroundRequests(t)
				})
				if r.background.unreceived["STREAM.INFO"] < 1 {
					t.Fatalf("J5 %s %s closed with no background STREAM.INFO request carried unreceived", cause, path)
				}
			case cause == "reconnect_buffer" && path == "typed":
				// The next window releases the requests, well within the probe's 10 s read bound; the
				// server receives and answers them in it, against the requests carried into it.
				var held uint64
				r.row(t, "J5 "+cause+" "+path, want, map[string]uint64{}, func() {
					work()
					released := requests
					requests = nil
					held = r.releaseBackgroundRequests(t, released, 0)
				})
				if answered := r.background.answered["STREAM.INFO"]; answered < held {
					t.Fatalf("J5 %s %s counted %d background STREAM.INFO answers, with %d held requests released in it", cause, path, answered, held)
				}
			default:
				r.row(t, "J5 "+cause+" "+path, want, map[string]uint64{}, work)
			}
			apiProofOf(t).assertion("J5 " + cause + " " + path + ": native error")
			proved := (cause == "draining" && result.Draining) ||
				(cause == "max_payload" && result.MaxPayload) ||
				(cause == "reconnect_buffer" && result.ReconnectBuffer)
			if !proved {
				t.Fatalf("J5 %s %s did not return the required native error: %+v", cause, path, result)
			}
			apiProofOf(t).assertion("J5 " + cause + " " + path + ": no request delivered")
			delta := r.recordedPrefix(t, clientPrefix) - before
			if delta != 0 {
				t.Fatalf("J5 %s %s delivered %d requests under %s, want zero", cause, path, delta, clientPrefix)
			}
			evidence[cause+"/"+path] = liveAPINativeEvidence{result.Error, delta}
		}
		apiProofOf(t).assertion("J5 " + cause + ": no deferred request")
		if drainRelay != nil {
			drainRelay.Release()
		}
		if proxy != nil {
			proxy.Restore()
			testwait.Until(t, "the refused connection to reconnect", func() (string, bool) {
				status := r.listener.Control.API(t, listenertest.APICommand{Action: "status", Client: id}).Status
				return status, status == "CONNECTED"
			})
			r.listener.Control.API(t, listenertest.APICommand{Action: "flush", Client: id})
		}
		if postDelta := r.recordedPrefix(t, clientPrefix) - before; postDelta != 0 {
			t.Fatalf("J5 %s delivered %d deferred requests after reconnect/flush under %s, want zero", cause, postDelta, clientPrefix)
		}
		r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: id})
	}
	apiProofOf(t).assertion("J5 validation: client setup")
	valPrefix := r.prefix + "_j5_validation"
	r.openWithPrefix(t, "validation", "", "", valPrefix)
	before := r.recordedPrefix(t, valPrefix)
	var result listenertest.APIResult
	work := func() { result = r.call(t, "validation", "raw_update_consumer", bus.Stream, "", false) }
	if counted {
		r.row(t, "J5 validation before the raw send", liveOperation("durable", "returned_error", "none", 1), map[string]uint64{}, work)
	} else {
		apiProofOf(t).assertion("J5 validation before the raw send: native call")
		work()
	}
	apiProofOf(t).assertion("J5 validation before the raw send: native error")
	if !strings.Contains(result.Error, nats.ErrConsumerNameRequired.Error()) {
		t.Fatalf("J5 validation returned %q, want %v", result.Error, nats.ErrConsumerNameRequired)
	}
	apiProofOf(t).assertion("J5 validation before the raw send: no request delivered")
	valDelta := r.recordedPrefix(t, valPrefix) - before
	if valDelta != 0 {
		t.Fatalf("J5 validation delivered %d requests under %s, want zero", valDelta, valPrefix)
	}
	evidence["validation"] = liveAPINativeEvidence{result.Error, valDelta}
	r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: "validation"})
	apiProofOf(t).settled()
	apiProofOf(t).hookReports(r.listener)
	return evidence
}

func (r *liveAPIRig) nativeUnclearEnds(t *testing.T, counted bool) map[string]liveAPINativeEvidence {
	t.Helper()
	apiProofOf(t).entered()
	evidence := make(map[string]liveAPINativeEvidence)
	for _, path := range []string{"legacy", "typed"} {
		for _, end := range []string{"canceled", "closed"} {
			id := "unclear-" + path + "-" + end
			apiProofOf(t).assertion("J6 " + path + " " + end + ": client setup")
			relay := testnats.StartReplyHoldRelay(t, r.uri, "$JS.API.STREAM.INFO."+bus.Stream)
			opened := make(chan struct{})
			go func() {
				defer close(opened)
				r.open(t, id, relay.URL(), "")
			}()
			testwait.Until(t, "the constructor's native stream-info answer to be held", func() (bool, bool) {
				held := relay.Held()
				return held, held
			})
			if err := relay.Release(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the controlled native client to connect", opened)
			if end == "closed" {
				r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: id})
			}
			method := path + "_stream_info"
			want := map[string]uint64{"A STREAM.INFO sdk none": 1}
			if path == "legacy" {
				maps.Copy(want, liveOperation("stream_subjects", "returned_error", "none", 1))
			}
			before := r.recordedPrefix(t, r.prefix+"_fixture")
			var result listenertest.APIResult
			work := func() {
				call := fmt.Sprintf("%s-measured-%d", id, time.Now().UnixNano())
				finished := make(chan listenertest.APIResult, 1)
				go func() {
					finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: id, Call: call, Method: method, Stream: bus.Stream})
				}()
				if end == "canceled" {
					testwait.Until(t, "the native answer to a recorded request to be held", func() (bool, bool) {
						held := relay.Held()
						return held, held
					})
					if r.recordedPrefix(t, r.prefix+"_fixture")-before != 1 {
						t.Fatal("canceling before the recorder confirmed exactly one request")
					}
					r.listener.Control.API(t, listenertest.APICommand{Action: "cancel", Call: call})
				}
				result = testwait.Receive(t, "the native unclear-end call to return", finished)
			}
			accepted := map[string]uint64{}
			if end == "canceled" {
				accepted["STREAM.INFO"] = 1
			}
			if counted {
				r.row(t, "J6 "+path+" "+end, want, accepted, work)
			} else {
				apiProofOf(t).assertion("J6 " + path + " " + end + ": native call")
				work()
			}
			apiProofOf(t).native(listenertest.APICommand{Action: "call", Client: id, Method: method, Stream: bus.Stream}, result)
			apiProofOf(t).assertion("J6 " + path + " " + end + ": native error")
			if (end == "canceled" && !result.Canceled) || (end == "closed" && !result.Closed) {
				t.Fatalf("J6 %s %s returned %+v", path, end, result)
			}
			apiProofOf(t).assertion("J6 " + path + " " + end + ": recorded requests")
			delta := r.recordedPrefix(t, r.prefix+"_fixture") - before
			wantRequests := 0
			if end == "canceled" {
				wantRequests = 1
			}
			if delta != wantRequests {
				t.Fatalf("J6 %s %s recorded %d requests, want %d", path, end, delta, wantRequests)
			}
			apiProofOf(t).assertion("J6 " + path + " " + end + ": client closed")
			evidence[id] = liveAPINativeEvidence{result.Error, delta}
			relay.Drop()
			r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: id})
		}
	}
	apiProofOf(t).settled()
	apiProofOf(t).hookReports(r.listener)
	return evidence
}

func (r *liveAPIRig) lateAnswer(t *testing.T) {
	apiProofOf(t).entered()
	apiProofOf(t).assertion("J7 late answer accounting: parked answer accounting")
	r.open(t, "late-answer", "", "")
	hold := r.listener.Control.Arm(t, listenertest.BarrierAPIAnswerBeforeAccounting, listenertest.Selector{Family: "CONSUMER.INFO", Origin: "sdk"})
	finished := make(chan listenertest.APIResult, 1)
	seq := r.listener.Control.Seq(t)
	go func() {
		finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "late-answer", Call: "late-answer", Method: "typed_consumer_info", Stream: bus.Stream, Name: "jsapi-compound", Timeout: "1s"})
	}()
	r.listener.Control.AwaitReached(t, seq, hold)
	// The bank counted the call's attempt before the opening cut, and the window counts its answer.
	r.background.beforeOpening("A CONSUMER.INFO sdk none", 1)
	// The response arrived within its 1s deadline; only accounting is parked.
	// Passing that deadline puts the opening cut beyond the request deadline.
	timer := time.NewTimer(1100 * time.Millisecond)
	<-timer.C
	apiProofOf(t).assertion("J7 late answer accounting: opening cut")
	opening := r.cutBracketed(t)
	apiProofOf(t).assertion("J7 late answer accounting: native answer")
	r.listener.Control.Release(t, hold.ID)
	if result := testwait.Receive(t, "the native SDK answer after accounting release", finished); result.Error != "" {
		t.Fatal(result.Error)
	}
	apiProofOf(t).assertion("J7 late answer accounting: closing cut")
	closing := r.cutBracketed(t)
	want := map[string]uint64{"R CONSUMER.INFO sdk none none": 1}
	accepted := map[string]uint64{}
	apiProofOf(t).sEvidence("fixture_accepted_publish", "J7 late answer accounting", accepted)
	apiProofOf(t).assertion("J7 late answer accounting: exact delta")
	reconcileBackground(t, "J7 late answer accounting", r.prefixes[0], opening, closing, want, accepted)
	listenertest.RequireExactAPIDelta(t, "J7 late answer accounting", opening.cut, closing.cut, want)
	apiProofOf(t).assertion("J7 late answer accounting: S bounds")
	requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
	apiProofOf(t).settled()
	apiProofOf(t).hookReports(r.listener)
}

func (r *liveAPIRig) lateRefusal(t *testing.T) {
	apiProofOf(t).entered()
	apiProofOf(t).assertion("J8 late raw refusal: parked refusal accounting")
	r.open(t, "late-refusal", "", "")
	hold := r.listener.Control.Arm(t, listenertest.BarrierAPIRawRefusalBeforeAccounting, listenertest.Selector{Family: "CONSUMER.CREATE", Origin: "raw", Caller: "durable"})
	finished := make(chan listenertest.APIResult, 1)
	seq := r.listener.Control.Seq(t)
	call := fmt.Sprintf("late-refusal-%d", time.Now().UnixNano())
	go func() {
		finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "late-refusal", Call: call, Method: "raw_update_consumer", Stream: bus.Stream, Name: "missing", Oversized: true, Timeout: "10s"})
	}()
	r.listener.Control.AwaitReached(t, seq, hold)
	apiProofOf(t).assertion("J8 late raw refusal: opening cut")
	opening := r.cut(t)
	apiProofOf(t).assertion("J8 late raw refusal: native refusal")
	r.listener.Control.Release(t, hold.ID)
	if result := testwait.Receive(t, "the native proved raw refusal after accounting release", finished); !result.MaxPayload {
		t.Fatalf("J8 not a native payload refusal: %+v", result)
	}
	r.listener.Control.Await(t, seq, "J8 native refusal call settled", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventAPINativeCallSettled && e.Reason == call
	})
	apiProofOf(t).assertion("J8 late raw refusal: closing cut")
	closing := r.cut(t)
	apiProofOf(t).assertion("J8 late raw refusal: exact delta")
	listenertest.RequireExactAPIDelta(t, "J8 late raw refusal", opening, closing, liveAPICounts(
		map[string]uint64{"F CONSUMER.CREATE durable max_payload": 1},
		liveOperation("durable", "returned_error", "none", 1),
	))
	apiProofOf(t).assertion("J8 late raw refusal: interval")
	bounds, err := listenertest.APIInterval(opening, closing)
	if err != nil {
		t.Fatal(err)
	}
	b := bounds["CONSUMER.CREATE"]
	if b.B0 != 1 || b.B1 != 0 || b.DA != 0 || b.DR != 0 || b.DF != 1 || b.Upper != 0 {
		t.Fatalf("J8 expected B0=1 B1=0 dA=dR=0 dF=1 both uppers=0; observed %+v", b)
	}
	apiProofOf(t).sEvidence("fixture_accepted_publish", "J8 late raw refusal", map[string]uint64{})
	apiProofOf(t).assertion("J8 late raw refusal: S bounds")
	requireLiveAPIBounds(t, opening, closing, map[string]uint64{})
	apiProofOf(t).settled()
	apiProofOf(t).hookReports(r.listener)
}

func wallSeconds(at time.Time) float64 {
	return float64(at.Unix()) + float64(at.Nanosecond())/1e9
}

func liveAPICoherentCuts(t *testing.T) {
	process := metrics.NewProcessIdentity()
	registry := metrics.New()
	metrics.RegisterProcessLifetime(registry, process)
	bank := bus.NewJetStreamAPIBank(process)
	bank.Register(registry)
	const subject = "$JS.API.STREAM.INFO.isolated"
	var before, after [4]float64
	before[0] = wallSeconds(time.Now())
	bank.SDKAttempt(subject)
	after[0] = wallSeconds(time.Now())
	initial := string(registry.Text(listenertest.APIMetricNames...))
	normal := make(chan string, 1)
	requested := make(chan struct{})
	go func() {
		close(requested)
		normal <- string(registry.Text(listenertest.APIMetricNames...))
	}()
	<-requested
	before[1] = wallSeconds(time.Now())
	bank.SDKAttempt(subject)
	after[1] = wallSeconds(time.Now())
	before[2] = wallSeconds(time.Now())
	bank.SDKAnswer(subject, nil, nil)
	after[2] = wallSeconds(time.Now())
	before[3] = wallSeconds(time.Now())
	bank.SDKAnswer(subject, nil, nil)
	after[3] = wallSeconds(time.Now())
	final := string(registry.Text(listenertest.APIMetricNames...))
	normalBody := testwait.Receive(t, "the racing normal bank cut", normal)
	apiProofOf(t).cutText(map[string]string{"initial": initial, "normal": normalBody, "final": final}, before, after)
	apiProofOf(t).assertion("J9 coherent cuts: normal cut complete")
	cut := listenertest.MustAPICut(t, normalBody)
	end := wallSeconds(time.Now())
	apiProofOf(t).hostTime("J9 coherent cuts: end", end)
	apiProofOf(t).assertion("J9 coherent cuts: normal tuple permissible")
	tuple := cut.Families["STREAM.INFO"]
	permissible := []listenertest.APITotals{{A: 1, B: 1}, {A: 2, B: 2}, {A: 2, R: 1, B: 1}, {A: 2, R: 2}}
	index := slices.Index(permissible, tuple)
	if index < 0 {
		t.Fatalf("J9 impermissible normal tuple %+v", tuple)
	}
	apiProofOf(t).assertion("J9 coherent cuts: normal tuple time")
	lower, upper := before[0], end
	if index > 0 {
		lower = before[index]
	}
	if index < 3 {
		upper = after[index+1]
	}
	if cut.At < lower || cut.At > upper {
		t.Fatalf("J9 tuple %+v timestamp %.9f outside independently observed interval [%.9f,%.9f]", tuple, cut.At, lower, upper)
	}
	t.Logf("J9 normal expected one of %v; observed %+v at %.9f within [%.9f,%.9f]", permissible, tuple, cut.At, lower, upper)

	apiProofOf(t).assertion("J9 coherent cuts: initial and final cuts")
	old := listenertest.MustAPICut(t, initial)
	last := listenertest.MustAPICut(t, final)
	if old.Families["STREAM.INFO"] != permissible[0] || last.Families["STREAM.INFO"] != permissible[3] {
		t.Fatal("J9 completed initial/final snapshots do not establish the required update ordering")
	}
	// Both impossible torn-cut forms: old A=1 with new R=2, F=0 and B=0 or recomputed B=-1.
	for _, balance := range []int64{0, -1} {
		apiProofOf(t).assertion(fmt.Sprintf("J9 coherent cuts: mixed B=%d rejected by the interval", balance))
		mixed := last
		mixed.Families = maps.Clone(last.Families)
		total := mixed.Families["STREAM.INFO"]
		total.A = old.Families["STREAM.INFO"].A
		total.B = balance
		mixed.Families["STREAM.INFO"] = total
		if _, err := listenertest.APIInterval(listenertest.APIAtStart(mixed), mixed); err == nil {
			t.Fatalf("J9 accepted mixed tuple (A=1,R=2,F=0,B=%d) as complete", balance)
		}
		apiProofOf(t).assertion(fmt.Sprintf("J9 coherent cuts: mixed B=%d rejected by the reader", balance))
		mixedText := strings.Replace(final, `envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"} 2`, `envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"} 1`, 1)
		mixedText = strings.Replace(mixedText, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} 0`, fmt.Sprintf(`envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} %d`, balance), 1)
		if _, err := listenertest.ReadAPICut(mixedText); err == nil {
			t.Fatalf("J9 ReadAPICut accepted mixed Prometheus text (A=1,R=2,F=0,B=%d)", balance)
		}
	}
	apiProofOf(t).assertion("J9 coherent cuts: invalid endpoint rejected")
	// Separately inject invalid endpoint evidence (both cut_valid=0 and clamped balance).
	invalid := strings.Replace(final, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} 0`, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} -1`, 1)
	invalid = strings.Replace(invalid, "envoy_jetstream_api_cut_valid 1", "envoy_jetstream_api_cut_valid 0", 1)
	if _, err := listenertest.ReadAPICut(invalid); err == nil {
		t.Fatal("J9 invalid endpoint accepted after clamping")
	}
	apiProofOf(t).assertion("J9 coherent cuts: missing endpoint rejected")
	if _, err := listenertest.APIInterval(old, listenertest.APICut{}); err == nil {
		t.Fatal("J9 missing closing endpoint reported complete")
	}
	apiProofOf(t).settled()
}

func (r *liveAPIRig) restart(owner *testing.T, t *testing.T) {
	apiProofOf(t).assertion("J9 restart: old cut")
	old := r.cut(t)
	apiProofOf(t).hookReports(r.listener)
	apiProofOf(t).assertion("J9 restart: old listener stopped")
	r.listener.Stopped(t)
	before := wallSeconds(time.Now())
	apiProofOf(t).hostTime("J9 restart: host before", before)
	apiProofOf(t).assertion("J9 restart: fresh-prefix listener started")
	prefix := r.prefix + "_restart"
	r.listener = startLiveAPIListener(owner, r.binary, r.uri, "jsapi-live", prefix)
	r.prefixes = []string{prefix, r.prefix + "_ordered", r.prefix + "_ordered_gen2"}
	apiProofOf(t).assertion("J9 restart: closing cut")
	closing := listenertest.MustAPICut(t, r.listener.Metrics(t))
	apiProofOf(t).cut(r.listener.URL, nil, nil, nil, nil)
	after := wallSeconds(time.Now())
	apiProofOf(t).hostTime("J9 restart: host after", after)
	apiProofOf(t).assertion("J9 restart: new lifetime")
	if old.Lifetime == closing.Lifetime {
		t.Fatal("J9 listener restart kept its old lifetime")
	}
	apiProofOf(t).assertion("J9 restart: host clock bound")
	if !(before <= closing.Start && closing.Start <= closing.At && closing.At <= after) {
		t.Fatalf("J9 host clock bound failed: before %.9f <= start %.9f <= cut %.9f <= after %.9f", before, closing.Start, closing.At, after)
	}
	apiProofOf(t).assertion("J9 restart: lifetimes not joined")
	if _, err := listenertest.APIInterval(old, closing); err == nil {
		t.Fatal("J9 joined listener lifetimes across a restart")
	}
	apiProofOf(t).assertion("J9 restart: equal-sample lifetimes not joined")
	// Keep the actual cross-restart window above. Equal samples isolate the lifetime
	// guard so decreased startup counters cannot hide a reader that joins lifetimes.
	sameSamples := closing
	sameSamples.Lifetime, sameSamples.Start, sameSamples.At = old.Lifetime, old.Start, old.At
	if _, err := listenertest.APIInterval(sameSamples, closing); err == nil {
		t.Fatal("J9 joined distinct actual listener lifetimes with equal counter samples")
	}
	t.Logf("J9 equal-sample supplement rejected distinct actual lifetimes %v -> %v", old.Lifetime, closing.Lifetime)
	apiProofOf(t).assertion("J9 restart: fresh-prefix startup recorded")
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	recorded := make(map[string]uint64)
	var totalRecorded uint64
	for _, subject := range r.recorder.Subjects()[prefix] {
		recorded[bus.JetStreamAPIFamily(subject)]++
		totalRecorded++
	}
	if totalRecorded == 0 {
		t.Fatalf("J9 fresh prefix %s recorded zero startup/background requests", prefix)
	}
	apiProofOf(t).assertion("J9 restart: fresh-prefix bounds")
	for family, total := range closing.Families {
		if total.R > recorded[family] || recorded[family] > total.A-total.F {
			t.Fatalf("J9 fresh-prefix %s bounds %d <= recorder %d <= A-F %d failed", family, total.R, recorded[family], total.A-total.F)
		}
	}
	apiProofOf(t).sEvidence("recorder_requests", "J9 restart: zero-start bounds", recorded)
	apiProofOf(t).assertion("J9 restart: zero-start bounds")
	requireLiveAPIBounds(t, listenertest.APIAtStart(closing), closing, recorded)
	t.Logf("J9 restarted lifetime expected new identity and host range [%.9f,%.9f]; observed lifetime=%v start=%.9f cut=%.9f; recorder=%v",
		before, after, closing.Lifetime, closing.Start, closing.At, recorded)
	apiProofOf(t).settled()
}

// resetWireGenerations returns the deliver subjects subscribed on the wire for each reset
// generation under inboxPrefix, excluding the request-reply wildcard and the initial subscription.
func resetWireGenerations(subs []string, inboxPrefix string) []string {
	wantPrefix := inboxPrefix + "."
	var deliverSubs []string
	for _, subject := range subs {
		if !strings.HasPrefix(subject, wantPrefix) {
			continue
		}
		if strings.ContainsAny(subject, "*>") {
			continue
		}
		deliverSubs = append(deliverSubs, subject)
	}
	if len(deliverSubs) <= 1 {
		return nil
	}
	return deliverSubs[1:]
}

// joinResetGenerations joins wire reset generations (by DeliverSubject) to RequestSent hook-return
// reports. It refuses the cut whenever any wire generation lacks a matching create hook-return or
// the required delete hook-returns are absent.
func joinResetGenerations(wireGenerations []string, hookReturned []listenertest.APIReport, requiredDeletes int) (map[string]uint64, error) {
	if len(wireGenerations) == 0 {
		return nil, fmt.Errorf("no reset generation observed on the wire")
	}
	returnedCreatesByDeliver := make(map[string]string)
	byFamily := make(map[string]uint64)
	deletes := 0
	for _, report := range hookReturned {
		switch report.Family {
		case "CONSUMER.DELETE":
			deletes++
			byFamily[report.Family]++
		case "CONSUMER.CREATE", "CONSUMER.DURABLE.CREATE":
			if report.DeliverSubject != "" {
				returnedCreatesByDeliver[report.DeliverSubject] = report.Family
			}
			byFamily[report.Family]++
		}
	}
	for _, deliverSubject := range wireGenerations {
		if _, ok := returnedCreatesByDeliver[deliverSubject]; !ok {
			return nil, fmt.Errorf("wire reset generation %q has no create hook-return report", deliverSubject)
		}
	}
	if deletes < requiredDeletes {
		return nil, fmt.Errorf("observed %d delete hook-return reports, want at least %d", deletes, requiredDeletes)
	}
	return byFamily, nil
}

func (r *liveAPIRig) runResetGenerationsCase(t *testing.T, adminJS jetstream.JetStream, clientID, clientPrefix, orderedSubject string, minGenerations int, bound time.Duration) {
	t.Helper()
	apiProofOf(t).assertion("J10 " + clientID + ": ordered consumer started")
	t.Logf("J10 %s configured real idle heartbeat=%s stated bound=%s minGenerations=%d", clientID, orderedResetIdleHeartbeat, bound, minGenerations)
	if _, err := adminJS.Publish(testwait.Context(t), orderedSubject, []byte(`{"event_id":"jsapi-ordered-seed"}`)); err != nil {
		t.Fatal(err)
	}
	proxy := testnats.StartProxy(t, r.uri)
	r.openWithPrefix(t, clientID, proxy.URL(), "", clientPrefix)
	started := r.call(t, clientID, "ordered", bus.Stream, orderedSubject, false)
	if started.Error != "" || started.Consumer == "" {
		t.Fatalf("J10 %s start ordered consumer failed: %+v", clientID, started)
	}
	t.Logf("J10 %s ordered consumer=%s subscribed and initial message drained", clientID, started.Consumer)

	apiProofOf(t).assertion("J10 " + clientID + ": opening cut")
	seq := r.listener.Control.Seq(t)
	opening := r.cutBracketed(t)
	apiProofOf(t).assertion("J10 " + clientID + ": both parked before closure")
	parkHold := r.listener.Control.Arm(t, listenertest.BarrierAPIResetRequestParked, listenertest.Selector{Origin: "sdk"})
	released := false
	t.Cleanup(func() {
		if !released {
			r.listener.Control.Release(t, parkHold.ID)
		}
	})
	// Admin delete is on the separate admin connection and is never counted as listener work or reset completion.
	if err := adminJS.DeleteConsumer(testwait.Context(t), bus.Stream, started.Consumer); err != nil {
		t.Fatalf("J10 %s admin delete ordered consumer %s: %v", clientID, started.Consumer, err)
	}

	stepCtx, cancelStep := context.WithTimeout(testwait.Context(t), bound)
	defer cancelStep()
	var parkedDeletes uint64
	parkedCreateDeliver := make(map[string]bool)
	parkedSeen := make(map[uint64]bool)
	for parkedDeletes == 0 || len(parkedCreateDeliver) < minGenerations || len(resetWireGenerations(proxy.Subscriptions(), clientPrefix)) < minGenerations {
		ev, ok := r.listener.Control.AwaitWithin(t, stepCtx, seq, fmt.Sprintf("reset delete and %d create(s) parked at closed gate", minGenerations), func(e listenertest.Event) bool {
			return e.Kind == listenertest.EventAPIResetParked && e.API != nil && !parkedSeen[e.API.CallbackID]
		})
		if !ok {
			t.Fatalf("J10 %s both-parked precondition timed out within %s: parkedDeletes=%d parkedCreates=%d wireGenerations=%v",
				clientID, bound, parkedDeletes, len(parkedCreateDeliver), resetWireGenerations(proxy.Subscriptions(), clientPrefix))
		}
		parkedSeen[ev.API.CallbackID] = true
		switch ev.API.Family {
		case "CONSUMER.DELETE":
			parkedDeletes++
		case "CONSUMER.CREATE", "CONSUMER.DURABLE.CREATE":
			key := ev.API.DeliverSubject
			if key == "" {
				key = fmt.Sprintf("id:%d", ev.API.CallbackID)
			}
			parkedCreateDeliver[key] = true
		}
	}
	t.Logf("J10 %s precondition met before connection closure: parkedDeletes=%d parkedCreates=%d wireGenerations=%v",
		clientID, parkedDeletes, len(parkedCreateDeliver), resetWireGenerations(proxy.Subscriptions(), clientPrefix))

	// Only after required delete and create(s) are confirmed parked: close client, wait for client-side EOF on proxy, then release gate.
	apiProofOf(t).assertion("J10 " + clientID + ": client closed")
	r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: clientID})
	if err := proxy.WaitClientEOF(stepCtx, 1); err != nil {
		t.Fatalf("J10 %s proxy did not observe client-side EOF within %s: %v", clientID, bound, err)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": wire generations")
	wireGenerations := resetWireGenerations(proxy.Subscriptions(), clientPrefix)
	if len(wireGenerations) < minGenerations {
		t.Fatalf("J10 %s observed %d wire reset generations %v, want at least %d", clientID, len(wireGenerations), wireGenerations, minGenerations)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": hook-return join")
	r.listener.Control.Release(t, parkHold.ID)
	released = true

	collect := func() (arrived map[uint64]listenertest.APIReport, returned []listenertest.APIReport, returnedIDs map[uint64]bool) {
		arrived = make(map[uint64]listenertest.APIReport)
		returnedIDs = make(map[uint64]bool)
		for _, e := range r.listener.Control.Events(t, seq) {
			if e.API == nil || e.API.CallbackID == 0 {
				continue
			}
			switch e.Kind {
			case listenertest.EventAPIResetArrived:
				arrived[e.API.CallbackID] = *e.API
			case listenertest.EventAPIResetHookReturned:
				returned = append(returned, *e.API)
				returnedIDs[e.API.CallbackID] = true
			}
		}
		return arrived, returned, returnedIDs
	}
	var byFamily map[string]uint64
	for {
		arrived, returned, returnedIDs := collect()
		joined, joinErr := joinResetGenerations(wireGenerations, returned, 1)
		if joinErr == nil && len(returnedIDs) == len(arrived) {
			byFamily = joined
			break
		}
		_, ok := r.listener.Control.AwaitWithin(t, stepCtx, seq, "every wire reset generation and arrival to report hook-return", func(e listenertest.Event) bool {
			return e.Kind == listenertest.EventAPIResetHookReturned && e.API != nil && !returnedIDs[e.API.CallbackID]
		})
		if !ok {
			t.Fatalf("J10 %s wire-to-decorator hook-return join timed out within %s: wire=%v joinErr=%v arrived=%d returned=%d",
				clientID, bound, wireGenerations, joinErr, len(arrived), len(returnedIDs))
		}
	}

	apiProofOf(t).assertion("J10 " + clientID + ": closing cut")
	closing := r.cutBracketed(t)
	apiProofOf(t).assertion("J10 " + clientID + ": nonzero delete and create counts")
	deleteCount := byFamily["CONSUMER.DELETE"]
	createCount := byFamily["CONSUMER.CREATE"] + byFamily["CONSUMER.DURABLE.CREATE"]
	if deleteCount == 0 || createCount < uint64(len(wireGenerations)) {
		t.Fatalf("J10 %s requires nonzero deletes and creates >= wire generations (%d); reconciled=%v", clientID, len(wireGenerations), byFamily)
	}
	var totalCallbacks uint64
	want := make(map[string]uint64, len(byFamily)+2)
	for family, count := range byFamily {
		want["A "+family+" sdk none"] = count
		totalCallbacks += count
	}
	accepted := map[string]uint64{}
	fixtureWant := maps.Clone(want)
	apiProofOf(t).sEvidence("fixture_accepted_publish", "J10 "+clientID, accepted)
	apiProofOf(t).assertion("J10 " + clientID + ": exact delta")
	reconcileBackground(t, "J10 "+clientID, r.prefixes[0], opening, closing, want, accepted)
	listenertest.RequireExactAPIDelta(t, "J10 "+clientID+" reconciled wire generations (RequestSent hook-return accounting completion, not native call return)", opening.cut, closing.cut, want)
	apiProofOf(t).assertion("J10 " + clientID + ": interval")
	bounds, err := listenertest.APIInterval(opening.cut, closing.cut)
	if err != nil {
		t.Fatalf("J10 %s incomplete interval: %v", clientID, err)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": per-family balance")
	// The window's background attempts and answers of a family are exactly what reconcileBackground
	// added to want for it; the rest of each delta is the fixture's parked requests, never answered.
	var totalDB, backgroundDB int64
	for family, count := range byFamily {
		attemptKey, answerKey := "A "+family+" sdk none", "R "+family+" sdk none none"
		attempts, answers := want[attemptKey]-fixtureWant[attemptKey], want[answerKey]-fixtureWant[answerKey]
		b := bounds[family]
		dB := int64(b.B1) - int64(b.B0)
		if b.DA != count+attempts || b.DR != answers || b.DF != 0 || dB != int64(count+attempts)-int64(answers) {
			t.Fatalf("J10 %s %s expected dA=%d dR=%d dF=0 dB=%d, the fixture's %d parked requests and %d background attempts with %d answers; observed %+v",
				clientID, family, count+attempts, answers, int64(count+attempts)-int64(answers), count, attempts, answers, b)
		}
		totalDB += dB
		backgroundDB += int64(attempts) - int64(answers)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": total balance")
	if totalDB != int64(totalCallbacks)+backgroundDB {
		t.Fatalf("J10 %s total balance delta %d != reconciled callbacks %d and background balance %d", clientID, totalDB, totalCallbacks, backgroundDB)
	}
	apiProofOf(t).assertion("J10 " + clientID + ": S bounds")
	requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
	t.Logf("J10 %s ledger (hook-return = accounting completion, not native private call error/sub closure): wireGenerations=%v parkedDeletes=%d parkedCreates=%d reconciled=%v totalDB=%d",
		clientID, wireGenerations, parkedDeletes, len(parkedCreateDeliver), byFamily, totalDB)
	apiProofOf(t).settled()
}

func (r *liveAPIRig) everyResetRequest(t *testing.T, adminJS jetstream.JetStream) {
	apiProofOf(t).entered()
	apiProofOf(t).settled()
	t.Run("wire_join_refuses_missing_generation", func(t *testing.T) {
		apiProofOf(t).assertion("J10 wire join refuses a missing generation")
		wire := []string{"_INBOX_jsapi_live_ordered.gen1", "_INBOX_jsapi_live_ordered.gen2"}
		decorator := []listenertest.APIReport{
			{Family: "CONSUMER.DELETE", Origin: "sdk", Caller: "none", CallbackID: 1},
			{Family: "CONSUMER.CREATE", Origin: "sdk", Caller: "none", CallbackID: 2, DeliverSubject: "_INBOX_jsapi_live_ordered.gen1"},
		}
		if got, err := joinResetGenerations(wire, decorator, 1); err == nil {
			t.Fatalf("J10 wire join accepted 2 wire generations with only 1 create hook-return: %v", got)
		}
		apiProofOf(t).settled()
	})
	r.runResetGenerationsCase(t, adminJS, "ordered", r.prefix+"_ordered", "notifications.team.jsapi_ordered", 1, orderedResetBound)
	t.Run("forced_second_generation", func(t *testing.T) {
		// Hold first generation longer than one activity interval (2 * 5s = 10s) so a second native
		// generation subscribes on the wire and parks its create before Close.
		r.runResetGenerationsCase(t, adminJS, "ordered-gen2", r.prefix+"_ordered_gen2", "notifications.team.jsapi_ordered_gen2", 2, 45*time.Second)
	})
	apiProofOf(t).hookReports(r.listener)
}

func liveAPIListingPages(t *testing.T, binary string) {
	apiProofOf(t).entered()
	apiProofOf(t).settled()
	for _, failure := range []string{"success", "coded", "held"} {
		t.Run(failure, func(t *testing.T) {
			apiProofOf(t).assertion("J3 actual migration " + failure + ": setup")
			_, uri := testnats.Start(t)
			admin := testnats.Connect(t, uri)
			js, err := jetstream.New(admin)
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
				Name:         bus.Stream,
				Subjects:     []string{"notifications.>"},
				Storage:      jetstream.FileStorage,
				MaxConsumers: 2000,
				MaxAge:       72 * time.Hour,
			}); err != nil {
				t.Fatal(err)
			}
			const consumers = 1040
			for index := range consumers {
				config := jetstream.ConsumerConfig{
					Durable:   fmt.Sprintf("jsapi-page-%04d", index),
					AckPolicy: jetstream.AckExplicitPolicy,
				}
				if index == 0 || index == consumers-1 {
					config.FilterSubject = "notifications.>"
				}
				if _, err := js.CreateConsumer(ctx, bus.Stream, config); err != nil {
					t.Fatal(err)
				}
			}
			prefix := "_INBOX_jsapi_pages_" + failure
			recorder := testnats.RecordJSAPI(t, uri, prefix)
			apiProofOf(t).recorder(recorder)
			var relay *testnats.ReplyHoldRelay
			clientURL := uri
			if failure == "held" {
				relay = testnats.StartReplyHoldRelay(t, uri, bus.StreamConsumerNamesSubject)
				clientURL = relay.URL()
			}
			listener := listenertest.Start(t, listenertest.Options{
				Binary:    binary,
				NATSURL:   clientURL,
				MachineID: "jsapi-pages",
				Token:     liveAPIToken,
				Observe:   true,
				Env:       []string{"ENVOY_INBOX_PREFIX=" + prefix},
				Holds:     []string{listenertest.BarrierConsumerNamesBeforePage},
			})
			// A legacy listing bypasses these hooks. Detect its native page in the
			// independent recorder instead of waiting for a hook it never calls.
			awaitCountedPage := func(after uint64, what string, match func(listenertest.Event) bool) listenertest.Event {
				pageCtx, cancel := context.WithTimeout(ctx, 3*bus.RequestTimeout)
				defer cancel()
				return testwait.Until(t, what, func() (listenertest.Event, bool) {
					for _, event := range listener.Control.Events(t, after) {
						if match(event) {
							return event, true
						}
					}
					var recorded uint64
					for _, subject := range recorder.Subjects()[prefix] {
						if subject == bus.StreamConsumerNamesSubject {
							recorded++
						}
					}
					cut := listenertest.MustAPICut(t, listener.Metrics(t))
					attempts := cut.Events["A CONSUMER.NAMES raw stream_subjects"]
					held := relay != nil && relay.Held()
					if recorded > attempts {
						t.Fatalf("J3 %s missing counted NAMES page: raw attempts=%d < recorder requests=%d; awaiting %s; reply held=%t; bank=%+v",
							failure, attempts, recorded, what, held, cut.Families["CONSUMER.NAMES"])
					}
					if pageCtx.Err() != nil {
						t.Fatalf("J3 %s missing counted-page completion %s within %s: raw attempts=%d recorder requests=%d reply held=%t bank=%+v",
							failure, what, 3*bus.RequestTimeout, attempts, recorded, held, cut.Families["CONSUMER.NAMES"])
					}
					return listenertest.Event{}, false
				})
			}
			apiProofOf(t).assertion("J3 actual migration " + failure + ": first page counted")
			first := awaitCountedPage(0, "the actual migration's first NAMES page", func(e listenertest.Event) bool {
				return e.Kind == listenertest.EventReached && e.Barrier == listenertest.BarrierConsumerNamesBeforePage && e.Offset == "0"
			})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": opening cut")
			opening := listenertest.MustAPICut(t, listener.Metrics(t))
			apiProofOf(t).cut(listener.URL, nil, nil, nil, nil)
			apiProofOf(t).assertion("J3 actual migration " + failure + ": second page counted")
			second := listener.Control.Arm(t, listenertest.BarrierConsumerNamesBeforePage, listenertest.Selector{Offset: "1024"})
			listener.Control.Release(t, first.Hold)
			if relay != nil {
				testwait.Until(t, "the first native NAMES answer to be held", func() (bool, bool) {
					held := relay.Held()
					return held, held
				})
				if err := relay.Release(); err != nil {
					t.Fatal(err)
				}
			}
			awaitCountedPage(first.Seq, "the actual migration's second NAMES page", func(e listenertest.Event) bool {
				return e.Kind == listenertest.EventReached && e.Hold == second.ID
			})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": page result counted")
			var end listenertest.Hold
			if failure == "success" {
				end = listener.Control.Arm(t, listenertest.BarrierAPIOperationSettled, listenertest.Selector{Caller: "stream_subjects"})
			} else {
				end = listener.Control.Arm(t, listenertest.BarrierConsumerNamesAfterFailure, listenertest.Selector{Offset: "1024"})
			}
			if failure == "coded" {
				if err := js.DeleteStream(ctx, bus.Stream); err != nil {
					t.Fatal(err)
				}
			}
			listener.Control.Release(t, second.ID)
			if relay != nil {
				testwait.Until(t, "the second native NAMES answer to be held past its unchanged request wait", func() (bool, bool) {
					held := relay.Held()
					return held, held
				})
			}
			settled := awaitCountedPage(first.Seq, "the migration's counted page result", func(e listenertest.Event) bool {
				return e.Kind == listenertest.EventReached && e.Hold == end.ID
			})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": closing cut")
			closing := listenertest.MustAPICut(t, listener.Metrics(t))
			apiProofOf(t).cut(listener.URL, nil, nil, nil, nil)
			apiProofOf(t).assertion("J3 actual migration " + failure + ": native failure reached the migration")
			want := map[string]uint64{
				"A CONSUMER.NAMES raw stream_subjects":      2,
				"R CONSUMER.NAMES raw stream_subjects none": 2,
				"O stream_subjects api success none":        2,
			}
			if failure != "success" {
				want["R CONSUMER.NAMES raw stream_subjects none"] = 1
				want["O stream_subjects api success none"] = 1
				if settled.API == nil || settled.API.Error == "" {
					t.Fatal("the migration swallowed its later-page failure")
				}
				if failure == "coded" {
					want["R CONSUMER.NAMES raw stream_subjects 10059"] = 1
					want["O stream_subjects api coded_error 10059"] = 1
				} else {
					want["O stream_subjects api returned_error none"] = 1
				}
			}
			apiProofOf(t).assertion("J3 actual migration " + failure + ": exact delta")
			listenertest.RequireExactAPIDelta(t, "J3 actual migration "+failure, opening, closing, want)
			apiProofOf(t).sEvidence("fixture_accepted_publish", "J3 actual migration "+failure, map[string]uint64{"CONSUMER.NAMES": 2})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": S bounds")
			requireLiveAPIBounds(t, opening, closing, map[string]uint64{"CONSUMER.NAMES": 2})
			apiProofOf(t).assertion("J3 actual migration " + failure + ": recorder pages")
			if err := recorder.Flush(ctx); err != nil {
				t.Fatal(err)
			}
			names := 0
			for _, subject := range recorder.Subjects()[prefix] {
				if subject == bus.StreamConsumerNamesSubject {
					names++
				}
			}
			if names != 2 {
				t.Fatalf("J3 recorder holds %d NAMES pages, want 2", names)
			}
			apiProofOf(t).hookReports(listener)
			apiProofOf(t).assertion("J3 actual migration " + failure + ": migration result")
			listener.Control.Release(t, end.ID)
			if relay != nil {
				relay.Drop()
			}
			if failure == "success" {
				listener.WaitForOutput(t, liveAPIReady)
				for _, index := range []int{0, consumers - 1} {
					consumer, err := js.Consumer(ctx, bus.Stream, fmt.Sprintf("jsapi-page-%04d", index))
					if err != nil {
						t.Fatal(err)
					}
					info, err := consumer.Info(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if info.Config.FilterSubject != "" || len(info.Config.FilterSubjects) == 0 {
						t.Fatalf("J3 did not migrate the actual legacy consumer on page %d", index/1024)
					}
				}
				listener.Stopped(t)
			} else {
				listener.WaitExit(t, "its native startup migration failure")
				if code, exited := listener.ExitCode(); !exited || code == 0 {
					t.Fatalf("J3 %s exited %d (exited=%t), want nonzero startup failure", failure, code, exited)
				}
			}
			apiProofOf(t).settled()
		})
	}
}
