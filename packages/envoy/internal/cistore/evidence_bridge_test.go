package cistore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rewriteAsEarlierRelease drops the fields an earlier writer did not know. The CAS and cache
// fence keep a following listener step from observing either an intervening or an earlier write.
func rewriteAsEarlierRelease(t *testing.T, s *Store) {
	t.Helper()
	kv := s.watcher.KV().WatchHandle()
	entry, err := kv.Get(testnats.Context(t), verifyRecordKey)
	if err != nil {
		t.Fatalf("read the record to rewrite: %v", err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Fatalf("decode the record to rewrite: %v", err)
	}
	var checks map[string]map[string]json.RawMessage
	if err := json.Unmarshal(wire["checks"], &checks); err != nil {
		t.Fatalf("decode the checks to rewrite: %v", err)
	}
	for _, check := range checks {
		delete(check, "app_id")
		delete(check, "merge_window")
	}
	wire["checks"], err = json.Marshal(checks)
	if err != nil {
		t.Fatalf("encode the rewritten checks: %v", err)
	}
	if raw, ok := wire["claim"]; ok {
		var claim map[string]json.RawMessage
		if err := json.Unmarshal(raw, &claim); err != nil {
			t.Fatalf("decode the claim to rewrite: %v", err)
		}
		delete(claim, "id")
		wire["claim"], err = json.Marshal(claim)
		if err != nil {
			t.Fatalf("encode the rewritten claim: %v", err)
		}
	}
	delete(wire, "settled_hash")
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("encode the rewritten record: %v", err)
	}
	revision, err := kv.Update(testnats.Context(t), verifyRecordKey, raw, entry.Revision())
	if err != nil {
		t.Fatalf("rewrite the record as the earlier release: %v", err)
	}
	waitRecordFieldsRevision(t, s, revision)
}

// mainBuildHead is the head every record of testdata/main-build is of (its capture.txt,
// "Identities"), and mainBuildStart the moment the capture's fake clock stood at, which every
// moment main stamped on those records reads.
var (
	mainBuildHead  = head{"acme", "widgets", "7", "0123456789abcdef0123456789abcdef01234567"}
	mainBuildStart = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
)

// The GitHub objects testdata/main-build/capture.txt's capture test mapped into main's
// observations, copied from its source there (captureBuildRun, captureLintRun, captureNoAppRun,
// captureInProgressSuite, captureWaitingSuite and captureLegacyStatus), each unchanged.
const (
	mainBuildBuildRun = `{"id": 4001, "name": "build", "head_sha": "0123456789abcdef0123456789abcdef01234567",
		"status": "completed", "conclusion": "success", "started_at": "2026-12-01T09:50:00Z", "completed_at": "2026-12-01T09:55:00Z",
		"html_url": "https://github.com/acme/widgets/actions/runs/9001/job/4001", "app": {"id": 15368, "slug": "github-actions"}}`
	mainBuildLintRun = `{"id": 4002, "name": "lint", "head_sha": "0123456789abcdef0123456789abcdef01234567",
		"status": "completed", "conclusion": "failure", "started_at": "2026-12-01T09:51:00Z", "completed_at": "2026-12-01T09:56:00Z",
		"html_url": "https://github.com/acme/widgets/runs/4002", "app": {"id": 57789, "slug": "other-app"}}`
	mainBuildSkippedLintRun = `{"id": 4004, "name": "lint", "head_sha": "0123456789abcdef0123456789abcdef01234567",
		"status": "completed", "conclusion": "skipped", "started_at": "2026-12-01T09:51:00Z", "completed_at": "2026-12-01T09:57:00Z",
		"html_url": "https://github.com/acme/widgets/runs/4004", "app": {"id": 57789, "slug": "other-app"}}`
	mainBuildNoAppRun = `{"id": 4003, "name": "build", "head_sha": "0123456789abcdef0123456789abcdef01234567",
		"status": "completed", "conclusion": "success", "started_at": "2026-12-01T09:50:00Z", "completed_at": "2026-12-01T09:55:00Z",
		"html_url": "https://github.com/acme/widgets/runs/4003"}`
	mainBuildInProgressSuite = `{"id": 5001, "head_sha": "0123456789abcdef0123456789abcdef01234567", "head_branch": "feature",
		"status": "in_progress", "conclusion": null, "updated_at": "2026-12-01T09:51:00Z",
		"pull_requests": [{"number": 7}], "app": {"id": 15368, "slug": "github-actions"}}`
	mainBuildWaitingSuite = `{"id": 5002, "head_sha": "0123456789abcdef0123456789abcdef01234567", "head_branch": "feature",
		"status": "completed", "conclusion": "action_required", "updated_at": "2026-12-01T09:52:00Z",
		"pull_requests": [], "app": {"id": 15368, "slug": "github-actions"}}`
	mainBuildLegacyStatus = `{"context": "ci/legacy", "state": "success", "created_at": "2026-12-01T09:53:00Z",
		"target_url": "https://ci.example.com/acme/widgets/7", "description": "legacy CI passed"}`
)

// bridgeRig is this build's listener store and Dispatch writer of one isolated account's CI bucket
// and evidence bucket, both stamping on fake, which stands at mainBuildStart until a row moves it.
type bridgeRig struct {
	conn     *natsgo.Conn
	js       jetstream.JetStream
	store    *Store
	writer   *Writer
	evidence jetstream.KeyValue
	handle   bus.KeyValue
	fake     *clocktest.Fake
}

func newBridgeRig(t *testing.T) *bridgeRig {
	t.Helper()
	conn, closeConn := connectNATS(t)
	t.Cleanup(closeConn)
	js, kv, handle := evidenceBucket(t, conn)
	fake := clocktest.New(mainBuildStart)
	return &bridgeRig{
		conn: conn, js: js, evidence: kv, handle: handle, fake: fake,
		store:  openStore(t, conn, WithEvidenceBucket(handle), WithClock(stampsOn(t, fake))),
		writer: dispatchWriter(t, conn, WithWriterEvidenceBucket(handle), WithWriterClock(stampsOn(t, fake))),
	}
}

// verifyingStore is another listener's store of the rig's buckets with ENVOY_CI_VERIFY on, stamping
// on the rig's fake, as openVerifyingStore opens one.
func (r *bridgeRig) verifyingStore(t *testing.T) *Store {
	t.Helper()
	return openStore(t, r.conn, WithEvidenceBucket(r.handle), WithTTL(time.Hour), WithVerify(true), WithClock(stampsOn(t, r.fake)))
}

// mainFold is a listener of the build before on the rig's CI bucket: a store with no evidence
// bucket whose every write reads the record as main's State reads it, with no ext, and stores it
// as main's does, with no ext at schema 1. Main's State has no Ext, so main's transitions see
// neither the publishing mark nor the other runs this build keeps there: stripExt takes ext off the
// stored record just before each write's compare-and-swap (casHook), which then loses, and the
// write applies again to the record without it. A write that changes nothing leaves the record as
// it is, as main's does. Its folds (applyCheckRun, recordSuite and recordStatus) are this build's
// for a store with no evidence bucket. They store what main's store, and differ in two answers: a
// commit status in a state that has not ended is no change and no error, where main's recordStatus
// answers an error, and a workflow run's event alone, which main never maps, is no change.
func (r *bridgeRig) mainFold(t *testing.T) *Store {
	t.Helper()
	s := openStore(t, r.conn, WithClock(stampsOn(t, r.fake)))
	s.casHook = func(key string) { stripExt(t, s, key) }
	return s
}

// stripExt takes ext off key's record as s's bucket stores it, at schema 1, as main's State reads
// the record and main's write stores it. A record that holds no ext, or none at all, is left as it
// is, and a write that lands first leaves the record to the hook's next call, which the write's
// retry makes.
func stripExt(t *testing.T, s *Store, key string) {
	kv := s.watcher.KV().Legacy()
	entry, err := kv.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return
	}
	if err != nil {
		t.Errorf("read %s to take its ext off: %v", key, err)
		return
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Errorf("decode %s to take its ext off: %v", key, err)
		return
	}
	if _, ok := wire["ext"]; !ok {
		return
	}
	delete(wire, "ext")
	wire["schema"] = json.RawMessage("1")
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Errorf("encode %s without its ext: %v", key, err)
		return
	}
	if _, err := kv.Update(key, raw, entry.Revision()); err != nil && !bus.IsCASConflict(err) {
		t.Errorf("take the ext off %s: %v", key, err)
	}
}

// expireEvidence removes every value of the evidence bucket with no marker left, as the bucket's
// backstop removes an expired head's values: the head's evidence record is gone.
func (r *bridgeRig) expireEvidence(t *testing.T) {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), "KV_"+cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(t.Context(), jetstream.WithPurgeSubject("$KV."+cievidence.EvidenceBucketName+".>")); err != nil {
		t.Fatal(err)
	}
}

// mainBuildFile is testdata/main-build/name, the bytes main stored or published, without the one
// newline capture.txt says each file ends with.
func mainBuildFile(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/main-build/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSuffix(raw, []byte("\n"))
}

// mainBuildStatePaths is testdata/main-build/state-fields.txt: the json path of every field of
// main's State and of each struct it holds.
func mainBuildStatePaths(t *testing.T) []string {
	t.Helper()
	return strings.Split(strings.TrimSpace(string(mainBuildFile(t, "state-fields.txt"))), "\n")
}

// mainBuildRun is the check run or check suite raw of the capture as this build maps it.
func mainBuildRun(t *testing.T, kind, raw string) contracts.CIObservation {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(raw), &object); err != nil {
		t.Fatal(err)
	}
	h := mainBuildHead
	o, ok := contracts.GithubCIObservation(kind, object, h.owner, h.repo, h.number)
	if !ok {
		t.Fatalf("no observation of %s", raw)
	}
	return o
}

func mainBuildStatus(t *testing.T, raw string) contracts.StatusObservation {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(raw), &object); err != nil {
		t.Fatal(err)
	}
	h := mainBuildHead
	o, ok := contracts.GithubStatusObservation(object, h.owner, h.repo, h.number, h.sha)
	if !ok {
		t.Fatalf("no status of %s", raw)
	}
	return o
}

// putRaw stores raw at key as the build before stored it, and waits until s's copy holds it.
func putRaw(t *testing.T, s *Store, key string, raw []byte) {
	t.Helper()
	revision, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), key, raw)
	if err != nil {
		t.Fatal(err)
	}
	cachedAt(t, s, key, revision)
}

// cachedAt waits until s's copy holds key at revision or later.
func cachedAt(t *testing.T, s *Store, key string, revision uint64) {
	t.Helper()
	testwait.Until(t, "the copy to hold "+key, func() (cachedRecord, bool) {
		row, ok := s.cached(key)
		return row, ok && row.Revision >= revision
	})
}

// storedRaw is key's record as the bucket holds it, its bytes, decoded wire and revision.
func storedRaw(t *testing.T, s *Store, key string) ([]byte, map[string]json.RawMessage, uint64) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &wire); err != nil {
		t.Fatal(err)
	}
	return entry.Value(), wire, entry.Revision()
}

// recordPathValues is each value path names in record (a record decoded as JSON), keyed by the
// entry it is of: a path of state-fields.txt names the entries of a map by its key placeholder
// (<name>, <id>, <context>).
func recordPathValues(record map[string]any, path string) map[string]any {
	values := map[string]any{}
	var walk func(node any, parts []string, at string)
	walk = func(node any, parts []string, at string) {
		if len(parts) == 0 {
			values[at] = node
			return
		}
		object, ok := node.(map[string]any)
		if !ok {
			return
		}
		if strings.HasPrefix(parts[0], "<") {
			for key, child := range object {
				walk(child, parts[1:], at+"."+key)
			}
			return
		}
		if child, ok := object[parts[0]]; ok {
			walk(child, parts[1:], at+"."+parts[0])
		}
	}
	walk(record, strings.Split(path, "."), "")
	return values
}

func decodeWire(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

// statePaths adds the json path of each exported field of typ, a struct of the record, under
// prefix, with a map's entries under its key placeholder (state-fields.txt's form).
func statePaths(typ reflect.Type, prefix string, paths map[string]bool) {
	placeholders := map[string]string{"checks": "<name>", "suites": "<id>", "statuses": "<context>", "ext.all_statuses": "<context>"}
	for i := range typ.NumField() {
		field := typ.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "" || name == "-" {
			continue
		}
		path := prefix + name
		paths[path] = true
		elem := field.Type
		if elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		switch {
		case elem.Kind() == reflect.Struct:
			statePaths(elem, path+".", paths)
		case elem.Kind() == reflect.Map && elem.Elem().Kind() == reflect.Struct && placeholders[path] != "":
			statePaths(elem.Elem(), path+"."+placeholders[path]+".", paths)
		}
	}
}

// This build reads a record main wrote whole and keeps every field of it: its State holds each
// path of testdata/main-build/state-fields.txt, by reflection, and decodes and encodes
// testdata/main-build/every-field-set.json (a record with every one of them set) to its own bytes.
// That record stored at main's key, this build's write of a run the record already holds (Dispatch's
// read of lint) keeps the value at each path: it restores schema 2 and Ext and re-arms nothing. A
// write that re-arms (a new run) keeps the record's claim id, merge window mark and App ids, and every
// other path main's re-arming write keeps, and moves last_event_at, generation, settled_emitted and
// settled_hash as main's does.
func TestThisBuildKeepsEveryFieldOfARecordTheBuildBeforeWrote(t *testing.T) {
	paths := mainBuildStatePaths(t)
	ours := map[string]bool{}
	statePaths(reflect.TypeOf(State{}), "", ours)
	for _, path := range paths {
		if !ours[path] {
			t.Errorf("this build's State holds no field at %s, which main's State holds", path)
		}
	}
	raw := mainBuildFile(t, "every-field-set.json")
	before := decodeWire(t, raw)
	for _, path := range paths {
		if len(recordPathValues(before, path)) == 0 {
			t.Fatalf("every-field-set.json leaves %s unset", path)
		}
	}
	var decoded State
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if again, err := json.Marshal(decoded); err != nil || !bytes.Equal(again, raw) {
		t.Fatalf("this build's State does not keep main's record whole (%v):\nmain %s\nthis %s", err, raw, again)
	}

	r := newBridgeRig(t)
	// Restoration alone changes no old field while evidence is active. With no evidence, Option X
	// deliberately changes the projection and re-arms, covered by the restoration test below.
	observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildBuildRun))
	observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildLintRun))
	observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildSkippedLintRun))
	key := mainBuildHead.key()
	putRaw(t, r.store, key, raw)
	lint := mainBuildRun(t, "check_run", mainBuildSkippedLintRun)
	if _, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{lint}); err != nil {
		t.Fatal(err)
	}
	written, wire, _ := storedRaw(t, r.store, key)
	after := decodeWire(t, written)
	for _, path := range paths {
		if path == "schema" {
			continue
		}
		if want, got := recordPathValues(before, path), recordPathValues(after, path); !reflect.DeepEqual(want, got) {
			t.Errorf("this build's write changed %s: main wrote %v, this build wrote %v", path, want, got)
		}
	}
	if string(wire["schema"]) != "2" || wire["ext"] == nil {
		t.Fatalf("this build's write restored no schema 2 and Ext: %s", written)
	}

	r.fake.Advance(time.Minute)
	test := lint
	test.CheckName, test.CheckRunID, test.Status, test.Conclusion, test.CompletedAt = "test", 4010, "queued", "", ""
	if _, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{test}); err != nil {
		t.Fatal(err)
	}
	rearmed, _, _ := storedRaw(t, r.store, key)
	afterRearm := decodeWire(t, rearmed)
	moved := map[string]bool{"schema": true, "last_event_at": true, "generation": true, "settled_emitted": true, "settled_hash": true}
	for _, path := range paths {
		if moved[path] {
			continue
		}
		got := recordPathValues(afterRearm, path)
		for entry, want := range recordPathValues(before, path) {
			if path == "checks" || path == "statuses" || path == "suites" || path == "claim" {
				continue
			}
			if !reflect.DeepEqual(got[entry], want) {
				t.Errorf("this build's re-arming write changed %s: main wrote %v, this build wrote %v", entry, want, got[entry])
			}
		}
	}
	var st State
	if err := json.Unmarshal(rearmed, &st); err != nil {
		t.Fatal(err)
	}
	if st.SettledHash != "" || st.SettledEmitted || st.Generation != decoded.Generation+1 || st.LastEventAt != r.fake.Now().UnixMilli() ||
		st.Claim == nil || st.Claim.ID != "holder-identity" || !st.Checks["lint"].MergeWindow || st.Checks["build"].AppID != "15368" {
		t.Fatalf("the re-arming write is not main's re-arm keeping #7974's fields: %s", rearmed)
	}
}

// A run that only a record main wrote holds is folded into the head's evidence record by its
// check-run id, held, with the App id main gave or none: the evidence record is not complete, a read
// is asked, and no revision carries the run, until a read answer gives its App and fields. Rows start
// from testdata/main-build/check-without-app-id.json (no App id) and
// testdata/main-build/two-checks-with-app-id.json (main's App ids), from a newer state of a run that
// main's fold took while this build held an earlier one, and from a run main wrote into a record
// whose evidence record was complete, which this build folds before it claims the record; the last
// row's earlier release drops what rewriteAsEarlierRelease drops.
func TestARunTheBuildBeforeWroteIsFoldedIntoTheHeadRecord(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		apps    map[int64]int64
	}{
		{"check-without-app-id.json", map[int64]int64{4003: 0}},
		{"two-checks-with-app-id.json", map[int64]int64{4001: 15368, 4002: 57789}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			r := newBridgeRig(t)
			key := mainBuildHead.key()
			raw := mainBuildFile(t, tc.fixture)
			putRaw(t, r.store, key, raw)
			// This build's next write of the head: Dispatch reads a commit status of it.
			if _, err := r.writer.RecordStatus(t.Context(), mainBuildStatus(t, mainBuildLegacyStatus)); err != nil {
				t.Fatal(err)
			}
			head := cievidence.Head{Owner: mainBuildHead.owner, Repo: mainBuildHead.repo, SHA: mainBuildHead.sha}
			value, _, err := r.store.readEvidence(t.Context(), head)
			if err != nil {
				t.Fatal(err)
			}
			if value.Complete || len(value.revisionRecord().CheckRuns) != 0 || len(value.Record.CheckRuns) != len(tc.apps) {
				t.Fatalf("the evidence record carries main's runs unheld or lost one: %+v", value)
			}
			for _, run := range value.Record.CheckRuns {
				if !run.Held || run.AppID != tc.apps[run.ID] || run.Status != cievidence.RunCompleted {
					t.Fatalf("main's run %d is not held with main's App id %d: %+v", run.ID, tc.apps[run.ID], run)
				}
			}
			if _, err := r.store.kv().WatchHandle().Get(t.Context(), cievidence.AskKey(head)); err != nil {
				t.Fatalf("no read asked for main's held runs: %v", err)
			}
			var original State
			if err := json.Unmarshal(raw, &original); err != nil {
				t.Fatal(err)
			}
			for name, check := range original.Checks {
				check.Status, check.Conclusion = "in_progress", ""
				original.Checks[name] = check
				if guard := liveGuard(t, value, contracts.CIObservation{CheckRunID: uint64(check.CheckRunID)}); guard.Seq != value.Seq {
					t.Fatalf("the legacy run is guarded at %d, want the bridge's %d", guard.Seq, value.Seq)
				}
			}
			projected := getState(t, r.store, mainBuildHead.owner, mainBuildHead.repo, mainBuildHead.number, mainBuildHead.sha)
			if !reflect.DeepEqual(projected.Checks, original.Checks) || len(markerOf(projected)) != len(tc.apps) {
				t.Fatalf("the legacy checks were not preserved behind Option X's running projection: %+v, want %+v", projected, original.Checks)
			}

			// The read answer gives each run its App and fields, and ends the hold.
			var runs []cievidence.CheckRun
			for _, run := range value.Record.CheckRuns {
				run.Held, run.AppID, run.AppSlug, run.CheckSuiteID = false, 15368, "github-actions", 9001
				run.StartedAt = run.CompletedAt.Add(-time.Minute)
				runs = append(runs, run)
			}
			if _, _, err := r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: head, Read: cievidence.ReadPoint{Boundary: value.Seq, ReadAt: evidenceReadTime()}, CheckRuns: runs,
				Statuses: []cievidence.Status{{ID: 77, Context: "ci/legacy", State: cievidence.StateSuccess, CreatedAt: time.Date(2026, 12, 1, 9, 53, 0, 0, time.UTC), CreatorLogin: "ci-bot", CreatorID: 5}}}); err != nil {
				t.Fatal(err)
			}
			value, _, err = r.store.readEvidence(t.Context(), head)
			if err != nil {
				t.Fatal(err)
			}
			if !value.Complete || len(value.revisionRecord().CheckRuns) != len(tc.apps) || value.hasHeldRun() {
				t.Fatalf("the read answer did not end the hold: %+v", value)
			}
		})
	}

	t.Run("a newer state main's fold took", func(t *testing.T) {
		r := newBridgeRig(t)
		main := r.mainFold(t)
		key := mainBuildHead.key()
		build := mainBuildRun(t, "check_run", mainBuildBuildRun)
		running := build
		running.Status, running.Conclusion, running.CompletedAt, running.ObservedAt = "in_progress", "", "", build.StartedAt
		if err := r.store.Record(t.Context(), running); err != nil {
			t.Fatal(err)
		}
		// Main's listener takes the run's completion during the rolling deploy.
		if err := main.Record(t.Context(), build); err != nil {
			t.Fatal(err)
		}
		_, _, revision := storedRaw(t, r.store, key)
		cachedAt(t, r.store, key, revision)
		lint := mainBuildRun(t, "check_run", mainBuildLintRun)
		if err := r.store.Record(t.Context(), lint); err != nil {
			t.Fatal(err)
		}
		value := evidenceOf(t, r.store, build)
		run := value.Record.CheckRuns[0]
		if run.ID != 4001 || run.Status != cievidence.RunCompleted || !run.Held || run.AppSlug != "github-actions" || value.Complete {
			t.Fatalf("main's completion was not taken held: %+v", run)
		}
		if st := getState(t, r.store, mainBuildHead.owner, mainBuildHead.repo, mainBuildHead.number, mainBuildHead.sha); st.Checks["build"].Status != "completed" || st.Ext == nil {
			t.Fatalf("this build's write took the record back to the run's start: %+v", st.Checks)
		}
	})

	t.Run("a run main wrote into a complete record, before a claim", func(t *testing.T) {
		r := newBridgeRig(t)
		main := r.mainFold(t)
		run := recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z")
		run.AppID, run.AppSlug, run.CheckSuiteID, run.StartedAt, run.CompletedAt = "15368", "github-actions", "900", "2026-11-22T00:04:00Z", run.ObservedAt
		if err := r.store.Record(t.Context(), run); err != nil {
			t.Fatal(err)
		}
		head := evidenceHeadOf(run)
		value := evidenceOf(t, r.store, run)
		if _, _, err := r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: head, Read: cievidence.ReadPoint{Boundary: value.Seq, ReadAt: evidenceReadTime()}, CheckRuns: []cievidence.CheckRun{evidenceRun(run)}}); err != nil {
			t.Fatal(err)
		}
		if !evidenceOf(t, r.store, run).Complete {
			t.Fatal("the read answer left the record not complete")
		}
		late := recordRunsCheck("late", 2, "completed", "failure", "2026-11-22T00:06:00Z")
		late.AppID = "57789"
		if err := main.Record(t.Context(), late); err != nil {
			t.Fatal(err)
		}
		rewriteAsEarlierRelease(t, r.store)
		cached, ok := r.store.cached(verifyRecordKey)
		if !ok {
			t.Fatal("no row of the record main wrote")
		}
		r.fake.Advance(time.Minute)
		if _, claimed, err := r.store.ClaimSettlement(verifyRecordKey, cached.Hash(), cached.Generation, r.fake.Now().UnixMilli(), 0); err != nil || claimed {
			t.Fatalf("claimed a record holding a run the evidence record lacks: %v, %v", claimed, err)
		}
		value = evidenceOf(t, r.store, run)
		i := slices.IndexFunc(value.Record.CheckRuns, func(run cievidence.CheckRun) bool { return run.ID == 2 })
		if i < 0 || !value.Record.CheckRuns[i].Held || value.Record.CheckRuns[i].AppID != 0 || value.Complete {
			t.Fatalf("the run main wrote, its App dropped by the earlier release, is not held: %+v", value)
		}
		assertEvidenceAsk(t, r.store, run, true)
		st, _ := recordRunsStored(t, r.store)
		if st.Checks["late"].CheckRunID != 2 || st.Ext == nil || st.Ext.EvidenceSeq != value.Seq {
			t.Fatalf("the pull request's record was not written again from the evidence record: %+v", st)
		}
	})
}

// Each pull request's record this build writes holds main's fold of the same runs, entry for entry,
// byte for byte: the records main stored for testdata/main-build's captured observations
// (two-checks-with-app-id.json, check-without-app-id.json, suite-holds.json, skipped-above-failure.json's
// checks with their concluded run, and every-field-set.json's suite and status), field for field but
// schema; the settlement main published of skipped-above-failure.json's runs, whose concluded_runs
// and snapshot this build's settlement of the same runs names; and, for runs no captured record holds
// (two Apps' runs of one name in either order, a completion before its queued observation, a pending
// status newer than a success), the record main's fold writes of them on another head.
func TestAPullRequestRecordIsTheBuildBeforesFoldOfTheSameRuns(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		keys    []string
		record  func(t *testing.T, r *bridgeRig)
	}{
		{"two-checks-with-app-id.json", nil, func(t *testing.T, r *bridgeRig) {
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildBuildRun))
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildLintRun))
		}},
		{"skipped-above-failure.json", []string{"checks", "suites", "statuses"}, func(t *testing.T, r *bridgeRig) {
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildLintRun))
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildSkippedLintRun))
		}},
		{"check-without-app-id.json", nil, func(t *testing.T, r *bridgeRig) {
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildNoAppRun))
		}},
		{"suite-holds.json", nil, func(t *testing.T, r *bridgeRig) {
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildBuildRun))
			if err := r.store.RecordSuite(t.Context(), mainBuildRun(t, "check_suite", mainBuildInProgressSuite)); err != nil {
				t.Fatal(err)
			}
		}},
		{"every-field-set.json", []string{"suites", "statuses"}, func(t *testing.T, r *bridgeRig) {
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildBuildRun))
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildLintRun))
			observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildSkippedLintRun))
			if err := r.store.RecordSuite(t.Context(), mainBuildRun(t, "check_suite", mainBuildWaitingSuite)); err != nil {
				t.Fatal(err)
			}
			if _, err := r.writer.RecordStatus(t.Context(), mainBuildStatus(t, mainBuildLegacyStatus)); err != nil {
				t.Fatal(err)
			}
			if _, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{mainBuildRun(t, "check_run", mainBuildSkippedLintRun)}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			r := newBridgeRig(t)
			tc.record(t, r)
			written, wire, _ := storedRaw(t, r.store, mainBuildHead.key())
			var main map[string]json.RawMessage
			if err := json.Unmarshal(mainBuildFile(t, tc.fixture), &main); err != nil {
				t.Fatal(err)
			}
			keys := tc.keys
			if keys == nil {
				for key := range main {
					if key != "schema" {
						keys = append(keys, key)
					}
				}
				for key := range wire {
					if _, ok := main[key]; !ok && key != "ext" {
						t.Errorf("this build's record holds %s, which main's record of the same runs does not", key)
					}
				}
			}
			for _, key := range keys {
				if !bytes.Equal(wire[key], main[key]) {
					t.Errorf("%s: main wrote %s, this build wrote %s", key, main[key], wire[key])
				}
			}
			if string(wire["schema"]) != "2" {
				t.Errorf("this build's record has schema %s, want 2: %s", wire["schema"], written)
			}
		})
	}

	t.Run("skipped-above-failure.envelope.json", func(t *testing.T) {
		r := newBridgeRig(t)
		observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildLintRun))
		observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildSkippedLintRun))
		published := onlySettlement(t, r.settleNow(t, &recPub{}, logging.New("test"), mainBuildHead.key()), "the skipped run above a failure")
		var envelope contracts.Envelope
		if err := json.Unmarshal(mainBuildFile(t, "skipped-above-failure.envelope.json"), &envelope); err != nil {
			t.Fatal(err)
		}
		var want Summary
		if err := json.Unmarshal([]byte(envelope.Payload), &want); err != nil {
			t.Fatal(err)
		}
		if len(want.ConcludedRuns) == 0 || !slices.Equal(published.ConcludedRuns, want.ConcludedRuns) || published.Snapshot != want.Snapshot {
			t.Fatalf("evidence settled concluded_runs %+v snapshot %s; main settled %+v snapshot %s",
				published.ConcludedRuns, published.Snapshot, want.ConcludedRuns, want.Snapshot)
		}
	})

	// Derived from mainBuildBuildRun: a second App's run of build, App 57789 (other-app), at a
	// higher check-run id; and mainBuildLegacyStatus's context pending a minute after its success.
	other := head{"acme", "widgets", "9", "89abcdef0123456789abcdef0123456789abcdef"}
	onHead := func(o contracts.CIObservation, h head) contracts.CIObservation {
		o.Owner, o.Repo, o.Number, o.SHA = h.owner, h.repo, h.number, h.sha
		return o
	}
	build := mainBuildRun(t, "check_run", mainBuildBuildRun)
	second := build
	second.CheckRunID, second.AppID, second.AppSlug, second.Conclusion, second.URL = 4005, "57789", "other-app", "failure", "https://github.com/acme/widgets/runs/4005"
	queued := build
	queued.Status, queued.Conclusion, queued.CompletedAt, queued.ObservedAt = "queued", "", "", build.StartedAt
	success := mainBuildStatus(t, mainBuildLegacyStatus)
	pending := success
	pending.State, pending.CreatedAt = "pending", "2026-12-01T09:54:00Z"
	for _, tc := range []struct {
		name     string
		runs     []contracts.CIObservation
		statuses []contracts.StatusObservation
		others   int
	}{
		{"two Apps' runs of one name, the lower id first", []contracts.CIObservation{build, second}, nil, 1},
		{"two Apps' runs of one name, the higher id first", []contracts.CIObservation{second, build}, nil, 1},
		{"a completion before its queued observation", []contracts.CIObservation{build, queued}, nil, 0},
		{"a pending status newer than a success", []contracts.CIObservation{build}, []contracts.StatusObservation{success, pending}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBridgeRig(t)
			main := r.mainFold(t)
			for _, run := range tc.runs {
				observeEvidence(t, r.store, run)
				if err := main.Record(t.Context(), onHead(run, other)); err != nil {
					t.Fatal(err)
				}
			}
			for _, status := range tc.statuses {
				if _, err := r.writer.RecordStatus(t.Context(), status); err != nil {
					t.Fatal(err)
				}
				status.Owner, status.Repo, status.Number, status.SHA = other.owner, other.repo, other.number, other.sha
				if _, err := main.recordStatus(t.Context(), status); err != nil {
					t.Fatal(err)
				}
			}
			_, wire, _ := storedRaw(t, r.store, mainBuildHead.key())
			_, mainWire, _ := storedRaw(t, main, other.key())
			for _, key := range []string{"checks", "suites", "statuses"} {
				if !bytes.Equal(wire[key], mainWire[key]) {
					t.Errorf("%s: main's fold wrote %s, this build wrote %s", key, mainWire[key], wire[key])
				}
			}
			var ext RecordExt
			if err := json.Unmarshal(wire["ext"], &ext); err != nil {
				t.Fatal(err)
			}
			if len(ext.OtherRuns) != tc.others || tc.others > 0 && ext.OtherRuns[0].CheckRunID != 4001 {
				t.Fatalf("other runs %+v, want %d of App 15368's run", ext.OtherRuns, tc.others)
			}
			if tc.statuses != nil && ext.AllStatuses[pending.Context].State != "pending" {
				t.Fatalf("all statuses %+v lack the newer pending status", ext.AllStatuses)
			}
		})
	}
}

// The only value this build writes into the CI bucket main reads is the contract's read request,
// ci.ask.<owner>.<repository>.<sha>, which main's readers pass over with no decode error: its key's
// tokens fail main's state-key check (DecodeState), so the copy keeps no row of it and logs no
// malformed value, and the marks scan, whose filter takes four tokens, never reads it. Every other
// value of the bucket is a pull request's record at main's key, which main's State decodes whole,
// dropping Ext alone. The evidence bucket is another bucket: no key of it reaches the CI bucket,
// whose watch is the only one main's store holds.
func TestEveryValueOnlyThisBuildWritesIsPassedOverByTheBuildBefore(t *testing.T) {
	r := newBridgeRig(t)
	var logs bytes.Buffer
	r.store.logger = logging.NewWithWriter("test", &logs)
	o := capturedEvidenceRun(t)
	observeEvidence(t, r.store, o)
	second := o
	second.Number = "3"
	observeEvidence(t, r.store, second)
	head := evidenceHeadOf(o)
	ask := cievidence.AskKey(head)
	entry, err := r.store.kv().WatchHandle().Get(t.Context(), ask)
	if err != nil {
		t.Fatalf("this build asked no read: %v", err)
	}
	asked := putEntry(entry.Key(), entry.Value())
	if _, keep, err := DecodeState(asked); keep || err != nil {
		t.Fatalf("main's state-key check kept the read request (%v) or failed to decode it: %v", keep, err)
	}
	if _, keep, err := decodeRecord(asked); keep || err != nil {
		t.Fatalf("main's copy kept a row of the read request (%v) or failed to decode it: %v", keep, err)
	}
	if isRequestKey(ask) {
		t.Fatalf("the read request %s is taken for a verify or read request of main's", ask)
	}
	if strings.Count(ask, ".") == strings.Count(recordKeys, ".") {
		t.Fatalf("the read request %s has the token count of main's record keys %s", ask, recordKeys)
	}
	if _, err := r.writer.ReadMarks(t.Context(), time.Now(), time.Now().Add(-time.Hour), MarksCursor{}); err != nil {
		t.Fatalf("main's marks scan failed beside the read request: %v", err)
	}

	keys, err := r.store.kv().WatchHandle().Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mainState := mainStateType()
	records := 0
	for _, key := range keys {
		if key == ask {
			continue
		}
		raw, wire, _ := storedRaw(t, r.store, key)
		st, keep, err := DecodeState(putEntry(key, raw))
		if err != nil || !keep || st.Ext == nil {
			t.Fatalf("the CI bucket holds %s, which is no pull request's record of this build (%v)", key, err)
		}
		records++
		decoded := reflect.New(mainState)
		if err := json.Unmarshal(raw, decoded.Interface()); err != nil {
			t.Fatalf("main's State does not decode this build's record %s: %v", key, err)
		}
		again, err := json.Marshal(decoded.Interface())
		if err != nil {
			t.Fatal(err)
		}
		delete(wire, "ext")
		withoutExt, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decodeWire(t, again), decodeWire(t, withoutExt)) {
			t.Fatalf("main's State lost more than Ext of %s:\nthis build %s\nmain       %s", key, raw, again)
		}
		if _, ok := r.store.cached(key); !ok {
			t.Fatalf("the copy holds no row of the record %s", key)
		}
	}
	if records != 2 {
		t.Fatalf("the CI bucket holds %d records, want the two pull requests' (%v)", records, keys)
	}
	if _, ok := r.store.cached(ask); ok {
		t.Fatal("the copy holds a row of the read request")
	}
	if strings.Contains(logs.String(), "malformed") {
		t.Fatalf("a reader logged the read request as malformed: %s", logs.String())
	}
	evidenceKeys, err := r.evidence.Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range evidenceKeys {
		if !strings.HasPrefix(key, evidencePrefix(head)+sourceKeyPrefix) && !strings.HasPrefix(key, evidencePrefix(head)+writtenKeyPrefix) || slices.Contains(keys, key) {
			t.Fatalf("the evidence bucket holds %s, outside its head's source and written keys or in the CI bucket", key)
		}
	}
	if r.store.kv().Bucket() != bus.CIStateBucket || r.writer.store.kv().Bucket() != bus.CIStateBucket || bus.CIStateBucket == cievidence.EvidenceBucketName {
		t.Fatal("main's store reads a bucket other than the CI bucket")
	}
}

// mainStateType is main's State as a type: this build's State without Ext, the one field main's
// lacks (TestThisBuildKeepsEveryFieldOfARecordTheBuildBeforeWrote holds the rest equal).
func mainStateType() reflect.Type {
	typ := reflect.TypeOf(State{})
	var fields []reflect.StructField
	for i := range typ.NumField() {
		if field := typ.Field(i); field.IsExported() && field.Name != "Ext" {
			fields = append(fields, field)
		}
	}
	return reflect.StructOf(fields)
}

// putEntry is a put of raw at key as the copy's watch delivers it.
func putEntry(key string, raw []byte) kvwatch.Entry {
	return kvwatch.Entry{Key: key, Value: raw, Op: kvwatch.OpPut}
}

// Each pull request's record names its own head: its key is the key its owner, repository, number
// and SHA build, so main's state-key check keeps it, and it has schema 2, so main's handover rule
// for a record with no schema (legacyBacklog) never holds it back after a rollback. One SHA on two
// pull requests gives two records, each of its own number.
func TestEachPullRequestRecordNamesItsOwnHeadAndASchema(t *testing.T) {
	r := newBridgeRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, r.store, o)
	second := o
	second.Number = "3"
	observeEvidence(t, r.store, second)
	seq := evidenceOf(t, r.store, o).Seq
	for _, number := range []string{"2", "3"} {
		key := Key(o.Owner, o.Repo, number, o.SHA)
		raw, _, revision := storedRaw(t, r.store, key)
		st, keep, err := DecodeState(putEntry(key, raw))
		if err != nil || !keep {
			t.Fatalf("main's state-key check passes over %s (%v)", key, err)
		}
		if st.Owner != o.Owner || st.Repo != o.Repo || st.Number != number || st.SHA != o.SHA {
			t.Fatalf("the record at %s names %s/%s#%s@%s", key, st.Owner, st.Repo, st.Number, st.SHA)
		}
		if st.Schema != derivedSchema || st.Ext == nil || st.Ext.EvidenceSeq != seq {
			t.Fatalf("the record at %s has schema %d and Ext %+v, want schema 2 at evidence %d", key, st.Schema, st.Ext, seq)
		}
		if legacyBacklog(cachedOf(st, revision), st.LastEventAt+(30*24*time.Hour).Milliseconds(), 5*time.Second) {
			t.Fatalf("main's handover rule holds the record at %s back", key)
		}
		cachedAt(t, r.store, key, revision)
	}
}

// A pull request's record is written only for the pull request the newest listing names: the one
// a write's observation names, as GitHub's pull_requests names each carrying pull request and the
// webhook makes one observation of each. A read answer names none, so a head no record lists gets
// no record and no settlement from it; a pull request whose record is gone gets none from another
// pull request's change; a pull request whose record stands but which the newest observation does
// not name (closed, or moved on) keeps its record byte for byte and gets no new settlement; and a
// listing of a pull request alone is no change of the head's evidence record, which keeps no
// listing.
func TestAPullRequestNoListingNamesGetsNoNewSettlement(t *testing.T) {
	t.Run("a read answer names no pull request", func(t *testing.T) {
		r := newBridgeRig(t)
		o := capturedEvidenceRun(t)
		if _, _, err := r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: evidenceHeadOf(o), Read: cievidence.ReadPoint{ReadAt: evidenceReadTime()}, CheckRuns: []cievidence.CheckRun{evidenceRun(o)}}); err != nil {
			t.Fatal(err)
		}
		evidenceOf(t, r.store, o)
		if records, err := r.store.headRecords(t.Context(), evidenceHeadOf(o)); err != nil || len(records) != 0 {
			t.Fatalf("a read answer made pull requests' records %+v (%v)", records, err)
		}
		pub := &recPub{}
		runSummaryTick(r.store, pub, 0, logging.New("test"))
		if pub.count() != 0 {
			t.Fatalf("a head no listing names settled: %+v", pub.all())
		}
	})

	t.Run("a pull request whose record is gone", func(t *testing.T) {
		r := newBridgeRig(t)
		o := capturedEvidenceRun(t)
		observeEvidence(t, r.store, o)
		gone := o
		gone.Number = "3"
		observeEvidence(t, r.store, gone)
		goneKey := Key(o.Owner, o.Repo, "3", o.SHA)
		if err := r.store.kv().WatchHandle().Purge(t.Context(), goneKey); err != nil {
			t.Fatal(err)
		}
		next := o
		next.CheckName, next.CheckRunID = "next", o.CheckRunID+1
		observeEvidence(t, r.store, next)
		if _, err := r.store.kv().WatchHandle().Get(t.Context(), goneKey); !errors.Is(err, jetstream.ErrKeyNotFound) {
			t.Fatalf("pull request 3's record, gone, was made again: %v", err)
		}
		_, wire, revision := storedRaw(t, r.store, Key(o.Owner, o.Repo, o.Number, o.SHA))
		if !strings.Contains(string(wire["checks"]), `"next"`) {
			t.Fatalf("pull request 2's record lacks the new run: %s", wire["checks"])
		}
		cachedAt(t, r.store, Key(o.Owner, o.Repo, o.Number, o.SHA), revision)
		pub := &recPub{}
		runSummaryTick(r.store, pub, 0, logging.New("test"))
		for _, env := range pub.all() {
			if strings.HasSuffix(env.Topic, ".pr.3.checks") {
				t.Fatalf("pull request 3, which no listing names, settled: %+v", env)
			}
		}
		if pub.count() != 1 {
			t.Fatalf("settled %d pull requests, want pull request 2 alone", pub.count())
		}
	})

	t.Run("a pull request the newest observation does not name", func(t *testing.T) {
		r := newBridgeRig(t)
		o := capturedEvidenceRun(t)
		observeEvidence(t, r.store, o)
		other := o
		other.Number = "3"
		observeEvidence(t, r.store, other)
		key2, key3 := Key(o.Owner, o.Repo, "2", o.SHA), Key(o.Owner, o.Repo, "3", o.SHA)
		for _, key := range []string{key2, key3} {
			_, _, revision := storedRaw(t, r.store, key)
			cachedAt(t, r.store, key, revision)
		}
		pub := &recPub{}
		runSummaryTick(r.store, pub, 0, logging.New("test"))
		if pub.count() != 2 {
			t.Fatalf("settled %d pull requests, want 2 and 3", pub.count())
		}
		settled3, _, revision3 := storedRaw(t, r.store, key3)
		cachedAt(t, r.store, key3, revision3)
		next := o
		next.CheckName, next.CheckRunID = "next", o.CheckRunID+1
		observeEvidence(t, r.store, next)
		after3, _, again3 := storedRaw(t, r.store, key3)
		if again3 != revision3 || !bytes.Equal(after3, settled3) {
			t.Fatalf("pull request 3's record, which the observation does not name, was written (revision %d to %d):\nbefore %s\nafter  %s", revision3, again3, settled3, after3)
		}
		_, wire2, revision2 := storedRaw(t, r.store, key2)
		if !strings.Contains(string(wire2["checks"]), `"next"`) {
			t.Fatalf("pull request 2's record lacks the run its observation names: %s", wire2["checks"])
		}
		cachedAt(t, r.store, key2, revision2)
		runSummaryTick(r.store, pub, 0, logging.New("test"))
		for _, env := range pub.all()[2:] {
			if strings.HasSuffix(env.Topic, ".pr.3.checks") {
				t.Fatalf("pull request 3, which the observation does not name, settled again: %+v", env)
			}
		}
		if pub.count() != 3 {
			t.Fatalf("settled %d times, want pull request 2's new settlement alone after the first two", pub.count())
		}
	})

	t.Run("a listing alone", func(t *testing.T) {
		r := newBridgeRig(t)
		o := capturedEvidenceRun(t)
		observeEvidence(t, r.store, o)
		before := evidenceOf(t, r.store, o)
		listed := o
		listed.Number = "3"
		observeEvidence(t, r.store, listed)
		if after := evidenceOf(t, r.store, o); !reflect.DeepEqual(before, after) {
			t.Fatalf("a listing alone changed the evidence record: %+v, then %+v", before, after)
		}
		key := Key(o.Owner, o.Repo, "3", o.SHA)
		st := getState(t, r.store, o.Owner, o.Repo, "3", o.SHA)
		if st.Ext == nil || st.Ext.Listing == nil || st.Ext.Listing.By != listedByWebhook || st.Ext.Listing.At != r.fake.Now().UnixMilli() {
			t.Fatalf("pull request 3's record keeps no webhook listing: %+v", st.Ext)
		}
		_, _, revision := storedRaw(t, r.store, key)
		observeEvidence(t, r.store, listed)
		if _, _, again := storedRaw(t, r.store, key); again != revision {
			t.Fatalf("the same listing wrote pull request 3's record again (revision %d to %d)", revision, again)
		}
	})
}

// A commit status GitHub's `status` webhook gives names a commit and no pull request, and lists the
// branches that contain the commit with their heads. Before any pull request names the head the
// status makes no record and asks no read; the check run that names pull request 2 asks it. Once
// pull requests 2 and 3 name the head and both records settled, a late success whose delivery lists
// a branch at the head re-arms both records, each keeping its own listing and webhook mark, and the
// next pass settles each naming the success. A redelivery of that success changes nothing, and a
// newer success in the same state writes its time and re-arms nothing, so no pass settles after
// either. A late failure the head's evidence record took before the write of the CI bucket after it
// failed answers an error and leaves both records holding the success; its redelivery changes no
// evidence, re-arms both records, and the next pass settles each naming the failure.
//
// Pushes then move both pull requests to another head. A status whose delivery lists branches
// that contain the head and none at it (NoBranchHead), as the branches the pushes moved on list
// it, reaches the head's evidence record and writes neither pull request's record of the head, so
// no pass settles either there again. A status whose delivery lists a branch at the head again, as
// after a push back, settles both again. Once the head's evidence record expired and its read
// request was answered, a status whose delivery lists branches containing the head, none at it,
// starts a series that defers its read, asks none, and writes neither record.
func TestALateStatusEventSettlesEachPullRequestOfItsHeadAgain(t *testing.T) {
	r := newBridgeRig(t)
	kv := &writeKV{KeyValue: r.store.watcher.KV().Legacy(), written: map[string][]writtenState{}}
	useKV(t, r.store, kv)
	pub := &recPub{}
	logger := logging.New("test")
	o := capturedEvidenceRun(t)
	head := evidenceHeadOf(o)
	status := func(id, state, createdAt string) contracts.StatusObservation {
		return contracts.StatusObservation{
			Owner: o.Owner, Repo: o.Repo, SHA: o.SHA, ID: id, Context: "ci/preview", State: state, CreatedAt: createdAt,
			URL: "https://ci.example.com/preview/" + id, Description: "The preview build is " + state,
			CreatorLogin: "preview-bot[bot]", CreatorID: "41", Webhook: true,
		}
	}
	// left is status as a delivery gives it that lists branches containing the head, none at it.
	left := func(id, state, createdAt string) contracts.StatusObservation {
		s := status(id, state, createdAt)
		s.NoBranchHead = true
		return s
	}
	deliver := func(t *testing.T, what string, observation contracts.StatusObservation) bool {
		t.Helper()
		changed, err := recordStatus(t, r.store, observation)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return changed
	}

	if !deliver(t, "a pending status before any pull request names the head", status("4021", "pending", "2026-12-01T09:58:00Z")) {
		t.Fatal("a pending status before any pull request names the head changed nothing")
	}
	if records, err := r.store.headRecords(t.Context(), head); err != nil || len(records) != 0 {
		t.Fatalf("a status that names no pull request made the records %+v (%v)", records, err)
	}
	assertEvidenceAsk(t, r.store, o, false)

	other := o
	other.Number = "3"
	observeEvidence(t, r.store, o)
	assertEvidenceAsk(t, r.store, o, true)
	observeEvidence(t, r.store, other)
	key2, key3 := Key(o.Owner, o.Repo, "2", o.SHA), Key(o.Owner, o.Repo, "3", o.SHA)
	if first := r.settleNow(t, pub, logger, key2, key3); len(first) != 2 {
		t.Fatalf("the two records settled %d times, want once each: %+v", len(first), first)
	}
	settled := map[string]State{}
	keepSettled := func() {
		for _, key := range []string{key2, key3} {
			settled[key] = getRecord(t, r.store, key).state
		}
	}
	keepSettled()
	// requireRearmed fails unless the records of pull requests 2 and 3 are re-armed past the
	// generation they settled at, hold want, and keep their own listing and webhook mark.
	requireRearmed := func(t *testing.T, what string, want StatusRef) {
		t.Helper()
		for _, key := range []string{key2, key3} {
			st, was := getRecord(t, r.store, key).state, settled[key]
			if got := st.Statuses[want.Context]; st.SettledEmitted || st.Generation <= was.Generation || got.State != want.State || got.CreatedAt != want.CreatedAt {
				t.Fatalf("%s left %s settled %v at generation %d holding %+v; want it re-armed past generation %d holding %+v",
					what, key, st.SettledEmitted, st.Generation, got, was.Generation, want)
			}
			if st.Ext == nil || was.Ext == nil || !reflect.DeepEqual(st.Ext.Listing, was.Ext.Listing) || st.WebhookAt != was.WebhookAt {
				t.Fatalf("%s wrote %s with the listing %+v and the webhook mark at %d; want its own, %+v at %d",
					what, key, heldListing(st), st.WebhookAt, heldListing(was), was.WebhookAt)
			}
		}
	}
	// settleAgain runs the next pass and fails unless it settles pull requests 2 and 3 alone, once
	// each, at the head, naming want.
	settleAgain := func(t *testing.T, what string, want StatusRef) {
		t.Helper()
		var numbers []string
		for _, sum := range r.settleNow(t, pub, logger, key2, key3) {
			if sum.SHA != o.SHA || !slices.Equal(sum.Statuses, []StatusRef{want}) {
				t.Fatalf("%s: pull request %s settled %s naming the statuses %+v, want %s naming %+v", what, sum.Number, sum.SHA, sum.Statuses, o.SHA, want)
			}
			numbers = append(numbers, sum.Number)
		}
		slices.Sort(numbers)
		if !slices.Equal(numbers, []string{"2", "3"}) {
			t.Fatalf("%s: the pass settled the pull requests %v, want 2 and 3 once each", what, numbers)
		}
	}
	type stored struct {
		raw      []byte
		revision uint64
	}
	keep := func() map[string]stored {
		kept := map[string]stored{}
		for _, key := range []string{key2, key3} {
			raw, _, revision := storedRaw(t, r.store, key)
			kept[key] = stored{raw, revision}
		}
		return kept
	}
	// requireKept fails unless both records are as kept, byte for byte at the same revision, and the
	// next pass settles neither.
	requireKept := func(t *testing.T, what string, kept map[string]stored) {
		t.Helper()
		for key, was := range kept {
			if raw, _, revision := storedRaw(t, r.store, key); revision != was.revision || !bytes.Equal(raw, was.raw) {
				t.Fatalf("%s, which lists no branch at %s, wrote %s (revision %d to %d)", what, o.SHA, key, was.revision, revision)
			}
		}
		if again := r.settleNow(t, pub, logger, key2, key3); len(again) != 0 {
			t.Fatalf("%s, which lists no branch at %s, settled %d times, want none: %+v", what, o.SHA, len(again), again)
		}
	}

	r.fake.Advance(time.Minute)
	success := StatusRef{Context: "ci/preview", State: "success", CreatedAt: "2026-12-01T10:05:00Z"}
	late := status("4022", success.State, success.CreatedAt)
	if !deliver(t, "the late success", late) {
		t.Fatal("the late success changed nothing")
	}
	requireRearmed(t, "the late success", success)
	settleAgain(t, "the late success", success)

	keepSettled()
	if deliver(t, "the late success given again", late) {
		t.Fatal("the late success given again changed a record")
	}
	newer := status("4024", success.State, "2026-12-01T10:07:00Z")
	newer.Description = "The preview build passed again"
	if !deliver(t, "a newer success", newer) {
		t.Fatal("a newer success changed nothing")
	}
	for _, key := range []string{key2, key3} {
		st, was := getRecord(t, r.store, key).state, settled[key]
		if got := st.Statuses["ci/preview"]; !st.SettledEmitted || st.Generation != was.Generation || st.Hash() != was.Hash() || got.CreatedAt != newer.CreatedAt {
			t.Fatalf("a newer success left %s settled %v at generation %d, snapshot %s, holding %+v; want it settled at %d, %s, holding the newer success",
				key, st.SettledEmitted, st.Generation, st.Hash(), got, was.Generation, was.Hash())
		}
	}
	if again := r.settleNow(t, pub, logger, key2, key3); len(again) != 0 {
		t.Fatalf("a redelivered success and a newer one in the same state settled %d times, want none: %+v", len(again), again)
	}

	keepSettled()
	seq := evidenceOf(t, r.store, o).Seq
	failure := StatusRef{Context: "ci/preview", State: "failure", CreatedAt: "2026-12-01T10:10:00Z"}
	failed := status("4025", failure.State, failure.CreatedAt)
	kv.onWrite(func(int) error { return natsgo.ErrPermissionViolation })
	_, err := recordStatus(t, r.store, failed)
	kv.onWrite(nil)
	if err == nil {
		t.Fatal("the late failure answered no error with every write of the CI bucket refused")
	}
	took := evidenceOf(t, r.store, o)
	if took.Seq <= seq || !slices.ContainsFunc(took.Record.Statuses, func(s cievidence.Status) bool { return s.ID == 4025 }) {
		t.Fatalf("the head's evidence record at %d (from %d) did not take the late failure before the write failed: %+v", took.Seq, seq, took.Record.Statuses)
	}
	for _, key := range []string{key2, key3} {
		if got := getRecord(t, r.store, key).state.Statuses["ci/preview"]; got.State != success.State {
			t.Fatalf("%s holds %+v after a write the CI bucket refused, want the success it held", key, got)
		}
	}
	if !deliver(t, "the late failure given again", failed) {
		t.Fatal("the late failure given again changed nothing")
	}
	if again := evidenceOf(t, r.store, o).Seq; again != took.Seq {
		t.Fatalf("the late failure given again moved the evidence record from %d to %d, want no change", took.Seq, again)
	}
	requireRearmed(t, "the late failure given again", failure)
	settleAgain(t, "the late failure given again", failure)

	r.fake.Advance(time.Minute)
	movedSHA := "0123456789abcdef0123456789abcdef01234567"
	for _, number := range []string{"2", "3"} {
		pushed := o
		pushed.Number, pushed.SHA = number, movedSHA
		observeEvidence(t, r.store, pushed)
	}
	if moved := r.settleNow(t, pub, logger, Key(o.Owner, o.Repo, "2", movedSHA), Key(o.Owner, o.Repo, "3", movedSHA)); len(moved) != 2 {
		t.Fatalf("the pushed head settled %d times, want once for each pull request: %+v", len(moved), moved)
	}
	keepSettled()
	kept := keep()
	seq = evidenceOf(t, r.store, o).Seq
	if !deliver(t, "an error after both pull requests moved on", left("4026", "error", "2026-12-01T10:12:00Z")) {
		t.Fatal("an error after both pull requests moved on changed nothing")
	}
	if took := evidenceOf(t, r.store, o); took.Seq <= seq || !slices.ContainsFunc(took.Record.Statuses, func(s cievidence.Status) bool { return s.ID == 4026 }) {
		t.Fatalf("the head's evidence record at %d (from %d) did not take the error: %+v", took.Seq, seq, took.Record.Statuses)
	}
	requireKept(t, "an error after both pull requests moved on", kept)

	back := StatusRef{Context: "ci/preview", State: "success", CreatedAt: "2026-12-01T10:14:00Z"}
	if !deliver(t, "a success that lists a branch at the head again", status("4027", back.State, back.CreatedAt)) {
		t.Fatal("a success that lists a branch at the head again changed nothing")
	}
	requireRearmed(t, "a success that lists a branch at the head again", back)
	settleAgain(t, "a success that lists a branch at the head again", back)

	if revision, asked := askedAt(t, r.store, head); asked {
		doneAsking(t, r.writer, head, revision)
	}
	assertEvidenceAsk(t, r.store, o, false)
	r.expireEvidence(t)
	kept = keep()
	if !deliver(t, "a failure that lists no branch at the head after its evidence expired", left("4028", "failure", "2026-12-01T10:16:00Z")) {
		t.Fatal("a failure that lists no branch at the head after its evidence expired changed nothing")
	}
	if fresh := evidenceOf(t, r.store, o); !fresh.ReadDeferred || fresh.AskReason == "" {
		t.Fatalf("the series the failure started owes %q, deferred %t; want a read deferred", fresh.AskReason, fresh.ReadDeferred)
	}
	assertEvidenceAsk(t, r.store, o, false)
	requireKept(t, "a failure after the head's evidence expired", kept)
}

// A fork's pull request is at a commit no branch of the base repository contains, so GitHub's
// `status` delivery for that commit lists no branch: its `branches` is empty, which says nothing
// of where a pull request stands. The check run whose pull request's head repository is the fork
// makes pull request 42's record of the head, which takes a success delivered before it and
// settles naming it. A later failure, whose delivery lists no branch either, re-arms that record,
// and the next pass settles it again naming the failure.
func TestALateStatusOnAForksHeadSettlesItsPullRequestAgain(t *testing.T) {
	r := newBridgeRig(t)
	pub := &recPub{}
	logger := logging.New("test")
	data, err := os.ReadFile("../contracts/testdata/ci/check_run-completed.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	checkRun := body["check_run"].(map[string]any)
	checkRun["app"].(map[string]any)["slug"] = "octocoders-linter"
	pull := checkRun["pull_requests"].([]any)[0].(map[string]any)
	pull["number"] = float64(42)
	pull["head"].(map[string]any)["repo"] = map[string]any{"id": float64(2002), "url": "https://api.github.com/repos/contributor/Hello-World", "name": "Hello-World"}
	observations := contracts.GithubCIObservations("check_run", body, "")
	if len(observations) != 1 || observations[0].Number != "42" {
		t.Fatalf("the fork's check run mapped to %+v, want one observation of pull request 42", observations)
	}
	run := observations[0]
	deliver := func(t *testing.T, id int64, state, createdAt string) {
		t.Helper()
		observation, ok := contracts.GithubStatusEventObservation(map[string]any{
			"id": float64(id), "sha": run.SHA, "context": "ci/preview", "state": state,
			"target_url": "https://ci.example.com/preview/" + strconv.FormatInt(id, 10), "description": "The preview build is " + state,
			"created_at": createdAt, "updated_at": createdAt, "branches": []any{},
			"sender":     map[string]any{"login": "preview-bot[bot]", "id": float64(41)},
			"repository": body["repository"],
		})
		if !ok {
			t.Fatalf("the %s status %d did not map", state, id)
		}
		if changed, err := recordStatus(t, r.store, observation); err != nil || !changed {
			t.Fatalf("the %s status %d on the fork's head changed the records %t (%v), want a change", state, id, changed, err)
		}
	}
	key := Key(run.Owner, run.Repo, "42", run.SHA)

	success := StatusRef{Context: "ci/preview", State: "success", CreatedAt: "2026-12-01T10:05:00Z"}
	deliver(t, 4031, success.State, success.CreatedAt)
	observeEvidence(t, r.store, run)
	first := onlySettlement(t, r.settleNow(t, pub, logger, key), "the fork's head")
	if first.Number != "42" || !slices.Equal(first.Statuses, []StatusRef{success}) {
		t.Fatalf("pull request %s settled naming the statuses %+v, want pull request 42 naming %+v", first.Number, first.Statuses, success)
	}
	settled := getRecord(t, r.store, key).state

	r.fake.Advance(time.Minute)
	failure := StatusRef{Context: "ci/preview", State: "failure", CreatedAt: "2026-12-01T10:10:00Z"}
	deliver(t, 4032, failure.State, failure.CreatedAt)
	if st := getRecord(t, r.store, key).state; st.SettledEmitted || st.Generation <= settled.Generation || st.Statuses["ci/preview"].State != failure.State {
		t.Fatalf("the late failure left pull request 42's record settled %t at generation %d holding %+v; want it re-armed past generation %d holding the failure",
			st.SettledEmitted, st.Generation, st.Statuses["ci/preview"], settled.Generation)
	}
	again := onlySettlement(t, r.settleNow(t, pub, logger, key), "the late failure")
	if again.Number != "42" || again.SHA != run.SHA || !slices.Equal(again.Statuses, []StatusRef{failure}) {
		t.Fatalf("pull request %s settled at %s naming the statuses %+v, want pull request 42 at %s naming %+v",
			again.Number, again.SHA, again.Statuses, run.SHA, failure)
	}
}

// A `status` webhook names its delivery's sender as the status's creator, which need not be the
// creator GitHub's statuses list names, and names none where the sender was GitHub's placeholder.
// Dispatch's read of the same status, whole, takes its creator into the head's evidence record and
// pull request 2's record, and ends the hold of a status the webhook named no creator of; the
// webhook's status given again after it changes nothing, so the read's creator stands, and the read
// given again changes nothing either.
func TestAReadCorrectsTheCreatorAStatusWebhookNamed(t *testing.T) {
	r := newBridgeRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, r.store, o)
	status := func(context, id, login, creatorID, number string) contracts.StatusObservation {
		return contracts.StatusObservation{
			Owner: o.Owner, Repo: o.Repo, Number: number, SHA: o.SHA, ID: id, Context: context, State: "success",
			CreatedAt: "2026-12-01T09:58:00Z", URL: "https://ci.example.com/" + id, Description: context + " passed",
			CreatorLogin: login, CreatorID: creatorID, Webhook: number == "",
		}
	}
	for _, step := range []struct {
		what        string
		observation contracts.StatusObservation
		changes     bool
		login       string
		id          int64
		held        bool
	}{
		{"a webhook's status naming its sender", status("ci/preview", "4021", "status-sender[bot]", "99", ""), true, "status-sender[bot]", 99, false},
		{"Dispatch's read of the same status", status("ci/preview", "4021", "preview-bot[bot]", "41", o.Number), true, "preview-bot[bot]", 41, false},
		{"the webhook's status given again", status("ci/preview", "4021", "status-sender[bot]", "99", ""), false, "preview-bot[bot]", 41, false},
		{"Dispatch's read given again", status("ci/preview", "4021", "preview-bot[bot]", "41", o.Number), false, "preview-bot[bot]", 41, false},
		{"a webhook's status whose sender was GitHub's placeholder", status("ci/ghost", "4022", "", "", ""), true, "", 0, true},
		{"Dispatch's read of that status", status("ci/ghost", "4022", "ghost-bot[bot]", "42", o.Number), true, "ghost-bot[bot]", 42, false},
	} {
		changed, err := recordStatus(t, r.store, step.observation)
		if err != nil || changed != step.changes {
			t.Fatalf("%s: changed %t, %v; want changed %t", step.what, changed, err, step.changes)
		}
		name := step.observation.Context
		value := evidenceOf(t, r.store, o)
		i := slices.IndexFunc(value.Record.Statuses, func(s cievidence.Status) bool { return s.Context == name })
		if i < 0 || value.Record.Statuses[i].CreatorLogin != step.login || value.Record.Statuses[i].CreatorID != step.id || slices.Contains(value.HeldStatuses, name) != step.held {
			t.Fatalf("%s: the head's evidence record holds the statuses %+v, held for a read %v; want %s by %s (%d), held %t",
				step.what, value.Record.Statuses, value.HeldStatuses, name, step.login, step.id, step.held)
		}
		if step.observation.Number == "" {
			continue
		}
		st := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		if st.Ext == nil {
			t.Fatalf("%s: pull request 2's record keeps no Ext", step.what)
		}
		if newest := st.Ext.AllStatuses[name]; newest.CreatorLogin != step.login || newest.CreatorID != step.id {
			t.Fatalf("%s: pull request 2's record keeps %+v as the newest status of %s, want it by %s (%d)", step.what, newest, name, step.login, step.id)
		}
	}
}

// A late old pass after the head's evidence record expired settles nothing over newer evidence: a
// pull request's settled failure is seeded into the evidence record made again (the bridge), the
// late success makes the run unresolved, which is projected running, so no settlement passes it and
// a read is asked; the read answer settles it. No generation orders the record made again: the
// pull request's generation goes on from its record.
func TestAnExpiredRecordTakesNoLateOldPass(t *testing.T) {
	r := newBridgeRig(t)
	o := capturedEvidenceRun(t)
	o.Conclusion = "failure"
	observeEvidence(t, r.store, o)
	key := Key(o.Owner, o.Repo, o.Number, o.SHA)
	_, _, revision := storedRaw(t, r.store, key)
	cachedAt(t, r.store, key, revision)
	pub := &recPub{}
	runSummaryTick(r.store, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("the failure settled %d times, want once", pub.count())
	}
	settled := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)

	r.expireEvidence(t)
	if value, _, err := r.store.readEvidence(t.Context(), evidenceHeadOf(o)); err != nil || value.Seq != 0 {
		t.Fatalf("the evidence record did not expire: %+v, %v", value, err)
	}
	late := o
	late.Conclusion = "success"
	observeEvidence(t, r.store, late)

	value := evidenceOf(t, r.store, o)
	run := value.Record.CheckRuns[0]
	if !run.Unresolved || run.Conclusion != "" || value.Complete {
		t.Fatalf("the late pass was taken over the seeded failure: %+v", value)
	}
	assertEvidenceAsk(t, r.store, o, true)
	st := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
	if check := st.Checks[o.CheckName]; check.Status != "in_progress" || SettlementReady(st) || st.Generation <= settled.Generation {
		t.Fatalf("the record passes the late success or its generation went back: %+v", st)
	}
	_, _, revision = storedRaw(t, r.store, key)
	cachedAt(t, r.store, key, revision)
	runSummaryTick(r.store, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("a settlement followed the late pass: %+v", pub.last())
	}

	if _, _, err := r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: evidenceHeadOf(o), Read: cievidence.ReadPoint{Boundary: value.Seq, ReadAt: evidenceReadTime()}, CheckRuns: []cievidence.CheckRun{evidenceRun(o)}}); err != nil {
		t.Fatal(err)
	}
	// The read answer names no pull request; Dispatch's next read of the open pull request names it
	// and its record takes the settled run.
	if _, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{o}); err != nil {
		t.Fatal(err)
	}
	st = getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
	if check := st.Checks[o.CheckName]; check.Status != "completed" || check.Conclusion != "failure" {
		t.Fatalf("the read answer did not settle the run as GitHub read it: %+v", check)
	}
}

// The two Apps of the shared-name rows: App A is the captured run's own App (capturedEvidenceRun:
// id 15368, with the slug the capture lacks supplied), and App B the second App of
// testdata/main-build's capture (57789, other-app).
var (
	sharedAppA = [2]string{"15368", "octocoders-linter"}
	sharedAppB = [2]string{"57789", "other-app"}
)

// sharedRun is capturedEvidenceRun (contracts/testdata/ci/check_run-completed.json: run 3001 of
// Octocoders-linter on Codertocat/Hello-World#2, completed success) as app's run id of the same
// name: only its App id and slug, its check-run id, the run id its html_url ends with, and its
// conclusion changed.
func sharedRun(t *testing.T, app [2]string, id uint64, conclusion string) contracts.CIObservation {
	t.Helper()
	o := capturedEvidenceRun(t)
	o.AppID, o.AppSlug, o.CheckRunID, o.Conclusion = app[0], app[1], id, conclusion
	o.URL = "https://github.com/Codertocat/Hello-World/runs/" + strconv.FormatUint(id, 10)
	return o
}

// neutralRun is capturedEvidenceRun as App A's run 3002 of another name, advice, which GitHub
// concluded neutral: its name, check-run id, html_url's run id and conclusion changed.
func neutralRun(t *testing.T) contracts.CIObservation {
	t.Helper()
	o := sharedRun(t, sharedAppA, 3002, "neutral")
	o.CheckName = "advice"
	return o
}

// capturedStatus is the commit status contracts/testdata/github/<sha>/statuses.json holds, as
// Dispatch's read maps it onto the head of o.
func capturedStatus(t *testing.T, sha string, o contracts.CIObservation) contracts.StatusObservation {
	t.Helper()
	raw, err := os.ReadFile("../contracts/testdata/github/" + sha + "/statuses.json")
	if err != nil {
		t.Fatal(err)
	}
	var pages [][]map[string]any
	if err := json.Unmarshal(raw, &pages); err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 || len(pages[0]) != 1 {
		t.Fatalf("%s holds %d pages, want one status", sha, len(pages))
	}
	status, ok := contracts.GithubStatusObservation(pages[0][0], o.Owner, o.Repo, o.Number, o.SHA)
	if !ok {
		t.Fatalf("no status of %s", raw)
	}
	return status
}

// sharedStatuses are two commit statuses of one context on the head of o: 175d7a85's legion/tester
// success as captured, and 72bdb00e's scratch-proof-gate pending, created later, with only its
// context changed to legion/tester.
func sharedStatuses(t *testing.T, o contracts.CIObservation) (success, pending contracts.StatusObservation) {
	t.Helper()
	success = capturedStatus(t, "175d7a859059de58dca3d18822fd5e9d42adcdbf", o)
	pending = capturedStatus(t, "72bdb00e47895aee76f61839a701b33db54be9a6", o)
	pending.Context = success.Context
	return success, pending
}

// settleNow runs one summary pass of r's store at the moment r's fake stands, at a debounce of
// zero, once its copy holds each of keys' records as the bucket does, and answers the settlements
// the pass published, decoded.
func (r *bridgeRig) settleNow(t *testing.T, pub *recPub, logger *logging.Logger, keys ...string) []Summary {
	t.Helper()
	for _, key := range keys {
		_, _, revision := storedRaw(t, r.store, key)
		cachedAt(t, r.store, key, revision)
	}
	before := pub.count()
	runSummaryTick(r.store, pub, 0, logger)
	return settlementsOf(t, pub.all()[before:])
}

// settlementsOf is each envelope's settlement, decoded.
func settlementsOf(t *testing.T, envelopes []contracts.Envelope) []Summary {
	t.Helper()
	settlements := make([]Summary, len(envelopes))
	for i, env := range envelopes {
		if err := json.Unmarshal([]byte(env.Payload), &settlements[i]); err != nil {
			t.Fatalf("decode the settlement %s: %v", env.Payload, err)
		}
	}
	return settlements
}

// onlySettlement is the one settlement of settlements, failing the test on any other count.
func onlySettlement(t *testing.T, settlements []Summary, what string) Summary {
	t.Helper()
	if len(settlements) != 1 {
		t.Fatalf("%s: %d settlements published, want one: %+v", what, len(settlements), settlements)
	}
	return settlements[0]
}

// runOf is the check_runs entry of settlement named name, failing the test where it names none.
func runOf(t *testing.T, settlement Summary, name string) CheckRunRef {
	t.Helper()
	i := slices.IndexFunc(settlement.CheckRuns, func(run CheckRunRef) bool { return run.Name == name })
	if i < 0 {
		t.Fatalf("the settlement names no run of %s: %+v", name, settlement.CheckRuns)
	}
	return settlement.CheckRuns[i]
}

// settleAsTheBuildBefore leaves key's record as the build before's summary loop leaves a record
// it published and marked (testdata/main-build/verified-and-marked.json, captured): the build
// before's State, with no Ext and schema 1, marked settled, its emitted count one more and no
// claim, at the generation it stood at. It answers the record as that loop published it, before
// the mark.
func settleAsTheBuildBefore(t *testing.T, s *Store, key string) State {
	t.Helper()
	kv := s.watcher.KV().WatchHandle()
	entry, err := kv.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatal(err)
	}
	st.Ext, st.Claim = nil, nil
	published := st
	st.SettledEmitted, st.EmittedCount, st.Schema = true, st.EmittedCount+1, recordSchema
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := kv.Update(testnats.Context(t), key, raw, entry.Revision())
	if err != nil {
		t.Fatalf("settle %s as the build before: %v", key, err)
	}
	cachedAt(t, s, key, revision)
	return published
}

// A completion the build before took over a queued run carries no start: a pull request's record
// keeps none. Bridged, it takes none from the queued state either, whose start GitHub moves when the
// run starts, so the redelivery of that same completion to this build is the same observation, not a
// second one that leaves the run unresolved. This build's write then only restores what main's write
// dropped, so the record stays at main's generation (ce-v-mixed). The queued state is this build's
// own observation, or an entry of main's record that this build bridged, which keeps the queued
// start as its observed time.
func TestABridgedCompletionTakesNoStartFromTheQueuedRunItCompletes(t *testing.T) {
	completed := capturedEvidenceRun(t)
	queued := completed
	queued.Status, queued.Conclusion, queued.CompletedAt = "queued", "", ""
	queued.StartedAt, queued.ObservedAt = "2019-05-15T15:20:12Z", "2019-05-15T15:20:12Z"
	if queued.StartedAt == completed.StartedAt || completed.StartedAt == "" {
		t.Fatalf("the queued start %q must differ from the completion's %q", queued.StartedAt, completed.StartedAt)
	}
	other := completed
	other.CheckRunID, other.CheckName = completed.CheckRunID+1, "another check"
	for _, tc := range []struct {
		name   string
		queued func(t *testing.T, r *bridgeRig)
	}{
		{"this build's queued observation", func(t *testing.T, r *bridgeRig) { observeEvidence(t, r.store, queued) }},
		// The head's series wrote the pull request's record before main wrote it queued, so the
		// bridge knows the record and guards none of its runs (Option X stays out of the row).
		{"main's queued entry, bridged", func(t *testing.T, r *bridgeRig) {
			observeEvidence(t, r.store, other)
			if err := r.mainFold(t).Record(t.Context(), queued); err != nil {
				t.Fatal(err)
			}
			observeEvidence(t, r.store, other)
			value := evidenceOf(t, r.store, queued)
			if run := runIn(t, value, queued); run.Status != cievidence.RunQueued || run.StartedAt.IsZero() || value.guarded(run.ID) {
				t.Fatalf("the bridged queued entry is %+v (guarded %t), want it queued at its start and unguarded", run, value.guarded(run.ID))
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBridgeRig(t)
			tc.queued(t, r)
			if err := r.mainFold(t).Record(t.Context(), completed); err != nil {
				t.Fatal(err)
			}
			published := settleAsTheBuildBefore(t, r.store, keyOf(completed))
			observeEvidence(t, r.store, completed)
			if run := runIn(t, evidenceOf(t, r.store, completed), completed); run.Unresolved {
				t.Fatalf("the redelivered completion left the run unresolved: %+v", run)
			}
			st := getState(t, r.store, completed.Owner, completed.Repo, completed.Number, completed.SHA)
			if check := st.Checks[completed.CheckName]; check.Status != "completed" || check.Conclusion != completed.Conclusion || st.Generation != published.Generation {
				t.Fatalf("the record holds %+v at generation %d, want the completion at main's %d", check, st.Generation, published.Generation)
			}
		})
	}
}

// checkRunIDs is each check name of st's checks with its check-run id.
func checkRunIDs(st State) map[string]uint64 {
	ids := map[string]uint64{}
	for name, check := range st.Checks {
		ids[name] = uint64(check.CheckRunID)
	}
	return ids
}

// settledRunIDs is each name of settlement's check_runs with its id.
func settledRunIDs(settlement Summary) map[string]uint64 {
	ids := map[string]uint64{}
	for _, run := range settlement.CheckRuns {
		ids[run.Name] = run.ID
	}
	return ids
}

// A record main can hold hashes as main hashes it: main's own snapshot of each record it claimed or
// published (testdata/main-build: settled-with-claim.json's claim, and the snapshot of each
// envelope main published) is this build's Hash of that record, and of this build's record of the
// same two runs, which holds Ext with no other run and no status that is not terminal. A record
// main cannot hold hashes otherwise: one where another App's newest run of a shared name stands
// beside the name's run of highest id (sharedRun), and one whose context's newest status is pending
// (sharedStatuses); its snapshot moves when that run or that status changes.
func TestTheSnapshotOfARecordTheBuildBeforeCanHoldIsItsSnapshot(t *testing.T) {
	var mainHash string
	for _, fixture := range []string{"settled-with-claim", "verified-and-marked"} {
		var st State
		if err := json.Unmarshal(mainBuildFile(t, fixture+".json"), &st); err != nil {
			t.Fatal(err)
		}
		var env contracts.Envelope
		if err := json.Unmarshal(mainBuildFile(t, fixture+".envelope.json"), &env); err != nil {
			t.Fatal(err)
		}
		var published Summary
		if err := json.Unmarshal([]byte(env.Payload), &published); err != nil {
			t.Fatal(err)
		}
		if st.Hash() != published.Snapshot || st.Claim != nil && st.Claim.Hash != published.Snapshot {
			t.Fatalf("%s: this build hashes main's record %s, main published %s and claimed %+v", fixture, st.Hash(), published.Snapshot, st.Claim)
		}
		mainHash = published.Snapshot
	}

	r := newBridgeRig(t)
	observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildBuildRun))
	observeEvidence(t, r.store, mainBuildRun(t, "check_run", mainBuildLintRun))
	derived := getState(t, r.store, mainBuildHead.owner, mainBuildHead.repo, mainBuildHead.number, mainBuildHead.sha)
	if derived.Ext == nil || derived.Hash() != mainHash {
		t.Fatalf("this build's record of main's two runs hashes %s with Ext %+v, want main's %s", derived.Hash(), derived.Ext, mainHash)
	}

	o := sharedRun(t, sharedAppA, 100, "failure")
	observeEvidence(t, r.store, o)
	observeEvidence(t, r.store, sharedRun(t, sharedAppB, 200, "success"))
	snapshot := func() (State, string) {
		st := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		return st, st.Hash()
	}
	shared, sharedHash := snapshot()
	asMain := shared
	asMain.Ext = nil
	if asMain.Hash() == sharedHash {
		t.Fatalf("App A's run %+v beside the name's run of highest id moves no snapshot", shared.Ext)
	}
	observeEvidence(t, r.store, sharedRun(t, sharedAppA, 150, "success"))
	if _, again := snapshot(); again == sharedHash {
		t.Fatal("App A's newest run of the shared name changed, and the snapshot did not move")
	}
	_, beforeStatuses := snapshot()
	success, pending := sharedStatuses(t, o)
	if _, err := r.writer.RecordStatus(t.Context(), success); err != nil {
		t.Fatal(err)
	}
	withSuccess, successHash := snapshot()
	if successHash == beforeStatuses {
		t.Fatal("a status of a new context moved no snapshot")
	}
	if _, err := r.writer.RecordStatus(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	withPending, pendingHash := snapshot()
	// The same record with the success as its context's newest status hashes as before it.
	asSuccess := withPending
	ext := *withPending.Ext
	ext.AllStatuses = withSuccess.Ext.AllStatuses
	asSuccess.Ext = &ext
	if pendingHash == successHash || asSuccess.Hash() != successHash || !reflect.DeepEqual(withPending.Statuses, withSuccess.Statuses) {
		t.Fatalf("a newer pending status hashes %s (success %s, with the success newest %s) with statuses %+v, want its own snapshot and the success kept",
			pendingHash, successHash, asSuccess.Hash(), withPending.Statuses)
	}
}

// Restoring the extension on an already-settled legacy record leaves its generation and settlement
// unchanged while evidence is active. Without active evidence, Option X first projects every
// legacy run in progress and re-arms once. Repeating that write neither re-arms nor commits again.
func TestRestoringTheExtensionTheBuildBeforeDroppedRearmsNothing(t *testing.T) {
	for _, active := range []bool{true, false} {
		t.Run("active evidence "+strconv.FormatBool(active), func(t *testing.T) {
			g := newGuardRig(t)
			runs := []contracts.CIObservation{
				mainBuildRun(t, "check_run", mainBuildBuildRun), mainBuildRun(t, "check_run", mainBuildLintRun),
			}
			if active {
				for _, run := range runs {
					observeEvidence(t, g.store, run)
				}
			}
			key := mainBuildHead.key()
			putRaw(t, g.store, key, mainBuildFile(t, "verified-and-marked.json"))
			h := mainBuildHead
			before := getState(t, g.store, h.owner, h.repo, h.number, h.sha)
			if _, err := g.writer.RecordRuns(t.Context(), runs); err != nil {
				t.Fatal(err)
			}
			after := getState(t, g.store, h.owner, h.repo, h.number, h.sha)
			if after.Ext == nil || after.Schema != derivedSchema || after.EmittedCount != before.EmittedCount || after.Claim != nil {
				t.Fatalf("restoring the extension lost legacy fields: before %+v, after %+v", before, after)
			}
			if active {
				if after.Generation != before.Generation || !after.SettledEmitted ||
					after.LastEventAt != before.LastEventAt || after.SettledHash != before.SettledHash {
					t.Fatalf("restoring Ext with active evidence re-armed the record:\nbefore %+v\nafter %+v", before, after)
				}
				g.assertSeeded(t, 0, runs[0], "", "")
			} else {
				if after.Generation != before.Generation+1 || after.SettledEmitted || after.SettledHash != "" {
					t.Fatalf("Option X did not re-arm the legacy record exactly once: before %+v, after %+v", before, after)
				}
				value := evidenceOf(t, g.store, runs[0])
				for _, run := range runs {
					liveGuard(t, value, run)
					if check := after.Checks[run.CheckName]; check.Status != "in_progress" || check.Conclusion != "" {
						t.Fatalf("a direct record reader can pass the legacy run while it waits: %+v", check)
					}
				}
				assertEvidenceAsk(t, g.store, runs[0], true)
				_, _, revision := storedRaw(t, g.store, key)
				if _, err := g.writer.RecordRuns(t.Context(), runs); err != nil {
					t.Fatal(err)
				}
				if _, _, again := storedRaw(t, g.store, key); again != revision {
					t.Fatalf("repeating the guarded write changed the record, revision %d to %d", revision, again)
				}
				g.assertSeeded(t, 1, runs[0], value.Series, guardByLegacyRecord)
			}
			if settlements := g.settleNow(t, g.pub, g.logger, key); len(settlements) != 0 {
				t.Fatalf("restoring the extension published an unauthorized settlement: %+v", settlements)
			}
		})
	}
}

// A pull request's record that holds what the head's evidence record lacks is not settled as it
// stands: this build folds it into the evidence record first (the bridge), before a claim and before
// a publish, and settles only the record written again from it.
//
//   - A run main wrote into the record after this build's last write: the pass bridges it and
//     claims nothing, and the next pass settles the record naming main's run.
//   - A run the evidence record lost between this build's claim and its publish, as the bucket's
//     backstop removes an expired head's values: the publish bridges the record first, so the
//     evidence record holds the run again, held, and the record publishes once its claim still
//     holds on the record written again, carrying the evidence record's new sequence.
//   - A record derived from a newer evidence record than the one a write holds: the write changes
//     nothing of it.
func TestARecordOutOfStepWithItsHeadRecordIsNotSettledHere(t *testing.T) {
	t.Run("a run main wrote after this build's last write", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		observeEvidence(t, r.store, o)
		late := sharedRun(t, sharedAppB, 200, "failure")
		late.CheckName = "late"
		if err := r.mainFold(t).Record(t.Context(), late); err != nil {
			t.Fatal(err)
		}
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		pub := &recPub{}
		if settlements := r.settleNow(t, pub, logging.New("test"), key); len(settlements) != 0 {
			t.Fatalf("a record holding a run the evidence record lacks settled as it stood: %+v", settlements)
		}
		if i := slices.IndexFunc(evidenceOf(t, r.store, o).Record.CheckRuns, func(run cievidence.CheckRun) bool { return run.ID == 200 }); i < 0 {
			t.Fatal("the pass bridged no run of main's into the evidence record")
		}
		settled := onlySettlement(t, r.settleNow(t, pub, logging.New("test"), key), "the pass after the bridge")
		if run := runOf(t, settled, "late"); run.ID != 200 || !slices.Contains(settled.Failed.Checks, "late") {
			t.Fatalf("the settlement after the bridge lacks main's failed run: %+v", settled)
		}
	})

	t.Run("a run the evidence record lost between the claim and the publish", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "failure")
		observeEvidence(t, r.store, o)
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		_, _, revision := storedRaw(t, r.store, key)
		cachedAt(t, r.store, key, revision)
		cached, _ := r.store.cached(key)
		now := r.fake.Now().UnixMilli()
		claimed, ok, err := r.store.ClaimSettlement(key, cached.Hash(), cached.Generation, now, 0)
		if err != nil || !ok {
			t.Fatalf("this build's claim: %v, %v", ok, err)
		}
		r.expireEvidence(t)
		pub := &recPub{}
		testSummarizer(r.store, 0).publish(pub, logging.New("test"), key, o.SHA, claimed.Generation, claimed.Claim.Hash, claimed.Claim.ClaimedAt, 0, now)
		value := evidenceOf(t, r.store, o)
		if len(value.Record.CheckRuns) != 1 || value.Record.CheckRuns[0].ID != 100 || !value.Record.CheckRuns[0].Held {
			t.Fatalf("the publish did not bridge the record into the evidence record first: %+v", value)
		}
		settled := onlySettlement(t, settlementsOf(t, pub.all()), "the publish of the bridged record")
		st := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		if settled.Generation != claimed.Generation || settled.Snapshot != claimed.Hash() || st.Ext == nil || st.Ext.EvidenceSeq != value.Seq || !st.SettledEmitted {
			t.Fatalf("the settlement %+v of the record %+v is not the claim's on the record the bridge wrote from evidence %d", settled, st, value.Seq)
		}
	})

	t.Run("a record of a newer evidence record", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		observeEvidence(t, r.store, o)
		older := evidenceOf(t, r.store, o)
		observeEvidence(t, r.store, sharedRun(t, sharedAppA, 300, "success"))
		st := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		stale := false
		if changed := r.store.settlementFrom(older, nil, &stale)(&st); changed || stale {
			t.Fatalf("a write holding evidence %d changed a record of evidence %d (stale %t)", older.Seq, st.Ext.EvidenceSeq, stale)
		}
	})
}

// Each build claims, publishes and marks only its own claim. A claim main holds is neither
// published nor written here: this build's passes within its window publish nothing and leave the
// record main stored while its loop held the claim (testdata/main-build/settled-with-claim.json)
// byte for byte, and once main marks it, they publish nothing of it either. Main's claim of a
// record this build wrote is stored as main stores every record, with no ext at schema 1, while
// main's loop publishes it. A claim of this build's whose record main's build writes before this
// build publishes, with a run the head's evidence record lacks, is published nothing of and not
// marked here, and this build's next write folds main's run into the evidence record.
func TestAClaimOfTheOtherBuildIsNeitherPublishedNorMarkedHere(t *testing.T) {
	t.Run("main's claim", func(t *testing.T) {
		r := newBridgeRig(t)
		key := mainBuildHead.key()
		raw := mainBuildFile(t, "settled-with-claim.json")
		putRaw(t, r.store, key, raw)
		r.fake.Advance(5 * time.Second)
		pub := &recPub{}
		runSummaryTick(r.store, pub, 5*time.Second, logging.New("test"))
		if stored, _, _ := storedRaw(t, r.store, key); pub.count() != 0 || !bytes.Equal(stored, raw) {
			t.Fatalf("this build published %d settlements of main's claim or wrote its record:\nmain %s\nnow  %s", pub.count(), raw, stored)
		}
		settleAsTheBuildBefore(t, r.store, key)
		marked, _, _ := storedRaw(t, r.store, key)
		runSummaryTick(r.store, pub, 5*time.Second, logging.New("test"))
		if stored, _, _ := storedRaw(t, r.store, key); pub.count() != 0 || !bytes.Equal(stored, marked) {
			t.Fatalf("this build published %d settlements of the record main marked or wrote it", pub.count())
		}
	})

	t.Run("main's claim of a record this build wrote", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		observeEvidence(t, r.store, o)
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		main := r.mainFold(t)
		_, _, revision := storedRaw(t, main, key)
		cachedAt(t, main, key, revision)
		runStuck(t, func(pub Publisher) {
			testSummarizer(main, 0).pass(t.Context(), pub, logging.New("test"), r.fake.Now().UnixMilli())
		})
		if _, wire, _ := storedRaw(t, r.store, key); wire["claim"] == nil || wire["ext"] != nil || string(wire["schema"]) != "1" {
			t.Fatalf("main's claim stored claim %s, ext %s and schema %s; want main's claim with no ext at schema 1", wire["claim"], wire["ext"], wire["schema"])
		}
	})

	t.Run("main writes between this build's claim and its publish", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		observeEvidence(t, r.store, o)
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		_, _, revision := storedRaw(t, r.store, key)
		cachedAt(t, r.store, key, revision)
		cached, _ := r.store.cached(key)
		now := r.fake.Now().UnixMilli()
		claimed, ok, err := r.store.ClaimSettlement(key, cached.Hash(), cached.Generation, now, 0)
		if err != nil || !ok {
			t.Fatalf("this build's claim: %v, %v", ok, err)
		}
		late := sharedRun(t, sharedAppB, 200, "failure")
		late.CheckName = "late"
		if err := r.mainFold(t).Record(t.Context(), late); err != nil {
			t.Fatal(err)
		}
		pub := &recPub{}
		testSummarizer(r.store, 0).publish(pub, logging.New("test"), key, o.SHA, claimed.Generation, claimed.Claim.Hash, claimed.Claim.ClaimedAt, 0, now)
		st := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		if pub.count() != 0 || st.SettledEmitted || st.EmittedCount != 0 {
			t.Fatalf("this build published %d settlements for a claim main's write replaced, or marked it: %+v", pub.count(), st)
		}
		success, _ := sharedStatuses(t, o)
		if _, err := r.writer.RecordStatus(t.Context(), success); err != nil {
			t.Fatal(err)
		}
		value := evidenceOf(t, r.store, o)
		if i := slices.IndexFunc(value.Record.CheckRuns, func(run cievidence.CheckRun) bool { return run.ID == 200 }); i < 0 || !value.Record.CheckRuns[i].Held {
			t.Fatalf("this build's next write did not fold main's run into the evidence record, held: %+v", value.Record.CheckRuns)
		}
	})
}

// While main settles a pull request during the rolling deploy, its settlement takes main's groups.
// When this build next writes a record main last settled, here Dispatch's read of the same runs,
// which changes no evidence, and its groups differ from main's, it re-arms the record, and the
// settlement it then publishes carries the same check-run ids in this build's groups at the exact
// generation the snapshot policy gives, sealRecord unchanged (D13), g being main's: with active
// evidence on a record the series bridged or wrote before main's write, the restoring write moves
// it to g+1 and the settlement is published at g+1; under Option X -- no active evidence, or a
// record main made that the series first bridges after its first change -- the guarded projection
// is g+1, the guarded write repeated and the covering bare read answer leave it at g+1, the
// explicit named write after the read moves it to g+2, its repeat leaves it at g+2, and the
// settlement is published at g+2. Each is exact, so a third increment fails. Main groups a shared
// name by its run of highest id alone, so App B's pass hid App A's failure; and it groups a neutral
// run passed.
func TestAMainSettlementWhoseGroupsDifferIsPublishedAgainAtTheNextGeneration(t *testing.T) {
	for _, tc := range []struct {
		name  string
		runs  func(t *testing.T) []contracts.CIObservation
		check func(t *testing.T, settled Summary)
	}{
		{"a shared name whose run of highest id passed", func(t *testing.T) []contracts.CIObservation {
			return []contracts.CIObservation{sharedRun(t, sharedAppA, 100, "failure"), sharedRun(t, sharedAppB, 200, "success")}
		}, func(t *testing.T, settled Summary) {
			if !slices.Equal(settled.Failed.Checks, []string{"Octocoders-linter"}) || len(settled.Passed.Checks) != 0 {
				t.Fatalf("the settlement at the next generation hides App A's failure: %+v", settled)
			}
		}},
		{"a neutral run", func(t *testing.T) []contracts.CIObservation {
			return []contracts.CIObservation{sharedRun(t, sharedAppA, 100, "success"), neutralRun(t)}
		}, func(t *testing.T, settled Summary) {
			if !slices.Equal(settled.Skipped.Checks, []string{"advice"}) || !slices.Equal(settled.Passed.Checks, []string{"Octocoders-linter"}) {
				t.Fatalf("the settlement at the next generation groups the neutral run as main does: %+v", settled)
			}
		}},
	} {
		for _, mode := range []struct {
			name    string
			guarded bool
			prepare func(t *testing.T, g *guardRig, runs []contracts.CIObservation)
		}{
			{"active evidence on a record the series wrote", false, func(t *testing.T, g *guardRig, runs []contracts.CIObservation) {
				for _, run := range runs {
					observeEvidence(t, g.store, run)
				}
			}},
			{"no active evidence", true, func(t *testing.T, g *guardRig, runs []contracts.CIObservation) {
				for _, run := range runs {
					observeEvidence(t, g.store, run)
				}
			}},
			{"a record main made that the series first bridges after its first change", true, func(t *testing.T, g *guardRig, runs []contracts.CIObservation) {
				fold := g.mainFold(t)
				for _, run := range runs {
					other := run
					other.Number = "9"
					observeEvidence(t, g.store, other)
					if err := fold.Record(t.Context(), run); err != nil {
						t.Fatal(err)
					}
				}
			}},
		} {
			t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
				g := newGuardRig(t)
				runs := tc.runs(t)
				mode.prepare(t, g, runs)
				o := runs[0]
				key := keyOf(o)
				published := settleAsTheBuildBefore(t, g.store, key)
				t.Logf("main settlement generation=%d ids=%v", published.Generation, checkRunIDs(published))
				if mode.name == "no active evidence" {
					g.expire(t, expiryPaths[1], o)
				}
				if _, err := g.writer.RecordRuns(t.Context(), runs); err != nil {
					t.Fatal(err)
				}
				st := g.record(t, o)
				t.Logf("projection generation=%d emitted=%t", st.Generation, st.SettledEmitted)
				if st.Generation != published.Generation+1 || st.SettledEmitted || st.SettledHash != "" || st.Ext == nil ||
					!mode.guarded && st.LastEventAt != published.LastEventAt {
					t.Fatalf("this build's write over main's settlement %+v did not re-arm it at exactly generation %d: %+v", published, published.Generation+1, st)
				}
				want := published.Generation + 1
				if mode.guarded {
					atGeneration := func(what string, generation uint64) {
						t.Helper()
						got := g.record(t, o).Generation
						t.Logf("%s generation=%d", what, got)
						if got != generation {
							t.Fatalf("%s left the record at generation %d, want exactly %d (main's %d)", what, got, generation, published.Generation)
						}
					}
					g.settleNothing(t, o, "the guarded legacy record before a read")
					value := evidenceOf(t, g.store, o)
					if !value.hasLiveGuard() {
						t.Fatal("the legacy record with no active evidence seeded no guard")
					}
					assertEvidenceAsk(t, g.store, o, true)
					if _, err := g.writer.RecordRuns(t.Context(), runs); err != nil {
						t.Fatal(err)
					}
					atGeneration("the repeated guarded write", published.Generation+1)
					g.answer(t, evidenceHeadOf(o), value.Seq, runs...)
					if read := evidenceOf(t, g.store, o); read.hasLiveGuard() || read.LegacyGuardAt != 0 {
						t.Fatalf("the qualifying read did not clear the guard: %+v", read.Guards)
					}
					atGeneration("the covering bare read answer", published.Generation+1)
					if _, err := g.writer.RecordRuns(t.Context(), runs); err != nil {
						t.Fatal(err)
					}
					atGeneration("the explicit named write", published.Generation+2)
					if _, err := g.writer.RecordRuns(t.Context(), runs); err != nil {
						t.Fatal(err)
					}
					atGeneration("the repeated named write", published.Generation+2)
					want = published.Generation + 2
				}
				settled := onlySettlement(t, g.settle(t, o), "the pass after the re-arm and any required read")
				t.Logf("published envelope generation=%d ids=%v", settled.Generation, settledRunIDs(settled))
				if settled.Generation != want || !reflect.DeepEqual(settledRunIDs(settled), checkRunIDs(published)) {
					t.Fatalf("the settlement %+v is not at exactly generation %d (main's %d) with main's ids %v", settled, want, published.Generation, checkRunIDs(published))
				}
				tc.check(t, settled)
			})
		}
	}
}

// A name's run of highest id that main wrote is never replaced by a run of lower id this build
// holds: App B's failure at id 400, which only main's listener took, is bridged into the evidence
// record at this build's next write, here a late observation of App A's failure at id 100, and the
// record and its settlement name the run of id 400 whole, failed, beside App A's newest run, 300.
func TestThisBuildNeverWritesALowerIDOverARunTheBuildBeforeWrote(t *testing.T) {
	r := newBridgeRig(t)
	o := sharedRun(t, sharedAppA, 300, "success")
	observeEvidence(t, r.store, o)
	if err := r.mainFold(t).Record(t.Context(), sharedRun(t, sharedAppB, 400, "failure")); err != nil {
		t.Fatal(err)
	}
	observeEvidence(t, r.store, sharedRun(t, sharedAppA, 100, "failure"))
	st := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
	entry := st.Checks[o.CheckName]
	if entry.CheckRunID != 400 || entry.Conclusion != "failure" || entry.AppID != sharedAppB[0] || entry.URL != sharedRun(t, sharedAppB, 400, "failure").URL {
		t.Fatalf("this build wrote a lower id over main's run 400: %+v", entry)
	}
	if st.Ext == nil || len(st.Ext.OtherRuns) != 1 || st.Ext.OtherRuns[0].CheckRunID != 300 {
		t.Fatalf("the record keeps %+v beside the name's run of highest id, want App A's newest, 300", st.Ext)
	}
	settled := onlySettlement(t, r.settleNow(t, &recPub{}, logging.New("test"), Key(o.Owner, o.Repo, o.Number, o.SHA)), "the record")
	if run := runOf(t, settled, o.CheckName); run.ID != 400 || run.Conclusion != "failure" || !slices.Contains(settled.Failed.Checks, o.CheckName) {
		t.Fatalf("the settlement names %+v, want main's run 400, failed: %+v", run, settled)
	}
}

// A head whose pull request's record its evidence record accounts for is claimed and published as
// any other while the head owes a whole read (evidenceValue.AskReason): the claim's bridge
// (bridgeBeforeClaim) and the publish's (bridgeBeforePublish) each write nothing and renew the head's
// read request, and the settlement is published. A renewal the bus refuses fails that claim, as any
// failure of the bucket fails it: the record stays unclaimed and the request where it was, and the
// next claim takes the record.
func TestAnAccountedHeadIsClaimedAndPublishedWhileItsReadRequestRenews(t *testing.T) {
	r := newBridgeRig(t)
	o := sharedRun(t, sharedAppA, 100, "failure")
	head := evidenceHeadOf(o)
	key := Key(o.Owner, o.Repo, o.Number, o.SHA)
	observeEvidence(t, r.store, o)
	listed := listedAsk(t, r.writer, head)
	made := evidenceOf(t, r.store, o)
	refused := errors.New("the bus refused the renewal")
	wrapAsks(t, r.store, head, nil).next(nil, refused, nil)
	_, _, revision := storedRaw(t, r.store, key)
	cachedAt(t, r.store, key, revision)
	cached, _ := r.store.cached(key)
	now := r.fake.Now().UnixMilli()
	if _, claimed, err := r.store.ClaimSettlement(key, cached.Hash(), cached.Generation, now, 0); !errors.Is(err, refused) || claimed {
		t.Fatalf("the claim whose renewal the bus refused answered %t, %v; want no claim and the refusal", claimed, err)
	}
	if revision, _ := askedAt(t, r.store, head); revision != listed || getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA).Claim != nil {
		t.Fatalf("the refused claim left the read request at %d, want it at the listed %d, and the record unclaimed", revision, listed)
	}
	claimed, ok, err := r.store.ClaimSettlement(key, cached.Hash(), cached.Generation, now, 0)
	if err != nil || !ok {
		t.Fatalf("the next claim: %t, %v", ok, err)
	}
	atClaim, asked := askedAt(t, r.store, head)
	if !asked || atClaim <= listed {
		t.Fatalf("the claim left the read request at %d (a request: %t), want it renewed past the listed %d", atClaim, asked, listed)
	}
	pub := &recPub{}
	testSummarizer(r.store, 0).publish(pub, logging.New("test"), key, o.SHA, claimed.Generation, claimed.Claim.Hash, claimed.Claim.ClaimedAt, 0, now)
	if settled := onlySettlement(t, settlementsOf(t, pub.all()), "the publish of a head that owes a read"); settled.Generation != claimed.Generation || settled.Snapshot != claimed.Hash() {
		t.Fatalf("the settlement %+v is not the claim's, generation %d snapshot %s", settled, claimed.Generation, claimed.Hash())
	}
	atPublish, asked := askedAt(t, r.store, head)
	if !asked || atPublish <= atClaim {
		t.Fatalf("the publish left the read request at %d (a request: %t), want it renewed past the claim's %d", atPublish, asked, atClaim)
	}
	if v := evidenceOf(t, r.store, o); v.Seq != made.Seq || v.AskReason == "" {
		t.Fatalf("the claim and the publish left the record at %d asking %q, want it unwritten at %d and owing its read", v.Seq, v.AskReason, made.Seq)
	}
}

// A head whose read a `status` webhook deferred (ReadDeferred) asks that read once a bridge holds a
// run of it for a read (askForHeldRuns). A pull request's record the build before wrote at the head
// (testdata/main-build/check-without-app-id.json) gives a run with no App, which the evidence record
// holds. An answer that could not read the head (RecordUnreadable) bridges that record, a cause newer
// than the answer's boundary, so it discharges nothing: the series owes the held run's read, no
// longer deferred, and the answer writes the read request. The claim's and the publish's bridge name
// the record's pull request, which ends the deferral by itself (settleDeferredRead); this answer's
// bridge names none.
func TestARunABridgeHoldsEndsAReadAStatusDeferred(t *testing.T) {
	r := newBridgeRig(t)
	head := cievidence.Head{Owner: mainBuildHead.owner, Repo: mainBuildHead.repo, SHA: mainBuildHead.sha}
	asked := func() bool {
		_, err := r.store.kv().WatchHandle().Get(t.Context(), cievidence.AskKey(head))
		return err == nil
	}
	if err := r.store.RecordStatus(t.Context(), contracts.StatusObservation{
		Owner: head.Owner, Repo: head.Repo, SHA: head.SHA, ID: "4051", Context: "ci/preview", State: "success",
		CreatedAt: "2026-12-01T10:05:00Z", CreatorLogin: "preview-bot[bot]", CreatorID: "41", Webhook: true,
	}); err != nil {
		t.Fatal(err)
	}
	deferred, _, err := r.store.readEvidence(t.Context(), head)
	if err != nil {
		t.Fatal(err)
	}
	if !deferred.ReadDeferred || deferred.AskReason == "" || asked() {
		t.Fatalf("the webhook's status left the series owing %q, deferred %t, a request written %t; want a read deferred and none asked",
			deferred.AskReason, deferred.ReadDeferred, asked())
	}
	putRaw(t, r.store, mainBuildHead.key(), mainBuildFile(t, "check-without-app-id.json"))
	if _, err := r.writer.RecordUnreadable(t.Context(), head, deferred.Seq, "GitHub answered 404 Not Found"); err != nil {
		t.Fatal(err)
	}
	owed, _, err := r.store.readEvidence(t.Context(), head)
	if err != nil {
		t.Fatal(err)
	}
	if !owed.hasHeldRun() || owed.ReadDeferred || owed.AskReason == "" || !asked() {
		t.Fatalf("the answer that bridged the build before's record left a held run %t, the series owing %q, deferred %t, a request written %t; want the held run's read asked",
			owed.hasHeldRun(), owed.AskReason, owed.ReadDeferred, asked())
	}
}

// olderAnswer is the answer of a read of o's head at boundary: GitHub's run o, whole, read at the
// rig's read time.
func olderAnswer(o contracts.CIObservation, boundary uint64) cievidence.ReadAnswer {
	return cievidence.ReadAnswer{Head: evidenceHeadOf(o), Read: cievidence.ReadPoint{Boundary: boundary, ReadAt: evidenceReadTime()}, CheckRuns: []cievidence.CheckRun{evidenceRun(o)}}
}

// A read answer renews the head's read request only for a cause newer than its boundary that leaves
// the head owing a read, and otherwise discharges it, so that Dispatch's delete at the revision it
// listed leaves no request and the next listing reads nothing: a whole answer, one that leaves a run
// held (its App's slug GitHub gave neither the observation nor the read), a partial answer
// (RecordPartialAnswer) and an answer that cannot read the head (RecordUnreadable), each of what its
// boundary covered, renew nothing, and the last clears the reason the head owed a read. A partial
// answer and an unreadable answer after a change past the boundary -- a completion of the run that
// differs from the read's, which no answer of an older read settles -- renew it past the change's
// own renewal, the unreadable one keeping the reason the head owed, so Dispatch's delete is refused.
// An answer whose renewal the bus refuses is no answer: it commits its record change and answers the
// refusal, so Dispatch keeps the request it listed.
func TestAReadAnswerRenewsItsRequestOnlyForACauseNewerThanItsBoundary(t *testing.T) {
	const unread = "the head's statuses list was not read: GitHub answered 403"
	const refusal = "GitHub answered 404 Not Found"
	whole := func(t *testing.T, r *bridgeRig, o contracts.CIObservation, boundary uint64) error {
		_, _, err := r.writer.RecordAnswer(t.Context(), olderAnswer(o, boundary))
		return err
	}
	partial := func(t *testing.T, r *bridgeRig, o contracts.CIObservation, boundary uint64) error {
		_, err := r.writer.RecordPartialAnswer(t.Context(), olderAnswer(o, boundary), unread)
		return err
	}
	unreadable := func(t *testing.T, r *bridgeRig, o contracts.CIObservation, boundary uint64) error {
		_, err := r.writer.RecordUnreadable(t.Context(), evidenceHeadOf(o), boundary, refusal)
		return err
	}
	differing := func(t *testing.T, r *bridgeRig, o contracts.CIObservation) {
		later := o
		later.Conclusion = "failure"
		observeEvidence(t, r.store, later)
	}
	for _, row := range []struct {
		name   string
		held   bool
		change func(*testing.T, *bridgeRig, contracts.CIObservation)
		answer func(*testing.T, *bridgeRig, contracts.CIObservation, uint64) error
		renews bool
	}{
		{"a whole answer of what its boundary covered", false, nil, whole, false},
		{"a whole answer that leaves a run held, of what its boundary covered", true, nil, whole, false},
		{"a partial answer of what its boundary covered", false, nil, partial, false},
		{"a partial answer after a change past its boundary", false, differing, partial, true},
		{"an unreadable answer of what its boundary covered", false, nil, unreadable, false},
		{"an unreadable answer after a change past its boundary", false, differing, unreadable, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newBridgeRig(t)
			o := sharedRun(t, sharedAppA, 100, "success")
			if row.held {
				o.AppSlug = ""
			}
			head := evidenceHeadOf(o)
			observeEvidence(t, r.store, o)
			listed := listedAsk(t, r.writer, head)
			boundary := boundaryOf(t, r.writer, head)
			if row.change != nil {
				row.change(t, r, o)
			}
			before, _ := askedAt(t, r.store, head)
			if err := row.answer(t, r, o, boundary); err != nil {
				t.Fatal(err)
			}
			after, asked := askedAt(t, r.store, head)
			v := evidenceOf(t, r.store, o)
			if v.holdsForRead() != row.held {
				t.Fatalf("the answer left the record holding for a read: %t, want %t", v.holdsForRead(), row.held)
			}
			if !row.renews {
				// A held run the answer returned still lacking a field is one no read can make
				// whole: the answer marks it and asks nothing for it.
				if after != before || v.AskReason != "" || v.unmendable(int64(o.CheckRunID)) != row.held {
					t.Fatalf("the answer left the read request at %d after %d, the record asking %q and the marks %v; want no renewal, no reason, and the held run marked",
						after, before, v.AskReason, v.Unmendable)
				}
				doneAsking(t, r.writer, head, listed)
				noAsks(t, r.writer)
				return
			}
			if !asked || after <= before || v.AskReason == "" {
				t.Fatalf("the answer left the read request at %d (a request: %t) after the change's %d and the record asking %q; want it renewed and a read owed",
					after, asked, before, v.AskReason)
			}
			doneAsking(t, r.writer, head, listed)
			if next := listedAsk(t, r.writer, head); next != after {
				t.Fatalf("the listing after the delete at %d names %d, want the answer's %d", listed, next, after)
			}
		})
	}

	t.Run("an answer whose renewal the bus refuses", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		head := evidenceHeadOf(o)
		observeEvidence(t, r.store, o)
		boundary := boundaryOf(t, r.writer, head)
		differing(t, r, o)
		before, _ := askedAt(t, r.store, head)
		refused := errors.New("the bus refused the renewal")
		wrapAsks(t, r.writer.store, head, nil).next(nil, refused, nil)
		seq, _, err := r.writer.RecordAnswer(t.Context(), olderAnswer(o, boundary))
		if !errors.Is(err, refused) {
			t.Fatalf("the answer whose renewal the bus refused answered %v, want the refusal", err)
		}
		if v := evidenceOf(t, r.store, o); seq == 0 || v.Seq != seq || !v.AnswersRead {
			t.Fatalf("the answer committed %d, the record stands at %d answering the read %t; want the answer's change committed", seq, v.Seq, v.AnswersRead)
		}
		if after, _ := askedAt(t, r.store, head); after != before {
			t.Fatalf("the refused renewal moved the read request from %d to %d", before, after)
		}
	})
}

// A hold the build before's record brings into a head's evidence record after Dispatch read the
// boundary of its answer -- a commit status, which that record keeps with no GitHub id or creator,
// and a queued run, which it keeps with no App slug or suite -- is a cause the answer's read did not
// cover, however it arrives: bridged by a listener's write of the head, whose sequence passes the
// boundary, or by the answer's own write, whose snapshot holds no sequence past it, and none at all
// once the bucket's backstop removed the head's evidence record. The answer leaves the hold standing
// and renews the request, so Dispatch's delete at the revision it listed is refused; the next whole
// answer reads the status or the run whole, ends the hold, renews nothing, and its delete leaves no
// request to list. GitHub's queued run starts when the build before's entry says it did, as
// CompareRun needs to take a read of a queued run for the state the entry holds.
func TestAHoldBridgedPastTheBoundaryKeepsTheRequestUntilAWholeAnswerEndsIt(t *testing.T) {
	status := func(t *testing.T, o contracts.CIObservation) contracts.StatusObservation {
		return capturedStatus(t, "175d7a859059de58dca3d18822fd5e9d42adcdbf", o)
	}
	queued := func(t *testing.T) contracts.CIObservation {
		run := queuedAfter(sharedRun(t, sharedAppB, 300, ""))
		run.CheckRunID, run.CheckName = 300, "late"
		return run
	}
	for _, hold := range []struct {
		name  string
		write func(*testing.T, *bridgeRig, contracts.CIObservation)
		whole func(*testing.T, *cievidence.ReadAnswer, contracts.CIObservation)
	}{
		{"a commit status", func(t *testing.T, r *bridgeRig, o contracts.CIObservation) {
			if _, err := r.mainFold(t).recordStatus(t.Context(), status(t, o)); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, answer *cievidence.ReadAnswer, o contracts.CIObservation) {
			answer.Statuses = append(answer.Statuses, evidenceStatus(status(t, o)))
		}},
		{"a queued run", func(t *testing.T, r *bridgeRig, _ contracts.CIObservation) {
			if err := r.mainFold(t).Record(t.Context(), queued(t)); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, answer *cievidence.ReadAnswer, _ contracts.CIObservation) {
			answer.CheckRuns = append(answer.CheckRuns, evidenceRun(queued(t)))
		}},
	} {
		for _, arrival := range []struct {
			name              string
			expired, listener bool
		}{
			{"bridged by a listener's write", false, true},
			{"bridged by a listener's write once the head's record was removed", true, true},
			{"bridged by the answer's own write", false, false},
			{"bridged by the answer's own write once the head's record was removed", true, false},
		} {
			t.Run(hold.name+" "+arrival.name, func(t *testing.T) {
				r := newBridgeRig(t)
				o := sharedRun(t, sharedAppA, 100, "success")
				head := evidenceHeadOf(o)
				observeEvidence(t, r.store, o)
				listed := listedAsk(t, r.writer, head)
				if arrival.expired {
					r.expireEvidence(t)
				}
				boundary := boundaryOf(t, r.writer, head)
				if arrival.expired != (boundary == 0) {
					t.Fatalf("the boundary is %d, want 0 exactly where the head's evidence record is gone", boundary)
				}
				hold.write(t, r, o)
				if arrival.listener {
					observeEvidence(t, r.store, o)
				}
				before, _ := askedAt(t, r.store, head)
				if _, _, err := r.writer.RecordAnswer(t.Context(), olderAnswer(o, boundary)); err != nil {
					t.Fatal(err)
				}
				if v := evidenceOf(t, r.store, o); !v.holdsForRead() || v.AskReason == "" || v.Complete {
					t.Fatalf("the older answer left the record holding for a read %t, asking %q, complete %t; want the hold standing and a read owed",
						v.holdsForRead(), v.AskReason, v.Complete)
				}
				renewed, asked := askedAt(t, r.store, head)
				if !asked || renewed <= before {
					t.Fatalf("the older answer left the read request at %d (a request: %t), want it renewed past %d", renewed, asked, before)
				}
				doneAsking(t, r.writer, head, listed)
				if next := listedAsk(t, r.writer, head); next != renewed {
					t.Fatalf("the listing after the delete at %d names %d, want the renewed %d", listed, next, renewed)
				}
				newer := olderAnswer(o, boundaryOf(t, r.writer, head))
				newer.Read.ReadAt = newer.Read.ReadAt.Add(time.Second)
				hold.whole(t, &newer, o)
				if _, _, err := r.writer.RecordAnswer(t.Context(), newer); err != nil {
					t.Fatal(err)
				}
				if v := evidenceOf(t, r.store, o); v.holdsForRead() || v.AskReason != "" || !v.Complete {
					t.Fatalf("the whole answer left the record holding for a read %t, asking %q, complete %t; want the hold ended and nothing owed",
						v.holdsForRead(), v.AskReason, v.Complete)
				}
				if revision, _ := askedAt(t, r.store, head); revision != renewed {
					t.Fatalf("the whole answer moved the read request from %d to %d, want no renewal", renewed, revision)
				}
				doneAsking(t, r.writer, head, renewed)
				noAsks(t, r.writer)
			})
		}
	}
}

// The boundary is set to the competing write's sequence to isolate the committing attempt's bridge
// flag: the first attempt bridges a status and loses its CAS, but the covered committed attempt
// bridges nothing. With a boundary read before the first attempt, that competing source write is
// newer and renews by its sequence anyway, so this is a unit-level flag check, not an end-to-end
// pre-read-boundary schedule.
func TestAnAnswerRenewsForNoBridgeOfAnAttemptItsHeadFenceRefused(t *testing.T) {
	r := newBridgeRig(t)
	o := sharedRun(t, sharedAppA, 100, "success")
	head := evidenceHeadOf(o)
	observeEvidence(t, r.store, o)
	first := evidenceOf(t, r.store, o).Seq
	if _, err := r.mainFold(t).recordStatus(t.Context(), capturedStatus(t, "175d7a859059de58dca3d18822fd5e9d42adcdbf", o)); err != nil {
		t.Fatal(err)
	}
	streams := &fencedStreams{JetStream: r.handle.Streams()}
	r.writer.store.evidence = bus.NewKeyValue(r.handle.Legacy(), r.handle.WatchHandle(), streams)
	var listener uint64
	streams.beforeNext(func() error {
		if err := r.store.Record(context.Background(), o); err != nil {
			return err
		}
		listener, _ = askedAt(t, r.store, head)
		return nil
	})
	conflicts := 0
	r.writer.store.fenceHook = func(cievidence.Head, error) { conflicts++ }
	if _, _, err := r.writer.RecordAnswer(t.Context(), olderAnswer(o, first+1)); err != nil {
		t.Fatal(err)
	}
	v := evidenceOf(t, r.store, o)
	if conflicts != 1 || v.Seq != first+2 || !v.holdsForRead() || v.AskReason == "" {
		t.Fatalf("the answer met %d refusals and committed at %d after the listener's %d, holding for a read %t asking %q; "+
			"want one refusal, the answer after the listener's write, and the status held", conflicts, v.Seq, first+1, v.holdsForRead(), v.AskReason)
	}
	if revision, asked := askedAt(t, r.store, head); !asked || listener == 0 || revision != listener {
		t.Fatalf("the answer left the read request at %d (a request: %t), want the listener's renewal %d untouched", revision, asked, listener)
	}
}

// A receipt newer than an unreadable answer's boundary is a newer cause, not an obligation by
// itself. When the expired series owed no read and no pull record supplies a bridge, the answer
// must not keep the default reason sourceTransition gives a new observation-created series.
func TestAnUnreadableAnswerCreatesNoObligationFromAnExpiryReceiptAlone(t *testing.T) {
	r := newBridgeRig(t)
	o := sharedRun(t, sharedAppA, 100, "success")
	head := evidenceHeadOf(o)
	if _, _, err := r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: head, Read: cievidence.ReadPoint{ReadAt: evidenceReadTime()}}); err != nil {
		t.Fatal(err)
	}
	snap, err := r.store.readHead(t.Context(), head)
	if err != nil {
		t.Fatal(err)
	}
	if snap.source.AskReason != "" {
		t.Fatalf("the answer-created series owes a read: %q", snap.source.AskReason)
	}
	r.fake.Advance(snap.due.Sub(r.fake.Now()) + time.Second)
	if _, err := r.writer.RecordUnreadable(t.Context(), head, 0, "GitHub answered 404 Not Found"); err != nil {
		t.Fatal(err)
	}
	value := evidenceOf(t, r.store, o)
	if value.Series == snap.source.Series || value.AskReason != "" || value.holdsForRead() {
		t.Fatalf("the unreadable answer made series %s asking %q, held %t; want a new series owing no read",
			value.Series, value.AskReason, value.holdsForRead())
	}
	noAsks(t, r.writer)
}
