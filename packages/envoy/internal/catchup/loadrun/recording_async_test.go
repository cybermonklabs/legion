//go:build catchupload

package loadrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type parkedRowWriter struct {
	file    *os.File
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (w *parkedRowWriter) Write(body []byte) (int, error) {
	w.once.Do(func() {
		close(w.entered)
		<-w.release
	})
	return w.file.Write(body)
}

func parkStreamCallFile(t *testing.T, l *Load) (func(), <-chan struct{}) {
	t.Helper()
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	writer := &parkedRowWriter{file: l.Report.StreamCalls.file.data, entered: make(chan struct{}), release: release}
	l.Report.StreamCalls.file.writer = bufio.NewWriterSize(writer, 1)
	called := make(chan struct{})
	go func() {
		l.leaderCalled(t.Context(), "", StreamCall{Operation: "parked"})
		close(called)
	}()
	select {
	case <-writer.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no row-file write reached the parked disk")
	}
	return resume, called
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestARowThatTheDiskRefusesFailsTheSealTheChecksAndTheReport(t *testing.T) {
	l := recordingLoad(t, Run{Name: t.Name(), Duration: time.Second})
	file := l.Report.Requests.file
	working := file.writer
	file.writer = bufio.NewWriterSize(fullDisk{}, 1)
	for _, id := range []string{"first", "second"} {
		l.answered(Request{ID: id, Outcome: "admitted"})
	}
	for _, seal := range []string{"first", "second"} {
		if err := l.sealRows(); !errors.Is(err, syscall.ENOSPC) {
			t.Errorf("the %s seal returned %v, want the refused write", seal, err)
		}
	}
	if l.Report.Requests.Len() != 2 {
		t.Errorf("a refused write left %d of 2 requests counted", l.Report.Requests.Len())
	}
	l.Report.Latency, l.Report.Receipts = Measure{Count: 2}, Measure{Count: 2}
	if err := l.Report.CheckAccounting(); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("accounting returned %v, want the refused write", err)
	}
	if err := l.Artifact(t.TempDir()); err == nil {
		t.Error("a report was written without the requests that the disk refused")
	}
	file.writer, file.err = working, nil
}

func TestReplicaRecorderCallsContinueWhileTheRowFileWriteIsBlocked(t *testing.T) {
	l := recordingLoad(t, Run{Name: t.Name(), Duration: time.Second})
	resume, first := parkStreamCallFile(t, l)
	began := time.Now()
	contexts := make([]context.Context, 3)
	cancels := make([]context.CancelFunc, 3)
	for i := range contexts {
		contexts[i], cancels[i] = context.WithCancel(t.Context())
		defer cancels[i]()
	}
	for round := range 40 {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for id, ctx := range contexts {
				r := &replica{id: id}
				filter, subject := fmt.Sprintf("notifications.blocked.%d", id), fmt.Sprintf("head.%d", id)
				l.readAdmitted(id, "session", l.Report.Started)
				l.pagePassed(ctx, r, filter, 1, 1, false)
				l.pagePassed(ctx, r, filter, 1, 2, true)
				l.pagePassed(ctx, r, filter, 1, 3, false)
				l.guardStarted(ctx, r, "creation", subject)
				l.leaderCalled(ctx, subject, StreamCall{Operation: fmt.Sprintf("call-%02d-%d", round, id)})
				l.answered(Request{ID: fmt.Sprintf("request-%02d-%d", round, id), Kind: "session", Outcome: "admitted"})
			}
		}()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("replica recorder calls waited for the blocked row-file write")
			resume()
			<-done
			<-first
			return
		}
		testwait.Span(t, 50*time.Millisecond, "the row file stays blocked across real seconds while replica calls keep running")
	}
	for _, cancel := range cancels {
		cancel()
	}
	blocked := time.Since(began)
	resume()
	<-first
	if err := l.sealRows(); err != nil {
		t.Fatal(err)
	}
	if l.Report.Recorder.LongestPendingRows < 360 {
		t.Errorf("longest pending queue = %d rows, want at least the 360 third-pass, leader-read and request rows queued while disk was blocked", l.Report.Recorder.LongestPendingRows)
	}
	if wait := l.Report.Recorder.LongestReplicaWaitSeconds; wait <= 0 || wait >= blocked.Seconds() {
		t.Errorf("a replica's recorder call took up to %fs while a row-file write was blocked for %s", wait, blocked)
	}
	var report Report
	if err := json.Unmarshal(artifactText(t, l), &report); err != nil {
		t.Fatal(err)
	}
	if report.Recorder.LongestPendingRows != l.Report.Recorder.LongestPendingRows || report.Recorder.LongestReplicaWaitSeconds != l.Report.Recorder.LongestReplicaWaitSeconds || !slices.Equal(report.Recorder.Seconds, l.Report.Recorder.Seconds) {
		t.Errorf("the report holds recorder observations %+v, want %+v", report.Recorder, l.Report.Recorder)
	}
	requests, pages := readRows(t, report.Requests), readRows(t, report.Pages)
	thirds, guards := readRows(t, report.ThirdPassPages), readRows(t, report.Guards)
	calls := readRows(t, report.StreamCalls)
	if len(requests) != 120 || len(pages) != 120 || len(thirds) != 120 || len(guards) != 120 || len(calls) != 121 {
		t.Fatalf("drained requests/pages/third-pass/guards/calls = %d/%d/%d/%d/%d, want 120/120/120/120/121", len(requests), len(pages), len(thirds), len(guards), len(calls))
	}
	if calls[0].Operation != "parked" {
		t.Errorf("first leader call = %q, want parked", calls[0].Operation)
	}
	for i := range 120 {
		round, id := i/3, i%3
		if requests[i].ID != fmt.Sprintf("request-%02d-%d", round, id) || calls[i+1].Operation != fmt.Sprintf("call-%02d-%d", round, id) {
			t.Errorf("row %d changed append order: request %q, call %q", i, requests[i].ID, calls[i+1].Operation)
		}
		if pages[i].Replica != id || thirds[i].Replica != id || guards[i].Replica != id || calls[i+1].Guard != i+1 || len(guards[i].Calls) != 1 || guards[i].Calls[0] != calls[i+1] {
			t.Errorf("row %d changed first-start order or guard ownership", i)
		}
		want := []PagePass{{Number: 1}, {Number: 2, Short: true}, {Number: 3}}
		if !slices.Equal(pages[i].Passes, want) || !slices.Equal(thirds[i].Passes, want) {
			t.Errorf("row %d lost its complete passes: page %v, third-pass snapshot %v", i, pages[i].Passes, thirds[i].Passes)
		}
	}
}

func TestSealingWaitsForDiskWithoutHoldingTheReplicaRecorderLock(t *testing.T) {
	l := recordingLoad(t, Run{Duration: time.Second})
	resume, first := parkStreamCallFile(t, l)
	sealed := make(chan error, 1)
	go func() { sealed <- l.sealRows() }()
	select {
	case err := <-sealed:
		t.Fatalf("sealing returned before the row-file write was released: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	called := make(chan struct{})
	go func() {
		l.readAdmitted(0, "session", l.Report.Started)
		close(called)
	}()
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Error("a replica recorder call waited for the row drain")
	}
	resume()
	<-first
	<-called
	if err := <-sealed; err != nil {
		t.Fatal(err)
	}
	if got := readRows(t, l.Report.StreamCalls); len(got) != 1 || got[0].Operation != "parked" {
		t.Fatalf("sealed leader calls = %+v, want the parked row", got)
	}
}

func TestEachReplicaCallReportsItsWaitInTheSecondItBegan(t *testing.T) {
	for _, row := range []struct {
		name string
		call func(context.Context, *Load, *replica)
	}{
		{"admitted-read", func(_ context.Context, l *Load, r *replica) { l.readAdmitted(r.id, "session", time.Now()) }},
		{"page-pass", func(ctx context.Context, l *Load, r *replica) {
			l.pagePassed(ctx, r, "notifications.waiting", 1, 1, false)
		}},
		{"guarded-write", func(ctx context.Context, l *Load, r *replica) { l.guardStarted(ctx, r, "creation", "head") }},
		{"leader-read", func(ctx context.Context, l *Load, _ *replica) {
			l.leaderCalled(ctx, "head", StreamCall{Operation: "STREAM.INFO"})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			l := recordingLoad(t, Run{Duration: 3 * time.Second})
			l.Report.Started = time.Now().Add(-2 * time.Second)
			calling, called := make(chan struct{}), make(chan struct{})
			l.mu.Lock()
			go func() {
				defer close(called)
				close(calling)
				row.call(t.Context(), l, &replica{})
			}()
			<-calling
			testwait.Span(t, 300*time.Millisecond, "replicaWaited measures real time while a mutex waiter is not durably blocked for synctest")
			l.mu.Unlock()
			<-called
			if err := l.sealRows(); err != nil {
				t.Fatal(err)
			}
			recorder := l.Report.Recorder
			if len(recorder.Seconds) != 3 || recorder.Seconds[0].LongestReplicaWaitSeconds != 0 || recorder.Seconds[1].LongestReplicaWaitSeconds != 0 {
				t.Fatalf("a call that began in second 2 is reported as %+v", recorder)
			}
			if wait := recorder.Seconds[2].LongestReplicaWaitSeconds; wait < .1 || wait != recorder.LongestReplicaWaitSeconds {
				t.Errorf("a call held up for about 0.3s is reported as %+v", recorder)
			}
		})
	}
}

func TestTheRecorderKeepsTheLongestWaitOfEachSecond(t *testing.T) {
	started := time.Date(2026, time.December, 27, 9, 33, 54, 0, time.UTC)
	at := func(milliseconds int) time.Time {
		return started.Add(time.Duration(milliseconds) * time.Millisecond)
	}
	var recorder Recorder
	recorder.observe(started, at(2500), at(3250))
	recorder.observe(started, at(2900), at(3000))
	recorder.observe(started, at(-1500), at(500))
	want := `{"longest_pending_rows":0,"longest_replica_wait_seconds":2,"seconds":[` +
		`{"second":0,"longest_replica_wait_seconds":2},` +
		`{"second":1,"longest_replica_wait_seconds":0},` +
		`{"second":2,"longest_replica_wait_seconds":0.75}]}`
	if got := string(must(json.Marshal(recorder))); got != want {
		t.Errorf("the recorder reports %s, want %s", got, want)
	}
}

func TestRowsStillOpenAtTheSealAreNotReportedAsABacklog(t *testing.T) {
	l := recordingLoad(t, Run{Duration: time.Second})
	for i := range 20 {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l.pagePassed(ctx, &replica{}, "notifications.open", uint64(i+1), 1, false)
	}
	if err := l.sealRows(); err != nil {
		t.Fatal(err)
	}
	if pages := readRows(t, l.Report.Pages); len(pages) != 20 || l.Report.Recorder.LongestPendingRows != 0 {
		t.Errorf("%d of 20 open pages were recorded, and %d rows are reported as a backlog, want none", len(pages), l.Report.Recorder.LongestPendingRows)
	}
}
