package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

const (
	privateReadStartMessage    = "private projects: bucket read starting"
	privateReadCompleteMessage = "private projects: bucket read completed"
)

// privateReadLog observes the state at the completed line's write, not after CompleteRead returns.
// Its reader takes the view's lock, so logging a completion under that lock cannot pass the test.
type privateReadLog struct {
	logtest.Buffer
	onCompleted func()
}

func (l *privateReadLog) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(privateReadCompleteMessage)) {
		l.onCompleted()
	}
	return l.Buffer.Write(p)
}

func nextPrivateReadEvent(t testing.TB, logs *logtest.Buffer, message string) map[string]any {
	t.Helper()
	var event map[string]any
	testwait.Next(t, message, logs.Stream(), func(line string) bool {
		for _, record := range edgeLogLines(line, "INFO", message) {
			if record["msg"] == message {
				event = record
				return true
			}
		}
		return false
	})
	return event
}

func privateReadValue(t testing.TB, value privatebucket.Value, revision uint64) kvwatch.Entry {
	t.Helper()
	data, err := privatebucket.Encode(value, 1<<20)
	if err != nil {
		t.Fatalf("encode the read's value: %v", err)
	}
	return kvwatch.Entry{Key: value.Key(), Revision: revision, Value: data, Op: kvwatch.OpPut, Created: time.Unix(1, 0)}
}

// The completion publishes the swept, fail-closed answer and applied sequence, not a scan end
// that still leaves the old public answer visible. No watcher or wall-clock wait drives this row.
func TestACompletedPrivateReadPublishesAppliedFailClosedState(t *testing.T) {
	t.Parallel()
	type state struct {
		project   projectState
		limited   limitState
		applied   uint64
		confirmed bool
		answered  bool
	}
	observed := make(chan state, 2)
	logs := &privateReadLog{}
	view := newPrivateProjects(logging.NewWithWriter("private-read", logs))
	view.state = privateProjectsWatched
	logs.onCompleted = func() {
		view.mu.Lock()
		got := state{project: view.projectLocked(gatePrivate).state,
			limited: view.limitationLocked(gateMember, []string{gatePrivate}).state,
			applied: view.applied, confirmed: view.currentLocked()}
		select {
		case <-view.answered:
			got.answered = true
		default:
		}
		view.mu.Unlock()
		observed <- got
	}
	cache := privateProjectsCopy{v: view}
	first := kvwatch.Read{StreamRead: 1, LastSeq: 5, Stream: time.Unix(1, 0).UTC()}
	cache.readStarting(first.StreamRead)
	cache.BeginRead(first)
	cache.Apply(privateReadValue(t, privatebucket.NewProject(gatePrivate, nil, []string{gateMember}, time.Unix(1, 0)), 1), first)
	cache.Apply(privateReadValue(t, privatebucket.NewKeyList([]string{gatePrivate}), 2), first)
	cache.Apply(privateReadValue(t, privatebucket.Reconciled{ReconciledAt: first.Stream, Generation: first.Stream}, 3), first)
	if events := edgeLogLines(logs.String(), "INFO", privateReadCompleteMessage); len(events) != 0 {
		t.Fatalf("ordinary puts published a completion before the read completed: %v", events)
	}
	complete := func(read kvwatch.Read) state {
		t.Helper()
		testwait.Returns(t, "CompleteRead to finish after writing its line", func() { cache.CompleteRead(read) })
		return testwait.Receive(t, "the applied state at the completion line", observed)
	}
	if got := complete(first); got != (state{project: projectPrivate, limited: limitNone, applied: 5, confirmed: true, answered: true}) {
		t.Fatalf("state at the first completion line: %+v; want the applied private answer, sequence, confirmation and first answer", got)
	}
	firstEvent := nextPrivateReadEvent(t, &logs.Buffer, privateReadCompleteMessage)
	for field, want := range map[string]any{"bucket": privatebucket.Bucket, "read": float64(1), "generation": float64(0), "stream_read": float64(1),
		"last_seq": float64(5), "keys": float64(3), "held": float64(1), "lost": float64(0), "key_list": "present"} {
		if firstEvent[field] != want {
			t.Errorf("first completion %s = %v, want %v", field, firstEvent[field], want)
		}
	}

	purged := kvwatch.Read{StreamRead: 2, LastSeq: 5, Stream: first.Stream}
	cache.readStarting(purged.StreamRead)
	cache.BeginRead(purged)
	if got := complete(purged); got != (state{project: projectUnknown, limited: limitUnknown, applied: 5, confirmed: true, answered: true}) {
		t.Fatalf("state at the purged read's completion line: %+v; want the already-applied fail-closed answer", got)
	}
	purgedEvent := nextPrivateReadEvent(t, &logs.Buffer, privateReadCompleteMessage)
	for field, want := range map[string]any{"read": float64(2), "generation": float64(0), "stream_read": float64(2), "last_seq": float64(5),
		"keys": float64(0), "held": float64(1), "lost": float64(1), "key_list": "missing"} {
		if purgedEvent[field] != want {
			t.Errorf("purged completion %s = %v, want %v", field, purgedEvent[field], want)
		}
	}
	if err := view.waitReadAfter(testwait.Context(t), 0, 1); err != nil {
		t.Fatalf("observe the already-applied purged read: %v", err)
	}
	if !strings.Contains(logs.String(), "\"lost_keys\":1") {
		t.Fatal("the purged read no longer logs the existing loss warning")
	}
	if view.completedChanged != nil {
		t.Fatal("completed reads or an already-satisfied waiter allocated a change channel")
	}
}

// Stream-read order, not completion count or BeginRead, decides the barrier. Two waiters share
// the lazy signal, and a late old completion cannot overwrite evidence before a waiter reads it.
func TestAPrivateReadCompletionWaitKeepsTheNewestStartedIdentity(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		view := newPrivateProjects(logging.NewWithWriter("private-read", io.Discard))
		view.state = privateProjectsWatched
		cache := privateProjectsCopy{v: view}
		cache.BeginRead(kvwatch.Read{StreamRead: 1})
		cache.CompleteRead(kvwatch.Read{StreamRead: 1})
		if view.completedChanged != nil {
			t.Fatal("an unwaited completion allocated a change channel")
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		waited := make(chan error, 2)
		for range 2 {
			go func() {
				err := view.waitReadAfter(ctx, 0, 3)
				if err == nil && view.project(gatePublic).state != projectUnknown {
					err = errors.New("the completion signal preceded the applied fail-closed answer")
				}
				waited <- err
			}()
		}
		synctest.Wait()
		if view.completedChanged == nil {
			t.Fatal("blocked waiters have no completion signal")
		}
		changed := view.completedChanged
		cache.readStarting(4)
		cache.BeginRead(kvwatch.Read{StreamRead: 3})
		synctest.Wait()
		select {
		case err := <-waited:
			t.Fatalf("a start or BeginRead released a waiter before completion: %v", err)
		case <-changed:
			t.Fatal("a start or BeginRead advanced the completion signal")
		default:
		}
		// Attempt 3 began at the sampled boundary, even though its completion came later.
		cache.CompleteRead(kvwatch.Read{StreamRead: 3})
		synctest.Wait()
		select {
		case err := <-waited:
			t.Fatalf("an older attempt's late completion released the post-3 barrier: %v", err)
		default:
		}
		cache.BeginRead(kvwatch.Read{StreamRead: 4, LastSeq: 5})
		cache.CompleteRead(kvwatch.Read{StreamRead: 4, LastSeq: 5})
		cache.BeginRead(kvwatch.Read{StreamRead: 2})
		cache.CompleteRead(kvwatch.Read{StreamRead: 2})
		for range 2 {
			if err := testwait.Receive(t, "a waiter to see the qualifying applied completion", waited); err != nil {
				t.Fatal(err)
			}
		}
		cancel()
		if err := view.waitReadAfter(ctx, 0, 3); err != nil {
			t.Fatalf("a late old completion erased the qualifying identity: %v", err)
		}
		if view.completed != (privateProjectsRead{streamRead: 4}) || view.read != 4 || view.applied != 5 {
			t.Fatalf("completed %+v, count %d, applied %d; want identity (0,4), four completions and applied sequence 5", view.completed, view.read, view.applied)
		}
		if err := view.waitReadAfter(ctx, 0, 4); !errors.Is(err, context.Canceled) {
			t.Fatalf("a wait with no newer completion returned %v, want context.Canceled", err)
		}
	})
}

// Retiring a copy suppresses its start, counter and signal. The replacement's stream-read
// numbering starts again, but its greater view generation and the completion count survive.
func TestPrivateReadEventsIgnoreRetiredCopiesAndCountAcrossReplacement(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	view := newPrivateProjects(logging.NewWithWriter("private-read", logs))
	view.state = privateProjectsWatched
	old := privateProjectsCopy{v: view}
	for number := uint64(1); number <= 2; number++ {
		old.readStarting(number)
		old.BeginRead(kvwatch.Read{StreamRead: number})
		old.CompleteRead(kvwatch.Read{StreamRead: number})
	}
	view.settle(privateProjectsMissing, errors.New("the bucket is gone"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := view.waitReadAfter(ctx, 0, 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait before the replacement completed: %v, want context.Canceled", err)
	}
	changed := view.completedChanged
	old.readStarting(99)
	old.BeginRead(kvwatch.Read{StreamRead: 99})
	old.Apply(privateReadValue(t, privatebucket.NewProject(gatePrivate, nil, nil, time.Unix(1, 0)), 99), kvwatch.Read{StreamRead: 99})
	old.CompleteRead(kvwatch.Read{StreamRead: 99})
	select {
	case <-changed:
		t.Fatal("a retired completion advanced the signal")
	default:
	}
	requireViewAnswer(t, view, gatePrivate, projectPublic, "after the retired callbacks")
	if view.read != 2 || len(edgeLogLines(logs.String(), "INFO", privateReadStartMessage)) != 2 || len(edgeLogLines(logs.String(), "INFO", privateReadCompleteMessage)) != 2 {
		t.Fatalf("retired callbacks changed the completion count or logged an event: count %d, logs %s", view.read, logs.String())
	}

	replacement := privateProjectsCopy{v: view, generation: view.generation}
	replacement.readStarting(1)
	replacement.BeginRead(kvwatch.Read{StreamRead: 1})
	replacement.CompleteRead(kvwatch.Read{StreamRead: 1})
	if err := view.waitReadAfter(ctx, 0, 2); err != nil {
		t.Fatalf("a later generation's first completion did not qualify: %v", err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("the replacement's completion did not wake the waiter")
	}
	events := edgeLogLines(logs.String(), "INFO", privateReadCompleteMessage)
	if len(events) != 3 || events[2]["read"] != float64(3) || events[2]["generation"] != float64(1) || events[2]["stream_read"] != float64(1) || view.read != 3 {
		t.Fatalf("replacement completions %v, count %d; want read 3 at identity (1,1)", events, view.read)
	}
	view.end(context.Background())
	replacement.readStarting(99)
	replacement.CompleteRead(kvwatch.Read{StreamRead: 99})
	if view.read != 3 || len(edgeLogLines(logs.String(), "INFO", privateReadStartMessage)) != 3 || len(edgeLogLines(logs.String(), "INFO", privateReadCompleteMessage)) != 3 {
		t.Fatalf("stopped callbacks changed the count or logged an event: count %d, logs %s", view.read, logs.String())
	}
}

func TestPrivateReadCompletionReportsTheHeldKeyListState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, list string
		valid, bad bool
		answer     projectState
	}{
		{name: "absent", list: "missing", answer: projectUnknown},
		{name: "no_valid_value", list: "invalid", bad: true, answer: projectUnknown},
		{name: "valid", list: "present", valid: true, answer: projectPublic},
		{name: "last_valid_retained", list: "present", valid: true, bad: true, answer: projectPublic},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &logtest.Buffer{}
			view := newPrivateProjects(logging.NewWithWriter("private-read", logs))
			view.state = privateProjectsWatched
			cache := privateProjectsCopy{v: view}
			read := kvwatch.Read{StreamRead: 1, LastSeq: 3, Stream: time.Unix(1, 0).UTC()}
			cache.BeginRead(read)
			if row.valid {
				cache.Apply(privateReadValue(t, privatebucket.NewKeyList(nil), 1), read)
			}
			if row.bad {
				cache.Apply(kvwatch.Entry{Key: privatebucket.KeyListKey, Revision: 2, Op: kvwatch.OpPut,
					Value: []byte(`{"stream":"KV_envoy_private_projects","seq":4}`)}, read)
			}
			cache.Apply(privateReadValue(t, privatebucket.Reconciled{ReconciledAt: read.Stream, Generation: read.Stream}, 3), read)
			cache.CompleteRead(read)
			event := nextPrivateReadEvent(t, logs, privateReadCompleteMessage)
			if event["key_list"] != row.list {
				t.Fatalf("key_list = %v, want %s", event["key_list"], row.list)
			}
			requireViewAnswer(t, view, gatePublic, row.answer, "at the completed read's key-list state")
		})
	}
}

// The production watch constructor supplies the start callback on both the first read and a
// rewatch. A later delivered write changes the view without publishing another read event.
func TestPrivateProjectsWatchMatchesReadEventsWithoutLoggingSteadyPuts(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.putValue(t, rig.projectValue(gatePrivate, nil, []string{gateMember}))
	logs := &logtest.Buffer{}
	rig.view.logger = logging.NewWithWriter("private-read", logs)
	rig.view.client = rig.harness.client
	for number := uint64(1); number <= 2; number++ {
		rig.view.open()
		start := nextPrivateReadEvent(t, logs, privateReadStartMessage)
		done := nextPrivateReadEvent(t, logs, privateReadCompleteMessage)
		if start["bucket"] != privatebucket.Bucket || start["generation"] != done["generation"] || start["stream_read"] != float64(number) || done["stream_read"] != start["stream_read"] || done["read"] != float64(number) {
			t.Fatalf("start %v, completion %v; want matching identity (0,%d), count %d", start, done, number, number)
		}
		// Only the event's three fields and the logger's five standard fields belong to a start.
		for field := range start {
			switch field {
			case "time", "level", "msg", "machine_id", "ts", "bucket", "generation", "stream_read":
			default:
				t.Errorf("the pre-stream start exposes unexpected field %q", field)
			}
		}
		requireViewAnswer(t, rig.view, gatePrivate, projectPrivate, "once the logged read completed")
	}
	rig.awaitApplied(t, rig.putValue(t, rig.projectValue(gatePrivate, []string{"C0123ABC"}, []string{gateMember})))
	if starts, completions := edgeLogLines(logs.String(), "INFO", privateReadStartMessage), edgeLogLines(logs.String(), "INFO", privateReadCompleteMessage); len(starts) != 2 || len(completions) != 2 {
		t.Fatalf("a steady put logged a read event: starts %v, completions %v", starts, completions)
	}
}
