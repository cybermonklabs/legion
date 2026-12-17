package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// statusHead is the head the commit status tests record.
var statusHead = head{"acme", "widgets", "7", "0123456789abcdef0123456789abcdef01234567"}

// status is a commit status of h as the reconcile's mapping gives it (contracts.NormalizeStatusObservation).
func (h head) status(name, state, createdAt string) contracts.StatusObservation {
	return contracts.StatusObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Context: name, State: state, CreatedAt: createdAt,
		URL: "https://ci.example.com/" + name, Description: name + " " + state,
	}
}

// recordStatus records one status as a whole read of its head that listed it alone, as the
// reconcile's writer does (Writer.RecordStatusRead), waiting for the call through the shared wait
// (testwait.Returns), which fails t naming the call rather than hanging the test binary when it
// never returns.
func recordStatus(t *testing.T, s *Store, observation contracts.StatusObservation) (bool, error) {
	t.Helper()
	var (
		changed bool
		err     error
	)
	testwait.Returns(t, fmt.Sprintf("the record of the %s status %q to return", observation.State, observation.Context), func() {
		changed, err = listedAlone(context.Background(), s, observation)
	})
	return changed, err
}

// listedAlone writes a whole read of observation's head that listed observation alone, of a
// record no read has marked unread (recordStatusRead).
func listedAlone(ctx context.Context, s *Store, observation contracts.StatusObservation) (bool, error) {
	return s.recordStatusRead(ctx, headOf(observation), &statusRead{listed: []contracts.StatusObservation{observation}})
}

// writtenAlone is listedAlone through writer, as the reconcile writes a read
// (Writer.RecordStatusRead).
func writtenAlone(ctx context.Context, writer *Writer, observation contracts.StatusObservation) (bool, error) {
	return writer.RecordStatusRead(ctx, headOf(observation), []contracts.StatusObservation{observation}, 0)
}

// headOf is the head observation is a status of.
func headOf(observation contracts.StatusObservation) contracts.CIHead {
	return contracts.CIHead{Owner: observation.Owner, Repo: observation.Repo, Number: observation.Number, SHA: observation.SHA}
}

// lastSettlement decodes the payload of pub's last settlement, and returns it with its one line.
func lastSettlement(t *testing.T, pub *recPub) (Summary, string) {
	t.Helper()
	env := pub.last()
	var sum Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v\n%s", err, env.Payload)
	}
	return sum, env.PayloadSummary
}

// In the CI record a commit status is an entry of its own kind. A status and a check run of one
// name are two entries, and a status never stands in for a check run, nor for the tester or
// architect check run that carries a verdict: the settlement's check runs, status groups and
// failing checks name check runs alone, and its statuses name every status apart. A failed status
// named ci leaves the passed check run ci passed, a passed status named tester leaves the failed
// check run tester failed, and a status named architect is no check run at all. A head whose
// record holds statuses alone holds no check run, so it never settles.
func TestAStatusIsAnEntryApartFromACheckRunOfItsName(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	pub := &recPub{}
	h := statusHead
	for _, status := range []contracts.StatusObservation{
		h.status("ci", "failure", "2026-11-17T05:00:00Z"),
		h.status("tester", "success", "2026-11-17T05:00:00Z"),
		h.status("architect", "failure", "2026-11-17T05:00:00Z"),
	} {
		if changed, err := recordStatus(t, s, status); err != nil || !changed {
			t.Fatalf("record the status %s: changed %v, %v", status.Context, changed, err)
		}
	}
	waitCached(t, s, h.key(), func(st State) bool { return len(st.Statuses) == 3 })
	runSummaryTick(s, pub, 0, logging.New("test"))
	if pub.count() != 0 {
		t.Fatalf("a head holding statuses alone published %d settlements, want none: a status is no check run", pub.count())
	}

	for _, run := range []struct{ name, id, conclusion string }{{"ci", "21", "success"}, {"tester", "23", "failure"}} {
		if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, run.name, run.id, "https://github.com/acme/widgets/runs/"+run.id,
			"completed", run.conclusion, "2026-11-17T05:01:00Z"); err != nil {
			t.Fatalf("record the check run %s: %v", run.name, err)
		}
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if len(st.Checks) != 2 || st.Checks["ci"].Conclusion != "success" || st.Checks["tester"].Conclusion != "failure" {
		t.Fatalf("the record's check runs = %+v, want ci passed and tester failed alone", st.Checks)
	}
	wantStatuses := map[string]string{"architect": "failure", "ci": "failure", "tester": "success"}
	if len(st.Statuses) != len(wantStatuses) {
		t.Fatalf("the record's statuses = %+v, want %v beside the check runs", st.Statuses, wantStatuses)
	}
	for name, state := range wantStatuses {
		if got := st.Statuses[name]; got.Context != name || got.State != state {
			t.Fatalf("the record's status %s = %+v, want %s", name, got, state)
		}
	}

	waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, 2)
	runSummaryTick(s, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("published %d settlements once the check runs completed, want one", pub.count())
	}
	sum, _ := lastSettlement(t, pub)
	assertCheckRuns(t, sum.CheckRuns, map[string]uint64{"ci": 21, "tester": 23})
	assertGroup(t, "passed", sum.Passed, []string{"ci"})
	assertGroup(t, "failed", sum.Failed, []string{"tester"})
	if len(sum.FailingChecks) != 1 || sum.FailingChecks[0].Name != "tester" {
		t.Fatalf("failing_checks = %+v, want the check run tester alone", sum.FailingChecks)
	}
	want := []StatusRef{{"architect", "failure", "2026-11-17T05:00:00Z"}, {"ci", "failure", "2026-11-17T05:00:00Z"}, {"tester", "success", "2026-11-17T05:00:00Z"}}
	if !slices.Equal(sum.Statuses, want) {
		t.Fatalf("statuses = %+v, want %+v", sum.Statuses, want)
	}
}

// The record keeps the newest status of each context, by the time GitHub gives it, in success,
// failure, error or pending: a newer status replaces the kept one whatever its state, a newer
// pending status replacing an earlier success among them, and an older one, or the kept one read
// again, changes nothing. The store refuses a status in any other state, or with no context,
// before it reads or writes a record.
func TestTheNewestStatusOfAContextIsKept(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := statusHead
	const (
		t0 = "2026-11-17T05:00:00Z"
		t1 = "2026-11-17T05:01:00Z"
		t2 = "2026-11-17T05:02:00Z"
		t3 = "2026-11-17T05:03:00Z"
		t4 = "2026-11-17T05:04:00Z"
		t5 = "2026-11-17T05:05:00Z"
	)
	kept := func(t *testing.T, what, state, createdAt string) {
		t.Helper()
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		got := st.Statuses["ci/build"]
		if len(st.Statuses) != 1 || got.State != state || got.CreatedAt != createdAt || got.URL != "https://ci.example.com/ci/build" {
			t.Fatalf("after %s the record keeps %+v, want ci/build in %s created at %s", what, st.Statuses, state, createdAt)
		}
	}
	for _, step := range []struct {
		what             string
		status           contracts.StatusObservation
		changed          bool
		state, createdAt string
	}{
		{"the first status", h.status("ci/build", "success", t1), true, "success", t1},
		{"a newer status in another state", h.status("ci/build", "failure", t2), true, "failure", t2},
		{"an older status", h.status("ci/build", "success", t0), false, "failure", t2},
		{"the kept status read again", h.status("ci/build", "failure", t2), false, "failure", t2},
		{"a newer status that succeeded", h.status("ci/build", "success", t3), true, "success", t3},
		{"an older error", h.status("ci/build", "error", t1), false, "success", t3},
		{"a newer pending status", h.status("ci/build", "pending", t4), true, "pending", t4},
		{"an older success", h.status("ci/build", "success", t3), false, "pending", t4},
	} {
		changed, err := recordStatus(t, s, step.status)
		if err != nil || changed != step.changed {
			t.Fatalf("%s: changed %v, %v; want changed %v", step.what, changed, err, step.changed)
		}
		kept(t, step.what, step.state, step.createdAt)
	}

	before := getRecord(t, s, h.key()).revision
	for _, state := range []string{"expected", "EXPECTED", "SUCCESS", "cancelled", ""} {
		if changed, err := recordStatus(t, s, h.status("ci/build", state, t5)); err == nil || changed {
			t.Fatalf("the store took a status in state %q: changed %v, %v; want it refused", state, changed, err)
		}
	}
	if changed, err := recordStatus(t, s, h.status("", "success", t5)); err == nil || changed {
		t.Fatalf("the store took a status with no context: changed %v, %v; want it refused", changed, err)
	}
	if changed, err := readStatuses(t, s, h, false, head{h.owner, h.repo, "9", h.sha}.status("ci/build", "success", t5)); err == nil || changed {
		t.Fatalf("the store took a status of another head in a read of this one: changed %v, %v; want it refused", changed, err)
	}
	if after := getRecord(t, s, h.key()).revision; after != before {
		t.Fatalf("a refused status wrote the record (revision %d to %d)", before, after)
	}
	kept(t, "the refused statuses", "pending", t4)
	other := head{h.owner, h.repo, "8", h.sha}
	if _, err := recordStatus(t, s, other.status("ci/build", "expected", t1)); err == nil {
		t.Fatal("the store took an expected status of a head it holds no record of")
	}
	if _, err := s.kv().WatchHandle().Get(testnats.Context(t), other.key()); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("a refused status of a head with no record left a record (%v), want none", err)
	}
}

// createdBy is status with the creator login and id.
func createdBy(status contracts.StatusObservation, login string, id int64) contracts.StatusObservation {
	status.CreatorLogin, status.CreatorID = login, id
	return status
}

// A reader trusts a status by its creator's login and account id and does not keep an earlier
// success under a newer pending status, so each is a fact of the head's CI: the record keeps each
// status with its creator, and a newer pending status, or a newer status in the same state of
// another creator or of the same id under another login, moves the snapshot and re-arms the head.
// A login that differs in case alone is the same login, as GitHub compares them. An older status
// changes nothing. The settlement's statuses still name a status in success, failure or error
// alone, so a context whose newest status is pending is named in its pending_statuses instead.
func TestAPendingStatusOrAnotherCreatorsStatusMovesTheSnapshot(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := statusHead
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "31", "https://github.com/acme/widgets/runs/31", "completed", "success", "2026-11-17T05:00:00Z"); err != nil {
		t.Fatalf("record the check run: %v", err)
	}
	snapshot := func() string { return getState(t, s, h.owner, h.repo, h.number, h.sha).Hash() }
	for i, step := range []struct {
		what          string
		status        contracts.StatusObservation
		changed       bool
		moves         bool
		login, state  string
		id            int64
		summaryStates []StatusRef
	}{
		{"the trusted success", createdBy(h.status("ci", "success", "2026-11-17T05:01:00Z"), "ci-bot", 9001), true, true, "ci-bot", "success", 9001,
			[]StatusRef{{"ci", "success", "2026-11-17T05:01:00Z"}}},
		{"a newer pending status", createdBy(h.status("ci", "pending", "2026-11-17T05:02:00Z"), "ci-bot", 9001), true, true, "ci-bot", "pending", 9001, nil},
		{"an older success", createdBy(h.status("ci", "success", "2026-11-17T05:01:30Z"), "ci-bot", 9001), false, false, "ci-bot", "pending", 9001, nil},
		{"a newer success", createdBy(h.status("ci", "success", "2026-11-17T05:03:00Z"), "ci-bot", 9001), true, true, "ci-bot", "success", 9001,
			[]StatusRef{{"ci", "success", "2026-11-17T05:03:00Z"}}},
		{"a newer success of another creator", createdBy(h.status("ci", "success", "2026-11-17T05:04:00Z"), "mallory", 666), true, true, "mallory", "success", 666,
			[]StatusRef{{"ci", "success", "2026-11-17T05:04:00Z"}}},
		{"a newer success of the same creator under a new login", createdBy(h.status("ci", "success", "2026-11-17T05:05:00Z"), "mallory-renamed", 666), true, true, "mallory-renamed", "success", 666,
			[]StatusRef{{"ci", "success", "2026-11-17T05:05:00Z"}}},
		{"a newer success of the same creator under its login in another case", createdBy(h.status("ci", "success", "2026-11-17T05:06:00Z"), "Mallory-Renamed", 666), true, false, "Mallory-Renamed", "success", 666,
			[]StatusRef{{"ci", "success", "2026-11-17T05:06:00Z"}}},
	} {
		before := getState(t, s, h.owner, h.repo, h.number, h.sha)
		changed, err := recordStatus(t, s, step.status)
		if err != nil || changed != step.changed {
			t.Fatalf("%s: changed %v, %v; want changed %v", step.what, changed, err, step.changed)
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if got := st.Statuses["ci"]; got.State != step.state || got.CreatorLogin != step.login || got.CreatorID != step.id {
			t.Fatalf("%s: the record keeps %+v, want ci in %s by %s (%d)", step.what, got, step.state, step.login, step.id)
		}
		if moved := snapshot() != before.Hash(); moved != step.moves {
			t.Fatalf("%s moved the snapshot %v, want %v", step.what, moved, step.moves)
		}
		if i > 0 && step.moves && (st.Generation <= before.Generation || st.LastEventAt < before.LastEventAt) {
			t.Fatalf("%s moved the snapshot and left generation %d, last event %d; want both past %d, %d",
				step.what, st.Generation, st.LastEventAt, before.Generation, before.LastEventAt)
		}
		if got := SummaryOf(st).Statuses; !slices.Equal(got, step.summaryStates) {
			t.Fatalf("%s: the settlement names statuses %+v, want %+v", step.what, got, step.summaryStates)
		}
		var pending []StatusRef
		if kept := st.Statuses["ci"]; kept.State == "pending" {
			pending = []StatusRef{{"ci", "pending", kept.CreatedAt}}
		}
		if got := SummaryOf(st).PendingStatuses; !slices.Equal(got, pending) {
			t.Fatalf("%s: the settlement names pending statuses %+v, want %+v", step.what, got, pending)
		}
	}
}

// A commit status settles a head again as a late check run does: on a settled head a new context,
// or a newer status of a context in another state, re-arms it and restarts its quiet period, and
// the next settlement names the status with its state and its created_at under a new generation
// and a new snapshot. A newer status in the same state, with a new time, link and description, is
// recorded and moves neither the generation, the snapshot nor the quiet period, so no settlement
// follows it.
func TestAChangedStatusSettlesAHeadAgain(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	pub := &recPub{}
	h := statusHead
	logger := logging.New("test")
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "31", "https://github.com/acme/widgets/runs/31", "completed", "success", "2026-11-17T05:00:00Z"); err != nil {
		t.Fatalf("record the check run: %v", err)
	}
	waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, 1)
	runSummaryTick(s, pub, 0, logger)
	if pub.count() != 1 {
		t.Fatalf("the head's check run settled %d times, want once", pub.count())
	}
	first, line := lastSettlement(t, pub)
	if first.Statuses != nil || strings.Contains(line, "statuses") {
		t.Fatalf("a settlement of no status names statuses %+v, line %q", first.Statuses, line)
	}

	settleAgain := func(t *testing.T, what string, status contracts.StatusObservation, before Summary) (Summary, string) {
		t.Helper()
		// The head's last event is set far back, so a write that restarts its quiet period shows.
		const lastEvent = 1
		setLastEventAt(t, s, h.owner, h.repo, h.number, h.sha, lastEvent)
		if changed, err := recordStatus(t, s, status); err != nil || !changed {
			t.Fatalf("%s: changed %v, %v; want it recorded", what, changed, err)
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if st.SettledEmitted || st.Generation <= before.Generation || st.LastEventAt <= lastEvent {
			t.Fatalf("%s left the head settled %v at generation %d, last event %d; want it re-armed past generation %d and last event %d",
				what, st.SettledEmitted, st.Generation, st.LastEventAt, before.Generation, lastEvent)
		}
		waitCached(t, s, h.key(), func(st State) bool { return st.Statuses[status.Context].State == status.State && !st.SettledEmitted })
		published := pub.count()
		runSummaryTick(s, pub, 0, logger)
		if pub.count() != published+1 {
			t.Fatalf("%s: the tick after it published %d settlements, want one", what, pub.count()-published)
		}
		sum, line := lastSettlement(t, pub)
		if sum.Generation <= before.Generation || sum.Snapshot == before.Snapshot {
			t.Fatalf("%s: settled at generation %d, snapshot %s; want both past the settlement before it (generation %d, snapshot %s)",
				what, sum.Generation, sum.Snapshot, before.Generation, before.Snapshot)
		}
		if !slices.Equal(sum.CheckRuns, before.CheckRuns) || sum.SupersededSettlement != "true" {
			t.Fatalf("%s: settled check runs %+v, superseded %q; want the same check runs re-settled", what, sum.CheckRuns, sum.SupersededSettlement)
		}
		return sum, line
	}
	second, line := settleAgain(t, "a new context", h.status("ci/preview", "success", "2026-11-17T05:01:00Z"), first)
	if want := []StatusRef{{"ci/preview", "success", "2026-11-17T05:01:00Z"}}; !slices.Equal(second.Statuses, want) {
		t.Fatalf("a new context's settlement names statuses %+v, want %+v", second.Statuses, want)
	}
	if !strings.HasSuffix(line, ": 1 passed, 0 failed, 0 cancelled, 0 skipped; statuses: 1 passed, 0 failed (re-settled)") {
		t.Fatalf("a new context's settlement reads %q", line)
	}
	third, line := settleAgain(t, "a newer status in another state", h.status("ci/preview", "failure", "2026-11-17T05:02:00Z"), second)
	if want := []StatusRef{{"ci/preview", "failure", "2026-11-17T05:02:00Z"}}; !slices.Equal(third.Statuses, want) {
		t.Fatalf("a changed state's settlement names statuses %+v, want %+v", third.Statuses, want)
	}
	if !strings.HasSuffix(line, ": 1 passed, 0 failed, 0 cancelled, 0 skipped; statuses: 0 passed, 1 failed; failing statuses: ci/preview (re-settled)") {
		t.Fatalf("a changed state's settlement reads %q", line)
	}

	settled := getState(t, s, h.owner, h.repo, h.number, h.sha)
	newer := h.status("ci/preview", "failure", "2026-11-17T05:03:00Z")
	newer.URL = "https://ci.example.com/ci/preview/2"
	newer.Description = "The preview build failed again"
	if changed, err := recordStatus(t, s, newer); err != nil || !changed {
		t.Fatalf("a newer status in the same state: changed %v, %v; want it recorded", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	got := st.Statuses["ci/preview"]
	if got.State != "failure" || got.CreatedAt != newer.CreatedAt || got.URL != newer.URL || got.Description != newer.Description {
		t.Fatalf("the record keeps %+v after a newer status in the same state, want its time, link and description", got)
	}
	if !st.SettledEmitted || st.Generation != third.Generation || st.Hash() != third.Snapshot || st.LastEventAt != settled.LastEventAt {
		t.Fatalf("a newer status in the same state left the head settled %v at generation %d, snapshot %s, last event %d; want it settled at %d, %s, %d",
			st.SettledEmitted, st.Generation, st.Hash(), st.LastEventAt, third.Generation, third.Snapshot, settled.LastEventAt)
	}
	waitCached(t, s, h.key(), func(st State) bool { return st.Statuses["ci/preview"].URL == newer.URL })
	published := pub.count()
	runSummaryTick(s, pub, 0, logger)
	if pub.count() != published {
		t.Fatalf("a newer status in the same state was followed by %d settlements, want none", pub.count()-published)
	}
}

// A read that took none of a head's commit statuses leaves the kept ones as they were, though
// GitHub may hold a newer one, so the record says its statuses are unread until a whole listing is
// written: a reader then takes no decision from them. Marking a settled head unread, and clearing
// the mark, each move the snapshot and re-arm the head, as a changed status does, so a decision a
// kept status made is taken again. Marking a marked record moves only its count of such reads
// (StatusesMarked), which moves neither the snapshot, the generation nor the settlement, and
// clearing an unmarked one writes nothing. A record never marked hashes as it did before the mark
// existed, and a merge of records is unread where any of them is.
func TestAnUnreadStatusListingMarksTheRecordUntilAWholeOneIsWritten(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	pub := &recPub{}
	h := statusHead
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "31", "https://github.com/acme/widgets/runs/31", "completed", "success", "2026-11-17T05:00:00Z"); err != nil {
		t.Fatalf("record the check run: %v", err)
	}
	success := createdBy(h.status("ci", "success", "2026-11-17T05:01:00Z"), "ci-bot", 9001)
	if changed, err := recordStatus(t, s, success); err != nil || !changed {
		t.Fatalf("record the trusted success: changed %v, %v", changed, err)
	}
	waitCached(t, s, h.key(), func(st State) bool { return len(st.Statuses) == 1 })
	runSummaryTick(s, pub, 0, logging.New("test"))
	settled := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !settled.SettledEmitted || settled.StatusesUnread {
		t.Fatalf("the head before any failed read is settled %v, unread %v; want settled and read", settled.SettledEmitted, settled.StatusesUnread)
	}

	if changed, err := readStatuses(t, s, h, true); err != nil || !changed {
		t.Fatalf("a read that took no status: changed %v, %v; want the record marked", changed, err)
	}
	unread := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !unread.StatusesUnread || unread.Statuses["ci"].State != "success" {
		t.Fatalf("after a read that took no status the record is unread %v and keeps %+v; want it unread, keeping the success", unread.StatusesUnread, unread.Statuses["ci"])
	}
	if unread.SettledEmitted || unread.Generation <= settled.Generation || unread.Hash() == settled.Hash() {
		t.Fatalf("marking the head unread left it settled %v at generation %d, snapshot moved %v; want it re-armed past generation %d with a new snapshot",
			unread.SettledEmitted, unread.Generation, unread.Hash() != settled.Hash(), settled.Generation)
	}
	if changed, err := readStatuses(t, s, h, true); err != nil || !changed {
		t.Fatalf("a second read that took no status: changed %v, %v; want its count of marks moved", changed, err)
	}
	if again := getState(t, s, h.owner, h.repo, h.number, h.sha); again.StatusesMarked <= unread.StatusesMarked || again.Hash() != unread.Hash() ||
		again.Generation != unread.Generation || again.SettledEmitted != unread.SettledEmitted {
		t.Fatalf("a second read that took no status left marks %d (from %d), snapshot moved %v, generation %d (from %d); want the count moved alone",
			again.StatusesMarked, unread.StatusesMarked, again.Hash() != unread.Hash(), again.Generation, unread.Generation)
	}
	unread = getState(t, s, h.owner, h.repo, h.number, h.sha)

	if changed, err := readStatuses(t, s, h, false, success); err != nil || !changed {
		t.Fatalf("a whole status read: changed %v, %v; want the mark cleared", changed, err)
	}
	read := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if read.StatusesUnread || read.Hash() != settled.Hash() || read.Generation < unread.Generation {
		t.Fatalf("after a whole read the record is unread %v, its snapshot back %v, generation %d; want it read, hashing as before the mark, generation at least %d",
			read.StatusesUnread, read.Hash() == settled.Hash(), read.Generation, unread.Generation)
	}
	if changed, err := readStatuses(t, s, h, false, success); err != nil || changed {
		t.Fatalf("a second whole status read: changed %v, %v; want no write", changed, err)
	}

	if merged := MergeStates(read, unread); !merged.StatusesUnread {
		t.Fatal("a merge of a read record and an unread one is read, want unread")
	}
}

// A record the bucket's TTL removes and the reconcile writes again in full starts its generation
// afresh, so a change of a status's state after it settles under a generation no higher than one
// the head's earlier settlements carried, and a consumer that ordered statuses by the generation
// would drop it. Each entry of the settlement's statuses carries the status's created_at, which
// orders it whatever the generation says: the change after the recreation settles naming the
// newer status with its later created_at.
func TestARecreatedRecordSettlesAStatusChangeWithItsCreatedAt(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	pub := &recPub{}
	h := statusHead
	logger := logging.New("test")
	const (
		t1 = "2026-11-17T05:01:00Z"
		t2 = "2026-11-17T05:02:00Z"
		t3 = "2026-11-17T05:03:00Z"
		t4 = "2026-11-17T05:04:00Z"
	)
	check := func() error {
		return recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "41", "https://github.com/acme/widgets/runs/41", "completed", "success", "2026-11-17T05:00:00Z")
	}
	status := func(state, createdAt string) func() error {
		return func() error {
			changed, err := recordStatus(t, s, h.status("ci", state, createdAt))
			if err == nil && !changed {
				return errors.New("the status changed nothing")
			}
			return err
		}
	}
	// settle makes each write in turn, then runs the summary loop once over the record the last
	// one left, which must settle the head once.
	settle := func(t *testing.T, what string, writes ...func() error) Summary {
		t.Helper()
		for _, write := range writes {
			if err := write(); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		}
		written := getState(t, s, h.owner, h.repo, h.number, h.sha)
		waitCached(t, s, h.key(), func(st State) bool {
			return !st.SettledEmitted && st.Generation == written.Generation && st.Hash() == written.Hash()
		})
		published := pub.count()
		runSummaryTick(s, pub, 0, logger)
		if pub.count() != published+1 {
			t.Fatalf("%s: the tick after it published %d settlements, want one", what, pub.count()-published)
		}
		sum, _ := lastSettlement(t, pub)
		return sum
	}

	settle(t, "the head's check run and first status", check, status("success", t1))
	settle(t, "a newer status that failed", status("failure", t2))
	before := settle(t, "a newer status that succeeded", status("success", t3))
	if want := []StatusRef{{"ci", "success", t3}}; !slices.Equal(before.Statuses, want) {
		t.Fatalf("before the recreation the head settled naming statuses %+v, want %+v", before.Statuses, want)
	}

	if err := s.watcher.KV().WatchHandle().Delete(testnats.Context(t), h.key()); err != nil {
		t.Fatalf("delete the record as its TTL would: %v", err)
	}
	waitCacheStateMissing(t, s, h.owner, h.repo, h.number, h.sha)
	again := settle(t, "the head written again in full", check, status("success", t3))
	if again.Generation >= before.Generation || !slices.Equal(again.Statuses, before.Statuses) {
		t.Fatalf("the recreated record settled at generation %d naming %+v, want a generation below %d, numbered afresh, and %+v",
			again.Generation, again.Statuses, before.Generation, before.Statuses)
	}

	changed := settle(t, "a newer status that failed after the recreation", status("failure", t4))
	if want := []StatusRef{{"ci", "failure", t4}}; !slices.Equal(changed.Statuses, want) {
		t.Fatalf("the status change after the recreation settled naming statuses %+v, want %+v, with its later created_at", changed.Statuses, want)
	}
	if changed.Generation > before.Generation {
		t.Fatalf("the status change after the recreation settled at generation %d, past the %d before it: this test proves nothing without a generation an earlier settlement reached",
			changed.Generation, before.Generation)
	}
}

// todaysHead is a head with check runs in each conclusion group and a check suite, settled once
// before, and no commit status.
func todaysHead() State {
	check := func(name string, id uint64, conclusion string) Check {
		return Check{Name: name, CheckRunID: checkRunID(id), URL: "https://github.com/acme/widgets/runs/" + name, Status: "completed", Conclusion: conclusion, ObservedAt: "2026-11-17T06:00:00Z"}
	}
	return State{
		Owner: "acme", Repo: "widgets", Number: "7", SHA: "0123456789abcdef0123456789abcdef01234567",
		Checks: map[string]Check{
			"build": check("build", 11, "success"),
			"lint":  check("lint", 12, "failure"),
			"image": check("image", 13, "cancelled"),
			"docs":  check("docs", 14, "skipped"),
		},
		Suites:       map[string]Suite{"900": {ID: "900", AppID: "15368", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-17T06:00:00Z"}},
		Generation:   3,
		EmittedCount: 1,
		LastEventAt:  1,
	}
}

// todaysPayload and todaysLine are the payload and the one line the listener of the release before
// commit statuses settled todaysHead in, byte for byte, with each check_runs entry carrying its
// run's conclusion word as this listener adds it: its SummaryOf and settledPayloadSummary, run
// on that head.
const (
	todaysPayload = `{"kind":"checks","repo":"acme/widgets","number":"7","sha":"0123456789abcdef0123456789abcdef01234567",` +
		`"check_runs":[{"name":"build","id":11,"conclusion":"success"},{"name":"docs","id":14,"conclusion":"skipped"},` +
		`{"name":"image","id":13,"conclusion":"cancelled"},{"name":"lint","id":12,"conclusion":"failure"}],` +
		`"generation":3,"snapshot":"8a05685f026c9caa16161a227de93b41bd04ed7de085ba044b495754afd55bdf","superseded_settlement":"true",` +
		`"failed":{"count":1,"checks":["lint"]},"running":{"count":0,"checks":[]},"passed":{"count":1,"checks":["build"]},` +
		`"queued":{"count":0,"checks":[]},"cancelled":{"count":1,"checks":["image"]},"skipped":{"count":1,"checks":["docs"]},` +
		`"failing_checks":[{"name":"lint","url":"https://github.com/acme/widgets/runs/lint"}]}`
	todaysLine = "checks settled on acme/widgets#7 @ 0123456: 1 passed, 1 failed, 1 cancelled, 1 skipped; failing: lint (re-settled)"
)

// Each settlement names each commit status of the record with its state and its created_at, in a
// field of its own and in context order. Its check_runs, failed and cancelled name check runs
// alone, and are the same with and without statuses on the record; its one line counts the
// statuses and names the failed ones after the failing check runs. A head with no status settles
// in the payload and the line of the release before commit statuses, byte for byte, its snapshot
// included.
func TestASettlementNamesStatusesAndKeepsTodaysFields(t *testing.T) {
	t.Run("a head with no status settles in today's bytes", func(t *testing.T) {
		env, err := settlementEnvelope(todaysHead(), 1)
		if err != nil {
			t.Fatalf("settlement: %v", err)
		}
		if env.Payload != todaysPayload {
			t.Fatalf("the settlement of a head with no status is\n%s\nwant today's\n%s", env.Payload, todaysPayload)
		}
		if env.PayloadSummary != todaysLine {
			t.Fatalf("the settlement of a head with no status reads %q, want today's %q", env.PayloadSummary, todaysLine)
		}
	})

	t.Run("the statuses are named apart from the check runs", func(t *testing.T) {
		today := SummaryOf(todaysHead())
		withStatuses := todaysHead()
		withStatuses.Statuses = map[string]Status{
			"test":       {Context: "test", State: "failure", CreatedAt: "2026-11-17T06:01:00Z", URL: "https://ci.example.com/test", ObservedAt: 1},
			"ci/preview": {Context: "ci/preview", State: "success", CreatedAt: "2026-11-17T06:01:00Z", URL: "https://ci.example.com/preview", ObservedAt: 1},
			"ci/license": {Context: "ci/license", State: "error", CreatedAt: "2026-11-17T06:01:00Z", ObservedAt: 1},
		}
		env, err := settlementEnvelope(withStatuses, 1)
		if err != nil {
			t.Fatalf("settlement: %v", err)
		}
		var sum Summary
		if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
			t.Fatalf("decode the settlement: %v", err)
		}
		want := []StatusRef{{"ci/license", "error", "2026-11-17T06:01:00Z"}, {"ci/preview", "success", "2026-11-17T06:01:00Z"}, {"test", "failure", "2026-11-17T06:01:00Z"}}
		if !slices.Equal(sum.Statuses, want) {
			t.Fatalf("statuses = %+v, want %+v", sum.Statuses, want)
		}
		if !slices.Equal(sum.CheckRuns, today.CheckRuns) || !reflect.DeepEqual(sum.Failed, today.Failed) || !reflect.DeepEqual(sum.Cancelled, today.Cancelled) ||
			!reflect.DeepEqual(sum.Passed, today.Passed) || !slices.Equal(sum.FailingChecks, today.FailingChecks) {
			t.Fatalf("with statuses the settlement names check runs %+v, failed %+v, cancelled %+v, passed %+v, failing %+v; want today's %+v, %+v, %+v, %+v, %+v",
				sum.CheckRuns, sum.Failed, sum.Cancelled, sum.Passed, sum.FailingChecks, today.CheckRuns, today.Failed, today.Cancelled, today.Passed, today.FailingChecks)
		}
		if sum.Snapshot == today.Snapshot {
			t.Fatal("the statuses left the settlement's snapshot as it is without them")
		}
		var payload, todays map[string]json.RawMessage
		if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil {
			t.Fatalf("decode the settlement: %v", err)
		}
		if err := json.Unmarshal([]byte(todaysPayload), &todays); err != nil {
			t.Fatalf("decode today's settlement: %v", err)
		}
		if got := string(payload["statuses"]); got != `[{"context":"ci/license","state":"error","created_at":"2026-11-17T06:01:00Z"},`+
			`{"context":"ci/preview","state":"success","created_at":"2026-11-17T06:01:00Z"},{"context":"test","state":"failure","created_at":"2026-11-17T06:01:00Z"}]` {
			t.Fatalf("the settlement's statuses field is %s", got)
		}
		delete(payload, "statuses")
		delete(payload, "snapshot")
		delete(todays, "snapshot")
		if !reflect.DeepEqual(payload, todays) {
			t.Fatalf("with statuses, every other field of the settlement is not today's:\n%s\nwant\n%s", env.Payload, todaysPayload)
		}
		// The line is the listener's one-line summary, cut at 160 runes (contracts.OneLineSummary),
		// as a long list of failing check runs is.
		full := "checks settled on acme/widgets#7 @ 0123456: 1 passed, 1 failed, 1 cancelled, 1 skipped; failing: lint; statuses: 1 passed, 2 failed; failing statuses: ci/license, test (re-settled)"
		if want := contracts.OneLineSummary(full); env.PayloadSummary != want {
			t.Fatalf("the settlement reads %q, want %q", env.PayloadSummary, want)
		}
		// The statuses come after the failing check runs and before the re-settled mark, and only
		// a failed status is named.
		short := Summary{
			Repo: "a/w", Number: "7", SHA: "0123456789abcdef", Passed: group([]string{"build"}), Failed: group([]string{"lint"}),
			SupersededSettlement: "true", Statuses: []StatusRef{{"ci/preview", "success", "2026-11-17T06:01:00Z"}, {"x", "error", "2026-11-17T06:01:00Z"}},
		}
		if got, want := settledPayloadSummary(short), "checks settled on a/w#7 @ 0123456: 1 passed, 1 failed, 0 cancelled, 0 skipped; failing: lint; statuses: 1 passed, 1 failed; failing statuses: x (re-settled)"; got != want {
			t.Fatalf("a settlement of a passed and a failed status reads %q, want %q", got, want)
		}
		passing := todaysHead()
		passing.EmittedCount = 0
		passing.Statuses = map[string]Status{"ci/preview": {Context: "ci/preview", State: "success"}}
		if got, want := settledPayloadSummary(SummaryOf(passing)), "checks settled on acme/widgets#7 @ 0123456: 1 passed, 1 failed, 1 cancelled, 1 skipped; failing: lint; statuses: 1 passed, 0 failed"; got != want {
			t.Fatalf("a settlement of a passed status alone reads %q, want %q", got, want)
		}
	})

	t.Run("through the store and the summary loop", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		pub := &recPub{}
		plain := head{"acme", "widgets", "7", "0123456789abcdef0123456789abcdef01234567"}
		named := head{"acme", "widgets", "8", "89abcdef0123456789abcdef0123456789abcdef"}
		for _, h := range []head{plain, named} {
			for _, run := range []struct{ name, id, conclusion string }{{"build", "11", "success"}, {"lint", "12", "failure"}, {"image", "13", "cancelled"}, {"docs", "14", "skipped"}} {
				if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, run.name, run.id, "https://github.com/acme/widgets/runs/"+run.id, "completed", run.conclusion, "2026-11-17T06:00:00Z"); err != nil {
					t.Fatalf("record %s on #%s: %v", run.name, h.number, err)
				}
			}
		}
		for _, status := range []contracts.StatusObservation{
			named.status("test", "failure", "2026-11-17T06:01:00Z"),
			named.status("ci/preview", "success", "2026-11-17T06:01:00Z"),
			named.status("ci/license", "error", "2026-11-17T06:01:00Z"),
		} {
			if changed, err := recordStatus(t, s, status); err != nil || !changed {
				t.Fatalf("record the status %s: changed %v, %v", status.Context, changed, err)
			}
		}
		waitCacheChecks(t, s, plain.owner, plain.repo, plain.number, plain.sha, 4)
		waitCached(t, s, named.key(), func(st State) bool { return len(st.Checks) == 4 && len(st.Statuses) == 3 })
		runSummaryTick(s, pub, 0, logging.New("test"))
		settlements := map[string]Summary{}
		payloads := map[string]string{}
		for _, env := range pub.all() {
			var sum Summary
			if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
				t.Fatalf("decode a settlement: %v", err)
			}
			settlements[sum.Number], payloads[sum.Number] = sum, env.Payload
		}
		withNone, withStatuses := settlements[plain.number], settlements[named.number]
		if len(settlements) != 2 || pub.count() != 2 {
			t.Fatalf("published %d settlements for %d heads, want one for each of the two", pub.count(), len(settlements))
		}
		if strings.Contains(payloads[plain.number], `"statuses"`) {
			t.Fatalf("the settlement of a head with no status names statuses: %s", payloads[plain.number])
		}
		if want := []StatusRef{{"ci/license", "error", "2026-11-17T06:01:00Z"}, {"ci/preview", "success", "2026-11-17T06:01:00Z"}, {"test", "failure", "2026-11-17T06:01:00Z"}}; !slices.Equal(withStatuses.Statuses, want) {
			t.Fatalf("the settlement names statuses %+v, want %+v", withStatuses.Statuses, want)
		}
		if !slices.Equal(withStatuses.CheckRuns, withNone.CheckRuns) || !reflect.DeepEqual(withStatuses.Failed, withNone.Failed) || !reflect.DeepEqual(withStatuses.Cancelled, withNone.Cancelled) {
			t.Fatalf("with statuses the settlement names check runs %+v, failed %+v, cancelled %+v; without, %+v, %+v, %+v",
				withStatuses.CheckRuns, withStatuses.Failed, withStatuses.Cancelled, withNone.CheckRuns, withNone.Failed, withNone.Cancelled)
		}
	})
}

// bigText is a text past the envelope text cap in `<`, which the record writes in 6 bytes a
// character (`\u003c`), ended by i so each is its own.
func bigText(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat("<", 3000), i) }

// bigCheckName is a check name at the envelope text cap in `<`, ended by i so each is its own.
func bigCheckName(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i) }

// bigStatus is a failed status of h as the reconcile's mapping gives it, whose context, link and
// description are each cut at the envelope text cap, so it costs the record about twice what a
// check of bigCheckName does.
func bigStatus(t *testing.T, h head, i int) contracts.StatusObservation {
	t.Helper()
	observation, ok := contracts.NormalizeStatusObservation(contracts.StatusObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Context: bigText(i), State: "failure", CreatedAt: "2026-11-17T05:00:00Z",
		URL: bigText(i), Description: bigText(i),
	})
	if !ok {
		t.Fatal("a big failed status maps to no observation")
	}
	return observation
}

// bigCheck is the passing check run i of h, named bigCheckName(i).
func bigCheck(i int) Check {
	return Check{Name: bigCheckName(i), CheckRunID: checkRunID(1000 + i), URL: fmt.Sprintf("https://github.com/acme/widgets/runs/%d", 1000+i),
		Status: "completed", Conclusion: "success", ObservedAt: "2026-11-17T05:00:00Z"}
}

// recordBigCheck records bigCheck(i) on h.
func recordBigCheck(s *Store, h head, i int) error {
	check := bigCheck(i)
	return recordCheck(s, h.owner, h.repo, h.number, h.sha, check.Name, fmt.Sprint(uint64(check.CheckRunID)), check.URL, check.Status, check.Conclusion, check.ObservedAt)
}

// sizeWith is the size h's record would be written in with change applied to it, as the store
// writes it: each write of an unsettled record that changes its snapshot advances its generation.
func sizeWith(t *testing.T, s *Store, h head, change func(*State)) int {
	t.Helper()
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	change(&st)
	st.Generation++
	buf, err := encodeRecord(&st)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	return len(buf)
}

// withCheck adds bigCheck(i) to a record.
func withCheck(i int) func(*State) {
	return func(st *State) {
		if st.Checks == nil {
			st.Checks = map[string]Check{}
		}
		st.Checks[bigCheckName(i)] = bigCheck(i)
	}
}

// fillChecks records bigCheck(from), bigCheck(from+1) and on, on h, while the record holds the next
// one with room bytes to spare under its bound, and returns the index of the first it left out.
func fillChecks(t *testing.T, s *Store, h head, from, room int) int {
	t.Helper()
	i := from
	for ; sizeWith(t, s, h, withCheck(i)) <= maxRecordBytes-room; i++ {
		if err := recordBigCheck(s, h, i); err != nil {
			t.Fatalf("record check %d: %v", i, err)
		}
	}
	return i
}

// warnings returns the JSON lines logs holds whose message is msg.
func warnings(logs *logtest.Buffer, msg string) []map[string]any {
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == msg {
			lines = append(lines, entry)
		}
	}
	return lines
}

// assertWarning fails unless logs holds exactly one WARN line msg naming h and each of fields.
func assertWarning(t *testing.T, logs *logtest.Buffer, msg string, h head, fields map[string]any) {
	t.Helper()
	lines := warnings(logs, msg)
	if len(lines) != 1 {
		t.Fatalf("%d lines %q, want one:\n%s", len(lines), msg, logs.String())
	}
	want := map[string]any{"level": "WARN", "owner": h.owner, "repo": h.repo, "number": h.number, "sha": h.sha}
	for field, value := range fields {
		want[field] = value
	}
	for field, value := range want {
		if lines[0][field] != value {
			t.Fatalf("the line %q has %s %v, want %v:\n%s", msg, field, lines[0][field], value, logs.String())
		}
	}
}

// A commit status never costs a head the settlements of its check runs. A status whose write
// would take the record past its bound is not recorded, a WARN line naming the head and the
// context, and the record is not marked Overflowed, so the head's check runs still settle. A check
// run whose write passes the bound only for the statuses the record holds is recorded and the
// statuses are dropped, a WARN line naming the head and how many, so the head still settles. Each
// rule judges the write as the store batches it: a status and a check run written together, past
// the bound together, record the check run alone. Where the check run is past the bound with no
// status left to give way, the record is marked Overflowed and the check run's write is refused,
// while the status that rode the same write is answered no change and no error.
func TestAStatusPastTheRecordBoundLeavesTheChecksSettling(t *testing.T) {
	t.Run("a status past the bound is not recorded", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		var logs logtest.Buffer
		s.logger = logging.NewWithWriter("test", &logs)
		pub := &recPub{}
		h := statusHead
		if err := recordBigCheck(s, h, 0); err != nil {
			t.Fatalf("record check 0: %v", err)
		}
		checks := fillChecks(t, s, h, 1, 0)
		status := bigStatus(t, h, 0)
		if size := sizeWith(t, s, h, func(st *State) {
			st.Statuses = map[string]Status{status.Context: {Context: status.Context, State: status.State, URL: status.URL, Description: status.Description}}
		}); size <= maxRecordBytes {
			t.Fatalf("the record with the status is %d bytes, within its %d-byte bound; the test needs it past", size, maxRecordBytes)
		}
		if changed, err := recordStatus(t, s, status); err != nil || changed {
			t.Fatalf("a status past the bound: changed %v, %v; want no change and no error", changed, err)
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if st.Overflowed || len(st.Statuses) != 0 || len(st.Checks) != checks {
			t.Fatalf("after a status past the bound the record is overflowed %v with %d statuses and %d checks, want not overflowed with none and %d",
				st.Overflowed, len(st.Statuses), len(st.Checks), checks)
		}
		assertWarning(t, &logs, "ci record refused a commit status past its bound", h, map[string]any{"context": status.Context})

		waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, checks)
		runSummaryTick(s, pub, 0, logging.New("test"))
		if pub.count() != 1 {
			t.Fatalf("the head published %d settlements after the status was refused, want its check runs' one", pub.count())
		}
		if sum, _ := lastSettlement(t, pub); len(sum.CheckRuns) != checks || sum.Statuses != nil {
			t.Fatalf("the settlement names %d check runs and statuses %v, want the %d check runs alone", len(sum.CheckRuns), sum.Statuses, checks)
		}
	})

	t.Run("a check run past the bound for the record's statuses drops them", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		var logs logtest.Buffer
		s.logger = logging.NewWithWriter("test", &logs)
		pub := &recPub{}
		h := statusHead
		for i := range 3 {
			if changed, err := recordStatus(t, s, bigStatus(t, h, i)); err != nil || !changed {
				t.Fatalf("record status %d: changed %v, %v", i, changed, err)
			}
		}
		next := fillChecks(t, s, h, 0, 0)
		if with, without := sizeWith(t, s, h, withCheck(next)), sizeWith(t, s, h, func(st *State) { st.Statuses = nil; withCheck(next)(st) }); with <= maxRecordBytes || without > maxRecordBytes {
			t.Fatalf("the record with check %d is %d bytes with its statuses and %d without; the test needs it past the %d-byte bound with them alone", next, with, without, maxRecordBytes)
		}
		if err := recordBigCheck(s, h, next); err != nil {
			t.Fatalf("a check run past the bound for the record's statuses: %v, want it recorded", err)
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if st.Overflowed || len(st.Statuses) != 0 || len(st.Checks) != next+1 {
			t.Fatalf("the record is overflowed %v with %d statuses and %d checks, want not overflowed with no status and %d checks",
				st.Overflowed, len(st.Statuses), len(st.Checks), next+1)
		}
		assertWarning(t, &logs, "ci record dropped its commit statuses to keep a check within its bound", h, map[string]any{"statuses": 3.0})

		waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, next+1)
		runSummaryTick(s, pub, 0, logging.New("test"))
		if pub.count() != 1 {
			t.Fatalf("the head published %d settlements after its statuses were dropped, want one", pub.count())
		}
		if sum, _ := lastSettlement(t, pub); len(sum.CheckRuns) != next+1 || sum.Statuses != nil {
			t.Fatalf("the settlement names %d check runs and statuses %v, want the %d check runs alone", len(sum.CheckRuns), sum.Statuses, next+1)
		}
	})

	t.Run("a status and a check run in one write record the check run", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s, kv := wrapStore(t, conn, 0)
		// The store stands on a fake (onStandingFake), so no caller's record wait ends while the
		// write the batch queues behind is held.
		onStandingFake(s)
		var logs logtest.Buffer
		s.logger = logging.NewWithWriter("test", &logs)
		h := statusHead
		if err := recordBigCheck(s, h, 0); err != nil {
			t.Fatalf("record check 0: %v", err)
		}
		// The record keeps 4 KiB to spare, room for two small check runs and not for the status.
		fillChecks(t, s, h, 1, 4<<10)
		status := bigStatus(t, h, 0)
		var statusChanged bool
		entered, release := kv.holdNextWrite()
		together := newCalls(t, s, kv, h.key(), 3, func(i int) error {
			switch i {
			case 0:
				return s.Record(context.Background(), h.check("small-a", 1, "completed", "success", "2026-11-17T05:00:00Z"))
			case 1:
				changed, err := listedAlone(context.Background(), s, status)
				statusChanged = changed
				return err
			default:
				return s.Record(context.Background(), h.check("small-b", 2, "completed", "success", "2026-11-17T05:00:00Z"))
			}
		})
		together.behind(entered, 3)
		release()
		requireNoErrors(t, "a status and a check run in one write", together.wait("a status and a check run in one write"))
		kv.onWrite(nil)
		if statusChanged {
			t.Fatal("the status past the bound answered that it changed the record")
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if _, ok := st.Checks["small-b"]; !ok || st.Overflowed || len(st.Statuses) != 0 {
			t.Fatalf("the record holds small-b %v, overflowed %v, %d statuses; want the check run recorded, no status, not overflowed",
				ok, st.Overflowed, len(st.Statuses))
		}
		assertWarning(t, &logs, "ci record refused a commit status past its bound", h, map[string]any{"context": status.Context})
	})

	t.Run("a status beside a check run past the bound is answered no change and no error", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s, kv := wrapStore(t, conn, 0)
		// The store stands on a fake (onStandingFake), so no caller's record wait ends while the
		// write the batch queues behind is held.
		onStandingFake(s)
		var logs logtest.Buffer
		s.logger = logging.NewWithWriter("test", &logs)
		h := statusHead
		if err := recordBigCheck(s, h, 0); err != nil {
			t.Fatalf("record check 0: %v", err)
		}
		// The record keeps room for one more big check run and not for two: the first is the
		// write the batch queues behind, and the second rides the batch beside the status.
		cost := sizeWith(t, s, h, withCheck(1)) - sizeWith(t, s, h, func(*State) {})
		first := fillChecks(t, s, h, 1, cost)
		second := first + 1
		if one, two := sizeWith(t, s, h, withCheck(first)), sizeWith(t, s, h, func(st *State) { withCheck(first)(st); withCheck(second)(st) }); one > maxRecordBytes || two <= maxRecordBytes {
			t.Fatalf("the record is %d bytes with check %d and %d with check %d beside it; the test needs the first within the %d-byte bound and the second past it",
				one, first, two, second, maxRecordBytes)
		}
		status := bigStatus(t, h, 0)
		var statusChanged bool
		var statusErr error
		entered, release := kv.holdNextWrite()
		together := newCalls(t, s, kv, h.key(), 3, func(i int) error {
			switch i {
			case 0:
				return recordBigCheck(s, h, first)
			case 1:
				statusChanged, statusErr = listedAlone(context.Background(), s, status)
				return nil
			default:
				return recordBigCheck(s, h, second)
			}
		})
		together.behind(entered, 3)
		release()
		errs := together.wait("a status and a check run past the bound in one write")
		kv.onWrite(nil)
		if errs[0] != nil {
			t.Fatalf("the check run the batch queued behind: %v, want it recorded", errs[0])
		}
		if statusChanged || statusErr != nil {
			t.Fatalf("the status beside a check run past the bound: changed %v, %v; want no change and no error", statusChanged, statusErr)
		}
		if !errors.Is(errs[2], bus.ErrTooLarge) {
			t.Fatalf("the check run past the bound: %v, want the bound's refusal (bus.ErrTooLarge)", errs[2])
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		_, kept := st.Checks[bigCheckName(first)]
		_, refused := st.Checks[bigCheckName(second)]
		if !st.Overflowed || !kept || refused || len(st.Statuses) != 0 {
			t.Fatalf("the record is overflowed %v, holds check %d %v, check %d %v and %d statuses; want it overflowed with check %d, without check %d and with no status",
				st.Overflowed, first, kept, second, refused, len(st.Statuses), first, second)
		}
		assertWarning(t, &logs, "ci record refused a commit status past its bound", h, map[string]any{"context": status.Context})
	})
}

// readStatuses writes one read of h's commit statuses that begins now, as the reconcile's writer
// does: a whole read of statuses, the newest status of each context it listed, taking the record's
// StatusesMarked as it finds it, or, where unread, a read that took not every status GitHub holds.
// It waits through the shared wait.
func readStatuses(t *testing.T, s *Store, h head, unread bool, statuses ...contracts.StatusObservation) (bool, error) {
	t.Helper()
	read := &statusRead{unread: true}
	if !unread {
		read = &statusRead{listed: statuses, since: marksOf(t, s, h)}
	}
	var (
		changed bool
		err     error
	)
	testwait.Returns(t, fmt.Sprintf("the record of a read of %d statuses (unread %v) to return", len(statuses), unread), func() {
		changed, err = s.recordStatusRead(context.Background(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, read)
	})
	return changed, err
}

// marksOf is the StatusesMarked of h's record as the bucket holds it, 0 where it holds none.
func marksOf(t *testing.T, s *Store, h head) uint64 {
	t.Helper()
	entry, err := s.kv().WatchHandle().Get(testnats.Context(t), h.key())
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the record of %s: %v", h.key(), err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode the record of %s: %v", h.key(), err)
	}
	return st.StatusesMarked
}

// A whole read of a head's commit statuses whose newer status of a context the record's bound
// refuses leaves the record's statuses unread: the trusted success the record keeps of that
// context is no longer its newest, so no reader may take a pass from it. The record keeps the
// success and every check run, is not marked Overflowed, and names the refused context at WARN;
// the mark moves the snapshot and re-arms the settled head, as a changed status does. The control
// is the same read with room under the bound, which records the newer status and leaves the
// statuses read.
func TestAStatusTheBoundRefusesLeavesTheRecordsStatusesUnread(t *testing.T) {
	const (
		succeeded = "2026-11-17T05:01:00Z"
		pended    = "2026-11-17T05:02:00Z"
	)
	for _, row := range []struct {
		name    string
		room    int
		refused bool
	}{
		{"a newer status past the bound", 1 << 10, true},
		{"a newer status within the bound", 64 << 10, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			var logs logtest.Buffer
			s.logger = logging.NewWithWriter("test", &logs)
			pub := &recPub{}
			h := statusHead
			if err := recordBigCheck(s, h, 0); err != nil {
				t.Fatalf("record check 0: %v", err)
			}
			success := createdBy(h.status("ci", "success", succeeded), "ci-bot", 9001)
			if changed, err := readStatuses(t, s, h, false, success); err != nil || !changed {
				t.Fatalf("a read of the trusted success: changed %v, %v; want it recorded", changed, err)
			}
			checks := fillChecks(t, s, h, 1, row.room)
			waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, checks)
			runSummaryTick(s, pub, 0, logging.New("test"))
			settled := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if pub.count() != 1 || !settled.SettledEmitted || settled.StatusesUnread || settled.Statuses["ci"].State != "success" {
				t.Fatalf("before the read the head published %d settlements, is settled %v, unread %v, keeps %+v; want one settlement of a read record keeping the success",
					pub.count(), settled.SettledEmitted, settled.StatusesUnread, settled.Statuses["ci"])
			}

			long := createdBy(h.status("ci", "pending", pended), "ci-bot", 9001)
			long.URL, long.Description = bigText(0), bigText(1)
			pending, ok := contracts.NormalizeStatusObservation(long)
			if !ok {
				t.Fatal("the pending status maps to no observation")
			}
			size := sizeWith(t, s, h, func(st *State) {
				st.Statuses["ci"] = Status{Context: "ci", State: pending.State, CreatedAt: pending.CreatedAt, URL: pending.URL,
					Description: pending.Description, CreatorLogin: pending.CreatorLogin, CreatorID: pending.CreatorID}
			})
			if past := size > maxRecordBytes; past != row.refused {
				t.Fatalf("the record with the pending status is %d bytes against its %d-byte bound; the row needs it past the bound %v", size, maxRecordBytes, row.refused)
			}

			changed, err := readStatuses(t, s, h, false, pending)
			st := getState(t, s, h.owner, h.repo, h.number, h.sha)
			refusedLines := warnings(&logs, "ci record refused a commit status past its bound")
			if !row.refused {
				if st.StatusesUnread || st.Statuses["ci"].State != "pending" || len(refusedLines) != 0 {
					t.Fatalf("a read with room for the pending status left the record unread %v, keeping %+v, with %d refused lines; want it read, keeping the pending status",
						st.StatusesUnread, st.Statuses["ci"], len(refusedLines))
				}
				if err != nil || !changed {
					t.Fatalf("a read with room for the pending status: changed %v, %v; want it recorded", changed, err)
				}
				return
			}
			if !st.StatusesUnread {
				t.Fatalf("after a whole read whose newer ci status the bound refused the record's statuses are read, keeping %+v; want them unread", st.Statuses["ci"])
			}
			if got := st.Statuses["ci"]; got.State != "success" || got.CreatedAt != succeeded {
				t.Fatalf("the record keeps ci as %+v, want the success it held, marked unread", got)
			}
			if st.Overflowed || len(st.Checks) != checks {
				t.Fatalf("the record is overflowed %v with %d checks, want not overflowed with %d", st.Overflowed, len(st.Checks), checks)
			}
			if st.SettledEmitted || st.Generation <= settled.Generation || st.Hash() == settled.Hash() {
				t.Fatalf("marking the record unread left it settled %v at generation %d, snapshot moved %v; want it re-armed past generation %d with a new snapshot",
					st.SettledEmitted, st.Generation, st.Hash() != settled.Hash(), settled.Generation)
			}
			if err != nil || !changed {
				t.Fatalf("a whole read whose newer status the bound refused: changed %v, %v; want the record marked", changed, err)
			}
			assertWarning(t, &logs, "ci record refused a commit status past its bound", h, map[string]any{"context": "ci"})
		})
	}
}

// A read whose token holds no Commit statuses asks for none of a head's statuses: it marks unread
// a record that holds statuses, so the trusted success it kept decides nothing, and writes nothing
// to a record that holds none, where no kept status could decide. Marking a record already marked
// moves only its count of such reads (StatusesMarked), not its snapshot nor its generation.
func TestAReadThatAskedForNoStatusMarksOnlyARecordHoldingStatuses(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	bare, held := statusHead, head{statusHead.owner, statusHead.repo, "8", statusHead.sha}
	for _, h := range []head{bare, held} {
		if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "31", "https://github.com/acme/widgets/runs/31", "completed", "success", "2026-11-17T05:00:00Z"); err != nil {
			t.Fatalf("record the check run of #%s: %v", h.number, err)
		}
	}
	if changed, err := recordStatus(t, s, createdBy(held.status("ci", "success", "2026-11-17T05:01:00Z"), "ci-bot", 9001)); err != nil || !changed {
		t.Fatalf("record the trusted success: changed %v, %v", changed, err)
	}
	at := func(h head) contracts.CIHead {
		return contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	}

	before := getRecord(t, s, bare.key()).revision
	if changed, err := writer.RecordStatusesUnasked(testnats.Context(t), at(bare)); err != nil || changed {
		t.Fatalf("a read asking no status of a record holding none: changed %v, %v; want no write", changed, err)
	}
	if after, st := getRecord(t, s, bare.key()).revision, getState(t, s, bare.owner, bare.repo, bare.number, bare.sha); after != before || st.StatusesUnread {
		t.Fatalf("a read asking no status of a record holding none moved its revision from %d to %d and left it unread %v; want it unwritten and read",
			before, after, st.StatusesUnread)
	}

	if changed, err := writer.RecordStatusesUnasked(testnats.Context(t), at(held)); err != nil || !changed {
		t.Fatalf("a read asking no status of a record holding one: changed %v, %v; want the record marked", changed, err)
	}
	if st := getState(t, s, held.owner, held.repo, held.number, held.sha); !st.StatusesUnread || st.Statuses["ci"].State != "success" {
		t.Fatalf("after a read asking no status the record is unread %v, keeping %+v; want it unread, keeping the success", st.StatusesUnread, st.Statuses["ci"])
	}
	marked := getState(t, s, held.owner, held.repo, held.number, held.sha)
	if changed, err := writer.RecordStatusesUnasked(testnats.Context(t), at(held)); err != nil || !changed {
		t.Fatalf("a second read asking no status: changed %v, %v; want its count of marks moved", changed, err)
	}
	if again := getState(t, s, held.owner, held.repo, held.number, held.sha); again.StatusesMarked <= marked.StatusesMarked || again.Hash() != marked.Hash() || again.Generation != marked.Generation {
		t.Fatalf("a second read asking no status left marks %d (from %d), snapshot moved %v, generation %d (from %d); want the count moved alone",
			again.StatusesMarked, marked.StatusesMarked, again.Hash() != marked.Hash(), again.Generation, marked.Generation)
	}
}

// A record whose trusted success fills it to within a byte of its bound, unsettled so no
// settled snapshot's room is there to reclaim, has no room for the unread mark. A read that must
// mark it -- a whole read whose newer ci status the bound refuses, a read that took no status, and
// one whose token holds no Commit statuses -- leaves no usable trusted success there: the record's
// statuses are dropped, or marked unread, and its check run stays, not Overflowed.
func TestAStatusReadWithNoRoomForTheMarkLeavesNoUsableSuccess(t *testing.T) {
	const (
		succeeded = "2026-11-17T05:01:00Z"
		pended    = "2026-11-17T05:02:00Z"
	)
	for _, row := range []string{"a newer status past the bound", "a read that took no status", "a read asking no status"} {
		t.Run(row, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			writer := dispatchWriter(t, conn)
			h := statusHead
			if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "31", "https://github.com/acme/widgets/runs/31", "completed", "success", "2026-11-17T05:00:00Z"); err != nil {
				t.Fatalf("record the check run: %v", err)
			}
			success := createdBy(h.status("ci", "success", succeeded), "ci-bot", 9001)
			observed := s.clock.Now().UnixMilli()
			described := func(length int) func(*State) {
				return func(st *State) {
					st.Statuses = map[string]Status{"ci": {Context: "ci", State: success.State, CreatedAt: success.CreatedAt, URL: success.URL,
						Description: strings.Repeat("a", length), ObservedAt: observed, CreatorLogin: success.CreatorLogin, CreatorID: success.CreatorID}}
					st.LastEventAt = observed
				}
			}
			// The longest description, one byte a character, that keeps the record a few bytes within
			// its bound, fewer than the unread mark costs.
			const slack = 8
			low, high := 0, maxRecordBytes
			for low < high {
				mid := (low + high + 1) / 2
				if sizeWith(t, s, h, described(mid)) <= maxRecordBytes-slack {
					low = mid
				} else {
					high = mid - 1
				}
			}
			success.Description = strings.Repeat("a", low)
			if changed, err := readStatuses(t, s, h, false, success); err != nil || !changed {
				t.Fatalf("a read of the trusted success: changed %v, %v; want it recorded", changed, err)
			}
			held := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if held.SettledHash != "" || held.StatusesUnread || held.Statuses["ci"].State != "success" {
				t.Fatalf("before the read the record has settled snapshot %q, unread %v, keeps %+v; want no settled snapshot and a read success",
					held.SettledHash, held.StatusesUnread, held.Statuses["ci"])
			}
			if size := sizeWith(t, s, h, func(st *State) { st.StatusesUnread = true }); size <= maxRecordBytes {
				t.Fatalf("the record with the unread mark is %d bytes, within its %d-byte bound; the test needs it past", size, maxRecordBytes)
			}

			switch row {
			case "a newer status past the bound":
				pending := createdBy(h.status("ci", "pending", pended), "ci-bot", 9001)
				pending.Description = strings.Repeat("b", low+64)
				if _, err := readStatuses(t, s, h, false, pending); err != nil {
					t.Fatalf("a read of the newer pending status: %v", err)
				}
			case "a read that took no status":
				if _, err := readStatuses(t, s, h, true); err != nil {
					t.Fatalf("a read that took no status: %v", err)
				}
			default:
				if _, err := writer.RecordStatusesUnasked(testnats.Context(t), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}); err != nil {
					t.Fatalf("a read asking no status: %v", err)
				}
			}

			st := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if got := st.Statuses["ci"]; got.State == "success" && !st.StatusesUnread {
				t.Fatalf("after %s the record keeps the trusted success read (created %s); want it dropped or marked unread", row, got.CreatedAt)
			}
			if st.Overflowed || len(st.Checks) != 1 {
				t.Fatalf("after %s the record is overflowed %v with %d checks, want not overflowed with its check run", row, st.Overflowed, len(st.Checks))
			}
		})
	}
}

// A whole read takes the record's StatusesMarked before it lists the head's statuses, and leaves
// them read only where no read has marked them unread since: one that began before a later read
// that took no status, or one whose token held no Commit statuses, and lands after it, leaves them
// unread, though every status it listed is held. A whole read that begins after the mark leaves
// them read again. A later read that marks them unread again moves the count each time, so a
// whole read that began between two such reads does not leave them read either.
func TestAWholeReadLeavesReadNoStatusesALaterReadMarked(t *testing.T) {
	for _, row := range []string{"a later read that took no status", "a later read asking no status"} {
		t.Run(row, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			writer := dispatchWriter(t, conn)
			h := statusHead
			at := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "31", "https://github.com/acme/widgets/runs/31", "completed", "success", "2026-11-17T05:00:00Z"); err != nil {
				t.Fatalf("record the check run: %v", err)
			}
			success := createdBy(h.status("ci", "success", "2026-11-17T05:01:00Z"), "ci-bot", 9001)
			if changed, err := readStatuses(t, s, h, false, success); err != nil || !changed {
				t.Fatalf("a whole read of the trusted success: changed %v, %v; want it recorded", changed, err)
			}
			later := func() {
				t.Helper()
				var err error
				if row == "a later read that took no status" {
					_, err = writer.RecordStatusesUnread(testnats.Context(t), at)
				} else {
					_, err = writer.RecordStatusesUnasked(testnats.Context(t), at)
				}
				if err != nil {
					t.Fatalf("%s: %v", row, err)
				}
			}
			unread := func(what string, want bool) {
				t.Helper()
				if st := getState(t, s, h.owner, h.repo, h.number, h.sha); st.StatusesUnread != want || st.Statuses["ci"].State != "success" {
					t.Fatalf("%s: the record is unread %v, keeping %+v; want unread %v, keeping the success", what, st.StatusesUnread, st.Statuses["ci"], want)
				}
			}

			older := marksOf(t, s, h)
			later()
			if _, err := writer.RecordStatusRead(testnats.Context(t), at, []contracts.StatusObservation{success}, older); err != nil {
				t.Fatalf("the older whole read: %v", err)
			}
			unread("after a whole read that began before the later read's mark", true)

			between := marksOf(t, s, h)
			later()
			if _, err := writer.RecordStatusRead(testnats.Context(t), at, []contracts.StatusObservation{success}, between); err != nil {
				t.Fatalf("the whole read between two marks: %v", err)
			}
			unread("after a whole read that began between two marks", true)

			if changed, err := readStatuses(t, s, h, false, success); err != nil || !changed {
				t.Fatalf("a whole read that began after the marks: changed %v, %v; want the mark cleared", changed, err)
			}
			unread("after a whole read that began after the marks", false)
		})
	}
}

// A whole read takes the count of each record of its head as it begins, under every spelling of
// the repository's name, before it knows the spelling GitHub gives the repository: asked by a
// row's lower-cased spelling, it answers the count of the record under GitHub's spelling, which
// the read's write goes to, apart from the lower-cased record's own, and 0 for a spelling that
// holds no record.
func TestStatusMarksAnswerTheCountOfEachSpellingOfTheHead(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	canonical := head{"Acme", "Widgets", "7", statusHead.sha}
	lower := head{"acme", "widgets", "7", statusHead.sha}
	for _, h := range []head{canonical, canonical, lower} {
		if _, err := writer.RecordStatusesUnread(testnats.Context(t), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}); err != nil {
			t.Fatalf("mark %s/%s unread: %v", h.owner, h.repo, err)
		}
	}
	if got := marksOf(t, s, canonical); got != 2 {
		t.Fatalf("the record under GitHub's spelling counts %d marks, want 2", got)
	}
	marks, err := writer.StatusMarks(lower.owner, lower.repo, lower.number, lower.sha)
	if err != nil {
		t.Fatalf("read the marks of the head: %v", err)
	}
	if got := marks.Of(canonical.owner, canonical.repo); got != 2 {
		t.Fatalf("asked by the lower-cased spelling, the marks answer %d for GitHub's spelling, want 2", got)
	}
	if got := marks.Of(lower.owner, lower.repo); got != 1 {
		t.Fatalf("the marks answer %d for the lower-cased spelling, want 1", got)
	}
	if got := marks.Of("ACME", "WIDGETS"); got != 0 {
		t.Fatalf("the marks answer %d for a spelling with no record, want 0", got)
	}
}
