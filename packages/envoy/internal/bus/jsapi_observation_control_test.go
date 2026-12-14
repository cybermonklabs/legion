//go:build envoy_observation_test

package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ownedInfoSubject is the subject of the SDK requests the rows below count by hand.
const ownedInfoSubject = "$JS.API.STREAM.INFO.JSAPI_OWNED"

// ownerObservers routes the one process-wide observation hook (SetAPIObservation) to the hook of
// each bank a test observes (observeOwnerBank), by the bank an observation names, so the tests of
// this file run beside each other. The routing hook stays installed for the rest of the binary;
// an observation of a bank no test observes reaches no hook.
var (
	ownerObservers        sync.Map // *JetStreamAPIBank -> func(APIObservation)
	installOwnerObservers sync.Once
)

// observeOwnerBank has hook hear every observation of bank until the test ends.
func observeOwnerBank(t *testing.T, bank *JetStreamAPIBank, hook func(APIObservation)) {
	t.Helper()
	installOwnerObservers.Do(func() {
		SetAPIObservation(func(event APIObservation) {
			if hook, ok := ownerObservers.Load(event.Bank); ok {
				hook.(func(APIObservation))(event)
			}
		})
	})
	ownerObservers.Store(bank, hook)
	t.Cleanup(func() { ownerObservers.Delete(bank) })
}

// ownerRig is a bank of its own that only its test observes: each api-cut-copied report a cut of
// the bank makes is kept for the reader of that cut (report), and every other observation of the
// bank goes to the test's hook.
type ownerRig struct {
	bank    *JetStreamAPIBank
	mu      sync.Mutex
	reports []APIObservation
}

// newOwnerRig is an ownerRig at zero, whose observations other than its cut reports go to hook,
// when it is not nil.
func newOwnerRig(t *testing.T, hook func(APIObservation)) *ownerRig {
	t.Helper()
	rig := &ownerRig{bank: NewJetStreamAPIBank(metrics.NewProcessIdentity())}
	observeOwnerBank(t, rig.bank, func(event APIObservation) {
		if event.Boundary != "api-cut-copied" {
			if hook != nil {
				hook(event)
			}
			return
		}
		rig.mu.Lock()
		rig.reports = append(rig.reports, event)
		rig.mu.Unlock()
	})
	return rig
}

// report is the one api-cut-copied report the bank made since the last report was read: the cut
// makes it before it returns, so the reader of a cut reads it after.
func (r *ownerRig) report(t *testing.T) APIObservation {
	t.Helper()
	r.mu.Lock()
	reports := r.reports
	r.reports = nil
	r.mu.Unlock()
	if len(reports) != 1 {
		t.Fatalf("one cut made %d api-cut-copied reports, want 1: %+v", len(reports), reports)
	}
	report := reports[0]
	if report.Family != "other" || report.Origin != "sdk" || report.Caller != "none" || report.Code != "none" || report.CutAt <= 0 {
		t.Fatalf("the api-cut-copied report is %+v; want family other, origin sdk, caller none, code none and its cut's time", report)
	}
	return report
}

// cut is one cut of the rig's bank: its counts (bankCounts) and the owner ledger its api-cut-copied
// report names, which the cut copied under the same mutex.
func (r *ownerRig) cut(t *testing.T) (map[string]uint64, []APIOwnedCount) {
	t.Helper()
	counts := bankCounts(r.bank)
	return counts, r.report(t).Owned
}

// ownedKey is the key ownedCounts gives the count of source's requests on subject of kind ("A" or
// "R"), an answer by its code, with no Status header.
func ownedKey(source, subject, kind, code string) string {
	return strings.Join([]string{source, subject, kind, code, ""}, " ")
}

// ownedCounts is owned keyed "source subject kind code status".
func ownedCounts(owned []APIOwnedCount) map[string]uint64 {
	counts := map[string]uint64{}
	for _, o := range owned {
		counts[strings.Join([]string{o.Source, o.Subject, o.Kind, o.Code, o.Status}, " ")] += o.N
	}
	return counts
}

// ownerBankCode is the code label the bank gives an answer of family that the owner ledger read as
// code and status: a DIRECT.GET answer's by its Status header alone, each one the code list names
// or other; any other answer's none, an err_code the code list names (10002 through 10228), or
// other.
func ownerBankCode(family, code, status string) string {
	if family == "DIRECT.GET" {
		if status == "" {
			return "none"
		}
		if slices.Contains([]string{"404", "408", "412", "413", "500"}, status) {
			return status
		}
		return metrics.Other
	}
	if code == "none" {
		return code
	}
	if n, err := strconv.Atoi(code); err == nil && n >= 10002 && n <= 10228 {
		return code
	}
	return metrics.Other
}

// Two clients count in one bank under two inbox prefixes, each through a legacy and a typed
// context at once. At one cut, each prefix owns exactly the SDK requests its own contexts sent,
// each answer by the code its body carries, and the whole owner ledger, read as the bank reads a
// request's family and code, is the bank's SDK counts, key for key.
func TestTheOwnerLedgerNamesEachInboxPrefixsSDKRequestsOnOneBank(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t, nil)
	uri := testnats.URL(t)
	ctx := testnats.Context(t)
	prefixes := []string{"_INBOX_JSAPI_OWNED_A", "_INBOX_JSAPI_OWNED_B"}
	const calls = 5
	want := map[string]uint64{}
	var traffic sync.WaitGroup
	for _, prefix := range prefixes {
		client, err := Connect([]string{uri}, answered(t, WithName(t.Name()+" "+prefix), WithJetStreamAPIBank(rig.bank), WithInboxPrefix(prefix),
			WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))...)
		if err != nil {
			t.Fatalf("connect the client of %s: %v", prefix, err)
		}
		t.Cleanup(func() { closeClient(t, client) })
		legacy, err := JetStreamOn(client.Connection(), nats.MaxWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("JetStreamOn: %v", err)
		}
		typed, err := NewJetStreamOn(client.Connection())
		if err != nil {
			t.Fatalf("NewJetStreamOn: %v", err)
		}
		legacyStream, typedStream := "JSAPI_OWNED_LEGACY"+prefix, "JSAPI_OWNED_TYPED"+prefix
		for _, stream := range []string{legacyStream, typedStream} {
			subject := jetStreamAPIPrefix + "STREAM.INFO." + stream
			want[ownedKey(prefix, subject, "A", "")] = calls
			want[ownedKey(prefix, subject, "R", "10059")] = calls
		}
		traffic.Go(func() {
			for range calls {
				if _, err := legacy.StreamInfo(legacyStream); !errors.Is(err, nats.ErrStreamNotFound) {
					t.Errorf("read the missing stream %s through the legacy context: %v, want %v", legacyStream, err, nats.ErrStreamNotFound)
				}
			}
		})
		traffic.Go(func() {
			for range calls {
				if _, err := typed.Stream(ctx, typedStream); !errors.Is(err, jetstream.ErrStreamNotFound) {
					t.Errorf("read the missing stream %s through the typed context: %v, want %v", typedStream, err, jetstream.ErrStreamNotFound)
				}
			}
		})
	}
	traffic.Wait()

	counts, owned := rig.cut(t)
	byKey := ownedCounts(owned)
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if byKey[key] != want[key] {
			t.Errorf("the owner ledger counts %q %d times, want %d", key, byKey[key], want[key])
		}
	}
	classified := map[string]uint64{}
	for _, o := range owned {
		if !slices.Contains(prefixes, o.Source) {
			t.Errorf("the owner ledger names the source %q, the inbox prefix of no connection of the bank: %+v", o.Source, o)
		}
		family := JetStreamAPIFamily(o.Subject)
		switch o.Kind {
		case "A":
			classified["A "+family+" sdk none"] += o.N
		case "R":
			classified["R "+family+" sdk none "+ownerBankCode(family, o.Code, o.Status)] += o.N
		default:
			t.Errorf("the owner ledger holds a count of kind %q: %+v", o.Kind, o)
		}
	}
	sdk := map[string]uint64{}
	for key, n := range counts {
		if strings.Contains(key, " sdk ") {
			sdk[key] = n
		}
	}
	if !maps.Equal(classified, sdk) {
		t.Errorf("the owner ledger, read as the bank reads a request, is\n%swant the bank's SDK counts\n%s", sortedCounts(classified), sortedCounts(sdk))
	}
}

// The owner ledger reads an answer's code by a decoding of its own: none with no top-level error,
// the err_code in decimal whether or not the bank's code list names it, missing for an error with
// no err_code, and undecodable for a body that is no JSON object or holds an error of another
// shape.
func TestAnAnswersOwnedCodeIsReadByItsOwnDecoding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ payload, want string }{
		{`{"type":"io.nats.jetstream.api.v1.stream_info_response"}`, "none"},
		{`{"description":"error"}`, "none"},
		{`{"config":{"error":{"err_code":10014}}}`, "none"},
		{`{"error":null}`, "none"},
		{`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`, "10059"},
		{`{"error":{"code":404,"err_code":10014}}`, "10014"},
		{`{"error":{"code":500,"err_code":99999}}`, "99999"},
		{`{"error":{"code":500,"err_code":0}}`, "0"},
		{`{"error":{"code":503}}`, "missing"},
		{`{"error":{"code":503,"err_code":null}}`, "missing"},
		{``, "undecodable"},
		{`null`, "undecodable"},
		{`[1,2]`, "undecodable"},
		{`not json "error"`, "undecodable"},
		{`{"error":"stream not found"}`, "undecodable"},
		{`{"error":{"err_code":"10059"}}`, "undecodable"},
		{`{"error":{"err_code":10059.5}}`, "undecodable"},
	} {
		if got := observedReplyCode([]byte(row.payload)); got != row.want {
			t.Errorf("observedReplyCode(%q) = %q, want %q", row.payload, got, row.want)
		}
	}
}

// A bank whose counts are off (SetAPIObservationCountsOff) owns nothing, as it counts nothing; once
// they are on again, the next request is owned in the same cut that counts it.
func TestACountsOffBankOwnsNothing(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t, nil)
	const source = "_INBOX_JSAPI_COUNTS_OFF"
	tb := apiTraceBank{JetStreamAPIBank: rig.bank, source: source}
	answer := []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response"}`)
	SetAPIObservationCountsOff(rig.bank, true)
	t.Cleanup(func() { SetAPIObservationCountsOff(rig.bank, false) })
	tb.SDKAttempt(ownedInfoSubject)
	tb.SDKAnswer(ownedInfoSubject, answer, nil)
	if counts, owned := rig.cut(t); len(counts) != 0 || len(owned) != 0 {
		t.Fatalf("a bank with its counts off counted\n%sand owned %+v; want nothing", sortedCounts(counts), owned)
	}

	SetAPIObservationCountsOff(rig.bank, false)
	tb.SDKAttempt(ownedInfoSubject)
	tb.SDKAnswer(ownedInfoSubject, answer, nil)
	counts, owned := rig.cut(t)
	if want := sdkAnswered("STREAM.INFO", "none", 1); !maps.Equal(counts, want) {
		t.Errorf("the bank with its counts on again counted\n%swant\n%s", sortedCounts(counts), sortedCounts(want))
	}
	want := map[string]uint64{ownedKey(source, ownedInfoSubject, "A", ""): 1, ownedKey(source, ownedInfoSubject, "R", "none"): 1}
	if got := ownedCounts(owned); !maps.Equal(got, want) {
		t.Errorf("the bank with its counts on again owned\n%swant\n%s", sortedCounts(got), sortedCounts(want))
	}
}

// An answer its observer holds at api-answer-before-accounting, before the bank's mutex, holds no
// cut: the cut returns with the attempt owned and the answer neither counted nor owned, and the
// answer is both once it is let go.
func TestAnAnswerHeldBeforeItsAccountingDoesNotHoldACut(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	rig := newOwnerRig(t, func(event APIObservation) {
		if event.Boundary == "api-answer-before-accounting" {
			close(entered)
			<-release
		}
	})
	const source = "_INBOX_JSAPI_HELD_ANSWER"
	tb := apiTraceBank{JetStreamAPIBank: rig.bank, source: source}
	tb.SDKAttempt(ownedInfoSubject)
	answered := make(chan struct{})
	go func() {
		tb.SDKAnswer(ownedInfoSubject, []byte(`{"error":{"code":404,"err_code":10059}}`), nil)
		close(answered)
	}()
	testwait.Receive(t, "the answer to reach api-answer-before-accounting", entered)

	var counts map[string]uint64
	testwait.Returns(t, "a cut taken while the answer is held before its accounting", func() { counts = bankCounts(rig.bank) })
	owned := rig.report(t).Owned
	if want := sdkUnanswered("STREAM.INFO", 1); !maps.Equal(counts, want) {
		t.Errorf("the cut beside the held answer counted\n%swant\n%s", sortedCounts(counts), sortedCounts(want))
	}
	want := map[string]uint64{ownedKey(source, ownedInfoSubject, "A", ""): 1}
	if got := ownedCounts(owned); !maps.Equal(got, want) {
		t.Errorf("the cut beside the held answer owned\n%swant\n%s", sortedCounts(got), sortedCounts(want))
	}

	letGo()
	testwait.Receive(t, "the held answer to be counted once it is let go", answered)
	counts, owned = rig.cut(t)
	if want := sdkAnswered("STREAM.INFO", "10059", 1); !maps.Equal(counts, want) {
		t.Errorf("the cut after the answer counted\n%swant\n%s", sortedCounts(counts), sortedCounts(want))
	}
	want[ownedKey(source, ownedInfoSubject, "R", "10059")] = 1
	if got := ownedCounts(owned); !maps.Equal(got, want) {
		t.Errorf("the cut after the answer owned\n%swant\n%s", sortedCounts(got), sortedCounts(want))
	}
}

// The bank's own SDKAttempt and SDKAnswer, a trace with no source and a raw sender's boundary count
// in the bank and own nothing. A trace on a connection with no inbox prefix is owned by nats.go's
// _INBOX, and one on a connection with a prefix by that prefix.
func TestTheBanksOwnSDKCountsAndRawCountsHaveNoOwner(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t, nil)
	rig.bank.SDKAttempt(ownedInfoSubject)
	rig.bank.SDKAnswer(ownedInfoSubject, nil, nil)
	unnamed := apiTraceBank{JetStreamAPIBank: rig.bank}
	unnamed.SDKAttempt(ownedInfoSubject)
	unnamed.SDKAnswer(ownedInfoSubject, nil, nil)
	const msgGet = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
	rig.bank.RawAttempt(CallerStoredRead, msgGet).Answered(nil, nil)
	counts, owned := rig.cut(t)
	want := countsOf(sdkAnswered("STREAM.INFO", "none", 2), rawAnswered("STREAM.MSG.GET", "stored_read", "none", 1))
	if !maps.Equal(counts, want) {
		t.Errorf("the bank counted\n%swant\n%s", sortedCounts(counts), sortedCounts(want))
	}
	if len(owned) != 0 {
		t.Errorf("requests counted with no source are owned: %+v", owned)
	}

	if got := traceBank(rig.bank, &nats.Conn{}).source; got != "_INBOX" {
		t.Errorf("a trace on a connection with no inbox prefix is owned by %q, want _INBOX", got)
	}
	if got := traceBank(rig.bank, &nats.Conn{Opts: nats.Options{InboxPrefix: "_INBOX_JSAPI_PREFIXED"}}).source; got != "_INBOX_JSAPI_PREFIXED" {
		t.Errorf("a trace on a connection with the inbox prefix _INBOX_JSAPI_PREFIXED is owned by %q", got)
	}
}

// The api-cut-copied report of the cut a scrape serves names the timestamp the scrape serves, as a
// reading parses it, so a reader joins a scrape to the owner ledger of its own cut.
func TestACutReportCarriesTheTimestampItsScrapeServes(t *testing.T) {
	t.Parallel()
	rig := newOwnerRig(t, nil)
	registry := metrics.New()
	rig.bank.Register(registry)
	const source = "_INBOX_JSAPI_SCRAPED"
	tb := apiTraceBank{JetStreamAPIBank: rig.bank, source: source}
	for i := range uint64(3) {
		tb.SDKAttempt(ownedInfoSubject)
		read := readBank(t, registry)
		report := rig.report(t)
		seconds, err := strconv.ParseFloat(read.timestamp, 64)
		if err != nil || seconds != report.CutAt {
			t.Fatalf("the scrape serves the cut timestamp %q (%v); its cut's api-cut-copied report names %v", read.timestamp, err, report.CutAt)
		}
		want := map[string]uint64{ownedKey(source, ownedInfoSubject, "A", ""): i + 1}
		if got := ownedCounts(report.Owned); !maps.Equal(got, want) {
			t.Fatalf("the scrape's cut owned\n%swant\n%s", sortedCounts(got), sortedCounts(want))
		}
	}
}

// asideInfo and asideAnswer are the request and the answer each answer of these tests counts.
const asideInfo = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"

var asideAnswer = []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response"}`)

// settledOutcomes returns the api-operation-settled events of bank so far, each as its caller,
// its epoch and its answer's epoch.
func settledOutcomes(t *testing.T, bank *JetStreamAPIBank) func() []string {
	var mu sync.Mutex
	var settled []string
	observeOwnerBank(t, bank, func(event APIObservation) {
		if event.Boundary != "api-operation-settled" {
			return
		}
		answered := "none"
		if event.AnsweredEpoch != nil {
			answered = fmt.Sprint(*event.AnsweredEpoch)
		}
		mu.Lock()
		settled = append(settled, fmt.Sprintf("%s: epoch %d, answered epoch %s", event.Caller, event.Epoch, answered))
		mu.Unlock()
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(settled)
	}
}

// requireSettled fails t unless the outcomes settled are want, in order.
func requireSettled(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("the outcomes settled as\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// An outcome that a call running aside counts after its operation gave up on the call and counted
// its own outcome links no answer, and leaves the answer kept under the operation's goroutine to
// that goroutine's next operation. The test's goroutine runs an operation through boundedBeside,
// whose call counts the operation's answer, ends its ctx and is held, so boundedBeside gives up on
// it. The operation counts its outcome, a cut is copied, the goroutine's next operation counts its
// answer, and a second cut is copied. The call, released, then counts a late answer and its own
// outcome, as KeptRoleForLaneSubjectsBy's call does, and the next operation counts its outcome
// last: its outcome reports its own answer, counted after the first cut.
func TestAnOutcomeCountedAsideAfterItsOperationSettledLinksNoAnswer(t *testing.T) {
	t.Parallel()
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	settled := settledOutcomes(t, bank)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	held, counted := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	_, answered, err := boundedBeside(ctx, func(context.Context) connWatch { return connWatch{} }, func() (int, error) {
		bank.SDKAnswer(asideInfo, asideAnswer, nil)
		cancel()
		<-held
		bank.SDKAnswer(asideInfo, asideAnswer, nil)
		value, err := countedOperation(bank, CallerStreamSubjects, 7, nil)
		close(counted)
		return value, err
	})
	if answered || !errors.Is(err, context.Canceled) {
		t.Fatalf("boundedBeside answered %t, %v; want it to give up on the held call with ctx's error", answered, err)
	}
	bank.OperationReturnedError(CallerKeptLane, OperationAPI)
	bank.cut()
	bank.SDKAnswer(asideInfo, asideAnswer, nil)
	bank.cut()
	release()
	testwait.Receive(t, "the call aside to count its outcome", counted)
	bank.OperationSucceeded(CallerStoredRead, OperationAPI)

	// The operation's answer, counted aside before it gave up, is its own; the late outcome links
	// none; the next operation's outcome links its answer, counted after the first cut.
	requireSettled(t, settled(), []string{
		"kept_lane: epoch 0, answered epoch 0",
		"stream_subjects: epoch 2, answered epoch none",
		"stored_read: epoch 2, answered epoch 1",
	})
}

// What a call running aside counts after its waiter returned is no operation's, though the
// waiter's goroutine counted no outcome for that call: the call counts its own, as
// KeptRoleForLaneSubjectsBy's does. The test's goroutine waits for a call through Bounded, and the
// call ends Bounded's ctx and is held, so Bounded gives up on it and returns. A cut is copied, the
// goroutine's next operation counts its answer, and a second cut is copied. The call, released,
// then counts a late answer and its outcome, and the next operation counts its outcome last: the
// late answer is kept nowhere, so the late outcome links none and the next operation's outcome
// links its own answer, counted after the first cut.
func TestWhatACallCountsAfterItsWaiterReturnedIsLinkedToNothing(t *testing.T) {
	t.Parallel()
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	settled := settledOutcomes(t, bank)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	held, counted := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	_, answered, err := Bounded(ctx, nil, func() (int, error) {
		cancel()
		<-held
		bank.SDKAnswer(asideInfo, asideAnswer, nil)
		value, err := countedOperation(bank, CallerStreamSubjects, 7, nil)
		close(counted)
		return value, err
	})
	if answered || !errors.Is(err, context.Canceled) {
		t.Fatalf("Bounded answered %t, %v; want it to give up on the held call with ctx's error", answered, err)
	}
	bank.cut()
	bank.SDKAnswer(asideInfo, asideAnswer, nil)
	bank.cut()
	release()
	testwait.Receive(t, "the call aside to count its outcome", counted)
	bank.OperationSucceeded(CallerStoredRead, OperationAPI)

	requireSettled(t, settled(), []string{
		"stream_subjects: epoch 2, answered epoch none",
		"stored_read: epoch 2, answered epoch 1",
	})
}

// A call that runs a call of its own aside stays its operation's once that inner call returns, and
// what the inner call counted while it was waited for stays linked. The test's goroutine waits for
// a call through Bounded; the call waits through Bounded for an inner call, which counts an answer
// and returns. The call then sees a cut copied, counts its outcome, as KeptRoleForLaneSubjectsBy's
// call does, and counts an answer, and the test's goroutine counts the operation's outcome once
// Bounded returns: the call's outcome links the inner call's answer, from before the cut, and the
// operation's outcome links the call's answer, from after it.
func TestACallStaysItsOperationsAfterACallItRanAsideReturns(t *testing.T) {
	t.Parallel()
	bank := NewJetStreamAPIBank(metrics.NewProcessIdentity())
	settled := settledOutcomes(t, bank)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	_, answered, err := Bounded(ctx, nil, func() (int, error) {
		_, innerAnswered, err := Bounded(ctx, nil, func() (int, error) {
			bank.SDKAnswer(asideInfo, asideAnswer, nil)
			return 7, nil
		})
		if !innerAnswered || err != nil {
			return 0, fmt.Errorf("the inner Bounded answered %t, %v; want its call's answer", innerAnswered, err)
		}
		bank.cut()
		value, err := countedOperation(bank, CallerStreamSubjects, 7, nil)
		bank.SDKAnswer(asideInfo, asideAnswer, nil)
		return value, err
	})
	if !answered || err != nil {
		t.Fatalf("Bounded answered %t, %v; want its call's answer", answered, err)
	}
	bank.OperationSucceeded(CallerStoredRead, OperationAPI)

	requireSettled(t, settled(), []string{
		"stream_subjects: epoch 1, answered epoch 0",
		"stored_read: epoch 1, answered epoch 1",
	})
}
