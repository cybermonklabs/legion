//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
			r.c.a.known.SetRegistrationWriteFault(func(_ context.Context, target string, _ []byte) error {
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

func TestTheLogOfAnUnconfirmedRegistrationSaysWhetherTheRecordMovedOrItsLeaderReadFailed(t *testing.T) {
	t.Parallel()
	const kept, unrelated, added = "notifications.team.unconfirmed-kept", "notifications.team.unconfirmed-unrelated", "notifications.team.unconfirmed-added"
	for _, row := range []struct {
		name   string
		unread error
	}{
		{"the record moved", nil},
		{"the leader read failed", natsgo.ErrTimeout},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "unconfirmed")
			var lost atomic.Bool
			known := &bucketWriteProbe{
				beforeSend: func(kind, key string) error {
					if key == s.id && kind != "Delete" && lost.CompareAndSwap(true, false) {
						return natsgo.ErrTimeout
					}
					return nil
				},
				readLeader: func(key string) error {
					if key == s.id && readBy("leaderHoldsAdmissionWithinBound") {
						return row.unread
					}
					return nil
				},
			}
			r := newReconcileRig(t, nil, known)
			r.registerOK(t, s, kept, unrelated)
			_, admitted := storedReconcileKnown(t, r.c.url, s.id)
			b := r.c.second(t, causeRigConfig{})
			body, err := json.Marshal(map[string]any{"session_id": s.id, "topics": []string{unrelated}})
			if err != nil {
				t.Fatal(err)
			}
			removal := make(chan *httptest.ResponseRecorder, 1)
			r.c.a.deps.afterRegistrationUnlock = func(string) {
				removal <- b.send(http.MethodPost, "/v1/interests/unsubscribe", string(body), nil)
				lost.Store(true)
			}
			answer := testwait.Receive(t, "the registration's answer", r.register(t, s, kept, unrelated, added))
			requireStatus(t, testwait.Receive(t, "the unsubscribe that moves the record", removal), http.StatusOK, "the unsubscribe that moves the record")
			requireStatus(t, answer, http.StatusServiceUnavailable, "the registration whose record moved")
			var refused listenerwire.APIError
			if err := json.Unmarshal(answer.Body.Bytes(), &refused); err != nil {
				t.Fatal(err)
			}
			if want := contracts.BusUnansweredPrefix + ": the listener could not confirm the admitted known-session record after this registration's row write: the record moved, or its leader read failed or ran past its bound"; refused.Code != listenerwire.CodeBusUnanswered || refused.Error != want {
				t.Errorf("the registration answers %q under the code %q, want %q under %q", refused.Error, refused.Code, want, listenerwire.CodeBusUnanswered)
			}
			_, moved := storedReconcileKnown(t, r.c.url, s.id)
			if moved <= admitted {
				t.Fatalf("the record stands at revision %d, admitted at %d, want it moved", moved, admitted)
			}
			want := fmt.Sprintf("the record moved: admitted at revision %d, the leader holds revision %d", admitted, moved)
			if row.unread != nil {
				want = "the leader read failed: " + row.unread.Error()
			}
			wantRecord(t, r.c.a.harness.logs.String(), "listener could not reconcile the known-session record's topics with the session's interest row; the registration is refused with the retryable 503",
				map[string]any{"session_id": s.id, "cause": want})
		})
	}
}

func TestARegistrationIsConfirmedOnlyByARecordOfItsWholeScope(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.whole-scope"
	for _, row := range []struct {
		name    string
		rewrite string
		refused bool
	}{
		{"a record with the registration's named projects and other refusals", "refusals", true},
		{"a record with the registration's named projects and another credential", "credential", true},
		{"control: a record with the registration's whole scope", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "whole_scope")
			r := newReconcileRig(t, nil, nil)
			r.registerOK(t, s, topic)
			requested, _ := storedReconcileKnown(t, r.c.url, s.id)
			brokerToken, recorded := requested.ScopeCredential()
			if !requested.ScopeRecorded() || !recorded {
				t.Fatalf("setup: the registration's record names no scope or credential: %+v", requested)
			}
			projects := session.TokenProjects{Named: requested.ScopeProjects(), Refused: requested.ScopeRefusedProjects()}
			switch row.rewrite {
			case "refusals":
				projects.Refused = append(projects.Refused, "PRIV")
			case "credential":
				brokerToken = !brokerToken
			}
			ctx := testwait.Context(t)
			admission, err := r.c.a.known.AdmitRegistration(ctx, s.id, requested.Principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			stored := requested
			stored.Title = "another registration's title"
			stored.Scope = session.NewKnownScope(requested.Principal, projects).WithCredential(brokerToken)
			if err := r.c.a.known.RecordRegistrationWithin(ctx, admission.WroteRow(), stored, nil); err != nil {
				t.Fatalf("record the other registration: %v", err)
			}
			err = completeRegisteredTopics(ctx, r.c.a.deps, requested, admission.WroteRow(), true, true, nil)
			switch {
			case row.refused && (err == nil || !strings.Contains(err.Error(), "does not establish this registration")):
				t.Errorf("the record %+v answered the registration of %+v with %v, want it refused as a record that does not establish it", stored.Scope, requested.Scope, err)
			case !row.refused && err != nil:
				t.Errorf("control: the record of the registration's whole scope did not confirm it: %v", err)
			}
		})
	}
}

func TestARegistrationWhoseBucketWasMadeAgainIsRefusedAsAStoreConflict(t *testing.T) {
	t.Parallel()
	const topic, made = "notifications.team.bucket-made-again", "the registration in the bucket made again"
	for _, row := range []struct {
		name    string
		follows bool
	}{
		{"on the store that admitted it, which has followed the bucket", true},
		{"on a store that was opened on the bucket made again", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "bucket_made_again")
			r := newReconcileRig(t, nil, nil)
			r.registerOK(t, s, topic)
			requested, _ := storedReconcileKnown(t, r.c.url, s.id)
			client := r.c.a.harness.client
			ctx := testwait.Context(t)
			known := openKnownSessionsOn(t, client.Conn, time.Now)
			admission, err := known.AdmitRegistration(ctx, s.id, requested.Principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
				t.Fatalf("delete the known-session bucket: %v", err)
			}
			opened := openKnownSessionsOn(t, client.Conn, time.Now)
			again, err := opened.AdmitRegistration(ctx, s.id, requested.Principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			stored := requested
			stored.Title = made
			if err := opened.RecordRegistrationWithin(ctx, again, stored, nil); err != nil {
				t.Fatalf("record the registration in the bucket made again: %v", err)
			}
			if row.follows {
				testwait.Eventually(t, "the store that admitted the registration to follow the bucket", func() bool {
					record, found := known.Get(s.id)
					return found && record.Title == made
				})
			} else {
				known = opened
			}
			err = completeRegisteredTopics(ctx, &listenerDeps{known: known, registry: r.c.a.deps.registry}, requested, admission.WroteRow(), true, true, nil)
			if code := registrationCompletionCode(ctx, err); err == nil || code != listenerwire.CodeStoreConflict {
				t.Errorf("a record of the bucket made again answers the registration with %v under the code %q, want a refusal under %q", err, code, listenerwire.CodeStoreConflict)
			}
		})
	}
}

func TestARegistrationWhoseRecordLosesEveryWriteIsRefusedAsAStoreConflict(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.record-outrun"
	s := newCauseSession(t, "record_outrun")
	r := newReconcileRig(t, nil, nil)
	r.registerOK(t, s, topic)
	requested, _ := storedReconcileKnown(t, r.c.url, s.id)
	outrun := &bucketWriteProbe{beforeSend: func(_, key string) error {
		if key != s.id {
			return nil
		}
		return natsgo.ErrKeyRevisionMismatch
	}}
	known := openKnownSessionsOn(t, r.c.a.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(outrun.wrap))
	ctx := testwait.Context(t)
	if _, err := r.c.a.harness.registry.Remove(ctx, s.id, nil, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("take the topics off the interest row: %v", err)
	}
	err := completeRegisteredTopics(ctx, &listenerDeps{known: known, registry: r.c.a.deps.registry}, requested, session.Admission{}, false, false, nil)
	if code := registrationCompletionCode(ctx, err); err == nil || code != listenerwire.CodeStoreConflict {
		t.Errorf("a record that other writers changed under every write answers the registration with %v under the code %q, want a refusal under %q", err, code, listenerwire.CodeStoreConflict)
	}
	if conflicts := outrun.conflicts.Load(); conflicts < 2 {
		t.Errorf("control: %d writes of the record lost, want every try of them", conflicts)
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

func TestAnEarlyAdmittedRegistrationCannotAcknowledgeATopicAnOlderReconcileCanRemove(t *testing.T) {
	t.Parallel()
	const (
		kept   = "notifications.team.early-admission-kept"
		topicT = "notifications.team.early-admission-t"
		titleA = "A owns the first full known-session record"
		titleB = "B re-adds T after an earlier admission"
	)
	for _, row := range []struct {
		name           string
		earlyAdmission bool
	}{
		{name: "admission_zero_with_older_reconcile_pending", earlyAdmission: true},
		{name: "control_no_older_reconcile_pending"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newReconcileRig(t, nil, nil)
			s := newCauseSession(t, "early_admission_fence")
			s.body = s.body.with("title", titleA)
			older := newCausePause(t, s.id)
			beforeBRow := newCausePause(t, s.id)
			beforeBRecord := newCausePause(t, s.id)
			interests := &bucketWriteProbe{beforeSend: func(kind, key string) error {
				if key == s.id && kind != "Delete" {
					beforeBRow.hold(key)
				}
				return nil
			}}
			var first, timedOut atomic.Bool
			first.Store(true)
			known := &bucketWriteProbe{beforeSend: func(kind, key string) error {
				if key == s.id && kind != "Delete" && first.CompareAndSwap(true, false) {
					timedOut.Store(true)
					return natsgo.ErrTimeout
				}
				return nil
			}}
			b := r.c.second(t, causeRigConfig{
				storeOptions: []store.OpenOption{store.WithBucketWrap(interests.wrap)},
				knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(known.wrap)},
			})
			// B is held before the write that decides. Admitted over no record, that is its first, which the
			// leader's read of A's record refuses unsent; over A's record, it is the retry of a write that
			// timed out before its commit.
			deciding, sent := int32(2), int64(1)
			if row.earlyAdmission {
				deciding, sent = 1, 0
			}
			var attempts atomic.Int32
			b.known.SetRegistrationWriteFault(func(_ context.Context, target string, _ []byte) error {
				if target == s.id && attempts.Add(1) == deciding {
					beforeBRecord.hold(target)
				}
				return nil
			})
			t.Cleanup(func() { b.known.SetRegistrationWriteFault(nil) })
			bodyB := s.encoded(t, s.body.with("title", titleB).with("topics", []string{kept, topicT}))
			startB := func() chan *httptest.ResponseRecorder {
				answer := make(chan *httptest.ResponseRecorder, 1)
				go func() { answer <- b.send(http.MethodPost, subscribeRoute, bodyB, nil) }()
				return answer
			}
			reached, release := r.holdRecordWrite(t, s.id, func() {
				r.reads.arm(s.id, nil, nil, func() { older.hold(s.id) })
			})
			releaseRecord := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseRecord)
			answerA := r.register(t, s, kept, topicT)
			testwait.Receive(t, "A's first known-record write before commit", reached)
			initial, _, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			if err != nil || !sameManifestTopics(initial.Topics, []string{kept, topicT, contracts.LegacyAgentSubject(s.id)}) {
				t.Fatalf("A did not commit its initial row: %+v, %v", initial, err)
			}
			if code := testwait.Receive(t, "the unsubscribe before any known record exists", r.unsubscribe(t, s, topicT)); code != http.StatusOK {
				t.Fatalf("removing T before A's known write answered %d, want 200", code)
			}
			removed, removedRevision, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			if err != nil || !sameManifestTopics(removed.Topics, []string{kept, contracts.LegacyAgentSubject(s.id)}) {
				t.Fatalf("the unsubscribe did not leave only G and the agent topic: %+v, %v", removed, err)
			}
			if _, revision := storedReconcileKnown(t, r.c.url, s.id); revision != 0 {
				t.Fatalf("a known record already exists at revision %d before A's first write", revision)
			}
			var answerB chan *httptest.ResponseRecorder
			var admittedRevision uint64
			if row.earlyAdmission {
				answerB = startB()
				testwait.Receive(t, "B after admission and before its first row write", beforeBRow.reached)
				_, admittedRevision = storedReconcileKnown(t, r.c.url, s.id)
				if admittedRevision != 0 || known.writes.Load() != 0 {
					t.Fatalf("B reached its pre-row gate at known revision %d after %d writes, want admission 0", admittedRevision, known.writes.Load())
				}
			}
			releaseRecord()
			testwait.Receive(t, "A's reconcile after its leader read of G without T", older.reached)
			owner, ownerRevision := storedReconcileKnown(t, r.c.url, s.id)
			if ownerRevision != 1 || owner.Title != titleA || !owner.PrincipalRecorded || !owner.ScopeRecorded() || !sameManifestTopics(owner.Topics, []string{kept, topicT, contracts.LegacyAgentSubject(s.id)}) {
				t.Fatalf("A does not own full known revision 1 containing G,T: revision %d, %+v", ownerRevision, owner)
			}
			standing, standingRevision := owner, ownerRevision
			var gotA *httptest.ResponseRecorder
			if !row.earlyAdmission {
				older.release()
				gotA = testwait.Receive(t, "control: A's reconcile before B is admitted", answerA)
				standing, standingRevision = storedReconcileKnown(t, r.c.url, s.id)
				if standingRevision <= ownerRevision || standing.Title != titleA || !sameManifestTopics(standing.Topics, []string{kept, contracts.LegacyAgentSubject(s.id)}) {
					t.Fatalf("control: A did not finish removing T: revision %d, %+v", standingRevision, standing)
				}
				answerB = startB()
				testwait.Receive(t, "control: B after admission and before its row write", beforeBRow.reached)
				atAdmission, revision := storedReconcileKnown(t, r.c.url, s.id)
				admittedRevision = revision
				if revision != standingRevision || !reflect.DeepEqual(atAdmission, standing) || known.writes.Load() != 0 {
					t.Fatalf("control: B was not admitted over A's completed revision %d: got %d, %+v", standingRevision, revision, atAdmission)
				}
			}
			beforeBRow.release()
			testwait.Receive(t, "B before the known-record write that decides", beforeBRecord.reached)
			readded, readdedRevision, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			beforeWrite, beforeRevision := storedReconcileKnown(t, r.c.url, s.id)
			if err != nil || readdedRevision <= removedRevision || !sameManifestTopics(readded.Topics, []string{kept, topicT, contracts.LegacyAgentSubject(s.id)}) {
				t.Fatalf("B did not re-add T before its known write: row %+v at %d, removal at %d, %v", readded, readdedRevision, removedRevision, err)
			}
			if timedOut.Load() == row.earlyAdmission || attempts.Load() != deciding || known.writes.Load() != sent || known.conflicts.Load() != 0 || beforeRevision != standingRevision || !reflect.DeepEqual(beforeWrite, standing) {
				t.Fatalf("B must reach the write that decides without changing A's record: timeout %t, attempts %d, want %d, writes %d, want %d, conflicts %d, revision %d, want %d", timedOut.Load(), attempts.Load(), deciding, known.writes.Load(), sent, known.conflicts.Load(), beforeRevision, standingRevision)
			}
			beforeBRecord.release()
			gotB := testwait.Receive(t, "B's answer before the older reconcile resumes", answerB)
			afterB, afterBRevision := storedReconcileKnown(t, r.c.url, s.id)
			older.release()
			if gotA == nil {
				gotA = testwait.Receive(t, "A's answer after its older reconcile resumes", answerA)
			}
			finalRow, _, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			finalKnown, finalRevision := storedReconcileKnown(t, r.c.url, s.id)
			if err != nil {
				t.Fatal(err)
			}
			requireStatus(t, gotA, http.StatusOK, "A's readable-row reconcile")
			if row.earlyAdmission {
				if made, writes := attempts.Load(), known.writes.Load(); made != deciding || writes != 0 {
					t.Errorf("B made %d attempts at its known record and sent %d writes, want the one that the leader's read of A's revision 1 refuses unsent", made, writes)
				}
				if afterB.SessionID != standing.SessionID || afterB.Title != titleA || !slices.Equal(afterB.Capabilities, standing.Capabilities) || afterB.Principal != standing.Principal || afterB.PrincipalRecorded != standing.PrincipalRecorded || afterB.KeyThumbprint != standing.KeyThumbprint || afterB.ProofHash != standing.ProofHash || afterB.ScopeRecorded() != standing.ScopeRecorded() || !slices.Equal(afterB.ScopeProjects(), standing.ScopeProjects()) {
					t.Errorf("B replaced the metadata of A's newer record: before %+v, after %+v", standing, afterB)
				}
			} else {
				if known.conflicts.Load() != 0 {
					t.Errorf("control: the retry over A's completed record conflicted %d times", known.conflicts.Load())
				}
				requireStatus(t, gotB, http.StatusOK, "the control with no older reconcile pending")
			}
			switch gotB.Code {
			case http.StatusOK:
				if row.earlyAdmission && afterBRevision <= standingRevision {
					t.Errorf("B answered 200 without fencing A's pending revision %d: after B revision %d", standingRevision, afterBRevision)
				}
				if !sameManifestTopics(finalRow.Topics, []string{kept, topicT, contracts.LegacyAgentSubject(s.id)}) || !sameManifestTopics(finalKnown.Topics, []string{kept, topicT, contracts.LegacyAgentSubject(s.id)}) {
					t.Errorf("B acknowledged T, but the older reconcile left row %v and known topics %v at revision %d", finalRow.Topics, finalKnown.Topics, finalRevision)
				}
			case http.StatusServiceUnavailable:
				if gotB.Header().Get("Retry-After") != "1" {
					t.Errorf("the truthful refusal carries Retry-After %q, want 1", gotB.Header().Get("Retry-After"))
				}
				if afterBRevision != standingRevision || !reflect.DeepEqual(afterB, standing) {
					t.Errorf("the refused B changed A's newer record from revision %d %+v to %d %+v", standingRevision, standing, afterBRevision, afterB)
				}
			default:
				t.Errorf("B answered %d %s, want retryable 503 or a fenced 200 whose T survives", gotB.Code, gotB.Body.String())
			}
		})
	}
}

func TestAnExpiryOnlyRevisionCannotProveAnUncertainChangedRowFencedAnOlderWriter(t *testing.T) {
	t.Parallel()
	const kept, topicT = "notifications.team.expiry-fence-kept", "notifications.team.expiry-fence-t"
	for _, mode := range []string{"precommit_timeout", "control_committed_write", "control_settled_permanent_refusal"} {
		t.Run(mode, func(t *testing.T) {
			r := newReconcileRig(t, nil, nil)
			r.c.a.relays.clearOwned(nil)
			s := newCauseSession(t, "expiry_only_post_row", kept, topicT)
			s.caller = &ciphertoken.Caller{
				Session: s.id, Service: "expiry-fence-service",
				ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"INFRA"},
			}
			body := s.encoded(t, s.body)
			requireStatus(t, r.c.a.send(http.MethodPost, subscribeRoute, body, s.caller), http.StatusOK, "the initial keyless service registration")
			original, originalRevision := storedReconcileKnown(t, r.c.url, s.id)
			if original.Principal == "" || original.Principal != s.caller.Principal() || !original.PrincipalRecorded || original.KeyThumbprint != "" || !original.ScopeRecorded() || !slices.Equal(original.ScopeProjects(), []string{"INFRA"}) {
				t.Fatalf("the fixture must use a recorded service principal, fixed projects and no key: %+v", original)
			}
			b := r.c.second(t, causeRigConfig{})
			b.relays.clearOwned(nil)
			if _, err := r.c.a.harness.registry.Remove(testwait.Context(t), s.id, []string{topicT}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
				t.Fatalf("remove T from the row before known-record reconciliation: %v", err)
			}
			removed, removedRevision, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			if err != nil || slices.Contains(removed.Topics, topicT) {
				t.Fatalf("the row still holds T before the older registration: %+v, %v", removed, err)
			}
			older, releaseOlder := r.holdRecordWrite(t, s.id, nil)
			letOlder := sync.OnceFunc(func() { close(releaseOlder) })
			t.Cleanup(letOlder)
			bodyA := s.encoded(t, s.body.with("topics", []string{kept}))
			answerA := make(chan *httptest.ResponseRecorder, 1)
			go func() { answerA <- r.c.a.send(http.MethodPost, subscribeRoute, bodyA, s.caller) }()
			testwait.Receive(t, "the older ordinary registration before its known-record CAS", older)
			atPause, pauseRevision := storedReconcileKnown(t, r.c.url, s.id)
			if pauseRevision != originalRevision || !sameManifestTopics(atPause.Topics, []string{kept, topicT, contracts.LegacyAgentSubject(s.id)}) {
				t.Fatalf("the older writer did not pause over the original full record: revision %d, %+v", pauseRevision, atPause)
			}
			expiry := r.c.second(t, causeRigConfig{})
			expiry.relays.clearOwned(nil)
			var attempts, expiryWrites atomic.Int32
			hookErrors := make(chan error, 1)
			b.known.SetRegistrationWriteFault(func(ctx context.Context, target string, _ []byte) error {
				if target != s.id {
					return nil
				}
				attempt := attempts.Add(1)
				if mode == "control_committed_write" {
					return nil
				}
				if mode == "control_settled_permanent_refusal" {
					return bus.ErrRefused
				}
				if attempt == 1 {
					return natsgo.ErrTimeout
				}
				sequence := uint64(attempt)
				if err := expiry.known.UpdateExpiry(ctx, s.id, func(record *session.KnownSession, _ uint64) error {
					record.Expiry = &session.KnownExpiry{StreamID: "expiry-fence-stream", RegisteredAfter: sequence}
					return nil
				}); err != nil {
					select {
					case hookErrors <- err:
					default:
					}
					return err
				}
				expiryWrites.Add(1)
				return nil
			})
			t.Cleanup(func() { b.known.SetRegistrationWriteFault(nil) })
			gotB := b.send(http.MethodPost, subscribeRoute, body, s.caller)
			afterB, afterBRevision := storedReconcileKnown(t, r.c.url, s.id)
			rowB, rowBRevision, rowErr := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			letOlder()
			gotA := testwait.Receive(t, "the older registration after the later registration's answer", answerA)
			if gotA.Code != http.StatusOK && (gotA.Code != http.StatusServiceUnavailable || gotA.Header().Get("Retry-After") != "1") {
				t.Errorf("the older registration answered %d %s, want 200 or retryable 503", gotA.Code, gotA.Body.String())
			}
			finalRow, _, finalErr := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			finalKnown, _ := storedReconcileKnown(t, r.c.url, s.id)
			var hookErr error
			select {
			case hookErr = <-hookErrors:
			default:
			}
			if hookErr != nil || rowErr != nil || finalErr != nil || rowBRevision <= removedRevision || !slices.Contains(rowB.Topics, topicT) || !slices.Contains(finalRow.Topics, topicT) {
				t.Fatalf("the later registration did not re-add and retain T in the row: before %d, later %d, row %v, final %v, errors %v / %v / %v", removedRevision, rowBRevision, rowB.Topics, finalRow.Topics, hookErr, rowErr, finalErr)
			}
			if afterB.Principal != original.Principal || afterB.KeyThumbprint != "" || !slices.Equal(afterB.ScopeProjects(), original.ScopeProjects()) {
				t.Errorf("the later answer changed the service identity used by the race: %+v", afterB)
			}
			switch mode {
			case "precommit_timeout":
				if attempts.Load() < 2 || expiryWrites.Load() == 0 || afterBRevision <= originalRevision || afterB.Expiry == nil || !slices.Contains(afterB.Topics, topicT) {
					t.Fatalf("the fixture did not reach newer expiry-only evidence after the precommit timeout: attempts %d, expiry writes %d, revision %d, record %+v", attempts.Load(), expiryWrites.Load(), afterBRevision, afterB)
				}
				if gotB.Code == http.StatusOK && !slices.Contains(finalKnown.Topics, topicT) {
					t.Errorf("the later 200 treated expiry-only revision %d as an ordinary-writer fence, but the older writer removed T from known topics %v", afterBRevision, finalKnown.Topics)
				}
				if gotB.Code != http.StatusOK && (gotB.Code != http.StatusServiceUnavailable || gotB.Header().Get("Retry-After") != "1") {
					t.Errorf("the uncertain registration answered %d %s with Retry-After %q, want a fenced 200 or retryable 503", gotB.Code, gotB.Body.String(), gotB.Header().Get("Retry-After"))
				}
			case "control_committed_write":
				requireStatus(t, gotB, http.StatusOK, "the later committed ordinary write")
				if !slices.Contains(finalKnown.Topics, topicT) || afterBRevision <= originalRevision {
					t.Errorf("the committed later registration failed to fence the older writer: known topics %v at revision %d", finalKnown.Topics, afterBRevision)
				}
			case "control_settled_permanent_refusal":
				requireStatus(t, gotB, http.StatusOK, "the settled permanent-refusal exception")
				if attempts.Load() != 1 || b.logCount("the record that stands names this registration's principal", s.id) == 0 {
					t.Errorf("the permanent-refusal control lost its one-attempt warning/200: attempts %d", attempts.Load())
				}
			}
		})
	}
}
