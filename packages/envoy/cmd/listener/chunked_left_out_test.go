package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAChunkedRecordKeepsNoTopicTheFilterLeavesOut(t *testing.T) {
	t.Parallel()
	const (
		fourth   = "*.team.chunked"
		matched  = "notifications.team.chunked"
		covering = "notifications.team.counted.>"
		counted  = "notifications.team.counted.k-0"
	)
	for _, tc := range []struct {
		name       string
		sessionID  string
		tokenBytes int
		pastMax    bool
	}{
		{"a record past the max payload, stored in chunks", "ses_chunked_left_out", recordTestLongToken, true},
		{"control: a record under the max payload", "ses_whole_left_out", recordTestShortToken, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, url := recordSizeBus(t, 0)
			wide := wideTopics(recordTestTopicCount, tc.tokenBytes, "legion-controller")
			wide = wide[:len(wide)-1]
			topics := append(slices.Clone(wide), covering, fourth)
			if size, maxPayload := len(mustJSON(t, topics)), int(client.Conn.MaxPayload()); (size > maxPayload) != tc.pastMax {
				t.Fatalf("UNKNOWN: the topics take %d bytes as JSON against the server's max payload of %d bytes: the case wants past it %v", size, maxPayload, tc.pastMax)
			}

			rig := newRecipientRigOn(t, client, url)
			rig.stillClock()
			rig.register(t, recipientSender, []string{counted})
			encoded, err := json.Marshal(map[string]any{
				"session_id":      tc.sessionID,
				"self_subscribed": true,
				"title":           "a wide session",
				"topics":          topics,
				"delivery":        map[string]any{"consumer": true, "epoch": "epoch-" + tc.sessionID},
			})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(encoded))
			answered := routeAnswer(t, rig.mux.ServeHTTP, request)
			recorder := testwait.Receive(t, "the registration of "+tc.sessionID+" to answer with the routes' clock unmoved", answered)
			if recorder.Code != http.StatusOK {
				t.Fatalf("the registration of %s was answered %d, want 200: %s", tc.sessionID, recorder.Code, recorder.Body.String())
			}
			var answer listenerwire.SubscribeResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode the registration's answer: %v", err)
			}
			if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.HasPrefix(warning, fourth+" was not registered") }) {
				t.Errorf("the answer's warnings %q name no %s as not registered", answer.Warnings, fourth)
			}

			row, _, err := rig.harness.registry.RefreshAt(testwait.Context(t), tc.sessionID)
			if err != nil {
				t.Fatalf("read %s's interest row from the bucket: %v", tc.sessionID, err)
			}
			if rowBytes, maxPayload := len(mustJSON(t, row)), int(client.Conn.MaxPayload()); (rowBytes > maxPayload) != tc.pastMax {
				t.Fatalf("UNKNOWN: the stored row takes %d bytes against the max payload of %d: the case wants past it %v", rowBytes, maxPayload, tc.pastMax)
			}
			var record []string
			testwait.Eventually(t, "the known-session store to hold "+tc.sessionID+"'s record", func() bool {
				known, ok := rig.known.Get(tc.sessionID)
				record = known.Topics
				return ok && slices.Contains(known.Topics, wide[1])
			})
			if slices.Contains(row.Topics, fourth) {
				t.Errorf("the interest row holds %s", fourth)
			}
			if slices.Contains(record, fourth) {
				t.Errorf("the known-session record holds %s", fourth)
			}
			for _, kept := range wide {
				if !slices.Contains(row.Topics, kept) {
					t.Fatalf("the interest row lacks %s, one of the %d wide topics registered", kept, len(wide))
				}
			}

			assertCounts(t, rig.publish(t, matched, "fourth-"+tc.sessionID), 0, 0)
			assertCounts(t, rig.publish(t, counted, "counted-"+tc.sessionID), 1, 1)
		})
	}
}

const synthesizedManifestTopic = "notifications.team.f.>"

func synthesizedManifestTopics() []string {
	topics := []string{"notifications.team.f.*.a", "notifications.team.f.b.*"}
	for i := range 300 {
		topics = append(topics, fmt.Sprintf("notifications.team.f.z%04d-%s", i, strings.Repeat("x", 270)))
	}
	return topics
}

func sameManifestTopics(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func fullManifestRecord(t *testing.T, client *bus.Client, sessionID string) (session.KnownSession, uint64, kvchunk.Layout) {
	t.Helper()
	ctx := testwait.Context(t)
	kv, err := bus.OpenKeyValueWaiting(ctx, client.Conn, client.JS(), bus.KnownSessionBucket, testwait.UntilGiveUp(t))
	if err != nil {
		t.Fatal(err)
	}
	head, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil || head.Kind != bus.LeaderPut {
		t.Fatalf("read the real known-session head: kind %v, %v", head.Kind, err)
	}
	value, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, head.Value, head.Revision)
	if err != nil {
		t.Fatalf("read the actual full known-session record: %v", err)
	}
	var record session.KnownSession
	if err := json.Unmarshal(value, &record); err != nil {
		t.Fatal(err)
	}
	return record, revision, layout
}

func TestAFullRegistrationNeverMistakesASynthesizedManifestWildcardForItsTopics(t *testing.T) {
	t.Parallel()
	for _, failEntry := range []bool{true, false} {
		t.Run(fmt.Sprintf("the_interrupted_registration_entry_fails_%t", failEntry), func(t *testing.T) {
			t.Parallel()
			client, url := recordSizeBus(t, 0)
			c := newCauseCaseOn(t, url, causeRigConfig{})
			s := newCauseSession(t, "manifest_admission", synthesizedManifestTopics()...)
			s.body = s.body.with("capabilities", []string{"steer"})
			requireStatus(t, c.a.send(http.MethodPost, subscribeRoute, s.encoded(t, s.body), nil), http.StatusOK, "the wide full registration")
			original, _, layout := fullManifestRecord(t, client, s.id)
			wantWide := append(synthesizedManifestTopics(), contracts.LegacyAgentSubject(s.id))
			if !layout.Chunked() || layout.Chunks < 2 || !sameManifestTopics(original.Topics, wantWide) || slices.Contains(original.Topics, synthesizedManifestTopic) {
				t.Fatalf("the fixture did not store actual wide chunks without the synthesized topic: %d topics, layout %+v", len(original.Topics), layout)
			}
			head, err := openKnownBucket(t, url).Get(s.id)
			if err != nil {
				t.Fatal(err)
			}
			var summary session.KnownSession
			if err := json.Unmarshal(head.Value(), &summary); err != nil {
				t.Fatal(err)
			}
			reduced := []string{synthesizedManifestTopic, contracts.LegacyAgentSubject(s.id)}
			if !kvchunk.IsManifest(head.Value()) || !sameManifestTopics(summary.Topics, reduced) {
				t.Fatalf("the real encoder did not synthesize the reduced wildcard: %v", summary.Topics)
			}
			entryFault := &causeWriteFault{}
			planter := c.second(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(entryFault.wrap)}})
			if err := openInterestBucket(t, url).Delete(s.id); err != nil {
				t.Fatal(err)
			}
			for _, rig := range []*causeRig{c.a, planter} {
				testwait.Eventually(t, "the interest cache to observe the lost row", func() bool {
					_, found := rig.harness.registry.CachedInterest(s.id)
					return !found
				})
			}
			if failEntry {
				entryFault.arm(s.id, fmt.Errorf("the entry after the reduced row is refused: %w", bus.ErrRefused))
			}
			s.body = s.body.with("topics", []string{synthesizedManifestTopic})
			planted := planter.send(http.MethodPost, subscribeRoute, s.encoded(t, s.body), nil)
			wantStatus := http.StatusOK
			if failEntry {
				wantStatus = http.StatusBadRequest
			}
			requireStatus(t, planted, wantStatus, "the interrupted reduced registration")
			if failEntry && entryFault.takenCount() != 1 {
				t.Fatal("the entry fault did not run after the reduced row committed")
			}
			interest, rowRevision, err := planter.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			if err != nil || !sameManifestTopics(interest.Topics, reduced) {
				t.Fatalf("the interrupted registration left row %v, %v", interest.Topics, err)
			}
			fresh := c.second(t, causeRigConfig{})
			fullBefore, unchangedBefore := fresh.registrations(t)
			got := fresh.send(http.MethodPost, subscribeRoute, s.encoded(t, s.body), nil)
			requireStatus(t, got, http.StatusOK, "the fresh full reduced registration")
			fullAfter, unchangedAfter := fresh.registrations(t)
			if fullAfter-fullBefore != 1 || unchangedAfter != unchangedBefore {
				t.Errorf("the fresh listener took full %d, unchanged %d paths; want the full path", fullAfter-fullBefore, unchangedAfter-unchangedBefore)
			}
			afterRow, afterRevision, err := fresh.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			if err != nil || afterRevision != rowRevision || !sameManifestTopics(afterRow.Topics, reduced) {
				t.Errorf("the already matching row changed from %d to %d, topics %v, %v", rowRevision, afterRevision, afterRow.Topics, err)
			}
			record, _, _ := fullManifestRecord(t, client, s.id)
			if !sameManifestTopics(record.Topics, reduced) {
				t.Errorf("the 200 registration left actual full known topics %v, want the requested wildcard and agent topic %v", record.Topics, reduced)
			}
			if record.Title != original.Title || !slices.Equal(record.Capabilities, original.Capabilities) || record.Principal != original.Principal || !record.PrincipalRecorded || !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), original.ScopeProjects()) {
				t.Errorf("the full registration changed unrelated fields: before %+v, after %+v", original, record)
			}
		})
	}
}

func TestAPrincipalClearNeverPromotesASynthesizedManifestWildcard(t *testing.T) {
	t.Parallel()
	for _, damaged := range []bool{true, false} {
		t.Run(fmt.Sprintf("the_clearing_listener_reads_damaged_chunks_%t", damaged), func(t *testing.T) {
			t.Parallel()
			client, url := recordSizeBus(t, 0)
			c := newCauseCaseOn(t, url, causeRigConfig{})
			s := newCauseSession(t, "manifest_clear", synthesizedManifestTopics()...)
			s.body = s.body.with("capabilities", []string{"steer"})
			prior := ciphertoken.Caller{Session: s.id, Person: "prior@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"PUB"}}
			next := prior
			next.Person = "next@example.com"
			requireStatus(t, c.a.send(http.MethodPost, subscribeRoute, s.encoded(t, s.body), &prior), http.StatusOK, "the prior principal's wide registration")
			original, originalRevision, layout := fullManifestRecord(t, client, s.id)
			if !layout.Chunked() || layout.Chunks < 2 || slices.Contains(original.Topics, synthesizedManifestTopic) {
				t.Fatalf("the fixture lacks real chunks without the synthesized wildcard: %+v", layout)
			}
			if damaged {
				keys := layout.Keys()
				if err := openKnownBucket(t, url).Delete(keys[len(keys)/2]); err != nil {
					t.Fatal(err)
				}
			}
			entryFault := &causeWriteFault{}
			clearing := c.second(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(entryFault.wrap)}})
			if err := clearing.known.WaitForCacheReady(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			if damaged {
				if copied, found := clearing.known.Get(s.id); found {
					t.Fatalf("the damaged record unexpectedly has a verified full copy: %d topics", len(copied.Topics))
				}
			}
			var registrationWrites atomic.Int32
			clearing.known.SetRegistrationWriteFault(func(_ context.Context, target string) error {
				if target == s.id {
					registrationWrites.Add(1)
				}
				return nil
			})
			t.Cleanup(func() { clearing.known.SetRegistrationWriteFault(nil) })
			entryFault.arm(s.id, fmt.Errorf("the new principal's entry is refused after its admission: %w", bus.ErrRefused))
			body := s.body.with("title", "the new registration never recorded").with("capabilities", []string{"not-recorded"})
			got := clearing.send(http.MethodPost, subscribeRoute, s.encoded(t, body), &next)
			requireStatus(t, got, http.StatusBadRequest, "the registration refused after the principal clear")
			if entryFault.takenCount() != 1 || registrationWrites.Load() != 0 {
				t.Fatalf("the fixture did not stop at its entry refusal: entry refusals %d, registration writes %d", entryFault.takenCount(), registrationWrites.Load())
			}
			record, revision, _ := fullManifestRecord(t, client, s.id)
			if revision <= originalRevision || record.Principal != "" || record.PrincipalRecorded {
				t.Fatalf("the admission did not clear the old principal: revision %d -> %d, %+v", originalRevision, revision, record)
			}
			if record.Title != original.Title || !slices.Equal(record.Capabilities, original.Capabilities) || record.LastSeen != original.LastSeen || record.KeyThumbprint != original.KeyThumbprint || record.ProofHash != original.ProofHash || record.Scope == nil || record.Scope.Principal() != original.Scope.Principal() || record.Scope.Registration() != original.Scope.Registration() || !slices.Equal(record.ScopeProjects(), original.ScopeProjects()) || record.ScopeRecorded() {
				t.Errorf("the principal clear changed safe head metadata: before %+v, after %+v", original, record)
			}
			if damaged && len(record.Topics) != 0 {
				t.Errorf("the damaged clear promoted unverified summary topics %v; want none", record.Topics)
			}
			if !damaged && !sameManifestTopics(record.Topics, original.Topics) {
				t.Errorf("the intact full-read control kept %d topics, want %d", len(record.Topics), len(original.Topics))
			}
			if slices.Contains(record.Topics, synthesizedManifestTopic) {
				t.Error("the principal clear made a synthesized wildcard an ordinary readable topic")
			}
		})
	}
}
