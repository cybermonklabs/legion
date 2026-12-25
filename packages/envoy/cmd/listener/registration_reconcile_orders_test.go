package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func storedReconcileKnown(t *testing.T, url, sessionID string) (session.KnownSession, uint64) {
	t.Helper()
	entry, err := openKnownBucket(t, url).Get(sessionID)
	if errors.Is(err, natsgo.ErrKeyNotFound) || errors.Is(err, natsgo.ErrKeyDeleted) {
		return session.KnownSession{}, 0
	}
	if err != nil {
		t.Fatal(err)
	}
	var record session.KnownSession
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatal(err)
	}
	return record, entry.Revision()
}

func TestAReplannedRegistrationKeepsItsEarlierRowWriteFence(t *testing.T) {
	t.Parallel()
	const kept, added = "notifications.team.replan-kept", "notifications.team.replan-added"
	for _, row := range []struct {
		name, lostBucket string
		settledBeforeB   bool
	}{
		{"a committed row answer is lost", bus.InterestBucket, false},
		{"a committed entry answer is lost after the row write", bus.SessionBucket, false},
		{"a permanent entry refusal after the row commits", "refused_entry", false},
		{"control: the row and entry answers arrive", "", false},
		{"control: the older reconcile already completed", bus.InterestBucket, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newReconcileRig(t, nil, nil)
			s := newCauseSession(t, "monotonic_replan")
			proxy := testnats.StartReplyHold(t, r.c.url)
			t.Cleanup(proxy.Restore)
			entryFault := &causeWriteFault{}
			b := r.c.second(t, causeRigConfig{
				clientURL: proxy.URL(), clientOptions: []bus.ConnectOption{bus.WithReconnectWait(10 * time.Millisecond)},
				sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(entryFault.wrap)},
			})
			older := newCausePause(t, s.id)
			reached, release := r.holdRecordWrite(t, s.id, func() {
				r.reads.arm(s.id, nil, nil, func() { older.hold(s.id) })
			})
			releaseRecord := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseRecord)
			answerA := r.register(t, s, kept, added)
			testwait.Receive(t, "the older registration's first record write", reached)
			if code := testwait.Receive(t, "the unsubscribe before a known record exists", r.unsubscribe(t, s, added)); code != http.StatusOK {
				t.Fatalf("the unsubscribe answered %d", code)
			}
			beforeRow, beforeRowRevision, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			if err != nil || slices.Contains(beforeRow.Topics, added) || !slices.Contains(beforeRow.Topics, kept) {
				t.Fatalf("the row before the older reconcile is %+v, %v", beforeRow, err)
			}
			if _, revision := storedReconcileKnown(t, r.c.url, s.id); revision != 0 {
				t.Fatalf("a non-registration created known revision %d", revision)
			}
			releaseRecord()
			testwait.Receive(t, "the older reconcile's completed leader read without the added topic", older.reached)
			before, beforeRevision := storedReconcileKnown(t, r.c.url, s.id)
			if !slices.Contains(before.Topics, added) {
				t.Fatalf("the older full write did not record its topic: %v", before.Topics)
			}
			var gotA *httptest.ResponseRecorder
			if row.settledBeforeB {
				older.release()
				gotA = testwait.Receive(t, "the older registration before the later one", answerA)
			}
			var withheld *testnats.HeldReplies
			if row.lostBucket == "refused_entry" {
				entryFault.arm(s.id, bus.ErrRefused)
			} else if row.lostBucket != "" {
				withheld = proxy.Hold("$KV." + row.lostBucket + "." + s.id)
			}
			body := s.encoded(t, s.body.with("topics", []string{kept, added}))
			answerB := make(chan *httptest.ResponseRecorder, 1)
			go func() { answerB <- b.send(http.MethodPost, subscribeRoute, body, nil) }()
			if withheld != nil {
				testwait.Receive(t, "the later registration's real committed acknowledgement", withheld.Withheld())
				committed, revision, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
				if err != nil || revision <= beforeRowRevision || !slices.Contains(committed.Topics, added) {
					t.Fatalf("the acknowledgement held no committed re-add: row %+v at %d, before %d: %v", committed, revision, beforeRowRevision, err)
				}
				conn := b.harness.client.Connection()
				proxy.Cut()
				testwait.Eventually(t, "the later listener to observe the cut connection", func() bool { return !conn.IsConnected() })
				proxy.Restore()
			}
			gotB := testwait.Receive(t, "the later registration after reconnect and replan", answerB)
			_, afterBRevision := storedReconcileKnown(t, r.c.url, s.id)
			older.release()
			if gotA == nil {
				gotA = testwait.Receive(t, "the older registration after its reconcile resumes", answerA)
			}
			if row.lostBucket != "" && row.lostBucket != "refused_entry" && b.logCount("listener registers the session again: a store request lost its NATS connection, which is back", s.id) == 0 {
				t.Fatal("the lost committed answer did not reach reconnect/replan")
			}
			if row.lostBucket == "refused_entry" {
				requireStatus(t, gotB, http.StatusBadRequest, "the refused entry after its row commits")
				if entryFault.takenCount() != 1 {
					t.Fatal("the entry refusal did not run")
				}
			} else {
				requireStatus(t, gotB, http.StatusOK, "the later completed registration")
			}
			requireStatus(t, gotA, http.StatusOK, "the older readable-row registration")
			if !row.settledBeforeB && afterBRevision <= beforeRevision {
				t.Errorf("the later row writer left known revision %d unchanged from %d", afterBRevision, beforeRevision)
			}
			interest, _, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			record, _ := storedReconcileKnown(t, r.c.url, s.id)
			if err != nil || !slices.Contains(interest.Topics, added) || !slices.Contains(record.Topics, added) {
				t.Errorf("the later registration's committed row %v lost its topic from known record %v, %v", interest.Topics, record.Topics, err)
			}
		})
	}
}

func TestAnUncertainRegistrationNeedsFullTopicEvidenceBefore200(t *testing.T) {
	t.Parallel()
	const kept, unrelated, added = "notifications.team.evidence-kept", "notifications.team.evidence-unrelated", "notifications.team.evidence-added"
	for _, row := range []struct {
		name       string
		first      string
		removal    string
		newer      bool
		wantStatus int
	}{
		{"a precommit timeout followed by an unrelated removal", "precommit", unrelated, false, http.StatusServiceUnavailable},
		{"a precommit timeout followed by a newer full record omitting the topic", "precommit", "", true, http.StatusServiceUnavailable},
		{"control: the first write committed before losing its answer", "committed", unrelated, false, http.StatusOK},
		{"control: no unrelated revision moved after the precommit timeout", "precommit", "", false, http.StatusOK},
		{"control: a legitimate unsubscribe removes the requested topic", "committed", added, false, http.StatusOK},
		{"control: a settled permanent refusal keeps its warning and 200", "refused", "", false, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "standing_evidence")
			var first, lost atomic.Bool
			var committed atomic.Uint64
			known := &bucketWriteProbe{}
			known.beforeSend = func(kind, key string) error {
				if key == s.id && kind != "Delete" && first.CompareAndSwap(true, false) {
					switch row.first {
					case "precommit":
						return natsgo.ErrTimeout
					case "refused":
						return bus.ErrRefused
					}
				}
				return nil
			}
			known.answer = func(w observedBucketWrite) error {
				if w.key == s.id && w.kind != "Delete" && lost.CompareAndSwap(true, false) {
					committed.Store(w.revision)
					return natsgo.ErrTimeout
				}
				return nil
			}
			r := newReconcileRig(t, nil, known)
			r.registerOK(t, s, kept, unrelated)
			original, originalRevision := storedReconcileKnown(t, r.c.url, s.id)
			b := r.c.second(t, causeRigConfig{})
			retry := newCausePause(t, s.id)
			var attempts atomic.Int32
			r.c.a.known.SetRegistrationWriteFault(func(_ context.Context, target string) error {
				if target == s.id && attempts.Add(1) == 2 {
					retry.hold(target)
				}
				return nil
			})
			t.Cleanup(func() { r.c.a.known.SetRegistrationWriteFault(nil) })
			first.Store(true)
			lost.Store(row.first == "committed")
			answer := r.register(t, s, kept, unrelated, added)
			if row.first != "refused" {
				testwait.Receive(t, "the second record attempt before its conditional write", retry.reached)
				afterFirst, revision := storedReconcileKnown(t, r.c.url, s.id)
				if row.first == "committed" {
					if committed.Load() <= originalRevision || revision != committed.Load() || !slices.Contains(afterFirst.Topics, added) {
						t.Fatalf("the first write did not commit the added topic: revision %d, committed %d, topics %v", revision, committed.Load(), afterFirst.Topics)
					}
				} else if revision != originalRevision || slices.Contains(afterFirst.Topics, added) {
					t.Fatalf("the precommit timeout changed known revision %d to %d with %v", originalRevision, revision, afterFirst.Topics)
				}
				if row.removal != "" {
					body, err := json.Marshal(map[string]any{"session_id": s.id, "topics": []string{row.removal}})
					if err != nil {
						t.Fatal(err)
					}
					requireStatus(t, b.send(http.MethodPost, "/v1/interests/unsubscribe", string(body), nil), http.StatusOK, "the concurrent unsubscribe")
				}
				if row.newer {
					newer := original
					newer.Title, newer.Capabilities, newer.Topics = "the newer registration's title", []string{"newer-capability"}, []string{kept}
					admission, err := b.known.AdmitRegistration(testwait.Context(t), s.id, newer.Principal, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					if err := b.known.RecordRegistrationWithin(testwait.Context(t), admission.WroteRow(), newer, nil); err != nil {
						t.Fatalf("the newer full registration record: %v", err)
					}
				}
			}
			standing, standingRevision := storedReconcileKnown(t, r.c.url, s.id)
			retry.release()
			got := testwait.Receive(t, "the registration's evidence-based answer", answer)
			requireStatus(t, got, row.wantStatus, "the uncertain registration")
			if row.wantStatus == http.StatusServiceUnavailable && got.Header().Get("Retry-After") != "1" {
				t.Errorf("the 503 carries Retry-After %q, want 1", got.Header().Get("Retry-After"))
			}
			record, revision := storedReconcileKnown(t, r.c.url, s.id)
			interest, _, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			if err != nil {
				t.Fatal(err)
			}
			if row.removal != "" || row.newer {
				if revision != standingRevision || record.Title != standing.Title || !slices.Equal(record.Capabilities, standing.Capabilities) || !slices.Equal(record.Topics, standing.Topics) || record.Principal != standing.Principal || record.KeyThumbprint != standing.KeyThumbprint || record.ProofHash != standing.ProofHash || record.LastSeen != standing.LastSeen || record.ScopeRecorded() != standing.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), standing.ScopeProjects()) {
					t.Errorf("the retry replaced the standing revision %d %+v with revision %d %+v", standingRevision, standing, revision, record)
				}
			}
			if row.removal == added {
				if slices.Contains(interest.Topics, added) || slices.Contains(record.Topics, added) {
					t.Errorf("the legitimate unsubscribe was undone: row %v, record %v", interest.Topics, record.Topics)
				}
			} else if row.first == "refused" || row.wantStatus == http.StatusServiceUnavailable {
				if !slices.Contains(interest.Topics, added) || slices.Contains(record.Topics, added) {
					t.Errorf("the standing record or changed row was overwritten: row %v, record %v", interest.Topics, record.Topics)
				}
				if row.first == "refused" && (attempts.Load() != 1 || r.c.a.logCount("the record that stands names this registration's principal", s.id) == 0 || record.Title != original.Title) {
					t.Errorf("the permanent refusal lost its one-attempt standing-record warning/200 contract: attempts %d", attempts.Load())
				}
			} else if !slices.Contains(record.Topics, added) {
				t.Errorf("the proven 200 omitted the requested topic: %v", record.Topics)
			}
		})
	}
}

func TestATerminalCommittedRecordAnswerStillCompletesReconciliation(t *testing.T) {
	t.Parallel()
	const topic, budget = "notifications.team.terminal-record", time.Second
	for _, row := range []struct {
		name                           string
		lose, noRetry, fail, exhausted bool
	}{
		{"a committed lost answer with no retry room", true, true, false, false},
		{"a terminal lost answer whose attempted repair fails", true, true, true, false},
		{"the final allowed record attempt commits with its answer lost", true, false, false, true},
		{"control: a delivered answer with the same remaining window", false, true, false, false},
		{"control: a committed lost answer with retry room", true, false, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "terminal_completion")
			clk := clocktest.New(time.Now())
			start := clk.Now()
			final := start.Add(budget + knownRecordWriteBound())
			var armed atomic.Bool
			var committed atomic.Uint64
			var attempts atomic.Int32
			known := &bucketWriteProbe{answer: func(w observedBucketWrite) error {
				if w.key == s.id && w.kind != "Delete" && armed.CompareAndSwap(true, false) {
					committed.Store(w.revision)
					if row.noRetry {
						clk.Set(final.Add(-300 * time.Millisecond))
					}
					if row.lose {
						return natsgo.ErrTimeout
					}
				}
				return nil
			}}
			known.beforeSend = func(kind, key string) error {
				if key == s.id && kind != "Delete" && attempts.Add(1) < knownRecordAttempts && row.exhausted {
					return natsgo.ErrTimeout
				}
				return nil
			}
			r := newReconcileRig(t, nil, known)
			r.c.a.deps.clock = clk
			r.c.a.deps.registrationBudget = budget
			r.c.a.deps.consumers.beforeAnswer = func() { clk.Set(start.Add(budget - 10*time.Millisecond)) }
			var judged atomic.Bool
			reached, release := r.holdRecordWrite(t, s.id, func() {
				armed.Store(true)
				var fail error
				if row.fail {
					fail = errors.New("the terminal reconcile's row read failed")
				}
				r.reads.arm(s.id, func(context.Context) {
					judged.Store(true)
					if !slices.Contains(clk.Armed(), final) {
						t.Errorf("the required repair has no timer at final %v: %v", final, clk.Armed())
					}
				}, fail, nil)
			})
			releaseRecord := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseRecord)
			answer := r.register(t, s, topic)
			testwait.Receive(t, "the record write before commit", reached)
			r.adminDelete(t, s.id)
			releaseRecord()
			got := testwait.Receive(t, "the terminal registration answer", answer)
			r.reads.arm("", nil, nil, nil)
			if committed.Load() == 0 {
				t.Fatal("the original record write never committed")
			}
			if row.lose && (row.noRetry || row.exhausted) {
				requireStatus(t, got, http.StatusServiceUnavailable, "the terminal lost answer")
				retries := r.c.a.logCount("listener known-session record write sent again: no answer settled the attempt before", s.id)
				wantRetries := 0
				if row.exhausted {
					wantRetries = knownRecordAttempts - 1
				}
				if got.Header().Get("Retry-After") != "1" || retries != wantRetries {
					t.Errorf("the terminal answer lost its retryable 503 contract: Retry-After %q, retries %d, want %d", got.Header().Get("Retry-After"), retries, wantRetries)
				}
			} else {
				requireStatus(t, got, http.StatusOK, "the successful control")
			}
			if !judged.Load() {
				t.Error("the handler selected its answer without attempting the required leader-row reconciliation")
			}
			interest, _, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			record, _ := storedReconcileKnown(t, r.c.url, s.id)
			if err != nil || len(interest.Topics) != 0 || slices.Contains(record.Topics, topic) != row.fail {
				t.Errorf("after the terminal answer row %v, record %v, error %v; stale topic permitted only after the attempted failed repair %t", interest.Topics, record.Topics, err, row.fail)
			}
			if clk.Now().After(final) {
				t.Errorf("the terminal answer exceeded final by %v", clk.Now().Sub(final))
			}
		})
	}
}
