//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// claimScopeWrite is the claim route's write of the claim's scope on the claimant's known
// record. A leader read of that record made beneath it is the write's own read of the record it
// writes over, made after the claim's admission judged the record.
const claimScopeWrite = "session.(*KnownSessions).RecordClaimScopeWithin"

// readUnder answers whether function is on the calling goroutine's stack, inlined or not.
func readUnder(function string) bool {
	pcs := make([]uintptr, 128)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, function) {
			return true
		}
		if !more {
			return false
		}
	}
}

// A bound session's own claim judges its known record (refreshedClaimAdmitted), and the claim's
// scope write lands only on a record of the authority that judgement read: the admitted record's
// principal, key, key holder and recorded mark (ClaimRegistration.WithAuthority). Between the
// judgement and the scope write, each row puts a record in the claimant's place: one of another
// principal and key, on which the claim's scope must not land, and, as the control row, one of the
// judged principal and key with another scope, on which it must.
func TestAClaimsKnownScopeKeepsTheAuthorityOfTheRecordItsAdmissionJudged(t *testing.T) {
	t.Parallel()
	const (
		role           = "_.tester-claim-authority"
		otherPrincipal = "person:grace@example.com"
		otherKey       = "tester-grace-key-thumbprint"
	)
	for _, row := range []struct {
		name  string
		other bool
	}{
		{"another principal and key hold the record when the claim's scope write reads it", true},
		{"control: the judged principal and key hold the record when the claim's scope write reads it", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			token := rig.personToken(privOwner, "PUB")
			if registered := rig.call(t, http.MethodPost, token, subscribeRoute, consumerRegistration(privOwner, "epoch-1", "notifications.team.tester-authority")); registered.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the claimant's registration answered %d %s", registered.Code, strings.TrimSpace(registered.Body.String()))
			}
			ctx := testwait.Context(t)

			kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatalf("UNKNOWN: open the known-session bucket: %v", err)
			}
			stored, err := kv.Get(privOwner)
			if err != nil {
				t.Fatalf("UNKNOWN: read the claimant's known record: %v", err)
			}
			if kvchunk.IsManifest(stored.Value()) {
				t.Fatal("UNKNOWN: the claimant's known record is stored in chunks; the row puts a record held in one value in its place")
			}
			var judged session.KnownSession
			if err := json.Unmarshal(stored.Value(), &judged); err != nil {
				t.Fatalf("UNKNOWN: decode the claimant's known record: %v", err)
			}
			if !judged.PrincipalRecorded || judged.Principal == "" || judged.KeyThumbprint == "" || judged.Principal == otherPrincipal || judged.KeyThumbprint == otherKey {
				t.Fatalf("UNKNOWN: the claimant's known record names principal %q (recorded %t) and key %q; the row needs the claimant's own recorded principal and key on the record the claim judges",
					judged.Principal, judged.PrincipalRecorded, judged.KeyThumbprint)
			}

			replacement := judged
			replacement.LastSeen = time.Now().UnixMilli()
			if row.other {
				replacement.Principal, replacement.KeyThumbprint = otherPrincipal, otherKey
				replacement.KeyPrincipal, replacement.KeyPrincipalThumbprint, replacement.ProofHash = "", "", ""
			}
			replacement.Scope = session.NewKnownScope(replacement.Principal, session.TokenProjects{Named: []string{"OPEN"}}).WithCredential(true)
			value, err := json.Marshal(replacement)
			if err != nil {
				t.Fatalf("UNKNOWN: encode the record put in the claimant's place: %v", err)
			}

			reads := &knownLeaderReads{}
			rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
			reads.open(t, rig.url)
			rig.rebuildRoutes()
			var once atomic.Bool
			placed := make(chan error, 1)
			reads.arm(privOwner, func(context.Context, int) error {
				if readUnder(claimScopeWrite) && once.CompareAndSwap(false, true) {
					_, err := kv.Put(privOwner, value)
					placed <- err
				}
				return nil
			}, nil)
			answer := rig.claimAs(t, token, privOwner, role)
			reads.disarm()
			select {
			case err := <-placed:
				if err != nil {
					t.Fatalf("UNKNOWN: put the record in the claimant's place when the claim's scope write read it: %v", err)
				}
			default:
				t.Fatalf("UNKNOWN: the claim answered %d %s, and no scope write of the claim read the known record of %s; the row puts its record in place at that read",
					answer.Code, strings.TrimSpace(answer.Body.String()), privOwner)
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the claim answered %d %s; the row needs a claim that lands", answer.Code, strings.TrimSpace(answer.Body.String()))
			}
			entry, found, err := rig.deps.sessions.StoredByWriter(ctx, privOwner)
			if err != nil || !found || entry.AdmissionToken == "" {
				t.Fatalf("UNKNOWN: the claimant's entry after the claim is %+v (found %t, %v); the row needs it under an admission token", entry, found, err)
			}
			after, found, err := rig.deps.known.Read(ctx, privOwner)
			if err != nil || !found {
				t.Fatalf("UNKNOWN: read the claimant's known record after the claim: found %t, %v", found, err)
			}
			registration := ""
			if after.Scope != nil {
				registration = after.Scope.Registration()
			}

			if row.other {
				if after.Principal != otherPrincipal || after.KeyThumbprint != otherKey || !slices.Equal(after.ScopeProjects(), []string{"OPEN"}) {
					t.Errorf("the claim judged the record of %s (key %s), and its scope write changed the record of %s (key %s) that took its place before the write: the record names %q, key %q, projects %v, registration %q; want %q, %q, [OPEN] as the other registration left it",
						judged.Principal, judged.KeyThumbprint, otherPrincipal, otherKey, after.Principal, after.KeyThumbprint, after.ScopeProjects(), registration, otherPrincipal, otherKey)
				}
				return
			}
			if after.Principal != judged.Principal || after.KeyThumbprint != judged.KeyThumbprint || !after.ScopeRecorded() || !slices.Equal(after.ScopeProjects(), []string{"PUB"}) || registration != entry.AdmissionToken {
				t.Errorf("the claim judged the record of %s (key %s), and a record of the same principal and key stood at its scope write: the record names %q, key %q, projects %v (recorded %t), registration %q; want the claim's scope [PUB] under its registration %q",
					judged.Principal, judged.KeyThumbprint, after.Principal, after.KeyThumbprint, after.ScopeProjects(), after.ScopeRecorded(), registration, entry.AdmissionToken)
			}
		})
	}
}

// TestAHeartbeatGivesTheRecordTheTopicThatTheSessionStillFollows: a role claim with a token for INFRA is
// about to write the scope of a session that follows two topics, and a newer registration has stored its
// entry. The claim's write lands, and the session unsubscribes from one topic before the claim looks at the
// entry again. The record then has the registration's scope and no topic, whether the answer to the claim's
// write came or not. A registration of PRIV with a broker token has a key, so it writes the record itself:
// it loses that write to the claim and is answered 503. One with the hosts' shared login has none. It was
// admitted before the claim was recorded on the entry, finds the record right, leaves it and is answered
// 200. The session's next request takes the full path, and the record holds the row's topics.
func TestAHeartbeatGivesTheRecordTheTopicThatTheSessionStillFollows(t *testing.T) {
	t.Parallel()
	const kept, left = "notifications.team.one", "notifications.team.two"
	for _, row := range []struct{ keyed, lost bool }{{true, false}, {true, true}, {false, false}, {false, true}} {
		t.Run(fmt.Sprintf("a registration with a key %t, the answer to the claim's write is lost %t", row.keyed, row.lost), func(t *testing.T) {
			t.Parallel()
			projects, newerStatus := []string{"PRIV"}, http.StatusServiceUnavailable
			if !row.keyed {
				projects, newerStatus = nil, http.StatusOK
			}
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			var armed, entryHeld, landed, answered atomic.Bool
			var writes atomic.Int64
			var unsubscribe atomic.Pointer[httptest.ResponseRecorder]
			newer := make(chan *httptest.ResponseRecorder, 1)
			underWay, released := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			defer release()
			hold := func() {
				close(underWay)
				<-released
			}
			entries, records := &bucketWriteProbe{}, &bucketWriteProbe{}
			c.openBuckets(t, func(kv bus.KeyValue) bus.KeyValue { return kv }, entries.wrap, records.wrap)
			call := func(path, body string) *httptest.ResponseRecorder {
				if row.keyed {
					return c.rig.call(t, http.MethodPost, c.token("PRIV"), path, body)
				}
				recorder := httptest.NewRecorder()
				c.rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
				return recorder
			}
			registers := func(topics ...string) *httptest.ResponseRecorder {
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				return call("/v1/interests/subscribe", consumerRegistration(accessSession, "epoch-1", topics...))
			}
			startNewer := func() {
				go func() { newer <- registers(kept) }()
				select {
				case <-underWay:
				case answer := <-newer:
					newer <- answer
				}
			}
			topics := func() (followed, record []string) {
				t.Helper()
				interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
				if err != nil {
					t.Fatalf("read the session's row: %v", err)
				}
				known, found, err := c.rig.deps.known.Read(testwait.Context(t), accessSession)
				if err != nil || !found || !slices.Equal(known.ScopeProjects(), projects) {
					t.Fatalf("the known-session record names %v (found %t, %v), want %v", known.ScopeProjects(), found, err, projects)
				}
				return slices.Sorted(slices.Values(interest.Topics)), slices.Sorted(slices.Values(known.Topics))
			}
			entries.set(func() {
				entries.beforeSend = func(_, key string) error {
					if !row.keyed && key == accessSession && armed.Load() && entryHeld.CompareAndSwap(false, true) {
						hold()
					}
					return nil
				}
			})
			records.set(func() {
				records.beforeSend = func(_, key string) error {
					if key != accessSession || !armed.Load() {
						return nil
					}
					switch write := writes.Add(1); {
					case write == 1 && row.keyed:
						startNewer()
					case write == 1:
						release()
						newer <- <-newer
					case write == 2 && row.keyed:
						hold()
					}
					return nil
				}
				records.answer = func(write observedBucketWrite) error {
					if row.lost && write.key == accessSession && armed.Load() && answered.CompareAndSwap(false, true) {
						return bus.ErrRequestLostWithConnection
					}
					return nil
				}
				records.after = func(write observedBucketWrite) {
					if write.key == accessSession && armed.Load() && landed.CompareAndSwap(false, true) {
						unsubscribe.Store(call("/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, accessSession, left)))
					}
				}
			})
			requireStatus(t, registers(kept, left), http.StatusOK, "setup: the session's first registration")
			requireStatus(t, call("/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"_.late-claim"}`, accessSession)), http.StatusOK, "setup: the session's own role claim")
			requireStatus(t, registers(kept, left), http.StatusOK, "setup: the session's second registration")
			if followed, record := topics(); !slices.Contains(followed, kept) || !slices.Contains(followed, left) || !slices.Equal(record, followed) {
				t.Fatalf("setup: the row holds topics %v and the record %v, want both topics on both", followed, record)
			}

			armed.Store(true)
			if !row.keyed {
				startNewer()
			}
			answer := c.rig.call(t, http.MethodPost, c.token("INFRA"), "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"_.late-claim"}`, accessSession))
			requireStatus(t, answer, http.StatusOK, "setup: the late role claim")
			release()
			if unsubscribe.Load() == nil || answered.Load() != row.lost {
				t.Fatalf("setup: the session unsubscribed %t, and an answer was lost %t", unsubscribe.Load() != nil, answered.Load())
			}
			requireStatus(t, unsubscribe.Load(), http.StatusOK, "setup: the unsubscribe")
			requireStatus(t, <-newer, newerStatus, "setup: the newer registration")
			followed, record := topics()
			if !slices.Contains(followed, kept) || slices.Contains(followed, left) {
				t.Fatalf("setup: after the unsubscribe the row holds topics %v, want %s and not %s", followed, kept, left)
			}
			if len(record) != 0 {
				t.Fatalf("after the claim the record holds topics %v, want none", record)
			}

			_, before := c.rig.deps.consumers.registrations.get(accessSession)
			requireStatus(t, registers(kept), http.StatusOK, "the session's next request")
			if _, after := c.rig.deps.consumers.registrations.get(accessSession); after == before {
				t.Fatal("the heartbeat took the unchanged path, want the full one")
			}
			if followed, record = topics(); !slices.Contains(followed, kept) || slices.Contains(followed, left) || !slices.Equal(record, followed) {
				t.Errorf("after the heartbeat the row holds topics %v and the record %v, want %s and not %s on both", followed, record, kept, left)
			}
		})
	}
}
