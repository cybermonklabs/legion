//go:build catchupload

package loadrun

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func recordingLoad(t *testing.T, run Run) *Load {
	t.Helper()
	l := &Load{Report: Report{Parameters: run, Started: time.Now(), Unavailable: make(map[string]uint64)}, recording: true}
	for i := range int(run.Duration / time.Second) {
		second := Second{Index: i, Kinds: make(map[string]Counts)}
		for _, offer := range run.Offers {
			second.Kinds[offer.Kind] = Counts{Reasons: make(map[string]uint64)}
		}
		l.Report.Seconds = append(l.Report.Seconds, second)
	}
	l.createRowFiles(t)
	return l
}

func readRows[T any](t *testing.T, rows Rows[T]) []T {
	t.Helper()
	var all []T
	for row, err := range rows.All() {
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, row)
	}
	return all
}

func artifactText(t *testing.T, l *Load) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := l.Artifact(dir); err != nil {
		t.Fatal(err)
	}
	return must(os.ReadFile(filepath.Join(dir, artifactName(l.Report.Parameters.Name))))
}

func reportEncodedFromMemory(t *testing.T, report Report) []byte {
	t.Helper()
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		t.Fatal(err)
	}
	return text.Bytes()
}

func pageLines(pages []Page) []string {
	var lines []string
	for _, page := range pages {
		lines = append(lines, fmt.Sprintf("%d %s %s %d %v", page.Replica, page.Stream, page.Filter, page.StartSequence, page.Passes))
	}
	return lines
}

func TestRecordedRowsWriteTheReportThatRowsInMemoryWould(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := recordingLoad(t, Run{Name: "recorded rows", Duration: 2 * time.Second, Offers: []Offer{{Kind: "session", PerSecond: 1, Contexts: 1}}})
		r := &replica{id: 4}
		at := time.Now()
		requests := []Request{
			{ID: "delayed", Kind: "session", Context: "sid.cid", Second: 1, OfferedAt: at.Add(time.Second), SentAt: at.Add(1900 * time.Millisecond), AnsweredAt: at.Add(2250 * time.Millisecond), LatencySeconds: 1.25, Outcome: "admitted"},
			{ID: "held", Kind: "context_change", Context: "sid.cid", OfferedAt: at, SentAt: at, AnsweredAt: at.Add(time.Millisecond), LatencySeconds: .001, Outcome: "unavailable", Refusal: "unavailable", RetryAfterMs: 40},
			{ID: "lost", Kind: "session", Context: "sid.cid", OfferedAt: at, SentAt: at, AnsweredAt: at.Add(35 * time.Second), LatencySeconds: 35.000000001, Outcome: "error", Refusal: "transport_or_codec", Error: "nats: <timeout> & \"closed\"\u2028"},
		}
		for _, request := range requests {
			l.answered(request)
		}
		read, endRead := context.WithCancel(t.Context())
		write, endWrite := context.WithCancel(t.Context())
		l.pagePassed(read, r, "notifications.team.load.000001", 1, 1, false)
		l.guardStarted(write, r, "creation", "$KV.records.head")
		l.guardStarted(write, r, "slot-first", "$KV.records.slot")
		call := StreamCall{At: at, Operation: "STREAM.INFO", Stream: "KV_records", Filter: "$KV.records.head", Listed: true, ResponseAt: at.Add(time.Millisecond)}
		l.leaderCalled(write, "$KV.records.head", call)
		l.pagePassed(read, r, "notifications.team.load.000001", 1, 2, true)
		l.pagePassed(read, r, "notifications.team.load.000001", 1, 3, false)
		endRead()
		endWrite()
		synctest.Wait()
		l.finish(t)

		page := Page{Replica: 4, Stream: "ENVOY_NOTIFICATIONS", Filter: "notifications.team.load.000001", StartSequence: 1, At: at, Passes: []PagePass{{Number: 1}, {Number: 2, Short: true}, {Number: 3}}}
		call.Guard = 1
		inMemory := l.Report
		inMemory.Requests = Rows[Request]{held: requests}
		inMemory.Pages = Rows[Page]{held: []Page{page}}
		inMemory.ThirdPassPages = Rows[Page]{held: []Page{page}}
		inMemory.StreamCalls = Rows[StreamCall]{held: []StreamCall{call}}
		inMemory.Guards = Rows[Guard]{held: []Guard{
			{Replica: 4, Kind: "creation", Subject: "$KV.records.head", At: at, Calls: []StreamCall{call}},
			{Replica: 4, Kind: "slot-first", Subject: "$KV.records.slot", At: at},
		}}
		want := reportEncodedFromMemory(t, inMemory)
		for _, output := range []string{"first", "second"} {
			if got := artifactText(t, l); !bytes.Equal(got, want) {
				t.Fatalf("the %s report written from recorded rows is\n%s\nwant\n%s", output, got, want)
			}
		}
	})
}

func TestALoadThatRecordedNoRowWritesNullRows(t *testing.T) {
	l := recordingLoad(t, Run{Name: "empty", Duration: time.Second})
	l.finish(t)
	inMemory := l.Report
	inMemory.Requests, inMemory.Pages, inMemory.ThirdPassPages = Rows[Request]{}, Rows[Page]{}, Rows[Page]{}
	inMemory.StreamCalls, inMemory.Guards = Rows[StreamCall]{}, Rows[Guard]{}
	if got, want := artifactText(t, l), reportEncodedFromMemory(t, inMemory); !bytes.Equal(got, want) {
		t.Fatalf("the report of no recorded rows is\n%s\nwant\n%s", got, want)
	}
}

func TestPagesKeepEveryPassInFirstPassOrderAndReleaseTheirContexts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := recordingLoad(t, Run{Duration: time.Second})
		r := &replica{id: 2}
		mailbox := native.SessionMailboxPrefix + "quick"
		slow, endSlow := context.WithCancel(t.Context())
		quick, endQuick := context.WithCancel(t.Context())
		l.pagePassed(slow, r, "notifications.slow", 1, 1, false)
		l.pagePassed(quick, r, mailbox, 7, 1, false)
		endQuick()
		synctest.Wait()
		if len(l.open) != 1 {
			t.Fatalf("%d contexts are held after one of two reads ended", len(l.open))
		}
		l.pagePassed(slow, r, "notifications.slow", 1, 2, true)
		l.pagePassed(slow, r, "notifications.slow", 1, 3, false)
		l.pagePassed(slow, r, "notifications.slow", 1, 1, false)
		l.pagePassed(slow, r, "notifications.slow", 1, 2, false)
		endSlow()
		synctest.Wait()
		if len(l.open) != 0 {
			t.Fatalf("%d contexts are held after every read ended", len(l.open))
		}
		if err := l.sealRows(); err != nil {
			t.Fatal(err)
		}
		want := []string{
			"2 ENVOY_NOTIFICATIONS notifications.slow 1 [{1 false} {2 true} {3 false}]",
			"2 " + native.MailboxStream + " " + mailbox + " 7 [{1 false}]",
			"2 ENVOY_NOTIFICATIONS notifications.slow 1 [{1 false} {2 false}]",
		}
		if got := pageLines(readRows(t, l.Report.Pages)); !slices.Equal(got, want) {
			t.Errorf("recorded pages are %q, want %q", got, want)
		}
		if got := pageLines(readRows(t, l.Report.ThirdPassPages)); !slices.Equal(got, want[:1]) {
			t.Errorf("recorded third-pass pages are %q, want %q", got, want[:1])
		}
		if err := l.Report.CheckPages(); err != nil {
			t.Errorf("complete pages were refused: %v", err)
		}
	})
}

func TestRowsWhoseServiceWorkMayStillRunKeepWhatItAddsLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := recordingLoad(t, Run{Duration: time.Second})
		serving, leaving := &replica{id: 0}, &replica{id: 1}
		expiring, cancelExpiring := context.WithTimeout(t.Context(), time.Second)
		defer cancelExpiring()
		stopped, stop := context.WithCancel(t.Context())
		unended, endUnended := context.WithCancel(t.Context())
		defer endUnended()
		l.pagePassed(expiring, serving, "notifications.expiring", 1, 1, false)
		l.guardStarted(expiring, serving, "creation", "$KV.records.head")
		l.pagePassed(stopped, leaving, "notifications.stopped", 1, 1, false)
		l.pagePassed(unended, serving, "notifications.unended", 1, 1, false)
		l.mu.Lock()
		leaving.stopping = true
		l.mu.Unlock()
		stop()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		l.pagePassed(expiring, serving, "notifications.expiring", 1, 2, false)
		l.pagePassed(stopped, leaving, "notifications.stopped", 1, 2, false)
		l.pagePassed(unended, serving, "notifications.unended", 1, 2, false)
		l.leaderCalled(expiring, "$KV.records.head", StreamCall{Operation: "STREAM.INFO", Filter: "$KV.records.head"})
		if err := l.sealRows(); err != nil {
			t.Fatal(err)
		}
		want := []string{
			"0 ENVOY_NOTIFICATIONS notifications.expiring 1 [{1 false} {2 false}]",
			"1 ENVOY_NOTIFICATIONS notifications.stopped 1 [{1 false} {2 false}]",
			"0 ENVOY_NOTIFICATIONS notifications.unended 1 [{1 false} {2 false}]",
		}
		if got := pageLines(readRows(t, l.Report.Pages)); !slices.Equal(got, want) {
			t.Errorf("recorded pages are %q, want %q", got, want)
		}
		guards, calls := readRows(t, l.Report.Guards), readRows(t, l.Report.StreamCalls)
		if len(guards) != 1 || len(guards[0].Calls) != 1 || len(calls) != 1 || calls[0].Guard != 1 {
			t.Errorf("a leader read answered after its deadline left its guard: guards %+v, calls %+v", guards, calls)
		}
		if len(l.open) != 0 {
			t.Errorf("%d contexts are held after the rows were sealed", len(l.open))
		}
	})
}

func TestLeaderReadsNameTheirGuardWhateverOrderGuardsEndIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := recordingLoad(t, Run{Duration: time.Second})
		r := &replica{}
		first, endFirst := context.WithCancel(t.Context())
		second, endSecond := context.WithCancel(t.Context())
		l.guardStarted(first, r, "creation", "head")
		l.guardStarted(second, r, "creation", "head")
		l.leaderCalled(second, "head", StreamCall{Operation: "STREAM.INFO", Filter: "head", Listed: true})
		l.leaderCalled(second, "head", StreamCall{Operation: "STREAM.MSG.GET", LastBySubject: "head"})
		endSecond()
		synctest.Wait()
		l.leaderCalled(first, "head", StreamCall{Operation: "STREAM.INFO", Filter: "head"})
		l.leaderCalled(first, "elsewhere", StreamCall{Operation: "STREAM.INFO", Filter: "elsewhere"})
		endFirst()
		synctest.Wait()
		if err := l.sealRows(); err != nil {
			t.Fatal(err)
		}
		var got []string
		for i, guard := range readRows(t, l.Report.Guards) {
			for _, call := range guard.Calls {
				got = append(got, fmt.Sprintf("row %d: guard %d %s %t", i+1, call.Guard, call.Operation, call.Listed))
			}
		}
		for _, call := range readRows(t, l.Report.StreamCalls) {
			got = append(got, fmt.Sprintf("guard %d %s", call.Guard, call.Operation))
		}
		want := []string{
			"row 1: guard 1 STREAM.INFO false",
			"row 2: guard 2 STREAM.INFO true", "row 2: guard 2 STREAM.MSG.GET false",
			"guard 2 STREAM.INFO", "guard 2 STREAM.MSG.GET", "guard 1 STREAM.INFO", "guard 0 STREAM.INFO",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("leader reads are %q, want %q", got, want)
		}
	})
}

func measureOfRequests(requests []Request, reasons map[string]uint64) Measure {
	m := Measure{Count: uint64(len(requests)), UnavailableReasons: reasons}
	latencies := make([]float64, len(requests))
	for i, request := range requests {
		latencies[i] = request.LatencySeconds
		if request.Outcome == "unavailable" {
			m.Unavailable++
		}
	}
	slices.Sort(latencies)
	if len(latencies) > 0 {
		m.P95Seconds = latencies[int(math.Ceil(float64(len(latencies))*.95))-1]
		m.P99Seconds = latencies[int(math.Ceil(float64(len(latencies))*.99))-1]
	}
	return m
}

func TestStreamedMeasuresEqualTheMeasuresOfEveryRequest(t *testing.T) {
	l := recordingLoad(t, Run{Duration: 5 * time.Second, Offers: []Offer{{Kind: "session", PerSecond: 1, Contexts: 1}, {Kind: "daemon", PerSecond: 1, Contexts: 1}}})
	for i := range l.Report.Seconds {
		l.Report.Seconds[i].Start.Replicas = []ReplicaSample{{Unavailable: map[string]uint64{"rate": uint64(10 * i)}}}
		l.Report.Seconds[i].End.Replicas = []ReplicaSample{{Unavailable: map[string]uint64{"rate": uint64(10*i + 3)}}}
	}
	random := rand.New(rand.NewPCG(8632, 20261227))
	outcomes := []Request{{Outcome: "admitted"}, {Outcome: "unavailable", Refusal: "unavailable"}, {Outcome: "refused", Refusal: "retired"}, {Outcome: "error", Refusal: "transport_or_codec", Error: "timeout"}}
	bySecond := make([][]Request, 5)
	var all []Request
	kinds := make([]map[string]Counts, 5)
	for i := range 4001 {
		request := outcomes[random.IntN(len(outcomes))]
		request.ID, request.Kind = fmt.Sprint(i), []string{"session", "daemon", "context_change"}[random.IntN(3)]
		request.Second = []int{0, 0, 1, 2, 4}[random.IntN(5)]
		request.LatencySeconds = random.ExpFloat64()
		l.answered(request)
		all = append(all, request)
		bySecond[request.Second] = append(bySecond[request.Second], request)
		if kinds[request.Second] == nil {
			kinds[request.Second] = make(map[string]Counts)
		}
		counts := kinds[request.Second][request.Kind]
		counts.Offered++
		switch request.Outcome {
		case "admitted":
			counts.Admitted++
		case "unavailable":
			counts.Unavailable++
			counts.Refused++
		default:
			counts.Refused++
		}
		kinds[request.Second][request.Kind] = counts
	}
	l.finish(t)
	for i, second := range l.Report.Seconds {
		want := measureOfRequests(bySecond[i], map[string]uint64{"rate": 3})
		if !reflect.DeepEqual(second.Latency, want) || !reflect.DeepEqual(second.Receipts, want) {
			t.Errorf("second %d measures %+v and receipts %+v, want %+v", i, second.Latency, second.Receipts, want)
		}
		for kind, want := range kinds[i] {
			got := second.Kinds[kind]
			var reasons uint64
			for _, count := range got.Reasons {
				reasons += count
			}
			if got.Offered != want.Offered || got.Admitted != want.Admitted || got.Refused != want.Refused || got.Unavailable != want.Unavailable || reasons != want.Refused {
				t.Errorf("second %d kind %s counts %+v, want %+v with a reason for each refusal", i, kind, got, want)
			}
		}
	}
	if want := measureOfRequests(all, map[string]uint64{"rate": 15}); !reflect.DeepEqual(l.Report.Latency, want) || !reflect.DeepEqual(l.Report.Receipts, want) {
		t.Errorf("the run measures %+v and receipts %+v, want %+v", l.Report.Latency, l.Report.Receipts, want)
	}
	rows := readRows(t, l.Report.Requests)
	if !reflect.DeepEqual(rows, all) {
		t.Errorf("%d recorded requests differ from the %d answered, or from their order", len(rows), len(all))
	}
}

func TestPercentilesAreAnsweredLatenciesAndNotEstimates(t *testing.T) {
	var latencies []float64
	for i := 20; i > 0; i-- {
		latencies = append(latencies, float64(i))
	}
	if m := measure(latencies, 2, nil); m.Count != 20 || m.Unavailable != 2 || m.P95Seconds != 19 || m.P99Seconds != 20 {
		t.Fatalf("twenty latencies of 1 to 20 seconds measure %+v, want p95 19 and p99 20", m)
	}
}

func TestAdmittedReadsCountInTheSecondTheirTokenWasTaken(t *testing.T) {
	l := recordingLoad(t, Run{Duration: 2 * time.Second, Offers: []Offer{{Kind: "session", PerSecond: 1, Contexts: 1}}})
	started := l.Report.Started
	l.readAdmitted(0, "session", started.Add(-time.Nanosecond))
	l.readAdmitted(0, "session", started.Add(1500*time.Millisecond))
	l.readAdmitted(0, "session", started)
	l.readAdmitted(1, "session", started.Add(time.Second-time.Nanosecond))
	l.readAdmitted(1, "daemon", started.Add(time.Second))
	l.readAdmitted(1, "daemon", started.Add(2*time.Second))
	l.finish(t)
	want := []map[int]map[string]uint64{
		{0: {"session": 1}, 1: {"session": 1}},
		{0: {"session": 1}, 1: {"daemon": 1}},
	}
	for i, second := range l.Report.Seconds {
		if !reflect.DeepEqual(second.ReplicaTokens, want[i]) {
			t.Errorf("second %d admits %v by replica, want %v", i, second.ReplicaTokens, want[i])
		}
	}
	if first, second := l.Report.Seconds[0].Kinds, l.Report.Seconds[1].Kinds; first["session"].Tokens != 2 || first["daemon"].Tokens != 0 || second["session"].Tokens != 1 || second["daemon"].Tokens != 1 {
		t.Errorf("admitted reads by kind are %+v and %+v", first, second)
	}
}
