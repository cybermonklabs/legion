//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
			clearing.known.SetRegistrationWriteFault(func(_ context.Context, target string, _ []byte) error {
				if target == s.id {
					registrationWrites.Add(1)
				}
				return nil
			})
			t.Cleanup(func() { clearing.known.SetRegistrationWriteFault(nil) })
			standing, found, err := clearing.deps.sessions.ReadEntry(testwait.Context(t), s.id)
			if err != nil || !found || standing.AdmissionToken == "" {
				t.Fatalf("read the entry of the prior principal's registration: admission %q, found %t, %v", standing.AdmissionToken, found, err)
			}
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
			if record.Title != original.Title || !slices.Equal(record.Capabilities, original.Capabilities) || record.LastSeen != original.LastSeen || record.KeyThumbprint != original.KeyThumbprint || record.ProofHash != original.ProofHash || record.Scope == nil || record.Scope.Principal() != original.Scope.Principal() || record.Scope.Registration() != standing.AdmissionToken || !slices.Equal(record.ScopeProjects(), original.ScopeProjects()) || record.ScopeRecorded() {
				t.Errorf("the principal clear changed safe head metadata: before %+v, after %+v; want the scope to name the standing entry's admission %q", original, record, standing.AdmissionToken)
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

func TestAFullRegistrationReplacesAnUnreadableChunkedRecordOnlyAtItsAdmittedRevision(t *testing.T) {
	t.Parallel()
	const (
		topicA = "notifications.team.typed-registration.requested-a"
		topicB = "notifications.team.typed-registration.requested-b"
		title  = "a full registration supplies readable metadata"
	)
	for _, row := range []struct {
		name       string
		chunked    bool
		wrongTitle bool
		superseded bool
	}{
		{name: "control_ordinary_malformed_known_value"},
		{name: "control_valid_chunked_known_record", chunked: true},
		{name: "intact_chunked_known_record_wrong_typed_title", chunked: true, wrongTitle: true},
		{name: "control_newer_record_after_unreadable_admission", chunked: true, wrongTitle: true, superseded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, url := recordSizeBus(t, 0)
			s := newCauseSession(t, "typed_chunked", topicA, topicB)
			s.body = s.body.with("title", title).with("capabilities", []string{"steer"})
			beforeRow := newCausePause(t, s.id)
			interests := &bucketWriteProbe{beforeSend: func(kind, key string) error {
				if kind != "Delete" {
					beforeRow.hold(key)
				}
				return nil
			}}
			rig := newCauseRig(t, url, true, causeRigConfig{
				storeOptions: []store.OpenOption{store.WithBucketWrap(interests.wrap)},
			})
			ctx := testwait.Context(t)
			kv, err := bus.OpenKeyValueWaiting(ctx, client.Conn, client.JS(), bus.KnownSessionBucket, testwait.UntilGiveUp(t))
			if err != nil {
				t.Fatal(err)
			}
			seed := []byte("not a known-session record")
			var seedRevision uint64
			if row.chunked {
				old := session.KnownSession{
					SessionID: s.id, Title: "the title before schema damage",
					Capabilities: []string{"steer"}, Topics: kvchunktest.Topics("typed_chunked_seed", 300),
					LastSeen: time.Now().UnixMilli(), PrincipalRecorded: true,
					Scope: session.NewKnownScope("", session.TokenProjects{}),
				}
				encode := func(topics []string) ([]byte, error) {
					record := old
					record.Topics = topics
					value, err := json.Marshal(record)
					if err != nil || !row.wrongTitle {
						return value, err
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(value, &fields); err != nil {
						return nil, err
					}
					fields["title"] = json.RawMessage("42")
					return json.Marshal(fields)
				}
				seed, err = encode(old.Topics)
				if err != nil {
					t.Fatal(err)
				}
				written, err := kvchunk.Write(ctx, kv, s.id, seed, func(room int) ([]byte, error) {
					return store.ChunkedRecordView(room, old.Topics, encode)
				}, kvchunk.Layout{}, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
					return kv.CreateWithin(ctx, s.id, value)
				}, time.Now, slog.Default(), "typed registration fixture", nil)
				if err != nil || !written.Stored || written.Layout.Chunks != 3 {
					t.Fatalf("store the three intact fixture chunks: %+v, %v", written, err)
				}
				seedRevision = written.Revision
			} else {
				seedRevision, err = kv.CreateWithin(ctx, s.id, seed)
				if err != nil {
					t.Fatal(err)
				}
			}
			before, err := kv.ReadFromLeader(ctx, s.id)
			if err != nil || before.Kind != bus.LeaderPut || before.Revision != seedRevision || kvchunk.IsManifest(before.Value) != row.chunked {
				t.Fatalf("fixture head: kind %v, revision %d, manifest %t, error %v", before.Kind, before.Revision, kvchunk.IsManifest(before.Value), err)
			}
			joined, layout, revision, err := kvchunk.Read(ctx, kv, s.id, before.Value, before.Revision)
			if err != nil || revision != seedRevision || layout.Chunked() != row.chunked || !bytes.Equal(joined, seed) {
				t.Fatalf("fixture chunks do not join with valid layout and hashes: revision %d, layout %+v, equal %t, error %v", revision, layout, bytes.Equal(joined, seed), err)
			}
			if row.chunked {
				decodeFixture := func(label string, value []byte) session.KnownSession {
					t.Helper()
					var decoded session.KnownSession
					err := json.Unmarshal(value, &decoded)
					if !row.wrongTitle {
						if err != nil {
							t.Fatalf("decode valid %s: %v", label, err)
						}
						return decoded
					}
					var fieldError *json.UnmarshalTypeError
					if !errors.As(err, &fieldError) || fieldError.Value != "number" || (fieldError.Field != "title" && !strings.HasSuffix(fieldError.Field, ".title")) {
						t.Fatalf("%s must fail only on the numeric title: %v", label, err)
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(value, &fields); err != nil || string(fields["title"]) != "42" {
						t.Fatalf("%s is not valid JSON with title:42: %v", label, err)
					}
					fields["title"] = json.RawMessage(`"the title before schema damage"`)
					repaired, err := json.Marshal(fields)
					if err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(repaired, &decoded); err != nil {
						t.Fatalf("restoring only the %s title leaves another decode failure: %v", label, err)
					}
					return decoded
				}
				whole := decodeFixture("joined body", joined)
				view := decodeFixture("manifest view", before.Value)
				if len(whole.Topics) != 301 || !slices.Equal(whole.Topics, kvchunktest.Topics("typed_chunked_seed", 300)) || !slices.Equal(view.Topics, []string{"notifications.team.typed_chunked_seed.>"}) {
					t.Fatalf("fixture topics: full %d, view %v; want 301 full topics and only the summary wildcard", len(whole.Topics), view.Topics)
				}
			}
			body := s.encoded(t, s.body)
			answers := make(chan *httptest.ResponseRecorder, 1)
			go func() { answers <- rig.send(http.MethodPost, subscribeRoute, body, nil) }()
			testwait.Receive(t, "the admitted registration before its first row write", beforeRow.reached)
			admitted, err := kv.ReadFromLeader(ctx, s.id)
			if err != nil || admitted.Revision != seedRevision || !bytes.Equal(admitted.Value, before.Value) {
				t.Fatalf("admission did not retain the seeded revision %d: %+v, %v", seedRevision, admitted, err)
			}
			var newerValue []byte
			var newerRevision uint64
			if row.superseded {
				newerValue, err = json.Marshal(session.KnownSession{
					SessionID: s.id, Title: "a newer registration owns this record",
					Topics:   []string{topicA},
					LastSeen: time.Now().UnixMilli(), Principal: "service:other-registration", PrincipalRecorded: true,
					Scope: session.NewKnownScope("service:other-registration", session.TokenProjects{Named: []string{"PRIV"}}),
				})
				if err != nil {
					t.Fatal(err)
				}
				newerRevision, err = kv.UpdateWithin(ctx, s.id, newerValue, seedRevision)
				if err != nil || newerRevision != seedRevision+1 {
					t.Fatalf("store the newer record over the exact admitted revision: revision %d, %v", newerRevision, err)
				}
			}
			beforeRow.release()
			answer := testwait.Receive(t, "the full registration answer", answers)
			after, err := kv.ReadFromLeader(ctx, s.id)
			if err != nil || after.Kind != bus.LeaderPut {
				t.Fatalf("read the final known head: kind %v, %v", after.Kind, err)
			}
			if row.superseded {
				requireStatus(t, answer, http.StatusServiceUnavailable, "the registration whose admitted record was superseded")
				if answer.Header().Get("Retry-After") != "1" || after.Revision != newerRevision || !bytes.Equal(after.Value, newerValue) {
					t.Errorf("the stale admission replaced the newer record or lost Retry-After 1: revision %d, body %s, Retry-After %q", after.Revision, after.Value, answer.Header().Get("Retry-After"))
				}
				return
			}
			requireStatus(t, answer, http.StatusOK, "the full registration over its admitted record")
			if after.Revision != seedRevision+1 {
				t.Errorf("known revision %d, want the exact replacement at %d", after.Revision, seedRevision+1)
			}
			value, _, _, err := kvchunk.Read(ctx, kv, s.id, after.Value, after.Revision)
			if err != nil {
				t.Fatal(err)
			}
			var record session.KnownSession
			if err := json.Unmarshal(value, &record); err != nil {
				t.Fatalf("the full registration left an unreadable known record: %v", err)
			}
			if !sameManifestTopics(record.Topics, []string{topicA, topicB, contracts.LegacyAgentSubject(s.id)}) {
				t.Errorf("full topics %v, want exactly both requested topics and the agent topic", record.Topics)
			}
			if record.SessionID != s.id || record.Title != title || !slices.Equal(record.Capabilities, []string{"steer"}) || record.Principal != "" || !record.PrincipalRecorded || !record.ScopeRecorded() || len(record.ScopeProjects()) != 0 {
				t.Errorf("the full registration did not store its supplied metadata and anonymous scope: %+v", record)
			}
		})
	}
}
