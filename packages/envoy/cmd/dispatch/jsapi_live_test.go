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
	liveAPIReady = `"msg":"envoy-listener ready (NATS connected)"`
	liveAPIToken = "jsapi-process-fixture"
	// liveAPIMachine is the machine the rig's listener runs as, before and after its restart.
	liveAPIMachine = "jsapi-live"
	// liveAPIDirectStream is a fixture stream the test creates (no lane's subjects are on it): J1's
	// direct gets read it, and J6's measured stream-info calls ask for its info.
	liveAPIDirectStream       = "JSAPI_DIRECT"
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
	// eventsOf is the listener whose control stream counts and outcomes hold the count and outcome
	// reports of, read up to its event read, and epoch the latest cut's number that stream reported.
	eventsOf *listenertest.Listener
	counts   []countedRequest
	outcomes []settledOperation
	read     uint64
	epoch    uint64
	// reads are the stream-info reads the rig's fixture clients started (fixtureRead), clients each
	// fixture client's inbox prefix by client id, and settled each fixture call's settlement as the
	// control stream reported it, by call; readsMu guards the three, which concurrent calls write.
	readsMu sync.Mutex
	reads   []fixtureRead
	clients map[string]string
	settled map[string]settledCall
}

// fixtureRead is a stream-info read a fixture client of the rig started: the listener whose process
// runs the client, and so whose bank counts the read, the client's inbox prefix, the read's
// subject, and the fixture call that made it, "" for the read of the deployed stream's subjects
// that Connect makes as the client opens, whose answer subjectsRead says the open saw.
type fixtureRead struct {
	listener              *listenertest.Listener
	prefix, subject, call string
	subjectsRead          bool
}

// settledCall is a fixture call's settlement as the control stream reported it: the number of its
// api-native-call-settled event, which the listener records once the call returned, and so once the
// bank counted the call's answer, and the call's error.
type settledCall struct {
	seq uint64
	err string
}

// startRead keeps a read that the fixture client id starts on subject, by the call that makes it,
// "" for Connect's read as the client opens.
func (r *liveAPIRig) startRead(id, subject, call string, subjectsRead bool) {
	r.readsMu.Lock()
	defer r.readsMu.Unlock()
	r.reads = append(r.reads, fixtureRead{listener: r.listener, prefix: r.clients[id], subject: subject, call: call, subjectsRead: subjectsRead})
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
	r.readsMu.Lock()
	if r.clients == nil {
		r.clients = make(map[string]string)
	}
	r.clients[id] = prefix
	r.readsMu.Unlock()
	opened := r.listener.Control.API(t, listenertest.APICommand{
		Action: "open",
		Client: id,
		URL:    uri,
		Seed:   seed,
		Prefix: prefix,
	})
	r.startRead(id, streamInfoOf(bus.Stream), "", opened.SubjectsRead)
}

// streamInfoOf is the subject of a stream-info request for stream.
func streamInfoOf(stream string) string { return "$JS.API.STREAM.INFO." + stream }

func (r *liveAPIRig) open(t *testing.T, id, uri, seed string) {
	t.Helper()
	r.openWithPrefix(t, id, uri, seed, "")
}

func (r *liveAPIRig) call(t *testing.T, id, method, stream, name string, oversized bool) listenertest.APIResult {
	t.Helper()
	call := fmt.Sprintf("%s-%s-%s-%d", id, method, name, time.Now().UnixNano())
	if method == "legacy_stream_info" || method == "typed_stream_info" {
		r.startRead(id, streamInfoOf(stream), call, false)
	}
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
// request group (on the group's subjects), and totalBefore and totalAfter those on every prefix of
// the rig, by family; senders is, by subject and inbox prefix, every request the recorder held after
// the scrape, which names the sender of a count that fits no lane. fixture is, by request group, the
// requests the recorder held on the subjects of a lane the fixture clients share (a shared lane)
// under the rig's fixture prefixes, prefixes[1:], and unsettled names each of them that the cut
// cannot take off the lane's counts as counted and answered before its scrape (unsettledReads).
// epoch is the cut's number among the bank's cuts; counts and outcomes are every count and every
// operation outcome the control stream reported up to it.
type bracketedLiveCut struct {
	cut                     listenertest.APICut
	bgBefore, bgAfter       map[string]uint64
	totalBefore, totalAfter map[string]uint64
	bgFamiliesBefore        map[string]uint64
	bgSubjectsAfter         map[string]uint64
	senders                 map[string]map[string]uint64
	fixture                 map[string]uint64
	unsettled               []string
	epoch                   uint64
	counts                  []countedRequest
	outcomes                []settledOperation
	// ledger is the background ledger of the rig that took the cut.
	ledger *backgroundLedger
}

// recorderSnapshot is what the recorder held at one flush: the requests on every prefix of the rig,
// by family (total), those on the listener's own prefix, prefixes[0], on each request group's
// subjects (requestGroups), by group (bg), and those on a shared lane's subjects under each fixture
// prefix, prefixes[1:], by subject and prefix (fixture).
type recorderSnapshot struct {
	total, bg              map[string]uint64
	bgFamilies, bgSubjects map[string]uint64
	fixture                map[string]map[string]uint64
}

func (r *liveAPIRig) snapshot(t *testing.T) recorderSnapshot {
	t.Helper()
	if err := r.recorder.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	s := recorderSnapshot{total: make(map[string]uint64), bg: make(map[string]uint64), fixture: make(map[string]map[string]uint64),
		bgFamilies: make(map[string]uint64), bgSubjects: make(map[string]uint64)}
	bgPrefix := r.prefixes[0]
	groups := requestGroups(r.background.lanes)
	shared := sharedSubjects(r.background.lanes)
	for prefix, subjects := range r.recorder.Subjects() {
		if !slices.Contains(r.prefixes, prefix) {
			continue
		}
		for _, subject := range subjects {
			s.total[bus.JetStreamAPIFamily(subject)]++
			if prefix != bgPrefix {
				if shared(subject) {
					if s.fixture[subject] == nil {
						s.fixture[subject] = make(map[string]uint64)
					}
					s.fixture[subject][prefix]++
				}
				continue
			}
			s.bgFamilies[bus.JetStreamAPIFamily(subject)]++
			s.bgSubjects[subject]++
			for _, group := range groups {
				if group.subjects.holds(subject) {
					s.bg[group.subjects.name]++
				}
			}
		}
	}
	return s
}

// recordedSnapshot flushes the recorder and returns the requests it holds on every prefix of the rig,
// by family, and those on the listener's own prefix, prefixes[0], on each request group's subjects
// (requestGroups), by group.
func (r *liveAPIRig) recordedSnapshot(t *testing.T) (total map[string]uint64, bg map[string]uint64) {
	t.Helper()
	s := r.snapshot(t)
	return s.total, s.bg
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
	before := r.snapshot(t)
	scrape := r.lastEvent(t)
	body := r.listener.Metrics(t)
	after := r.snapshot(t)
	cut := readRecordedAPICut(t, body, after.total)
	for family, total := range cut.Families {
		if total.R > after.total[family] || before.total[family] > total.A-total.F {
			t.Fatalf("%s: answers %d <= recorder [%d,%d] <= A-F %d failed", family, total.R, before.total[family], after.total[family], total.A-total.F)
		}
	}
	senders := make(map[string]map[string]uint64)
	for prefix, subjects := range r.recorder.Subjects() {
		for _, subject := range subjects {
			if senders[subject] == nil {
				senders[subject] = make(map[string]uint64)
			}
			senders[subject][prefix]++
		}
	}
	epoch := r.readEvents(t, cut)
	fixture := make(map[string]uint64)
	for _, group := range requestGroups(r.background.lanes) {
		for subject, by := range after.fixture {
			if group.subjects.holds(subject) {
				for _, n := range by {
					fixture[group.subjects.name] += n
				}
			}
		}
	}
	// Only the reads of this listener's clients count in its bank: a restart's earlier lifetime
	// took its clients and their reads with it.
	r.readsMu.Lock()
	var reads []fixtureRead
	for _, read := range r.reads {
		if read.listener == r.listener {
			reads = append(reads, read)
		}
	}
	unsettled := unsettledReads(sharedSubjects(r.background.lanes), r.prefixes[1:], before.fixture, after.fixture, reads, r.settled, scrape)
	r.readsMu.Unlock()
	return bracketedLiveCut{cut: cut, bgBefore: before.bg, bgAfter: after.bg, totalBefore: before.total, totalAfter: after.total, senders: senders,
		bgFamiliesBefore: before.bgFamilies, bgSubjectsAfter: after.bgSubjects,
		fixture: fixture, unsettled: unsettled, epoch: epoch, counts: r.counts, outcomes: r.outcomes, ledger: &r.background}
}

// lastEvent is the number of the last event the rig's listener recorded, read on from the rig's
// event read where it reads that listener's (Control.Seq reads from the first).
func (r *liveAPIRig) lastEvent(t *testing.T) uint64 {
	t.Helper()
	var seq uint64
	if r.eventsOf == r.listener {
		seq = r.read
	}
	for {
		events := r.listener.Control.Events(t, seq)
		if len(events) == 0 {
			return seq
		}
		seq = events[len(events)-1].Seq
	}
}

// unsettledReads names each fixture request on a subject a lane shares with the fixture clients
// (shared) that a cut cannot take off that lane's counts as one the bank counted, attempt and
// answer, before the cut's scrape. The bank's reports carry no inbox prefix, so the subtraction
// rests on the recorder and on the rig's own record of its fixture reads, and the cut holds both:
//   - the recorder's fixture-prefix requests on the subject, before and after the scrape (by subject
//     and prefix), are the same at both flushes: none reached the server during the cut;
//   - they are exactly the reads the rig's fixture clients started there (reads), each under the
//     rig's fixture prefix (prefixes, longest first as the recorder matches) that its client's
//     inbox prefix falls under;
//   - each of those reads had its answer counted before the scrape: Connect's read, answered as its
//     client opened (subjectsRead), or a fixture call whose api-native-call-settled event, recorded
//     once the call returned, is numbered at most scrape, with no error (settled).
func unsettledReads(shared func(string) bool, prefixes []string, before, after map[string]map[string]uint64, reads []fixtureRead, settled map[string]settledCall, scrape uint64) []string {
	var named []string
	for _, subject := range slices.Sorted(maps.Keys(after)) {
		for _, prefix := range slices.Sorted(maps.Keys(after[subject])) {
			if n, m := before[subject][prefix], after[subject][prefix]; n != m {
				named = append(named, fmt.Sprintf("%d fixture requests on %s under %s reached the server during the cut", m-min(m, n), subject, prefix))
			}
		}
	}
	owners := slices.Clone(prefixes)
	slices.SortFunc(owners, func(a, b string) int { return len(b) - len(a) })
	started := make(map[string]map[string]uint64)
	for _, read := range reads {
		if !shared(read.subject) {
			continue
		}
		i := slices.IndexFunc(owners, func(p string) bool { return read.prefix == p || strings.HasPrefix(read.prefix, p+".") })
		if i < 0 {
			named = append(named, fmt.Sprintf("a fixture read on %s under %s, which falls under no fixture prefix of the rig", read.subject, read.prefix))
			continue
		}
		owner := owners[i]
		if started[read.subject] == nil {
			started[read.subject] = make(map[string]uint64)
		}
		started[read.subject][owner]++
		switch st, ok := settled[read.call]; {
		case read.call == "" && !read.subjectsRead:
			named = append(named, fmt.Sprintf("Connect's read on %s under %s was not answered as its client opened", read.subject, read.prefix))
		case read.call == "":
		case !ok || st.seq > scrape:
			named = append(named, fmt.Sprintf("the fixture call %s on %s under %s had not settled before the cut's scrape", read.call, read.subject, read.prefix))
		case st.err != "":
			named = append(named, fmt.Sprintf("the fixture call %s on %s under %s settled with the error %q", read.call, read.subject, read.prefix, st.err))
		}
	}
	for _, subject := range slices.Sorted(maps.Keys(started)) {
		for _, prefix := range slices.Sorted(maps.Keys(started[subject])) {
			if n, m := after[subject][prefix], started[subject][prefix]; n != m {
				named = append(named, fmt.Sprintf("the recorder holds %d fixture requests on %s under %s, and the rig's fixture clients started %d reads there", n, subject, prefix, m))
			}
		}
	}
	for _, subject := range slices.Sorted(maps.Keys(after)) {
		for _, prefix := range slices.Sorted(maps.Keys(after[subject])) {
			if started[subject][prefix] == 0 {
				named = append(named, fmt.Sprintf("the recorder holds %d fixture requests on %s under %s, and the rig's fixture clients started no read there", after[subject][prefix], subject, prefix))
			}
		}
	}
	return named
}

// scrapeEvents scrapes a cut of the listener's bank with no recorder bracket, reads the control
// stream up to it (readEvents), and returns the cut's number.
func (r *liveAPIRig) scrapeEvents(t *testing.T) uint64 {
	t.Helper()
	return r.readEvents(t, listenertest.MustAPICut(t, r.listener.Metrics(t)))
}

// settledOperation is one operation outcome as the listener's control stream reported it: its key,
// the number of the bank's cuts copied before the outcome was counted, and the number copied before
// its operation's latest answer since its last outcome, nil for none.
type settledOperation struct {
	key      string
	epoch    uint64
	answered *uint64
}

// countedRequest is one count of an attempt, an answer or a raw refusal as the listener's control
// stream reported it: its key ("A family origin caller", "R family origin caller code", or
// "F family caller" for a raw refusal, whose report names no cause), the request's subject ("" for a
// raw answer or refusal, which RawAPIAttempt counts with no subject in hand), and the number of the
// bank's cuts copied before it was counted.
type countedRequest struct {
	key, subject string
	epoch        uint64
}

// apiRawRefusalAccounted is the boundary the bank reports once it has counted a raw refusal. No
// hold can be armed on it, so the control stream reports each reach as a passed event.
const apiRawRefusalAccounted = "api-raw-refusal-accounted"

// readEvents reads the control stream of the listener whose cut was just scraped. It returns that
// cut's number, from its api-cut-copied report, and adds every count and operation outcome report to
// the rig's until they hold, for each family, as many attempts, answers and refusals counted before
// the cut as the cut counts, and for each outcome key as many outcomes: a count's report follows the
// count by moments, so it waits on no clock.
func (r *liveAPIRig) readEvents(t *testing.T, cut listenertest.APICut) uint64 {
	t.Helper()
	control := r.listener.Control
	if r.eventsOf != r.listener {
		r.eventsOf, r.counts, r.outcomes, r.read, r.epoch = r.listener, nil, nil, 0, 0
	}
	for {
		for _, event := range control.Events(t, r.read) {
			r.read = event.Seq
			api := event.API
			if event.Kind == listenertest.EventAPINativeCallSettled && api != nil {
				r.readsMu.Lock()
				if r.settled == nil {
					r.settled = make(map[string]settledCall)
				}
				r.settled[event.Reason] = settledCall{seq: event.Seq, err: api.Error}
				r.readsMu.Unlock()
				continue
			}
			if api == nil || (event.Kind != listenertest.EventPassed && event.Kind != listenertest.EventReached) {
				continue
			}
			switch event.Barrier {
			case listenertest.BarrierAPICutCopied:
				r.epoch = api.Epoch
			case listenertest.BarrierAPIAttemptRecorded:
				r.counts = append(r.counts, countedRequest{key: "A " + api.Family + " " + api.Origin + " " + api.Caller, subject: api.Subject, epoch: api.Epoch})
			case listenertest.BarrierAPIAnswerAccounted:
				r.counts = append(r.counts, countedRequest{key: "R " + api.Family + " " + api.Origin + " " + api.Caller + " " + api.Code, subject: api.Subject, epoch: api.Epoch})
			case apiRawRefusalAccounted:
				r.counts = append(r.counts, countedRequest{key: "F " + api.Family + " " + api.Caller, epoch: api.Epoch})
			case listenertest.BarrierAPIOperationSettled:
				r.outcomes = append(r.outcomes, settledOperation{
					key:      "O " + api.Caller + " " + api.Kind + " " + api.Outcome + " " + api.Code,
					epoch:    api.Epoch,
					answered: api.AnsweredEpoch,
				})
			}
		}
		reported := make(map[string]uint64)
		for _, count := range r.counts {
			if count.epoch < r.epoch {
				kind, family := count.key[:1], keyFamily(count.key)
				reported[kind+" "+family]++
			}
		}
		for _, outcome := range r.outcomes {
			if outcome.epoch < r.epoch {
				reported[outcome.key]++
			}
		}
		counted := make(map[string]uint64)
		for family, total := range cut.Families {
			counted["A "+family], counted["R "+family], counted["F "+family] = total.A, total.R, total.F
		}
		for key, n := range cut.Events {
			if strings.HasPrefix(key, "O ") {
				counted[key] = n
			}
		}
		complete := true
		for key, n := range counted {
			if reported[key] > n {
				t.Fatalf("the control stream reported %d counts %q before the cut numbered %d, which counts %d", reported[key], key, r.epoch, n)
			}
			complete = complete && reported[key] == n
		}
		if complete {
			return r.epoch
		}
		control.Await(t, r.read, "the report of each count the cut counted", func(event listenertest.Event) bool {
			switch event.Barrier {
			case listenertest.BarrierAPIAttemptRecorded, listenertest.BarrierAPIAnswerAccounted, apiRawRefusalAccounted, listenertest.BarrierAPIOperationSettled:
				return true
			}
			return false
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
	opening := r.cutBracketed(t)
	work()
	closing := r.cutBracketed(t)
	wantAll := maps.Clone(want)
	acceptedAll := maps.Clone(accepted)
	reconcileBackground(t, what, r.prefixes[0], opening, closing, wantAll, acceptedAll)
	listenertest.RequireExactAPIDelta(t, what, opening.cut, closing.cut, wantAll)
	requireLiveAPIBounds(t, opening.cut, closing.cut, acceptedAll)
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

// laneSubjects is the set of subjects a background lane sends its requests on: name says it in
// messages, and holds reports whether subject is one of them.
type laneSubjects struct {
	name  string
	holds func(subject string) bool
}

// exactSubject is the set of subject alone.
func exactSubject(subject string) laneSubjects {
	return laneSubjects{name: subject, holds: func(s string) bool { return s == subject }}
}

// subjectsUnder is the set of base and every subject under it, base followed by a dot.
func subjectsUnder(base string) laneSubjects {
	return laneSubjects{name: base + "[.*]", holds: func(s string) bool { return s == base || strings.HasPrefix(s, base+".") }}
}

// backgroundLane is one kind of request the listener sends on its own inbox prefix while a fixture
// works, on subjects of its own. attempt and answer are the bank keys of its attempts and of their
// answers with no code; answers is the key prefix of every answer whatever its code, and refusal the
// key the control stream reports its raw refusals under, "" for an SDK lane, which has none;
// outcomes are the operation outcomes one of its answers can end in; family is the family its
// requests count under.
//
// An SDK lane's attempts and answers are its own by their subjects, which the SDK trace hands the
// bank. A raw lane's attempts are its own by their subjects too, but its answers and refusals carry
// none: RawAPIAttempt keeps only the family and the caller, and the bank counts the answer or the
// refusal with what the attempt keeps. So a raw lane places them by key, and every window asserts
// that each attempt of the lane's key in the lifetime is on the lane's subjects (rawSubjects). An
// answer or a refusal of that key resolves an attempt of the same key, so every one of them
// resolves an attempt of the lane, and the key alone places it exactly.
//
// A shared lane is an SDK lane whose subjects the rig's fixture clients send requests of the same
// key on too. The bank's counts there are the lane's and the fixture's together, so the lane takes
// off them the fixture's requests the recorder held there under the fixture prefixes between two
// cuts (fixtureShare): exactly the fixture's attempts and answers, since every cut holds that each
// of those requests was counted and answered before its scrape (unsettledReads).
type backgroundLane struct {
	name, family     string
	attempt, answer  string
	answers, refusal string
	raw, shared      bool
	subjects         laneSubjects
	outcomes         []string
}

// sdkLane is the lane name of the SDK requests of family on subjects.
func sdkLane(name, family string, subjects laneSubjects, outcomes ...string) backgroundLane {
	return backgroundLane{name: name, family: family, attempt: "A " + family + " sdk none", answer: "R " + family + " sdk none none",
		answers: "R " + family + " sdk none ", subjects: subjects, outcomes: outcomes}
}

// sharedLane is sdkLane on subjects the fixture clients share.
func sharedLane(name, family string, subjects laneSubjects, outcomes ...string) backgroundLane {
	lane := sdkLane(name, family, subjects, outcomes...)
	lane.shared = true
	return lane
}

// rawLane is the lane name of the raw requests of family that caller sends on subjects.
func rawLane(name, family, caller string, subjects laneSubjects, outcomes ...string) backgroundLane {
	return backgroundLane{name: name, family: family, attempt: "A " + family + " raw " + caller, answer: "R " + family + " raw " + caller + " none",
		answers: "R " + family + " raw " + caller + " ", refusal: "F " + family + " " + caller, raw: true, subjects: subjects, outcomes: outcomes}
}

// sharedSubjects reports whether subject is one of a shared lane's among lanes.
func sharedSubjects(lanes []backgroundLane) func(subject string) bool {
	return func(subject string) bool {
		return slices.ContainsFunc(lanes, func(lane backgroundLane) bool { return lane.shared && lane.subjects.holds(subject) })
	}
}

// backgroundLanes are the requests the listener of machine sends on its own that a window can hold,
// each lane on its own subjects:
//   - its KV watchers' reads of their buckets' streams (kvwatch's stream probe, every
//     streamProbeInterval, its read before a re-read completes, and the self-health's Check);
//   - its KV scans' pages of their buckets' keys, a raw STREAM.INFO of the bucket's stream with a
//     subjects filter, on the same subjects as the reads above: the interest-marker and role-claim
//     scans (internal/store/interest_markers.go:174, internal/store/roles.go:187) run
//     kvwatch.drainScan (internal/kvwatch/scan.go:195), whose KeyValue.StoredKeys pages through
//     subjectsPageAt (internal/bus/kv_stored_keys.go:267-268), which counts a raw attempt of caller
//     kv (internal/bus/kv_stored_keys.go:311) on $JS.API.STREAM.INFO.KV_<bucket>
//     (subjectsRequest, internal/bus/kv_stored_keys.go:292);
//   - its SDK reads of the notification stream's info, on $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS:
//     the notification-stream lane, which is shared, since every fixture client's Connect reads
//     the deployed stream there, and J1, J2 and J4 call its info. They are each bus client's read
//     of the deployed stream's subjects (internal/bus/nats.go:1552), at Connect
//     (internal/bus/nats.go:1322) and every followDeployedSubjects interval
//     (internal/bus/nats.go:1620, held here at the api-periodic-before-work barrier); the
//     durable names' stream-ID and first-sequence reads
//     (cmd/listener/listener_durable_names.go:78, :316); the session reaper's read of the
//     stream's state (internal/session/reaper.go:319); the takeovers' filtered reads
//     (internal/bus/takeover.go:116, :327); the edge's check that the stream is there
//     (cmd/listener/edge_nats.go:89); the kept role's keep-time lanes' filtered read
//     (internal/bus/stored.go:213, from cmd/listener/role_keep_lanes.go:55), whose outcome
//     counts under kept_lane; and a refused publish's check that the stream will not take it
//     (internal/bus/nats.go:4141);
//   - the kept-role sweep's raw reads of the stream's state, under caller kept_lane
//     (cmd/listener/role_keep_sweep.go:524, internal/bus/stream_state.go:149);
//   - the raw reads of the stream's state under caller stream_state: the session consumers'
//     (internal/bus/stream_state.go:141), the census frontier's
//     (cmd/listener/census_frontier.go:566) and the floor count's
//     (cmd/listener/floor_count.go:443);
//   - the self-health's durable probe of the machine's durable (bus.ListenerDurable);
//   - the session sweep's raw consumer list of the notification stream;
//   - the role-claims watcher's scheduled re-read. That watcher (store.newRoleWatcher) reads its
//     bucket whole again a minute after each read that completed
//     (kvwatch.WithScheduledRead(roleClaimRepairInterval), internal/store/role_claim_repair.go:26):
//     it installs a new watch, whose ordered consumer nats.go creates, and retires the old one,
//     whose consumer nats.go deletes, both on the role bucket's stream.
func backgroundLanes(machine string) []backgroundLane {
	roles := "KV_" + bus.RoleClaimBucket
	kvStreams := laneSubjects{name: "$JS.API.STREAM.INFO.KV_*", holds: func(s string) bool {
		return strings.HasPrefix(s, "$JS.API.STREAM.INFO.KV_")
	}}
	return []backgroundLane{
		// The copied-bucket monitor uses legacy StreamInfo on these subjects, unlike kvwatch's
		// typed probes, so these answers can also owe stream_subjects outcomes.
		sdkLane("STREAM.INFO", "STREAM.INFO", kvStreams, "O stream_subjects api success none"),
		rawLane("KV-scan STREAM.INFO", "STREAM.INFO", "kv", kvStreams, "O kv api success none"),
		sharedLane("notification-stream STREAM.INFO", "STREAM.INFO", exactSubject(streamInfoOf(bus.Stream)),
			"O stream_subjects api success none", "O kept_lane api success none"),
		rawLane("kept-lane STREAM.INFO", "STREAM.INFO", "kept_lane", exactSubject(streamInfoOf(bus.Stream)), "O kept_lane api success none"),
		rawLane("stream-state STREAM.INFO", "STREAM.INFO", "stream_state", exactSubject(streamInfoOf(bus.Stream)), "O stream_state api success none"),
		sdkLane("self-health CONSUMER.INFO", "CONSUMER.INFO", exactSubject("$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.ListenerDurable(machine)),
			"O durable api success none"),
		rawLane("session-sweep CONSUMER.LIST", "CONSUMER.LIST", "session_consumers", exactSubject("$JS.API.CONSUMER.LIST."+bus.Stream),
			"O session_consumers api success none"),
		sdkLane("role-claims CONSUMER.CREATE", "CONSUMER.CREATE", subjectsUnder("$JS.API.CONSUMER.CREATE."+roles)),
		sdkLane("role-claims CONSUMER.DELETE", "CONSUMER.DELETE", subjectsUnder("$JS.API.CONSUMER.DELETE."+roles)),
	}
}

// attempted, answered, resolved and refused report whether count is an attempt of lane, an answer to
// one with no code, an answer whatever its code or a refusal, and a refusal.
func (lane backgroundLane) attempted(count countedRequest) bool {
	return count.key == lane.attempt && lane.subjects.holds(count.subject)
}

func (lane backgroundLane) answered(count countedRequest) bool {
	return count.key == lane.answer && (lane.raw || lane.subjects.holds(count.subject))
}

func (lane backgroundLane) resolved(count countedRequest) bool {
	return (strings.HasPrefix(count.key, lane.answers) && (lane.raw || lane.subjects.holds(count.subject))) || lane.refused(count)
}

func (lane backgroundLane) refused(count countedRequest) bool {
	return lane.refusal != "" && count.key == lane.refusal
}

// laneCounts is a lane's attempts, answers with no code, answers and refusals, and refusals.
type laneCounts struct{ attempts, answers, resolved, refused uint64 }

// counts is lane's laneCounts of the counts made from the cut numbered from to the cut numbered to.
func (lane backgroundLane) counts(counts []countedRequest, from, to uint64) laneCounts {
	var c laneCounts
	for _, count := range counts {
		if count.epoch < from || count.epoch >= to {
			continue
		}
		if lane.attempted(count) {
			c.attempts++
		}
		if lane.answered(count) {
			c.answers++
		}
		if lane.resolved(count) {
			c.resolved++
		}
		if lane.refused(count) {
			c.refused++
		}
	}
	return c
}

// fixtureShare is, on a shared lane, the requests the recorder held on the lane's subjects under the
// rig's fixture prefixes from the cut from (nil: the lifetime's start, before which those prefixes
// sent none, since only the lifetime's listener opens their clients) to the cut to: the fixture's
// attempts and answers of the lane's keys there, each counted and answered before to's scrape, as
// to holds (unsettledReads). It is 0 on every other lane.
func (lane backgroundLane) fixtureShare(from *bracketedLiveCut, to bracketedLiveCut) uint64 {
	if !lane.shared {
		return 0
	}
	n := to.fixture[lane.subjects.name]
	if from != nil {
		n -= min(n, from.fixture[lane.subjects.name])
	}
	return n
}

// between is lane's own laneCounts from the cut from (nil: the lifetime's start) to the cut to:
// the counts on its subjects (counts), less the fixture's share of them (fixtureShare).
func (lane backgroundLane) between(from *bracketedLiveCut, to bracketedLiveCut) (laneCounts, error) {
	var start uint64
	if from != nil {
		start = from.epoch
	}
	c := lane.counts(to.counts, start, to.epoch)
	n := lane.fixtureShare(from, to)
	if n > c.attempts || n > c.answers {
		return laneCounts{}, fmt.Errorf("from the cut numbered %d to the cut numbered %d the recorder held %d fixture requests on %s, beyond the %d attempts and %d answers the bank counted there under %s's keys",
			start, to.epoch, n, lane.subjects.name, c.attempts, c.answers, lane.name)
	}
	c.attempts -= n
	c.answers -= n
	c.resolved -= n
	return c, nil
}

// unresolvedAt is lane's own attempts that no answer or refusal resolved by cut: its own balance,
// in which no fixture attempt counts (between).
func (lane backgroundLane) unresolvedAt(cut bracketedLiveCut) (uint64, error) {
	c, err := lane.between(nil, cut)
	if err != nil {
		return 0, err
	}
	if c.resolved > c.attempts {
		return 0, fmt.Errorf("by the cut numbered %d the bank resolved %d %s attempts on %s, of %d", cut.epoch, c.resolved, lane.name, lane.subjects.name, c.attempts)
	}
	return c.attempts - c.resolved, nil
}

// eventDelta is the count of key from one cut to a later one, and 0 where it fell, which the
// window's own interval refuses.
func eventDelta(from, to listenertest.APICut, key string) uint64 {
	if to.Events[key] < from.Events[key] {
		return 0
	}
	return to.Events[key] - from.Events[key]
}

// keyFamily is the family a counter key of the bank names, "" for an operation outcome's.
func keyFamily(key string) string {
	if fields := strings.Fields(key); len(fields) > 1 && fields[0] != "O" {
		return fields[1]
	}
	return ""
}

// backgroundLedger checks the listener's own background work across the windows of one listener
// lifetime, so each attempt, answer, request and operation outcome of it counts in the window where
// it happened. Each lane takes only the counts on its own subjects, and the epoch each count's report
// carries places it between two cuts, so a lane's counts in a window, and its balance at a cut, are
// exact: an attempt the bank counted before a window's closing cut and answered after it stays
// unresolved at that cut, and its answer counts in the window, or the gap between windows, where it
// landed. The fixture sends no request on a lane's subjects but a shared lane's, whose counts the
// fixture's share is taken off (between), so the fixture's want and the lanes' counts make up a
// window's count of each lane key: an attempt or answer of a lane's key beyond the fixture's want
// on no lane's subjects fits no lane, and its window fails at once, naming it.
//
// Each window first requires both its cuts to hold every fixture request on a shared lane's
// subjects as counted and answered before the cut's scrape (unsettledReads), and fails naming each
// that is not by its subject and inbox prefix: the fixture's share the lane takes off is exact only
// then.
//
// The bank's attempts and the recorder's requests balance by request group, the lanes that send on
// the same subjects (the recorder tells requests apart by subject only), on the listener's own
// prefix: at a cut, the group's attempts the bank counted by the scrape, less its refusals, less the
// requests on its subjects the recorder held when the cut's second flush ended, are no more than the
// group's unresolved attempts, since the server answers no request it has not received; and the
// requests the recorder held before the scrape are no more than the attempts counted by it. At the
// last cut of a lifetime (end) the group's requests the server never received are exactly its
// unresolved attempts, each one a hold of the step keeps unsent.
//
// An operation outcome ends one answer: a window counts an outcome only for an answer counted in it
// or before it that no window counted that outcome for. A gap's answers are owed their outcomes and
// a gap's outcomes pay none, since the fixture's work in a gap can count the same outcome. An outcome
// whose operation counted its last answer before the lifetime's first window, as the control
// stream's epochs say (settledOperation), is carried in to the window where it lands.
type backgroundLedger struct {
	// lanes are the lanes of the rig's listener (backgroundLanes).
	lanes    []backgroundLane
	lifetime [4]uint32
	start    float64
	// last is the closing cut of the last window reconciled, nil before the first.
	last *bracketedLiveCut
	// anchor is the epoch of the opening cut of the lifetime's first window.
	anchor uint64
	// unanswered is, by lane, its attempts that no answer or refusal resolved at last.
	unanswered map[string]uint64
	// answered is, by lane, its answers with no code the last window counted.
	answered map[string]uint64
	// unreceived is, by request group, its requests the server had not received at last.
	unreceived map[string]int64
	// owed is, by outcome key, the background answers whose outcome no window counted yet.
	owed map[string]uint64
	// carriedIn is, by outcome key, the outcomes the last window counted whose operation counted
	// its last answer before the lifetime's first window.
	carriedIn map[string]uint64
}

// requestGroup is the lanes that send their requests on the same subjects. The recorder tells
// requests apart by subject alone, so their requests balance together.
type requestGroup struct {
	subjects laneSubjects
	lanes    []backgroundLane
}

// requestGroups groups lanes by the name of their subjects, in the lanes' order.
func requestGroups(lanes []backgroundLane) []requestGroup {
	var groups []requestGroup
	for _, lane := range lanes {
		i := slices.IndexFunc(groups, func(g requestGroup) bool { return g.subjects.name == lane.subjects.name })
		if i < 0 {
			groups = append(groups, requestGroup{subjects: lane.subjects})
			i = len(groups) - 1
		}
		groups[i].lanes = append(groups[i].lanes, lane)
	}
	return groups
}

// names is the names of the group's lanes, for messages.
func (g requestGroup) names() string {
	names := make([]string, 0, len(g.lanes))
	for _, lane := range g.lanes {
		names = append(names, lane.name)
	}
	return strings.Join(names, " and ")
}

// requestsAt is group's requests the server had not received at cut: its lanes' attempts counted
// by the scrape less their refusals less the requests on its subjects the recorder held after the
// scrape, checked against its lanes' unresolved attempts there and against the requests the
// recorder held before the scrape.
func requestsAt(group requestGroup, where, bgPrefix string, cut bracketedLiveCut) (int64, error) {
	var sent, unresolved int64
	for _, lane := range group.lanes {
		c, err := lane.between(nil, cut)
		if err != nil {
			return 0, err
		}
		open, err := lane.unresolvedAt(cut)
		if err != nil {
			return 0, err
		}
		sent += int64(c.attempts) - int64(c.refused)
		unresolved += int64(open)
	}
	unreceived := sent - int64(cut.bgAfter[group.subjects.name])
	if unreceived > unresolved {
		return 0, fmt.Errorf("%d background requests of %s on %s the server had not received at the %s, beyond the %d attempts on %s unresolved there", unreceived, group.names(), bgPrefix, where, unresolved, group.subjects.name)
	}
	if early := sent - int64(cut.bgBefore[group.subjects.name]); early < 0 {
		return 0, fmt.Errorf("the recorder held %d requests on %s on %s before the %s's scrape that the bank had not counted by it as %s attempts", -early, group.subjects.name, bgPrefix, where, group.names())
	}
	return unreceived, nil
}

// rawSubjects asserts what places a raw lane's answers and refusals by key: each attempt of the
// lane's key counted before the cut numbered to is on the lane's subjects.
func (l *backgroundLedger) rawSubjects(counts []countedRequest, to uint64) error {
	for _, lane := range l.lanes {
		if !lane.raw {
			continue
		}
		for _, count := range counts {
			if count.epoch < to && count.key == lane.attempt && !lane.subjects.holds(count.subject) {
				return fmt.Errorf("an attempt %q on %s, counted after the cut numbered %d, is on no subject of the raw lane %s (%s), whose answers and refusals the ledger places by that key", count.key, count.subject, count.epoch, lane.name, lane.subjects.name)
			}
		}
	}
	return nil
}

// laneCheck requires, for each key a lane counts attempts or answers with no code under, the window's
// count of the key beyond the fixture's want to be exactly the count its lanes hold on their own
// subjects, less the fixture's share on a shared lane's (fixtureShare), and names, where it is not,
// each subject of the key's counts in the window that no lane holds.
func (l *backgroundLedger) laneCheck(opening, closing bracketedLiveCut, want map[string]uint64) error {
	keys := make(map[string][]backgroundLane)
	var order []string
	for _, lane := range l.lanes {
		for _, key := range []string{lane.attempt, lane.answer} {
			if keys[key] == nil {
				order = append(order, key)
			}
			keys[key] = append(keys[key], lane)
		}
	}
	for _, key := range order {
		lanes := keys[key]
		var held uint64
		other := make(map[string]uint64)
		for _, count := range closing.counts {
			if count.key != key || count.epoch < opening.epoch || count.epoch >= closing.epoch {
				continue
			}
			owned := false
			for _, lane := range lanes {
				owned = owned || lane.attempted(count) || lane.answered(count)
			}
			if !owned {
				other[count.subject]++
				continue
			}
			held++
		}
		var fixture uint64
		for _, lane := range lanes {
			fixture += lane.fixtureShare(&opening, closing)
		}
		if fixture > held {
			return fmt.Errorf("the recorder held %d fixture requests on a shared lane's subjects between the cuts, beyond the %d %q the lanes hold there", fixture, held, key)
		}
		held -= fixture
		if counted := eventDelta(opening.cut, closing.cut, key); int64(counted)-int64(want[key]) != int64(held) {
			var holders, named []string
			for _, lane := range lanes {
				holders = append(holders, lane.name+" on "+lane.subjects.name)
			}
			for _, subject := range slices.Sorted(maps.Keys(other)) {
				var sent []string
				for prefix, n := range closing.senders[subject] {
					if d := n - min(n, opening.senders[subject][prefix]); d > 0 {
						sent = append(sent, fmt.Sprintf("%s ×%d", prefix, d))
					}
				}
				slices.Sort(sent)
				if len(sent) == 0 {
					// The bank counts an attempt when it is sent and the recorder when the server receives
					// it, so an empty interval says only that no request on the subject was recorded
					// between these cuts: one sent on a closed connection, or one recorded in another window.
					sent = []string{"none recorded between the cuts"}
				}
				named = append(named, fmt.Sprintf("%s ×%d (the recorder's requests on it between the cuts, by inbox prefix: %s)", subject, other[subject], strings.Join(sent, ", ")))
			}
			return fmt.Errorf("the window counted %d %q, of which the fixture's want is %d and the lanes (%s) hold %d on their own subjects, less the fixture's %d on a shared lane's; counts of the key on no lane's subject: %s",
				counted, key, want[key], strings.Join(holders, ", "), held, fixture, strings.Join(named, ", "))
		}
	}
	return nil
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

// reconcile checks the window from opening to closing lane by lane and adds the window's own
// background counts to want and its background attempts to accepted. It returns, for the log, each
// lane's balance, and an error, with neither map and the ledger unchanged, where a cut holds a
// fixture request on a shared lane's subjects unsettled, or a count fits no lane or breaks a
// balance. An outcome key that several lanes' answers can end in is owed by all their answers
// together.
func (l *backgroundLedger) reconcile(bgPrefix string, opening, closing bracketedLiveCut, want, accepted map[string]uint64) ([]string, error) {
	o, c := opening.cut, closing.cut
	if o.Lifetime != c.Lifetime || o.Start != c.Start {
		return nil, fmt.Errorf("the window's cuts are of different lifetimes")
	}
	if err := settledAt("opening", opening); err != nil {
		return nil, err
	}
	if err := settledAt("closing", closing); err != nil {
		return nil, err
	}
	first := l.last == nil || l.lifetime != o.Lifetime || l.start != o.Start
	if err := l.rawSubjects(closing.counts, closing.epoch); err != nil {
		return nil, err
	}
	if err := l.laneCheck(opening, closing, want); err != nil {
		return nil, err
	}
	anchor := l.anchor
	owed := make(map[string]uint64)
	if first {
		anchor = opening.epoch
	} else {
		maps.Copy(owed, l.owed)
		for _, lane := range l.lanes {
			gap, err := lane.between(l.last, opening)
			if err != nil {
				return nil, err
			}
			for _, key := range lane.outcomes {
				owed[key] += gap.answers
			}
		}
	}
	carriedIn := carriedInOutcomes(anchor, opening, closing)
	beyond := func(key string) uint64 { return max(eventDelta(o, c, key), want[key]) - want[key] }
	type laneWindow struct {
		in, out uint64
		counts  laneCounts
	}
	windows := make([]laneWindow, len(l.lanes))
	var keys []string
	payers := make(map[string][]string)
	answers := make(map[string]uint64)
	for i, lane := range l.lanes {
		counts, err := lane.between(&opening, closing)
		if err != nil {
			return nil, err
		}
		w := laneWindow{counts: counts}
		if w.in, err = lane.unresolvedAt(opening); err != nil {
			return nil, err
		}
		if w.out, err = lane.unresolvedAt(closing); err != nil {
			return nil, err
		}
		if w.in+w.counts.attempts != w.out+w.counts.resolved {
			return nil, fmt.Errorf("background %s: %d unresolved at the opening + %d attempted - %d resolved != %d unresolved at the closing", lane.name, w.in, w.counts.attempts, w.counts.resolved, w.out)
		}
		for _, key := range lane.outcomes {
			if payers[key] == nil {
				keys = append(keys, key)
			}
			payers[key] = append(payers[key], lane.name)
			answers[key] += w.counts.answers
		}
		windows[i] = w
	}
	outcomes := make(map[string]uint64)
	credited := make(map[string]uint64)
	for _, key := range keys {
		n := beyond(key)
		credited[key] = min(n, carriedIn[key])
		if n-credited[key] > owed[key]+answers[key] {
			return nil, fmt.Errorf("the window counted %d background outcomes %q, %d of them carried in, with %d background answers of %s owing one", n, key, credited[key], owed[key]+answers[key], strings.Join(payers[key], " and "))
		}
		owed[key] = owed[key] + answers[key] - (n - credited[key])
		outcomes[key] = n
	}
	type groupBalance struct {
		group   requestGroup
		in, out int64
	}
	var balances []groupBalance
	for _, group := range requestGroups(l.lanes) {
		in, err := requestsAt(group, "opening", bgPrefix, opening)
		if err != nil {
			return nil, err
		}
		out, err := requestsAt(group, "closing", bgPrefix, closing)
		if err != nil {
			return nil, err
		}
		balances = append(balances, groupBalance{group, in, out})
	}

	var lines []string
	unanswered := make(map[string]uint64, len(l.lanes))
	answered := make(map[string]uint64, len(l.lanes))
	for i, lane := range l.lanes {
		w := windows[i]
		unanswered[lane.name], answered[lane.name] = w.out, w.counts.answers
		if w.counts.attempts > 0 {
			want[lane.attempt] += w.counts.attempts
			accepted[lane.family] += w.counts.attempts
		}
		if w.counts.answers > 0 {
			want[lane.answer] += w.counts.answers
		}
		if w.in+w.counts.attempts+w.counts.resolved > 0 {
			lines = append(lines, fmt.Sprintf("background %s on %s, subjects %s: %d unresolved at the opening + %d attempted - %d resolved = %d unresolved at the closing",
				lane.name, bgPrefix, lane.subjects.name, w.in, w.counts.attempts, w.counts.resolved, w.out))
		}
	}
	for _, key := range keys {
		if n := outcomes[key]; n > 0 {
			want[key] += n
			lines = append(lines, fmt.Sprintf("background outcomes %q of %s: %d, %d of them carried in from answers before the lifetime's first window", key, strings.Join(payers[key], " and "), n, credited[key]))
		}
	}
	unreceived := make(map[string]int64, len(balances))
	for _, b := range balances {
		unreceived[b.group.subjects.name] = b.out
		if b.in != 0 || b.out != 0 {
			lines = append(lines, fmt.Sprintf("background requests of %s on %s, subjects %s: %d unreceived at the opening, %d at the closing", b.group.names(), bgPrefix, b.group.subjects.name, b.in, b.out))
		}
	}
	l.lifetime, l.start, l.last, l.anchor = c.Lifetime, c.Start, &closing, anchor
	l.unanswered, l.answered, l.unreceived, l.owed, l.carriedIn = unanswered, answered, unreceived, owed, credited
	return lines, nil
}

// settledAt fails a cut that holds a fixture request on a shared lane's subjects which it cannot
// take off that lane as counted and answered before its scrape (unsettledReads), naming each by its
// subject and inbox prefix.
func settledAt(where string, cut bracketedLiveCut) error {
	if len(cut.unsettled) == 0 {
		return nil
	}
	return fmt.Errorf("the %s cut cannot take these fixture requests off a shared lane as counted and answered before its scrape: %s", where, strings.Join(cut.unsettled, "; "))
}

// end checks final, the last cut of the ledger's lifetime, after the last window, and requires each
// request group's requests that the server never received to be exactly its lanes' unresolved
// attempts there, no more than the attempts of its lanes the step's holds keep unsent (held, by
// lane). It returns, for the log, each group's balance.
//
// It sees the lanes alone, and so no attempt on a subject no lane holds, such as a fixture stream's:
// every such attempt is settled in the window that counted it, by the row's exact delta and the lane
// check, which fails a window whose count of a lane key beyond the fixture's want lies on no lane's
// subjects. J6's attempt on a connection it closed, which the server never receives and the bank
// never resolves, is one of them: its window's exact delta wants it, and no lane carries it.
func (l *backgroundLedger) end(bgPrefix string, final bracketedLiveCut, held map[string]uint64) ([]string, error) {
	if l.last == nil || l.lifetime != final.cut.Lifetime || l.start != final.cut.Start {
		return nil, fmt.Errorf("no window of the lifetime that the last cut ends was reconciled")
	}
	if err := settledAt("lifetime's last", final); err != nil {
		return nil, err
	}
	if err := l.rawSubjects(final.counts, final.epoch); err != nil {
		return nil, err
	}
	var lines []string
	for _, group := range requestGroups(l.lanes) {
		var unresolved, took uint64
		for _, lane := range group.lanes {
			open, err := lane.unresolvedAt(final)
			if err != nil {
				return nil, err
			}
			unresolved += open
			took += held[lane.name]
		}
		unreceived, err := requestsAt(group, "lifetime's last cut", bgPrefix, final)
		if err != nil {
			return nil, err
		}
		if unreceived != int64(unresolved) || unresolved > took {
			return nil, fmt.Errorf("at the lifetime's last cut, %d background requests of %s on %s the server never received, and %d of their attempts on %s unresolved, of which the step's holds took %d: every unresolved attempt must be one the step holds unsent", unreceived, group.names(), bgPrefix, unresolved, group.subjects.name, took)
		}
		lines = append(lines, fmt.Sprintf("background requests of %s on %s at the lifetime's last cut: %d the server never received, each held unsent by the step (its holds took %d)", group.names(), bgPrefix, unreceived, took))
	}
	return lines, nil
}

// The synthetic cuts' listener runs as syntheticMachine; their counts are on the subjects below: a
// KV bucket's stream, the notification stream's info (the kept lane's and the shared
// notification-stream lane's), the machine's durable and the role bucket's stream (each a lane's),
// and the notification stream's consumer named denied, a fixture's consumer create and the info of
// the fixture stream J6 reads (no lane's).
const syntheticMachine = "synthetic"

var (
	syntheticKV            = "$JS.API.STREAM.INFO.KV_envoy_sessions"
	syntheticKept          = streamInfoOf(bus.Stream)
	syntheticDurable       = "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.ListenerDurable(syntheticMachine)
	syntheticDenied        = "$JS.API.CONSUMER.INFO." + bus.Stream + ".denied"
	syntheticRoleCreate    = "$JS.API.CONSUMER.CREATE.KV_" + bus.RoleClaimBucket + ".reread"
	syntheticRoleDelete    = "$JS.API.CONSUMER.DELETE.KV_" + bus.RoleClaimBucket + ".retired"
	syntheticFixtureCreate = "$JS.API.CONSUMER.CREATE." + bus.Stream + ".fixture"
	syntheticFixtureStream = streamInfoOf(liveAPIDirectStream)
)

// sdkAttempt and sdkAnswer are an SDK attempt of family on subject and its answer with no code,
// counted after the cut numbered epoch, as the control stream reports them.
func sdkAttempt(family, subject string, epoch uint64) countedRequest {
	return countedRequest{key: "A " + family + " sdk none", subject: subject, epoch: epoch}
}

func sdkAnswer(family, subject string, epoch uint64) countedRequest {
	return countedRequest{key: "R " + family + " sdk none none", subject: subject, epoch: epoch}
}

// syntheticLedger is a ledger of syntheticMachine's lanes.
func syntheticLedger() *backgroundLedger {
	return &backgroundLedger{lanes: backgroundLanes(syntheticMachine)}
}

// syntheticLiveCut is the bracketed cut numbered epoch of ledger's lifetime, whose control stream
// reported counts and outcomes: the bank holds each of them counted before the cut, and each
// family's totals summed from them. The recorder holds bg[lane][0] and bg[lane][1] requests on the
// listener's prefix on the lane's subjects before and after the scrape, counted under the lane's
// request group.
func syntheticLiveCut(ledger *backgroundLedger, epoch uint64, counts []countedRequest, outcomes []settledOperation, bg map[string][2]uint64) bracketedLiveCut {
	c := listenertest.APICut{
		Families: make(map[string]listenertest.APITotals),
		Events:   make(map[string]uint64),
		Lifetime: [4]uint32{1, 2, 3, 4}, Start: 1, At: float64(epoch), Present: true,
	}
	for _, family := range listenertest.APIFamilies {
		c.Families[family] = listenertest.APITotals{}
	}
	for _, count := range counts {
		if count.epoch >= epoch {
			continue
		}
		c.Events[count.key]++
		family := keyFamily(count.key)
		total := c.Families[family]
		switch count.key[0] {
		case 'A':
			total.A++
		case 'R':
			total.R++
		case 'F':
			total.F++
		}
		c.Families[family] = total
	}
	for _, outcome := range outcomes {
		if outcome.epoch < epoch {
			c.Events[outcome.key]++
		}
	}
	for family, total := range c.Families {
		total.B = int64(total.A) - int64(total.R) - int64(total.F)
		c.Families[family] = total
	}
	cut := bracketedLiveCut{cut: c, bgBefore: map[string]uint64{}, bgAfter: map[string]uint64{}, totalBefore: map[string]uint64{}, totalAfter: map[string]uint64{},
		epoch: epoch, counts: counts, outcomes: outcomes, ledger: ledger}
	for name, recorded := range bg {
		group := name
		for _, lane := range ledger.lanes {
			if lane.name == name {
				group = lane.subjects.name
			}
		}
		cut.bgBefore[group], cut.bgAfter[group] = recorded[0], recorded[1]
	}
	return cut
}

// syntheticWindow reconciles the window from opening to closing as a row does, with the fixture's
// want and no request of the fixture's the server accepted, and requires the background counts it
// adds to want to be expected.
func syntheticWindow(t *testing.T, what string, opening, closing bracketedLiveCut, want, expected map[string]uint64) {
	t.Helper()
	syntheticFixtureWindow(t, what, opening, closing, want, map[string]uint64{}, expected)
}

// syntheticFixtureWindow is syntheticWindow with the fixture's requests the server accepted, by
// family (fixtureAccepted).
func syntheticFixtureWindow(t *testing.T, what string, opening, closing bracketedLiveCut, want, fixtureAccepted, expected map[string]uint64) {
	t.Helper()
	all, accepted := map[string]uint64{}, map[string]uint64{}
	maps.Copy(all, want)
	maps.Copy(accepted, fixtureAccepted)
	reconcileBackground(t, what, "_INBOX_synthetic", opening, closing, all, accepted)
	listenertest.RequireExactAPIDelta(t, what, opening.cut, closing.cut, all)
	requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
	background := maps.Clone(all)
	for key, n := range want {
		if background[key] -= n; background[key] == 0 {
			delete(background, key)
		}
	}
	if !maps.Equal(background, expected) {
		t.Fatalf("%s: background counts %v, want %v", what, background, expected)
	}
}

// TestABackgroundAnswerCountsInTheWindowItLandsIn reconciles windows of synthetic cuts. A KV
// watcher of the listener attempts a STREAM.INFO of its bucket's stream in one window, its request
// reaches the server before the closing cut's second flush and the bank counts its answer after that
// cut; it attempts another in the gap after the window; the next window counts both answers and no
// attempt. Each window expects what it counted. An answer on the lane's subject that no attempt of
// the lane is left for breaks the balance.
func TestABackgroundAnswerCountsInTheWindowItLandsIn(t *testing.T) {
	t.Parallel()
	ledger := syntheticLedger()
	counts := []countedRequest{
		sdkAttempt("STREAM.INFO", syntheticKV, 0), sdkAttempt("STREAM.INFO", syntheticKV, 0), sdkAttempt("STREAM.INFO", syntheticKV, 0),
		sdkAnswer("STREAM.INFO", syntheticKV, 0), sdkAnswer("STREAM.INFO", syntheticKV, 0), sdkAnswer("STREAM.INFO", syntheticKV, 0),
		sdkAttempt("STREAM.INFO", syntheticKV, 10),
		sdkAttempt("STREAM.INFO", syntheticKV, 11),
		sdkAnswer("STREAM.INFO", syntheticKV, 12), sdkAnswer("STREAM.INFO", syntheticKV, 12),
	}
	cut := func(counts []countedRequest, epoch, before, after uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, epoch, counts, nil, map[string][2]uint64{"STREAM.INFO": {before, after}})
	}
	syntheticWindow(t, "the window of the attempt", cut(counts, 10, 3, 3), cut(counts, 11, 3, 4), nil, map[string]uint64{"A STREAM.INFO sdk none": 1})
	syntheticWindow(t, "the window of the answers", cut(counts, 12, 5, 5), cut(counts, 13, 5, 5), nil, map[string]uint64{"R STREAM.INFO sdk none none": 2})

	extra := append(slices.Clone(counts), sdkAnswer("STREAM.INFO", syntheticKV, 14))
	if _, err := ledger.reconcile("_INBOX_synthetic", cut(extra, 14, 5, 5), cut(extra, 15, 5, 5), map[string]uint64{}, map[string]uint64{}); err == nil {
		t.Fatal("an answer on the lane's subject that no attempt of it is left for passed")
	}
}

// TestAnAttemptOnNoLanesSubjectFailsItsWindow reconciles windows of synthetic cuts. The durable
// probe's CONSUMER.INFO on the machine's durable is the self-health lane's, and a window counts it as
// background work; an SDK CONSUMER.INFO on another consumer that the fixture's want does not hold
// fits no lane, and its window fails, naming its subject; the same attempt in the fixture's want
// passes.
func TestAnAttemptOnNoLanesSubjectFailsItsWindow(t *testing.T) {
	t.Parallel()
	ledger := syntheticLedger()
	counts := []countedRequest{
		sdkAttempt("CONSUMER.INFO", syntheticDurable, 10), sdkAnswer("CONSUMER.INFO", syntheticDurable, 10),
		sdkAttempt("CONSUMER.INFO", syntheticDenied, 12),
	}
	cut := func(epoch, recorded uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, epoch, counts, nil, map[string][2]uint64{"self-health CONSUMER.INFO": {recorded, recorded}})
	}
	syntheticWindow(t, "the window of the durable probe", cut(10, 0), cut(11, 1), nil,
		map[string]uint64{"A CONSUMER.INFO sdk none": 1, "R CONSUMER.INFO sdk none none": 1})
	_, err := ledger.reconcile("_INBOX_synthetic", cut(12, 1), cut(13, 1), map[string]uint64{}, map[string]uint64{})
	if err == nil || !strings.Contains(err.Error(), syntheticDenied) {
		t.Fatalf("an attempt on no lane's subject beyond the fixture's want did not fail its window naming %s: %v", syntheticDenied, err)
	}
	t.Logf("the attempt on no lane's subject: %v", err)
	syntheticWindow(t, "the window of the fixture's attempt", cut(12, 1), cut(13, 1), map[string]uint64{"A CONSUMER.INFO sdk none": 1}, map[string]uint64{})
}

// TestABackgroundRequestTheServerReceivesAfterACutIsCarriedToTheNextWindow reconciles windows of
// synthetic cuts. The bank counts a KV watcher's STREAM.INFO attempt in one window and the server
// receives its request only after that window's second recorder flush: the lane carries it out
// unreceived, and the next window, where the recorder holds it and another, takes it off. A request
// answered and never received breaks the lane's balance. At the lifetime's last cut, a request the
// server never received passes only as one a hold of the step keeps unsent.
func TestABackgroundRequestTheServerReceivesAfterACutIsCarriedToTheNextWindow(t *testing.T) {
	t.Parallel()
	ledger := syntheticLedger()
	counts := []countedRequest{
		sdkAttempt("STREAM.INFO", syntheticKV, 0), sdkAttempt("STREAM.INFO", syntheticKV, 0), sdkAttempt("STREAM.INFO", syntheticKV, 0),
		sdkAnswer("STREAM.INFO", syntheticKV, 0), sdkAnswer("STREAM.INFO", syntheticKV, 0), sdkAnswer("STREAM.INFO", syntheticKV, 0),
		sdkAttempt("STREAM.INFO", syntheticKV, 10),
		sdkAttempt("STREAM.INFO", syntheticKV, 12), sdkAnswer("STREAM.INFO", syntheticKV, 12), sdkAnswer("STREAM.INFO", syntheticKV, 12),
	}
	cut := func(counts []countedRequest, epoch, before, after uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, epoch, counts, nil, map[string][2]uint64{"STREAM.INFO": {before, after}})
	}
	syntheticWindow(t, "the window of the unreceived request", cut(counts, 10, 3, 3), cut(counts, 11, 3, 3), nil, map[string]uint64{"A STREAM.INFO sdk none": 1})
	kvStreams := ledger.lanes[0].subjects.name
	if ledger.unreceived[kvStreams] != 1 {
		t.Fatalf("the window carried %d STREAM.INFO requests out unreceived, want 1", ledger.unreceived[kvStreams])
	}
	syntheticWindow(t, "the window that receives it", cut(counts, 12, 3, 3), cut(counts, 13, 5, 5), nil,
		map[string]uint64{"A STREAM.INFO sdk none": 1, "R STREAM.INFO sdk none none": 2})
	if ledger.unreceived[kvStreams] != 0 {
		t.Fatalf("the window carried %d STREAM.INFO requests out unreceived, want 0", ledger.unreceived[kvStreams])
	}

	answeredUnreceived := append(slices.Clone(counts), sdkAttempt("STREAM.INFO", syntheticKV, 14), sdkAnswer("STREAM.INFO", syntheticKV, 14))
	if _, err := ledger.reconcile("_INBOX_synthetic", cut(answeredUnreceived, 14, 5, 5), cut(answeredUnreceived, 15, 5, 5), map[string]uint64{}, map[string]uint64{}); err == nil {
		t.Fatal("a request the bank answered and the server never received passed")
	}
	held := cut(append(slices.Clone(counts), sdkAttempt("STREAM.INFO", syntheticKV, 15)), 16, 5, 5)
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
	ledger := syntheticLedger()
	answered := func(epoch uint64) *uint64 { return &epoch }
	counts := []countedRequest{sdkAttempt("CONSUMER.INFO", syntheticDurable, 3), sdkAnswer("CONSUMER.INFO", syntheticDurable, 4)}
	outcomes := []settledOperation{
		{key: "O durable api success none", epoch: 5, answered: answered(4)},
		{key: "O durable api success none", epoch: 7, answered: answered(6)},
	}
	cut := func(epoch uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, epoch, counts, outcomes, map[string][2]uint64{"self-health CONSUMER.INFO": {1, 1}})
	}
	syntheticWindow(t, "the lifetime's first window", cut(5), cut(6), nil, map[string]uint64{"O durable api success none": 1})
	if ledger.carriedIn["O durable api success none"] != 1 {
		t.Fatalf("the first window carried in %d outcomes, want 1", ledger.carriedIn["O durable api success none"])
	}
	if _, err := ledger.reconcile("_INBOX_synthetic", cut(7), cut(8), map[string]uint64{}, map[string]uint64{}); err == nil {
		t.Fatal("an outcome no answer owes passed")
	}
}

// TestARoleClaimsReReadCountsInTheWindowItHappensIn reconciles windows of synthetic cuts. A window
// that holds the role-claims watcher's scheduled re-read, which creates the new watch's consumer and
// deletes the old watch's on the role bucket's stream, counts all four requests' attempts and
// answers. A consumer create of the fixture's beyond its want, on the notification stream, fits no
// lane: its window fails, naming it. At the lifetime's last cut, a role-claims create that the
// server never received fails, since no step holds it unsent.
func TestARoleClaimsReReadCountsInTheWindowItHappensIn(t *testing.T) {
	t.Parallel()
	ledger := syntheticLedger()
	counts := []countedRequest{
		sdkAttempt("CONSUMER.CREATE", syntheticRoleCreate, 0), sdkAnswer("CONSUMER.CREATE", syntheticRoleCreate, 0),
		sdkAttempt("CONSUMER.CREATE", syntheticRoleCreate, 10), sdkAnswer("CONSUMER.CREATE", syntheticRoleCreate, 10),
		sdkAttempt("CONSUMER.DELETE", syntheticRoleDelete, 10), sdkAnswer("CONSUMER.DELETE", syntheticRoleDelete, 10),
	}
	cut := func(counts []countedRequest, epoch, creates, deletes uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, epoch, counts, nil, map[string][2]uint64{
			"role-claims CONSUMER.CREATE": {creates, creates}, "role-claims CONSUMER.DELETE": {deletes, deletes},
		})
	}
	syntheticWindow(t, "the window of the re-read", cut(counts, 10, 1, 0), cut(counts, 11, 2, 1), nil, map[string]uint64{
		"A CONSUMER.CREATE sdk none": 1, "R CONSUMER.CREATE sdk none none": 1,
		"A CONSUMER.DELETE sdk none": 1, "R CONSUMER.DELETE sdk none none": 1,
	})

	fixture := append(slices.Clone(counts), sdkAttempt("CONSUMER.CREATE", syntheticFixtureCreate, 12), sdkAttempt("CONSUMER.CREATE", syntheticFixtureCreate, 12))
	_, err := ledger.reconcile("_INBOX_synthetic", cut(fixture, 12, 2, 1), cut(fixture, 13, 2, 1), map[string]uint64{"A CONSUMER.CREATE sdk none": 1}, map[string]uint64{})
	if err == nil || !strings.Contains(err.Error(), syntheticFixtureCreate) {
		t.Fatalf("a fixture create beyond its want did not fail its window naming %s: %v", syntheticFixtureCreate, err)
	}
	t.Logf("the fixture create beyond its want: %v", err)

	unreceived := append(slices.Clone(counts), sdkAttempt("CONSUMER.CREATE", syntheticRoleCreate, 13))
	if _, err := ledger.end("_INBOX_synthetic", cut(unreceived, 14, 2, 1), map[string]uint64{}); err == nil {
		t.Fatal("a role-claims create that the server never received and no step holds passed at the lifetime's last cut")
	}
}

// TestARawLanesAttemptOnAnotherSubjectFailsItsWindow reconciles windows of synthetic cuts. The
// kept-role sweep's raw STREAM.INFO of the notification stream is the kept lane's, attempt and
// answer, the answer placed by its key. A raw attempt of the same key on another subject, counted
// before the window, would leave an answer of that key that the key cannot place, so the window
// fails, naming it.
func TestARawLanesAttemptOnAnotherSubjectFailsItsWindow(t *testing.T) {
	t.Parallel()
	ledger := syntheticLedger()
	kept := func(epoch uint64) []countedRequest {
		return []countedRequest{
			{key: "A STREAM.INFO raw kept_lane", subject: syntheticKept, epoch: epoch},
			{key: "R STREAM.INFO raw kept_lane none", epoch: epoch},
		}
	}
	counts := kept(10)
	cut := func(counts []countedRequest, epoch, recorded uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, epoch, counts, nil, map[string][2]uint64{"kept-lane STREAM.INFO": {recorded, recorded}})
	}
	syntheticWindow(t, "the window of the kept lane's read", cut(counts, 10, 0), cut(counts, 11, 1), nil,
		map[string]uint64{"A STREAM.INFO raw kept_lane": 1, "R STREAM.INFO raw kept_lane none": 1})

	other := "$JS.API.STREAM.INFO.OTHER"
	stray := append(kept(12), countedRequest{key: "A STREAM.INFO raw kept_lane", subject: other, epoch: 11})
	_, err := syntheticLedger().reconcile("_INBOX_synthetic", cut(stray, 12, 0), cut(stray, 13, 1), map[string]uint64{}, map[string]uint64{})
	if err == nil || !strings.Contains(err.Error(), other) {
		t.Fatalf("a raw kept-lane attempt on %s did not fail its window naming it: %v", other, err)
	}
	t.Logf("the raw attempt on another subject: %v", err)
}

// The recorder cannot distinguish the monitor's SDK bucket probe from a raw KV scan by subject.
func TestLanesOnTheSameSubjectsBalanceTheirRequestsTogether(t *testing.T) {
	t.Parallel()
	ledger := syntheticLedger()
	counts := []countedRequest{
		sdkAttempt("STREAM.INFO", syntheticKV, 10), sdkAnswer("STREAM.INFO", syntheticKV, 10),
		{key: "A STREAM.INFO raw kv", subject: syntheticKV, epoch: 10}, {key: "R STREAM.INFO raw kv none", epoch: 10},
	}
	outcomes := []settledOperation{
		{key: "O stream_subjects api success none", epoch: 10},
		{key: "O kv api success none", epoch: 10},
	}
	cut := func(epoch, recorded uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, epoch, counts, outcomes, map[string][2]uint64{"STREAM.INFO": {recorded, recorded}})
	}
	syntheticWindow(t, "the window of the monitor's bucket probe and the scan", cut(10, 0), cut(11, 2), nil, map[string]uint64{
		"A STREAM.INFO sdk none": 1, "R STREAM.INFO sdk none none": 1,
		"A STREAM.INFO raw kv": 1, "R STREAM.INFO raw kv none": 1,
		"O stream_subjects api success none": 1, "O kv api success none": 1,
	})

	outcomes = append(outcomes, settledOperation{key: "O stream_subjects api success none", epoch: 12})
	if _, err := ledger.reconcile("_INBOX_synthetic", cut(12, 2), cut(13, 2), map[string]uint64{}, map[string]uint64{}); err == nil {
		t.Fatal("an extra bucket-probe outcome with no answer left to owe it passed")
	}
}

// TestAFixtureReadOnASharedSubjectIsTakenOffItsLane reconciles a window of synthetic cuts on the
// notification stream's info, which the listener's own SDK reads share with its fixture clients'.
// The bank counts two attempts and two answers there under one key; the recorder holds one request
// under the listener's own prefix and one under a fixture prefix. The notification-stream lane takes
// the fixture's request off its counts, so the window counts one background attempt and answer
// beside the fixture's want. Without that subtraction the lane would hold the fixture's read as its
// own too, and the window would fail.
func TestAFixtureReadOnASharedSubjectIsTakenOffItsLane(t *testing.T) {
	t.Parallel()
	ledger := syntheticLedger()
	counts := []countedRequest{
		sdkAttempt("STREAM.INFO", syntheticKept, 10), sdkAnswer("STREAM.INFO", syntheticKept, 10),
		sdkAttempt("STREAM.INFO", syntheticKept, 10), sdkAnswer("STREAM.INFO", syntheticKept, 10),
	}
	cut := func(epoch, listener, fixture uint64) bracketedLiveCut {
		c := syntheticLiveCut(ledger, epoch, counts, nil, map[string][2]uint64{"notification-stream STREAM.INFO": {listener, listener}})
		c.fixture = map[string]uint64{syntheticKept: fixture}
		return c
	}
	read := map[string]uint64{"A STREAM.INFO sdk none": 1, "R STREAM.INFO sdk none none": 1}
	syntheticFixtureWindow(t, "the window of the listener's read and the fixture's", cut(10, 0, 0), cut(11, 1, 1), read, map[string]uint64{"STREAM.INFO": 1}, read)
}

// TestAnUnscriptedAttemptOnAFixtureStreamFailsItsWindowAtTheLaneCheck reconciles windows of
// synthetic cuts that count J6's kind of attempt: an SDK STREAM.INFO of the fixture stream J6 reads,
// on a connection closed before the call, which the server never receives and the bank never
// resolves. No lane holds that subject, so the window that counts the attempt settles it: in the
// fixture's want it passes, and the lifetime's end, which sees the lanes alone, passes with it
// unresolved; beyond the want it fails the window at the lane check, naming the subject.
func TestAnUnscriptedAttemptOnAFixtureStreamFailsItsWindowAtTheLaneCheck(t *testing.T) {
	t.Parallel()
	counts := []countedRequest{sdkAttempt("STREAM.INFO", syntheticFixtureStream, 10)}
	cut := func(ledger *backgroundLedger, epoch uint64) bracketedLiveCut {
		return syntheticLiveCut(ledger, epoch, counts, nil, nil)
	}
	scripted := syntheticLedger()
	syntheticWindow(t, "the window of J6's scripted attempt", cut(scripted, 10), cut(scripted, 11), map[string]uint64{"A STREAM.INFO sdk none": 1}, map[string]uint64{})
	if _, err := scripted.end("_INBOX_synthetic", cut(scripted, 12), map[string]uint64{}); err != nil {
		t.Fatalf("the lifetime's end failed on the scripted attempt its window settled: %v", err)
	}
	unscripted := syntheticLedger()
	_, err := unscripted.reconcile("_INBOX_synthetic", cut(unscripted, 10), cut(unscripted, 11), map[string]uint64{}, map[string]uint64{})
	if err == nil || !strings.Contains(err.Error(), "counts of the key on no lane's subject: "+syntheticFixtureStream) {
		t.Fatalf("an unscripted attempt on %s did not fail its window at the lane check naming it: %v", syntheticFixtureStream, err)
	}
	t.Logf("the unscripted attempt on the fixture stream: %v", err)
}

// TestAFixtureReadUnsettledAtACutFailsItsWindow checks what a cut holds of the fixture's reads on a
// shared lane's subject (unsettledReads). A Connect read its open saw answered, and a call that
// settled with no error before the scrape, are settled; a read on a fixture stream no lane holds is
// not the cut's to judge. A call that settled only after the scrape, as when its answer waits at the
// client past the cut, a Connect read the open did not see answered, a call that settled with an
// error, a request the recorder holds that no read of the rig started, and one that reached the
// server during the cut are each named by subject and prefix. A window whose cut names one fails
// there, before any balance.
func TestAFixtureReadUnsettledAtACutFailsItsWindow(t *testing.T) {
	t.Parallel()
	shared := sharedSubjects(syntheticLedger().lanes)
	prefixes := []string{"_INBOX_synthetic_fixture", "_INBOX_synthetic_ordered"}
	recorded := func(n uint64) map[string]map[string]uint64 {
		return map[string]map[string]uint64{syntheticKept: {"_INBOX_synthetic_fixture": n}}
	}
	reads := []fixtureRead{
		{prefix: "_INBOX_synthetic_fixture.a", subject: syntheticKept, subjectsRead: true},
		{prefix: "_INBOX_synthetic_fixture.a", subject: syntheticKept, call: "early"},
		{prefix: "_INBOX_synthetic_fixture.b", subject: syntheticKept, call: "late"},
		{prefix: "_INBOX_synthetic_fixture.b", subject: syntheticFixtureStream, call: "direct"},
	}
	settled := map[string]settledCall{"early": {seq: 5}, "late": {seq: 9}}
	if named := unsettledReads(shared, prefixes, recorded(3), recorded(3), reads, settled, 9); len(named) != 0 {
		t.Fatalf("settled reads were named: %v", named)
	}
	cases := []struct {
		what          string
		before, after uint64
		reads         []fixtureRead
		settled       map[string]settledCall
		scrape        uint64
		names         string
	}{
		{"a call that settled after the scrape", 3, 3, reads, settled, 7, "the fixture call late on " + syntheticKept + " under _INBOX_synthetic_fixture.b had not settled before the cut's scrape"},
		{"a call that never settled", 3, 3, reads, map[string]settledCall{"early": {seq: 5}}, 9, "the fixture call late on " + syntheticKept + " under _INBOX_synthetic_fixture.b had not settled before the cut's scrape"},
		{"a call that settled with an error", 3, 3, reads, map[string]settledCall{"early": {seq: 5}, "late": {seq: 6, err: "nats: timeout"}}, 9, "the fixture call late on " + syntheticKept + ` under _INBOX_synthetic_fixture.b settled with the error "nats: timeout"`},
		{"a Connect read its open did not see answered", 3, 3, append([]fixtureRead{{prefix: "_INBOX_synthetic_fixture.a", subject: syntheticKept}}, reads[1:]...), settled, 9, "Connect's read on " + syntheticKept + " under _INBOX_synthetic_fixture.a was not answered as its client opened"},
		{"a request no read of the rig started", 4, 4, reads, settled, 9, "the recorder holds 4 fixture requests on " + syntheticKept + " under _INBOX_synthetic_fixture, and the rig's fixture clients started 3 reads there"},
		{"a request that reached the server during the cut", 3, 4, reads, settled, 9, "1 fixture requests on " + syntheticKept + " under _INBOX_synthetic_fixture reached the server during the cut"},
	}
	ledger := syntheticLedger()
	for _, c := range cases {
		named := unsettledReads(shared, prefixes, recorded(c.before), recorded(c.after), c.reads, c.settled, c.scrape)
		if !slices.ContainsFunc(named, func(n string) bool { return strings.Contains(n, c.names) }) {
			t.Fatalf("%s was not named %q: %v", c.what, c.names, named)
		}
		closing := syntheticLiveCut(ledger, 11, nil, nil, nil)
		closing.unsettled = named
		_, err := ledger.reconcile("_INBOX_synthetic", syntheticLiveCut(ledger, 10, nil, nil, nil), closing, map[string]uint64{}, map[string]uint64{})
		if err == nil || !strings.HasPrefix(err.Error(), "the closing cut cannot take these fixture requests off a shared lane") || !strings.Contains(err.Error(), c.names) {
			t.Fatalf("the window whose closing cut holds %s did not fail at the cut naming it: %v", c.what, err)
		}
		t.Logf("%s: %v", c.what, err)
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
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	listener := startLiveAPIListener(t, binary, server.AdminURL, liveAPIMachine, prefix)
	dispatch := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: server.AdminURL,
		Env:     map[string]string{"DISPATCH_NATS_INBOX_PREFIX": dispatchPrefix},
	})
	dispatch.waitHealthy(t)
	t.Cleanup(func() {
		dispatch.Terminate(t)
		dispatch.WaitExit(t, "SIGTERM")
	})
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
	dispatchCut := readRecordedAPICut(t, dispatchBody, dispatchAfter)
	var dispatchTotal uint64
	for family, total := range dispatchCut.Families {
		dispatchTotal += total.A
		if total.R > dispatchAfter[family] || dispatchBefore[family] > total.A-total.F {
			t.Fatalf("Dispatch %s: answers %d <= recorder [%d,%d] <= A-F %d failed", family, total.R, dispatchBefore[family], dispatchAfter[family], total.A-total.F)
		}
	}
	if dispatchTotal == 0 {
		t.Fatal("Dispatch recorded zero JetStream API attempts at readiness")
	}
	requireLiveAPIBounds(t, listenertest.APIAtStart(dispatchCut), dispatchCut, dispatchAfter)

	admin := testnats.Connect(t, server.AdminURL)
	adminJS, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	const directStream = liveAPIDirectStream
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
		background: backgroundLedger{lanes: backgroundLanes(liveAPIMachine)},
	}
	t.Cleanup(func() {
		if r.listener != nil {
			if _, exited := r.listener.ExitCode(); !exited {
				r.listener.Stopped(t)
			}
		}
	})
	r.open(t, "foreground", "", "")
	r.open(t, "concurrent", "", "")

	t.Run("J1/coded_answers", func(t *testing.T) {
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
		if carried := r.background.carriedIn["O durable api success none"]; carried < 1 {
			t.Fatalf("J1 carried in %d outcomes of the durable probe whose answer the hold kept before its opening, want at least 1", carried)
		}
	})

	t.Run("J2/compound_and_concurrent", func(t *testing.T) {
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
	})

	t.Run("J3/listing_pages", func(t *testing.T) { liveAPIListingPages(t, binary) })

	t.Run("J4/permission_sets", func(t *testing.T) {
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
	})

	counted := make(map[string]liveAPINativeEvidence)
	t.Run("J5/local_refusals", func(t *testing.T) { maps.Copy(counted, r.nativeRefusals(t, true)) })
	t.Run("J6/unclear_ends", func(t *testing.T) {
		maps.Copy(counted, r.nativeUnclearEnds(t, true))
		requireNoInFlightBalanceSeries(t, r.listener.Metrics(t))
	})
	t.Run("J5_J6/counts_off", func(t *testing.T) {
		offBinary := listenertest.Binary(t, listenertest.Build{
			Tags: []string{listenertest.ObservationTag},
			X:    []string{"github.com/sjawhar/envoy/internal/bus.apiObservationCountsBuild=off"},
		})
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
		if !maps.Equal(counted, plain) {
			t.Fatalf("counts-on/off native errors or recorded requests differ: counted=%v off=%v", counted, plain)
		}
		t.Logf("counts-on/off expected=%v observed=%v", counted, plain)
		off.listener.Stopped(t)
	})

	t.Run("J7/late_answer", func(t *testing.T) { r.lateAnswer(t) })
	t.Run("J8/late_raw_refusal", func(t *testing.T) { r.lateRefusal(t) })
	parentT := t
	t.Run("J9/cuts_and_lifetimes", func(t *testing.T) {
		liveAPICoherentCuts(t)
		r.endLifetime(t, "J9 the first listener lifetime's end")
		r.restart(parentT, t)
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

// parkBackgroundAnswers holds every answer to backgroundInfo before the bank counts it. It returns
// once the bank has counted an attempt of the KV watchers' STREAM.INFO lane after the hold was armed,
// whose answer the hold takes, and the answer of every other attempt of the lane the bank holds
// unanswered waits at the hold: so each of those requests reached the server before the window's
// closing cut, and the window counts their attempts made in it and none of the held answers. It
// reads the lane's own counts on its subjects and the hold, never the ledger.
func (r *liveAPIRig) parkBackgroundAnswers(t *testing.T) *parkedHold {
	t.Helper()
	lane := r.background.lanes[0]
	control := r.listener.Control
	parked := &parkedHold{seq: control.Seq(t)}
	parked.hold = control.Arm(t, listenertest.BarrierAPIAnswerBeforeAccounting, backgroundInfo)
	read := func() (attempts, unanswered uint64) {
		c := lane.counts(r.counts, 0, r.scrapeEvents(t))
		return c.attempts, c.attempts - c.resolved
	}
	armed, _ := read()
	for after := parked.seq; ; {
		var waiting uint64
		for _, event := range control.Events(t, parked.seq) {
			if event.Kind == listenertest.EventReached && event.Hold == parked.hold.ID && event.API != nil && lane.subjects.holds(event.API.Subject) {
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
// and the bank counted an answer to every attempt of the KV watchers' STREAM.INFO lane, how many
// requests it held: the window it runs in receives and answers them all.
func (r *liveAPIRig) releaseBackgroundRequests(t *testing.T, parked *parkedHold) uint64 {
	t.Helper()
	lane := r.background.lanes[0]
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
		c := lane.counts(r.counts, 0, r.scrapeEvents(t))
		if released == held && c.attempts == c.resolved {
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
// lanes' families after the bank counts its attempt and before its send, waits until each lane's
// unresolved attempts are exactly the ones its holds took, cuts, and requires the requests the server
// never received to be exactly the held ones (backgroundLedger.end). Where the wait gives up at the
// test's deadline, it names each lane's attempts still unresolved by lane and subject, and each
// attempt its holds took, so an attempt that never resolves on a lane's own subjects is named, not
// only timed out. It releases the holds.
func (r *liveAPIRig) endLifetime(t *testing.T, what string) {
	t.Helper()
	control := r.listener.Control
	seq := control.Seq(t)
	lanes := r.background.lanes
	var families []string
	for _, lane := range lanes {
		if !slices.Contains(families, lane.family) {
			families = append(families, lane.family)
		}
	}
	holds := make(map[string]listenertest.Hold, len(families))
	for _, family := range families {
		holds[family] = control.Arm(t, listenertest.BarrierAPIAttemptRecorded, listenertest.Selector{Family: family})
	}
	defer func() {
		for _, hold := range holds {
			control.Release(t, hold.ID)
		}
	}()
	// held is the attempts the step's holds took, by lane ("no lane" for one on no lane's subjects),
	// and by lane, key and subject.
	held := func() (byLane, bySubject map[string]uint64, after uint64) {
		byLane, bySubject, after = make(map[string]uint64), make(map[string]uint64), seq
		for _, event := range control.Events(t, seq) {
			after = event.Seq
			if event.Kind != listenertest.EventReached || event.API == nil || event.Hold != holds[event.Family].ID {
				continue
			}
			count := countedRequest{key: "A " + event.API.Family + " " + event.API.Origin + " " + event.API.Caller, subject: event.API.Subject}
			name := "no lane"
			for _, lane := range lanes {
				if lane.attempted(count) {
					name = lane.name
				}
			}
			byLane[name]++
			bySubject[name+": "+count.key+" on "+count.subject]++
		}
		return byLane, bySubject, after
	}
	// unresolved is each lane's attempts that no answer or refusal resolved by the cut numbered
	// epoch, by lane and subject; a raw lane's answers carry no subject, so its count is by its
	// subjects together.
	unresolved := func(epoch uint64) map[string]int64 {
		by := make(map[string]int64)
		for _, lane := range lanes {
			for _, count := range r.counts {
				if count.epoch >= epoch {
					continue
				}
				subject := count.subject
				if lane.raw {
					subject = lane.subjects.name
				}
				if lane.attempted(count) {
					by[lane.name+" on "+subject]++
				}
				if lane.resolved(count) {
					by[lane.name+" on "+subject]--
				}
			}
		}
		maps.DeleteFunc(by, func(_ string, n int64) bool { return n == 0 })
		return by
	}
	for {
		byLane, bySubject, after := held()
		epoch := r.scrapeEvents(t)
		quiet := true
		for _, lane := range lanes {
			c := lane.counts(r.counts, 0, epoch)
			quiet = quiet && c.attempts-c.resolved == byLane[lane.name]
		}
		if quiet {
			break
		}
		_, found := control.AwaitWithin(t, testwait.Context(t), after, "every background attempt of the lanes resolved or held", func(event listenertest.Event) bool {
			return slices.Contains(families, event.Family) && (event.Barrier == listenertest.BarrierAPIAttemptRecorded ||
				event.Barrier == listenertest.BarrierAPIAnswerAccounted || event.Barrier == apiRawRefusalAccounted)
		})
		if !found {
			t.Fatalf("%s: the lanes' attempts never all resolved or held; unresolved by lane and subject: %v; the step's holds took: %v", what, unresolved(epoch), bySubject)
		}
	}
	final := r.cutBracketed(t)
	byLane, bySubject, _ := held()
	lines, err := r.background.end(r.prefixes[0], final, byLane)
	for _, line := range lines {
		t.Logf("%s: %s", what, line)
	}
	for _, took := range slices.Sorted(maps.Keys(bySubject)) {
		t.Logf("%s: the step held %d requests unsent at the lifetime's last cut, %s", what, bySubject[took], took)
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (r *liveAPIRig) nativeRefusals(t *testing.T, counted bool) map[string]liveAPINativeEvidence {
	t.Helper()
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
				work()
			case cause == "max_payload" && path == "legacy":
				// The forced order: the listener attempts one of its own STREAM.INFO in this window and its
				// answer waits at a hold past the closing cut, so the window counts the attempt alone.
				r.row(t, "J5 "+cause+" "+path, want, map[string]uint64{}, func() {
					work()
					parked = r.parkBackgroundAnswers(t)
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
				if r.background.unreceived[r.background.lanes[0].subjects.name] < 1 {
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
					held = r.releaseBackgroundRequests(t, released)
				})
				if answered := r.background.answered["STREAM.INFO"]; answered < held {
					t.Fatalf("J5 %s %s counted %d background STREAM.INFO answers, with %d held requests released in it", cause, path, answered, held)
				}
			default:
				r.row(t, "J5 "+cause+" "+path, want, map[string]uint64{}, work)
			}
			proved := (cause == "draining" && result.Draining) ||
				(cause == "max_payload" && result.MaxPayload) ||
				(cause == "reconnect_buffer" && result.ReconnectBuffer)
			if !proved {
				t.Fatalf("J5 %s %s did not return the required native error: %+v", cause, path, result)
			}
			delta := r.recordedPrefix(t, clientPrefix) - before
			if delta != 0 {
				t.Fatalf("J5 %s %s delivered %d requests under %s, want zero", cause, path, delta, clientPrefix)
			}
			evidence[cause+"/"+path] = liveAPINativeEvidence{result.Error, delta}
		}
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
	valPrefix := r.prefix + "_j5_validation"
	r.openWithPrefix(t, "validation", "", "", valPrefix)
	before := r.recordedPrefix(t, valPrefix)
	var result listenertest.APIResult
	work := func() { result = r.call(t, "validation", "raw_update_consumer", bus.Stream, "", false) }
	if counted {
		r.row(t, "J5 validation before the raw send", liveOperation("durable", "returned_error", "none", 1), map[string]uint64{}, work)
	} else {
		work()
	}
	if !strings.Contains(result.Error, nats.ErrConsumerNameRequired.Error()) {
		t.Fatalf("J5 validation returned %q, want %v", result.Error, nats.ErrConsumerNameRequired)
	}
	valDelta := r.recordedPrefix(t, valPrefix) - before
	if valDelta != 0 {
		t.Fatalf("J5 validation delivered %d requests under %s, want zero", valDelta, valPrefix)
	}
	evidence["validation"] = liveAPINativeEvidence{result.Error, valDelta}
	r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: "validation"})
	return evidence
}

func (r *liveAPIRig) nativeUnclearEnds(t *testing.T, counted bool) map[string]liveAPINativeEvidence {
	t.Helper()
	evidence := make(map[string]liveAPINativeEvidence)
	for _, path := range []string{"legacy", "typed"} {
		for _, end := range []string{"canceled", "closed"} {
			id := "unclear-" + path + "-" + end
			// The relay holds the answers to the measured call's stream-info on the fixture stream, not
			// the notification stream, so the client's own read of the deployed stream at connect goes
			// through unheld, and no fixture request on the notification stream outlives its call.
			relay := testnats.StartReplyHoldRelay(t, r.uri, streamInfoOf(liveAPIDirectStream))
			r.open(t, id, relay.URL(), "")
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
					finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: id, Call: call, Method: method, Stream: liveAPIDirectStream})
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
				work()
			}
			if (end == "canceled" && !result.Canceled) || (end == "closed" && !result.Closed) {
				t.Fatalf("J6 %s %s returned %+v", path, end, result)
			}
			delta := r.recordedPrefix(t, r.prefix+"_fixture") - before
			wantRequests := 0
			if end == "canceled" {
				wantRequests = 1
			}
			if delta != wantRequests {
				t.Fatalf("J6 %s %s recorded %d requests, want %d", path, end, delta, wantRequests)
			}
			evidence[id] = liveAPINativeEvidence{result.Error, delta}
			relay.Drop()
			r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: id})
		}
	}
	return evidence
}

func (r *liveAPIRig) lateAnswer(t *testing.T) {
	r.open(t, "late-answer", "", "")
	hold := r.listener.Control.Arm(t, listenertest.BarrierAPIAnswerBeforeAccounting, listenertest.Selector{Family: "CONSUMER.INFO", Origin: "sdk"})
	finished := make(chan listenertest.APIResult, 1)
	seq := r.listener.Control.Seq(t)
	go func() {
		finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "late-answer", Call: "late-answer", Method: "typed_consumer_info", Stream: bus.Stream, Name: "jsapi-compound", Timeout: "1s"})
	}()
	r.listener.Control.AwaitReached(t, seq, hold)
	// The response arrived within its 1s deadline; only accounting is parked.
	// Passing that deadline puts the opening cut beyond the request deadline.
	timer := time.NewTimer(1100 * time.Millisecond)
	<-timer.C
	opening := r.cutBracketed(t)
	r.listener.Control.Release(t, hold.ID)
	if result := testwait.Receive(t, "the native SDK answer after accounting release", finished); result.Error != "" {
		t.Fatal(result.Error)
	}
	closing := r.cutBracketed(t)
	want := map[string]uint64{"R CONSUMER.INFO sdk none none": 1}
	accepted := map[string]uint64{}
	reconcileBackground(t, "J7 late answer accounting", r.prefixes[0], opening, closing, want, accepted)
	listenertest.RequireExactAPIDelta(t, "J7 late answer accounting", opening.cut, closing.cut, want)
	requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
}

func (r *liveAPIRig) lateRefusal(t *testing.T) {
	r.open(t, "late-refusal", "", "")
	hold := r.listener.Control.Arm(t, listenertest.BarrierAPIRawRefusalBeforeAccounting, listenertest.Selector{Family: "CONSUMER.CREATE", Origin: "raw", Caller: "durable"})
	finished := make(chan listenertest.APIResult, 1)
	seq := r.listener.Control.Seq(t)
	call := fmt.Sprintf("late-refusal-%d", time.Now().UnixNano())
	go func() {
		finished <- r.listener.Control.API(t, listenertest.APICommand{Action: "call", Client: "late-refusal", Call: call, Method: "raw_update_consumer", Stream: bus.Stream, Name: "missing", Oversized: true, Timeout: "10s"})
	}()
	r.listener.Control.AwaitReached(t, seq, hold)
	opening := r.cut(t)
	r.listener.Control.Release(t, hold.ID)
	if result := testwait.Receive(t, "the native proved raw refusal after accounting release", finished); !result.MaxPayload {
		t.Fatalf("J8 not a native payload refusal: %+v", result)
	}
	r.listener.Control.Await(t, seq, "J8 native refusal call settled", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventAPINativeCallSettled && e.Reason == call
	})
	closing := r.cut(t)
	listenertest.RequireExactAPIDelta(t, "J8 late raw refusal", opening, closing, liveAPICounts(
		map[string]uint64{"F CONSUMER.CREATE durable max_payload": 1},
		liveOperation("durable", "returned_error", "none", 1),
	))
	bounds, err := listenertest.APIInterval(opening, closing)
	if err != nil {
		t.Fatal(err)
	}
	b := bounds["CONSUMER.CREATE"]
	if b.B0 != 1 || b.B1 != 0 || b.DA != 0 || b.DR != 0 || b.DF != 1 || b.Upper != 0 {
		t.Fatalf("J8 expected B0=1 B1=0 dA=dR=0 dF=1 both uppers=0; observed %+v", b)
	}
	requireLiveAPIBounds(t, opening, closing, map[string]uint64{})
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
	cut := listenertest.MustAPICut(t, normalBody)
	end := wallSeconds(time.Now())
	tuple := cut.Families["STREAM.INFO"]
	permissible := []listenertest.APITotals{{A: 1, B: 1}, {A: 2, B: 2}, {A: 2, R: 1, B: 1}, {A: 2, R: 2}}
	index := slices.Index(permissible, tuple)
	if index < 0 {
		t.Fatalf("J9 impermissible normal tuple %+v", tuple)
	}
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

	old := listenertest.MustAPICut(t, initial)
	last := listenertest.MustAPICut(t, final)
	if old.Families["STREAM.INFO"] != permissible[0] || last.Families["STREAM.INFO"] != permissible[3] {
		t.Fatal("J9 completed initial/final snapshots do not establish the required update ordering")
	}
	// Both impossible torn-cut forms: old A=1 with new R=2, F=0 and B=0 or recomputed B=-1.
	for _, balance := range []int64{0, -1} {
		mixed := last
		mixed.Families = maps.Clone(last.Families)
		total := mixed.Families["STREAM.INFO"]
		total.A = old.Families["STREAM.INFO"].A
		total.B = balance
		mixed.Families["STREAM.INFO"] = total
		if _, err := listenertest.APIInterval(listenertest.APIAtStart(mixed), mixed); err == nil {
			t.Fatalf("J9 accepted mixed tuple (A=1,R=2,F=0,B=%d) as complete", balance)
		}
		mixedText := strings.Replace(final, `envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"} 2`, `envoy_jetstream_api_attempts_total{family="STREAM.INFO",origin="sdk",caller="none"} 1`, 1)
		mixedText = strings.Replace(mixedText, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} 0`, fmt.Sprintf(`envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} %d`, balance), 1)
		if _, err := listenertest.ReadAPICut(mixedText); err == nil {
			t.Fatalf("J9 ReadAPICut accepted mixed Prometheus text (A=1,R=2,F=0,B=%d)", balance)
		}
	}
	// Separately inject invalid endpoint evidence (both cut_valid=0 and clamped balance).
	invalid := strings.Replace(final, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} 0`, `envoy_jetstream_api_unresolved_balance{family="STREAM.INFO"} -1`, 1)
	invalid = strings.Replace(invalid, "envoy_jetstream_api_cut_valid 1", "envoy_jetstream_api_cut_valid 0", 1)
	if _, err := listenertest.ReadAPICut(invalid); err == nil {
		t.Fatal("J9 invalid endpoint accepted after clamping")
	}
	if _, err := listenertest.APIInterval(old, listenertest.APICut{}); err == nil {
		t.Fatal("J9 missing closing endpoint reported complete")
	}
}

func (r *liveAPIRig) restart(owner *testing.T, t *testing.T) {
	old := r.cut(t)
	r.listener.Stopped(t)
	before := wallSeconds(time.Now())
	prefix := r.prefix + "_restart"
	r.listener = startLiveAPIListener(owner, r.binary, r.uri, liveAPIMachine, prefix)
	r.prefixes = []string{prefix, r.prefix + "_ordered", r.prefix + "_ordered_gen2"}
	closing := listenertest.MustAPICut(t, r.listener.Metrics(t))
	after := wallSeconds(time.Now())
	if old.Lifetime == closing.Lifetime {
		t.Fatal("J9 listener restart kept its old lifetime")
	}
	if !(before <= closing.Start && closing.Start <= closing.At && closing.At <= after) {
		t.Fatalf("J9 host clock bound failed: before %.9f <= start %.9f <= cut %.9f <= after %.9f", before, closing.Start, closing.At, after)
	}
	if _, err := listenertest.APIInterval(old, closing); err == nil {
		t.Fatal("J9 joined listener lifetimes across a restart")
	}
	// Keep the actual cross-restart window above. Equal samples isolate the lifetime
	// guard so decreased startup counters cannot hide a reader that joins lifetimes.
	sameSamples := closing
	sameSamples.Lifetime, sameSamples.Start, sameSamples.At = old.Lifetime, old.Start, old.At
	if _, err := listenertest.APIInterval(sameSamples, closing); err == nil {
		t.Fatal("J9 joined distinct actual listener lifetimes with equal counter samples")
	}
	t.Logf("J9 equal-sample supplement rejected distinct actual lifetimes %v -> %v", old.Lifetime, closing.Lifetime)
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
	for family, total := range closing.Families {
		if total.R > recorded[family] || recorded[family] > total.A-total.F {
			t.Fatalf("J9 fresh-prefix %s bounds %d <= recorder %d <= A-F %d failed", family, total.R, recorded[family], total.A-total.F)
		}
	}
	requireLiveAPIBounds(t, listenertest.APIAtStart(closing), closing, recorded)
	t.Logf("J9 restarted lifetime expected new identity and host range [%.9f,%.9f]; observed lifetime=%v start=%.9f cut=%.9f; recorder=%v",
		before, after, closing.Lifetime, closing.Start, closing.At, recorded)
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

// resetFamilies are the families of an ordered consumer's reset requests: its delete and its
// creates.
var resetFamilies = []string{"CONSUMER.CREATE", "CONSUMER.DURABLE.CREATE", "CONSUMER.DELETE"}

// ownedLiveKey is one count of the listener's owner ledger (listenertest.APIOwnedCount), by the
// source that owns it, the request's subject, its kind (A or R) and an answer's code and Status.
type ownedLiveKey struct{ Source, Subject, Kind, Code, Status string }

// ownedLiveCut is a bracketed scrape joined to the api-cut-copied report of its own cut: the owner
// ledger at that cut (cutOwnedReport).
type ownedLiveCut struct {
	bracketedLiveCut
	owned map[ownedLiveKey]uint64
}

// cutOwned is a bracketed scrape (cutBracketed) joined to its cut's report: of the control stream's
// events after seq, a number read before the scrape, exactly one api-cut-copied report names the
// scrape's cut timestamp.
func (r *liveAPIRig) cutOwned(t *testing.T, seq uint64) ownedLiveCut {
	t.Helper()
	bracket := r.cutBracketed(t)
	owned, err := cutOwnedReport(r.listener.Control.Events(t, seq), bracket.cut.At)
	if err != nil {
		t.Fatalf("join the scrape at %.9f to its cut's report: %v", bracket.cut.At, err)
	}
	return ownedLiveCut{bracketedLiveCut: bracket, owned: owned}
}

// cutOwnedReport is the owner ledger of the one api-cut-copied report among events whose CutAt is
// at, a scrape's cut timestamp: the report a passed reach carries, or a held reach's reached event.
// It refuses no such report, more than one, and a report that names one count twice.
func cutOwnedReport(events []listenertest.Event, at float64) (map[ownedLiveKey]uint64, error) {
	var reports []*listenertest.APIReport
	for _, e := range events {
		if e.Barrier == listenertest.BarrierAPICutCopied && e.API != nil && e.API.CutAt == at && (e.Kind == listenertest.EventPassed || e.Kind == listenertest.EventReached) {
			reports = append(reports, e.API)
		}
	}
	if len(reports) != 1 {
		return nil, fmt.Errorf("%d api-cut-copied reports name the cut timestamp %.9f, want exactly 1", len(reports), at)
	}
	owned := make(map[ownedLiveKey]uint64, len(reports[0].Owned))
	for _, o := range reports[0].Owned {
		key := ownedLiveKey{Source: o.Source, Subject: o.Subject, Kind: o.Kind, Code: o.Code, Status: o.Status}
		if _, twice := owned[key]; twice {
			return nil, fmt.Errorf("the cut's report names %+v twice", key)
		}
		owned[key] = o.N
	}
	return owned, nil
}

// ownedLiveFamily is the family of an owned request's subject by this proof's own reading of the
// JetStream API's subjects, never the bank's: STREAM.INFO with one token after it, CONSUMER.INFO,
// CONSUMER.DELETE and CONSUMER.DURABLE.CREATE with two, and CONSUMER.CREATE with one or more, each
// token nonempty. It refuses any other subject.
func ownedLiveFamily(subject string) (string, error) {
	for _, rule := range []struct {
		prefix, family string
		tokens         int
		more           bool
	}{
		{"$JS.API.STREAM.INFO.", "STREAM.INFO", 1, false},
		{"$JS.API.CONSUMER.INFO.", "CONSUMER.INFO", 2, false},
		{"$JS.API.CONSUMER.DELETE.", "CONSUMER.DELETE", 2, false},
		{"$JS.API.CONSUMER.DURABLE.CREATE.", "CONSUMER.DURABLE.CREATE", 2, false},
		{"$JS.API.CONSUMER.CREATE.", "CONSUMER.CREATE", 1, true},
	} {
		rest, ok := strings.CutPrefix(subject, rule.prefix)
		if !ok {
			continue
		}
		tokens := strings.Split(rest, ".")
		if len(tokens) < rule.tokens || (!rule.more && len(tokens) > rule.tokens) || slices.Contains(tokens, "") {
			return "", fmt.Errorf("the subject %q is no %s request: it takes %d nonempty tokens after %s (more allowed: %t)", subject, rule.family, rule.tokens, rule.prefix, rule.more)
		}
		return rule.family, nil
	}
	return "", fmt.Errorf("the subject %q is of no family this proof reads", subject)
}

// ownedLiveCode is an owned answer's code label by this proof's own rule: none, or a JetStream API
// err_code from 10002 through 10228 written in decimal. It refuses missing, undecodable and any
// other code.
func ownedLiveCode(code string) (string, error) {
	if code == "none" {
		return code, nil
	}
	if n, err := strconv.Atoi(code); err != nil || strconv.Itoa(n) != code || n < 10002 || n > 10228 {
		return "", fmt.Errorf("the answer code %q is neither none nor an err_code from 10002 through 10228", code)
	}
	return code, nil
}

// ownedLiveLabel is the family of an owned count (ownedLiveFamily) and the bank series key this
// proof derives for it, never copied from the bank's labels: "A <family> sdk none" for an attempt,
// which carries no code, and "R <family> sdk none <code>" for an answer (ownedLiveCode). No count
// of these families carries a Status header.
func ownedLiveLabel(key ownedLiveKey) (family, label string, err error) {
	if family, err = ownedLiveFamily(key.Subject); err != nil {
		return "", "", err
	}
	if key.Status != "" {
		return "", "", fmt.Errorf("%+v carries the Status header %q, which no %s answer carries", key, key.Status, family)
	}
	switch key.Kind {
	case "A":
		if key.Code != "" {
			return "", "", fmt.Errorf("the attempt %+v carries a code", key)
		}
		return family, "A " + family + " sdk none", nil
	case "R":
		code, err := ownedLiveCode(key.Code)
		if err != nil {
			return "", "", fmt.Errorf("%+v: %w", key, err)
		}
		return family, "R " + family + " sdk none " + code, nil
	}
	return "", "", fmt.Errorf("%+v is of kind %q, neither A nor R", key, key.Kind)
}

// ownedWindow is each owned count's change from opening to closing, the counts that moved alone. It
// refuses a count that decreased, and one that moved under a source outside sources.
func ownedWindow(opening, closing map[ownedLiveKey]uint64, sources []string) (map[ownedLiveKey]uint64, error) {
	for key, n := range opening {
		if closing[key] < n {
			return nil, fmt.Errorf("the owned count %+v decreased from %d to %d", key, n, closing[key])
		}
	}
	window := make(map[ownedLiveKey]uint64)
	for key, n := range closing {
		d := n - opening[key]
		if d == 0 {
			continue
		}
		if !slices.Contains(sources, key.Source) {
			return nil, fmt.Errorf("the owned count %+v moved %d under a source outside %v", key, d, sources)
		}
		window[key] = d
	}
	return window, nil
}

// resetLedger is J10's reading of the owner ledger over one window (readResetLedger): each source's
// owned counts as the bank series keys this proof derives (ownedLiveLabel), and each family's owned
// attempts and answers.
type resetLedger struct {
	fixture, background map[string]uint64
	// backgroundResets is background's keys of resetFamilies alone.
	backgroundResets                   map[string]uint64
	fixtureA, backgroundA, backgroundR map[string]uint64
}

// readResetLedger reads the window between two joined scrapes' owner ledgers (ownedWindow), with
// the fixture's connection owning clientPrefix and the listener's own owning bgPrefix. It refuses a
// count of any other source, of a subject or code this proof does not read, a fixture answer, and a
// fixture whose owned attempts are not exactly the wire-to-hook-return join's (joined, by family).
func readResetLedger(opening, closing map[ownedLiveKey]uint64, clientPrefix, bgPrefix string, joined map[string]uint64) (resetLedger, error) {
	window, err := ownedWindow(opening, closing, []string{clientPrefix, bgPrefix})
	if err != nil {
		return resetLedger{}, err
	}
	ledger := resetLedger{
		fixture: map[string]uint64{}, background: map[string]uint64{}, backgroundResets: map[string]uint64{},
		fixtureA: map[string]uint64{}, backgroundA: map[string]uint64{}, backgroundR: map[string]uint64{},
	}
	keys := slices.SortedFunc(maps.Keys(window), func(a, b ownedLiveKey) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	for _, key := range keys {
		n := window[key]
		family, label, err := ownedLiveLabel(key)
		if err != nil {
			return resetLedger{}, err
		}
		if key.Source == clientPrefix {
			if key.Kind != "A" {
				return resetLedger{}, fmt.Errorf("the fixture's source %s owns %d answers %+v, but its connection closed before its reset requests were sent", clientPrefix, n, key)
			}
			ledger.fixture[label] += n
			ledger.fixtureA[family] += n
			continue
		}
		ledger.background[label] += n
		if slices.Contains(resetFamilies, family) {
			ledger.backgroundResets[label] += n
		}
		if key.Kind == "A" {
			ledger.backgroundA[family] += n
		} else {
			ledger.backgroundR[family] += n
		}
	}
	join := make(map[string]uint64, len(joined))
	for family, n := range joined {
		join["A "+family+" sdk none"] = n
	}
	if !maps.Equal(ledger.fixture, join) {
		return resetLedger{}, fmt.Errorf("the fixture's owned counts %v are not the wire-to-hook-return join's attempts %v", ledger.fixture, join)
	}
	return ledger, nil
}

// ownedSDKKeysMatch requires every SDK series key of want to be the count the fixture's and the
// background's owned counts derive for it, and every derived key to be in want with that count.
func ownedSDKKeysMatch(want map[string]uint64, ledger resetLedger) error {
	derived := liveAPICounts(ledger.fixture, ledger.background)
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if strings.Contains(key, " sdk ") && derived[key] != want[key] {
			return fmt.Errorf("want holds %s=%d; the owner ledger derives %d", key, want[key], derived[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(derived)) {
		if want[key] != derived[key] {
			return fmt.Errorf("the owner ledger derives %s=%d; want holds %d", key, derived[key], want[key])
		}
	}
	return nil
}

// checkResetBalances requires each reset family's interval to be what the owned counts account
// for: dA the fixture's and the background's attempts, dR the background's answers, dF 0, and the
// balance's signed change their difference.
func checkResetBalances(bounds map[string]listenertest.APIBounds, ledger resetLedger) error {
	for _, family := range resetFamilies {
		b := bounds[family]
		fxA, bgA, bgR := ledger.fixtureA[family], ledger.backgroundA[family], ledger.backgroundR[family]
		if b.DA != fxA+bgA || b.DR != bgR || b.DF != 0 || int64(b.B1)-int64(b.B0) != int64(fxA+bgA)-int64(bgR) {
			return fmt.Errorf("%s: observed dA=%d dR=%d dF=%d B0=%d B1=%d; the owned counts account for dA=%d (fixture %d, background %d), dR=%d, dF=0 and B1-B0=%d",
				family, b.DA, b.DR, b.DF, b.B0, b.B1, fxA+bgA, fxA, bgA, bgR, int64(fxA+bgA)-int64(bgR))
		}
	}
	return nil
}

// rawAttempts is each family's raw attempts at cut, summed over their callers.
func rawAttempts(cut listenertest.APICut) map[string]uint64 {
	raw := make(map[string]uint64)
	for key, n := range cut.Events {
		if fields := strings.Fields(key); len(fields) == 4 && fields[0] == "A" && fields[2] == "raw" {
			raw[fields[1]] += n
		}
	}
	return raw
}

// checkBackgroundRecorder holds the background source's owned counts at a cut, totals since its
// lifetime's start, to the recorder of bgPrefix, which recorded from before that start: each
// subject's owned answers at most the requests the recorder held on it after the scrape (after),
// and each family's requests it held before the scrape (before) at most the family's owned
// attempts and the bank's raw attempts at the cut (rawA).
func checkBackgroundRecorder(owned map[ownedLiveKey]uint64, bgPrefix string, before, after, rawA map[string]uint64) error {
	attempts := make(map[string]uint64)
	answers := make(map[string]uint64)
	for key, n := range owned {
		if key.Source != bgPrefix {
			continue
		}
		switch key.Kind {
		case "A":
			attempts[bus.JetStreamAPIFamily(key.Subject)] += n
		case "R":
			answers[key.Subject] += n
		}
	}
	for _, subject := range slices.Sorted(maps.Keys(answers)) {
		if answers[subject] > after[subject] {
			return fmt.Errorf("%s owns %d answers on %s, more than the %d requests the recorder held after the scrape", bgPrefix, answers[subject], subject, after[subject])
		}
	}
	for _, family := range slices.Sorted(maps.Keys(before)) {
		if before[family] > attempts[family]+rawA[family] {
			return fmt.Errorf("the recorder held %d %s requests on %s before the scrape, more than the %d owned and %d raw attempts at the cut", before[family], family, bgPrefix, attempts[family], rawA[family])
		}
	}
	return nil
}

func (r *liveAPIRig) runResetGenerationsCase(t *testing.T, adminJS jetstream.JetStream, clientID, clientPrefix, orderedSubject string, minGenerations int, bound time.Duration) {
	t.Helper()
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

	seq := r.listener.Control.Seq(t)
	opening := r.cutOwned(t, seq)
	// The hold selects the fixture's own source, so the listener's background resets pass it.
	parkHold := r.listener.Control.Arm(t, listenertest.BarrierAPIResetRequestParked, listenertest.Selector{Origin: "sdk", Source: clientPrefix})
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
			return e.Kind == listenertest.EventAPIResetParked && e.API != nil && e.API.Source == clientPrefix && !parkedSeen[e.API.CallbackID]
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
	r.listener.Control.API(t, listenertest.APICommand{Action: "close", Client: clientID})
	if err := proxy.WaitClientEOF(stepCtx, 1); err != nil {
		t.Fatalf("J10 %s proxy did not observe client-side EOF within %s: %v", clientID, bound, err)
	}
	wireGenerations := resetWireGenerations(proxy.Subscriptions(), clientPrefix)
	if len(wireGenerations) < minGenerations {
		t.Fatalf("J10 %s observed %d wire reset generations %v, want at least %d", clientID, len(wireGenerations), wireGenerations, minGenerations)
	}
	r.listener.Control.Release(t, parkHold.ID)
	released = true

	collect := func() (arrived map[uint64]listenertest.APIReport, returned []listenertest.APIReport, returnedIDs map[uint64]bool) {
		arrived = make(map[uint64]listenertest.APIReport)
		returnedIDs = make(map[uint64]bool)
		for _, e := range r.listener.Control.Events(t, seq) {
			if e.API == nil || e.API.CallbackID == 0 || e.API.Source != clientPrefix {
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
			return e.Kind == listenertest.EventAPIResetHookReturned && e.API != nil && e.API.Source == clientPrefix && !returnedIDs[e.API.CallbackID]
		})
		if !ok {
			t.Fatalf("J10 %s wire-to-decorator hook-return join timed out within %s: wire=%v joinErr=%v arrived=%d returned=%d",
				clientID, bound, wireGenerations, joinErr, len(arrived), len(returnedIDs))
		}
	}

	closing := r.cutOwned(t, r.listener.Control.Seq(t))
	deleteCount := byFamily["CONSUMER.DELETE"]
	createCount := byFamily["CONSUMER.CREATE"] + byFamily["CONSUMER.DURABLE.CREATE"]
	if deleteCount == 0 || createCount < uint64(len(wireGenerations)) {
		t.Fatalf("J10 %s requires nonzero deletes and creates >= wire generations (%d); reconciled=%v", clientID, len(wireGenerations), byFamily)
	}
	bgPrefix := r.prefixes[0]
	for _, cut := range []ownedLiveCut{opening, closing} {
		if err := checkBackgroundRecorder(cut.owned, bgPrefix, cut.bgFamiliesBefore, cut.bgSubjectsAfter, rawAttempts(cut.cut)); err != nil {
			t.Fatalf("J10 %s background recorder at the cut %.9f: %v", clientID, cut.cut.At, err)
		}
	}
	ledger, err := readResetLedger(opening.owned, closing.owned, clientPrefix, bgPrefix, byFamily)
	if err != nil {
		t.Fatalf("J10 %s owner ledger: %v", clientID, err)
	}
	want := maps.Clone(ledger.fixture)
	fixtureWant := maps.Clone(want)
	var totalCallbacks uint64
	for _, n := range byFamily {
		totalCallbacks += n
	}
	accepted := map[string]uint64{}
	reconcileBackground(t, "J10 "+clientID, bgPrefix, opening.bracketedLiveCut, closing.bracketedLiveCut, want, accepted)
	if err := ownedSDKKeysMatch(want, ledger); err != nil {
		t.Fatalf("J10 %s expected SDK counts against the owner ledger: %v", clientID, err)
	}
	listenertest.RequireExactAPIDelta(t, "J10 "+clientID+" reconciled wire generations (RequestSent hook-return accounting completion, not native call return)", opening.cut, closing.cut, want)
	bounds, err := listenertest.APIInterval(opening.cut, closing.cut)
	if err != nil {
		t.Fatalf("J10 %s incomplete interval: %v", clientID, err)
	}
	if err := checkResetBalances(bounds, ledger); err != nil {
		t.Fatalf("J10 %s %v", clientID, err)
	}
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
	if totalDB != int64(totalCallbacks)+backgroundDB {
		t.Fatalf("J10 %s total balance delta %d != reconciled callbacks %d and background balance %d", clientID, totalDB, totalCallbacks, backgroundDB)
	}
	requireLiveAPIBounds(t, opening.cut, closing.cut, accepted)
	t.Logf("J10 %s ledger (hook-return = accounting completion, not native private call error/sub closure): wireGenerations=%v parkedDeletes=%d parkedCreates=%d reconciled=%v fixture=%v background=%v",
		clientID, wireGenerations, parkedDeletes, len(parkedCreateDeliver), byFamily, ledger.fixture, ledger.background)
}

func (r *liveAPIRig) everyResetRequest(t *testing.T, adminJS jetstream.JetStream) {
	t.Run("wire_join_refuses_missing_generation", func(t *testing.T) {
		wire := []string{"_INBOX_jsapi_live_ordered.gen1", "_INBOX_jsapi_live_ordered.gen2"}
		decorator := []listenertest.APIReport{
			{Family: "CONSUMER.DELETE", Origin: "sdk", Caller: "none", CallbackID: 1},
			{Family: "CONSUMER.CREATE", Origin: "sdk", Caller: "none", CallbackID: 2, DeliverSubject: "_INBOX_jsapi_live_ordered.gen1"},
		}
		if got, err := joinResetGenerations(wire, decorator, 1); err == nil {
			t.Fatalf("J10 wire join accepted 2 wire generations with only 1 create hook-return: %v", got)
		}
	})
	r.runResetGenerationsCase(t, adminJS, "ordered", r.prefix+"_ordered", "notifications.team.jsapi_ordered", 1, orderedResetBound)
	t.Run("forced_second_generation", func(t *testing.T) {
		// Hold first generation longer than one activity interval (2 * 5s = 10s) so a second native
		// generation subscribes on the wire and parks its create before Close.
		r.runResetGenerationsCase(t, adminJS, "ordered-gen2", r.prefix+"_ordered_gen2", "notifications.team.jsapi_ordered_gen2", 2, 45*time.Second)
	})
}

// The sources and subjects of the J10 oracle's own rows below.
const (
	resetTestFixture    = "_INBOX_jsapi_live_ordered_gen2"
	resetTestBackground = "_INBOX_jsapi_live_restart"
	resetTestDelete     = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.ordered"
	resetTestCreate     = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ordered.notifications.team.jsapi_ordered_gen2"
	resetTestBgDelete   = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.watch"
	resetTestBgCreate   = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.watch"
	resetTestInfo       = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
)

// resetTestOwned is the owned count of source on subject of kind, an answer by code.
func resetTestOwned(source, subject, kind, code string) ownedLiveKey {
	return ownedLiveKey{Source: source, Subject: subject, Kind: kind, Code: code}
}

// J10 reads an owned request's family from its subject by its own rules, and refuses a subject of
// any other shape or family.
func TestTheResetProofReadsAnOwnedSubjectByItsOwnRules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ subject, family string }{
		{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "STREAM.INFO"},
		{"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.envoy-machine", "CONSUMER.INFO"},
		{"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.ordered", "CONSUMER.DELETE"},
		{"$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.envoy-machine", "CONSUMER.DURABLE.CREATE"},
		{"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", "CONSUMER.CREATE"},
		{"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ordered.notifications.team.jsapi_ordered", "CONSUMER.CREATE"},
		{"$JS.API.STREAM.INFO.", ""},
		{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS.extra", ""},
		{"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS", ""},
		{"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS..envoy-machine", ""},
		{"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.", ""},
		{"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.ordered.extra", ""},
		{"$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS", ""},
		{"$JS.API.CONSUMER.DURABLE.CREATE.ENVOY_NOTIFICATIONS.envoy-machine.extra", ""},
		{"$JS.API.CONSUMER.CREATE", ""},
		{"$JS.API.CONSUMER.CREATE.", ""},
		{"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS..notifications.team.jsapi_ordered", ""},
		{"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS", ""},
		{"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ordered", ""},
		{"$JS.API.DIRECT.GET.KV_envoy-sessions.$KV.envoy-sessions.ses_1", ""},
		{"$JS.API.INFO", ""},
		{"notifications.team.jsapi_ordered", ""},
	} {
		family, err := ownedLiveFamily(row.subject)
		if family != row.family || (err == nil) != (row.family != "") {
			t.Errorf("ownedLiveFamily(%q) = %q, %v; want %q", row.subject, family, err, row.family)
		}
	}
}

// J10 reads an owned answer's code by its own rule, none or an err_code from 10002 through 10228,
// and derives each count's bank series key from its own family and code, refusing a Status header,
// a coded attempt and a kind other than A or R.
func TestTheResetProofReadsAnOwnedCodeByItsOwnRule(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"none", "10002", "10014", "10059", "10228"} {
		if got, err := ownedLiveCode(code); err != nil || got != code {
			t.Errorf("ownedLiveCode(%q) = %q, %v; want it as it is", code, got, err)
		}
	}
	for _, code := range []string{"missing", "undecodable", "", "other", "0", "404", "10001", "10229", "+10014", "010014", " 10014"} {
		if got, err := ownedLiveCode(code); err == nil {
			t.Errorf("ownedLiveCode(%q) = %q; want a refusal", code, got)
		}
	}
	withStatus := resetTestOwned(resetTestBackground, resetTestInfo, "R", "none")
	withStatus.Status = "503"
	for _, row := range []struct {
		key   ownedLiveKey
		label string
	}{
		{resetTestOwned(resetTestBackground, resetTestInfo, "A", ""), "A STREAM.INFO sdk none"},
		{resetTestOwned(resetTestBackground, resetTestInfo, "R", "none"), "R STREAM.INFO sdk none none"},
		{resetTestOwned(resetTestBackground, resetTestBgCreate, "R", "10148"), "R CONSUMER.CREATE sdk none 10148"},
		{resetTestOwned(resetTestFixture, resetTestDelete, "A", ""), "A CONSUMER.DELETE sdk none"},
		{withStatus, ""},
		{resetTestOwned(resetTestBackground, resetTestInfo, "A", "none"), ""},
		{resetTestOwned(resetTestBackground, resetTestInfo, "F", ""), ""},
		{resetTestOwned(resetTestBackground, resetTestInfo, "R", "missing"), ""},
		{resetTestOwned(resetTestBackground, resetTestInfo, "R", "undecodable"), ""},
	} {
		_, label, err := ownedLiveLabel(row.key)
		if label != row.label || (err == nil) != (row.label != "") {
			t.Errorf("ownedLiveLabel(%+v) = %q, %v; want %q", row.key, label, err, row.label)
		}
	}
}

// J10 reads the window between two cut reports as the fixture's attempts, exactly the
// wire-to-hook-return join's, and the background's attempts and answers. It refuses a count of a
// foreign source, a fixture answer, a subject or code it does not read, a Status header, a count
// that decreased, and a fixture that is not the join.
func TestTheResetProofReadsAWindowOfTheOwnerLedger(t *testing.T) {
	t.Parallel()
	opening := map[ownedLiveKey]uint64{
		resetTestOwned(resetTestBackground, resetTestInfo, "A", ""):     4,
		resetTestOwned(resetTestBackground, resetTestInfo, "R", "none"): 4,
		// An earlier fixture's count, which does not move in the window.
		resetTestOwned("_INBOX_jsapi_live_ordered", resetTestDelete, "A", ""): 1,
	}
	closing := maps.Clone(opening)
	maps.Copy(closing, map[ownedLiveKey]uint64{
		resetTestOwned(resetTestFixture, resetTestDelete, "A", ""):          1,
		resetTestOwned(resetTestFixture, resetTestCreate, "A", ""):          2,
		resetTestOwned(resetTestBackground, resetTestBgDelete, "A", ""):     1,
		resetTestOwned(resetTestBackground, resetTestBgDelete, "R", "none"): 1,
		resetTestOwned(resetTestBackground, resetTestBgCreate, "A", ""):     1,
		resetTestOwned(resetTestBackground, resetTestBgCreate, "R", "none"): 1,
		resetTestOwned(resetTestBackground, resetTestInfo, "A", ""):         5,
		resetTestOwned(resetTestBackground, resetTestInfo, "R", "none"):     5,
	})
	joined := map[string]uint64{"CONSUMER.DELETE": 1, "CONSUMER.CREATE": 2}
	ledger, err := readResetLedger(opening, closing, resetTestFixture, resetTestBackground, joined)
	if err != nil {
		t.Fatalf("readResetLedger refused an accountable window: %v", err)
	}
	resets := map[string]uint64{"A CONSUMER.DELETE sdk none": 1, "R CONSUMER.DELETE sdk none none": 1, "A CONSUMER.CREATE sdk none": 1, "R CONSUMER.CREATE sdk none none": 1}
	for _, check := range []struct {
		what      string
		got, want map[string]uint64
	}{
		{"fixture", ledger.fixture, map[string]uint64{"A CONSUMER.DELETE sdk none": 1, "A CONSUMER.CREATE sdk none": 2}},
		{"background resets", ledger.backgroundResets, resets},
		{"background", ledger.background, liveAPICounts(resets, liveSDK("STREAM.INFO", "none", 1))},
		{"fixture attempts", ledger.fixtureA, joined},
		{"background attempts", ledger.backgroundA, map[string]uint64{"CONSUMER.DELETE": 1, "CONSUMER.CREATE": 1, "STREAM.INFO": 1}},
		{"background answers", ledger.backgroundR, map[string]uint64{"CONSUMER.DELETE": 1, "CONSUMER.CREATE": 1, "STREAM.INFO": 1}},
	} {
		if !maps.Equal(check.got, check.want) {
			t.Errorf("the window's %s is %v, want %v", check.what, check.got, check.want)
		}
	}

	withStatus := resetTestOwned(resetTestBackground, resetTestInfo, "R", "none")
	withStatus.Status = "503"
	for what, change := range map[string]func(closing map[ownedLiveKey]uint64, joined map[string]uint64){
		"a foreign source": func(c map[ownedLiveKey]uint64, _ map[string]uint64) {
			c[resetTestOwned("_INBOX", resetTestBgCreate, "A", "")] = 1
		},
		"a fixture answer": func(c map[ownedLiveKey]uint64, _ map[string]uint64) {
			c[resetTestOwned(resetTestFixture, resetTestCreate, "R", "none")] = 1
		},
		"an unclassified subject": func(c map[ownedLiveKey]uint64, _ map[string]uint64) {
			c[resetTestOwned(resetTestBackground, "$JS.API.DIRECT.GET.KV_envoy-sessions.$KV.envoy-sessions.ses_1", "A", "")] = 1
		},
		"a missing code": func(c map[ownedLiveKey]uint64, _ map[string]uint64) {
			c[resetTestOwned(resetTestBackground, resetTestBgCreate, "R", "missing")] = 1
		},
		"an undecodable code": func(c map[ownedLiveKey]uint64, _ map[string]uint64) {
			c[resetTestOwned(resetTestBackground, resetTestBgDelete, "R", "undecodable")] = 1
		},
		"a Status header": func(c map[ownedLiveKey]uint64, _ map[string]uint64) { c[withStatus] = 1 },
		"a decreased count": func(c map[ownedLiveKey]uint64, _ map[string]uint64) {
			c[resetTestOwned(resetTestBackground, resetTestInfo, "A", "")] = 3
		},
		"a fixture attempt the join lacks": func(_ map[ownedLiveKey]uint64, j map[string]uint64) { j["CONSUMER.CREATE"] = 1 },
		"a join attempt the fixture lacks": func(c map[ownedLiveKey]uint64, _ map[string]uint64) {
			delete(c, resetTestOwned(resetTestFixture, resetTestDelete, "A", ""))
		},
	} {
		c, j := maps.Clone(closing), maps.Clone(joined)
		change(c, j)
		if got, err := readResetLedger(opening, c, resetTestFixture, resetTestBackground, j); err == nil {
			t.Errorf("readResetLedger accepted a window with %s: %+v", what, got)
		}
	}
}

// A window in which the bank counted a background create's attempt and answer beside the fixture's
// reset requests, and the owner ledger owns no background pair, is refused by both the balance and
// the SDK key cross-check; with the pair owned, both accept it. A balance that falls, as background
// answers to earlier attempts make it, is read signed.
func TestTheResetProofRefusesABackgroundResetTheLedgerDoesNotOwn(t *testing.T) {
	t.Parallel()
	bounds := map[string]listenertest.APIBounds{
		"CONSUMER.CREATE": {B0: 0, B1: 1, DA: 2, DR: 1},
		"CONSUMER.DELETE": {B0: 0, B1: 1, DA: 1},
	}
	want := map[string]uint64{
		"A CONSUMER.CREATE sdk none":            2,
		"R CONSUMER.CREATE sdk none none":       1,
		"A CONSUMER.DELETE sdk none":            1,
		"A CONSUMER.LIST raw session_consumers": 1,
	}
	unpaired := resetLedger{
		fixture:  map[string]uint64{"A CONSUMER.CREATE sdk none": 1, "A CONSUMER.DELETE sdk none": 1},
		fixtureA: map[string]uint64{"CONSUMER.CREATE": 1, "CONSUMER.DELETE": 1},
	}
	if err := checkResetBalances(bounds, unpaired); err == nil {
		t.Error("checkResetBalances accepted a background create the owner ledger does not own")
	}
	if err := ownedSDKKeysMatch(want, unpaired); err == nil {
		t.Error("ownedSDKKeysMatch accepted a background create the owner ledger does not own")
	}
	paired := unpaired
	paired.background = map[string]uint64{"A CONSUMER.CREATE sdk none": 1, "R CONSUMER.CREATE sdk none none": 1}
	paired.backgroundA = map[string]uint64{"CONSUMER.CREATE": 1}
	paired.backgroundR = map[string]uint64{"CONSUMER.CREATE": 1}
	if err := checkResetBalances(bounds, paired); err != nil {
		t.Errorf("checkResetBalances refused an owned background pair: %v", err)
	}
	if err := ownedSDKKeysMatch(want, paired); err != nil {
		t.Errorf("ownedSDKKeysMatch refused an owned background pair: %v", err)
	}
	short := maps.Clone(want)
	delete(short, "R CONSUMER.CREATE sdk none none")
	if err := ownedSDKKeysMatch(short, paired); err == nil {
		t.Error("ownedSDKKeysMatch accepted an owned answer that want does not hold")
	}

	falling := resetLedger{backgroundR: map[string]uint64{"CONSUMER.CREATE": 1}}
	if err := checkResetBalances(map[string]listenertest.APIBounds{"CONSUMER.CREATE": {B0: 1, DR: 1}}, falling); err != nil {
		t.Errorf("checkResetBalances refused a balance that fell by a background answer: %v", err)
	}
	if err := checkResetBalances(map[string]listenertest.APIBounds{"CONSUMER.CREATE": {B0: 1, B1: 2, DA: 1}}, falling); err == nil {
		t.Error("checkResetBalances accepted a rising balance where the owned counts make it fall")
	}
}

// J10 joins a scrape to the one api-cut-copied report whose CutAt is the scrape's cut timestamp,
// a held reach's reached event counting as that one report, and refuses no report, two, and a
// report that names one count twice.
func TestTheResetProofJoinsAScrapeToExactlyOneCutReport(t *testing.T) {
	t.Parallel()
	const at, other = 1765000000.123456789, 1765000001.5
	owned := []listenertest.APIOwnedCount{{Source: resetTestBackground, Subject: resetTestInfo, Kind: "A", N: 3}}
	report := func(kind, barrier string, cutAt float64, owned []listenertest.APIOwnedCount) listenertest.Event {
		return listenertest.Event{Kind: kind, Barrier: barrier, API: &listenertest.APIReport{Family: "other", Origin: "sdk", Caller: "none", Code: "none", CutAt: cutAt, Owned: owned}}
	}
	want := map[ownedLiveKey]uint64{resetTestOwned(resetTestBackground, resetTestInfo, "A", ""): 3}
	for what, events := range map[string][]listenertest.Event{
		"a passed report beside another cut's": {
			report(listenertest.EventPassed, listenertest.BarrierAPICutCopied, other, nil),
			report(listenertest.EventPassed, listenertest.BarrierAPICutCopied, at, owned),
		},
		"a held report's reached and released events": {
			report(listenertest.EventReached, listenertest.BarrierAPICutCopied, at, owned),
			report(listenertest.EventReleased, listenertest.BarrierAPICutCopied, at, owned),
		},
	} {
		if got, err := cutOwnedReport(events, at); err != nil || !maps.Equal(got, want) {
			t.Errorf("cutOwnedReport of %s = %v, %v; want %v", what, got, err, want)
		}
	}
	for what, events := range map[string][]listenertest.Event{
		"no report":                 {report(listenertest.EventPassed, listenertest.BarrierAPICutCopied, other, owned)},
		"another barrier's report":  {report(listenertest.EventPassed, listenertest.BarrierAPIAttemptRecorded, at, owned)},
		"two reports of one cut":    {report(listenertest.EventPassed, listenertest.BarrierAPICutCopied, at, owned), report(listenertest.EventPassed, listenertest.BarrierAPICutCopied, at, owned)},
		"a count named twice":       {report(listenertest.EventPassed, listenertest.BarrierAPICutCopied, at, append(slices.Clone(owned), owned...))},
		"an event with no report":   {{Kind: listenertest.EventPassed, Barrier: listenertest.BarrierAPICutCopied}},
		"a released event alone":    {report(listenertest.EventReleased, listenertest.BarrierAPICutCopied, at, owned)},
		"a report of no cut at all": nil,
	} {
		if got, err := cutOwnedReport(events, at); err == nil {
			t.Errorf("cutOwnedReport accepted %s: %v", what, got)
		}
	}
}

// J10 holds the background source's owned counts since its lifetime's start to the recorder of its
// prefix: each subject's answers to the requests the recorder held after the scrape, and each
// family's requests the recorder held before it to the owned and raw attempts at the cut.
func TestTheResetProofHoldsTheBackgroundLedgerToTheRecorder(t *testing.T) {
	t.Parallel()
	owned := map[ownedLiveKey]uint64{
		resetTestOwned(resetTestBackground, resetTestInfo, "A", ""):     3,
		resetTestOwned(resetTestBackground, resetTestInfo, "R", "none"): 2,
		// Another source's counts, which the background's recorder does not hold.
		resetTestOwned(resetTestFixture, resetTestDelete, "A", ""): 9,
	}
	rawA := rawAttempts(listenertest.APICut{Events: map[string]uint64{
		"A CONSUMER.LIST raw session_consumers":      2,
		"R CONSUMER.LIST raw session_consumers none": 2,
		"A STREAM.INFO sdk none":                     7,
		"O session_consumers api success none":       2,
	}})
	if want := map[string]uint64{"CONSUMER.LIST": 2}; !maps.Equal(rawA, want) {
		t.Fatalf("rawAttempts = %v, want %v", rawA, want)
	}
	before := map[string]uint64{"STREAM.INFO": 3, "CONSUMER.LIST": 2}
	after := map[string]uint64{resetTestInfo: 3}
	if err := checkBackgroundRecorder(owned, resetTestBackground, before, after, rawA); err != nil {
		t.Fatalf("checkBackgroundRecorder refused counts the recorder holds: %v", err)
	}
	for what, read := range map[string]struct{ before, after, rawA map[string]uint64 }{
		"answers on a subject past its recorded requests": {before, map[string]uint64{resetTestInfo: 1}, rawA},
		"answers on a subject the recorder did not hold":  {before, map[string]uint64{resetTestBgCreate: 3}, rawA},
		"recorded requests past the owned attempts":       {map[string]uint64{"STREAM.INFO": 4, "CONSUMER.LIST": 2}, after, rawA},
		"recorded requests past the raw attempts":         {before, after, map[string]uint64{"CONSUMER.LIST": 1}},
	} {
		if err := checkBackgroundRecorder(owned, resetTestBackground, read.before, read.after, read.rawA); err == nil {
			t.Errorf("checkBackgroundRecorder accepted %s", what)
		}
	}
}

func liveAPIListingPages(t *testing.T, binary string) {
	for _, failure := range []string{"success", "coded", "held"} {
		t.Run(failure, func(t *testing.T) {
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
			first := awaitCountedPage(0, "the actual migration's first NAMES page", func(e listenertest.Event) bool {
				return e.Kind == listenertest.EventReached && e.Barrier == listenertest.BarrierConsumerNamesBeforePage && e.Offset == "0"
			})
			opening := listenertest.MustAPICut(t, listener.Metrics(t))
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
			closing := listenertest.MustAPICut(t, listener.Metrics(t))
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
			listenertest.RequireExactAPIDelta(t, "J3 actual migration "+failure, opening, closing, want)
			requireLiveAPIBounds(t, opening, closing, map[string]uint64{"CONSUMER.NAMES": 2})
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
		})
	}
}
