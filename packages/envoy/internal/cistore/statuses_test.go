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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var statusHead = head{"acme", "widgets", "7", "0123456789abcdef0123456789abcdef01234567"}

func (h head) status(name, state, createdAt string) contracts.StatusObservation {
	return contracts.StatusObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Context: name, State: state, CreatedAt: createdAt,
		URL: "https://ci.example.com/" + name, Description: name + " " + state,
	}
}

func withID(o contracts.StatusObservation, id string) contracts.StatusObservation {
	o.ID = id
	return o
}

func recordStatus(t *testing.T, s *Store, observation contracts.StatusObservation) (bool, error) {
	t.Helper()
	var (
		changed bool
		err     error
	)
	testwait.Returns(t, fmt.Sprintf("the record of the %s status %q to return", observation.State, observation.Context), func() {
		changed, err = s.recordStatus(context.Background(), observation)
	})
	return changed, err
}

func lastSettlement(t *testing.T, pub *recPub) (Summary, string) {
	t.Helper()
	env := pub.last()
	var sum Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v\n%s", err, env.Payload)
	}
	return sum, env.PayloadSummary
}

func TestAStatusIsAnEntryApartFromACheckRunOfItsName(t *testing.T) {
	t.Parallel()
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
	want := []StatusRef{{Context: "architect", State: "failure", CreatedAt: "2026-11-17T05:00:00Z"}, {Context: "ci", State: "failure", CreatedAt: "2026-11-17T05:00:00Z"}, {Context: "tester", State: "success", CreatedAt: "2026-11-17T05:00:00Z"}}
	if !slices.Equal(sum.Statuses, want) {
		t.Fatalf("statuses = %+v, want %+v", sum.Statuses, want)
	}
}

func TestTheNewestTerminalStatusOfAContextIsKept(t *testing.T) {
	t.Parallel()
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
	kept := func(t *testing.T, what, state, createdAt, id string) {
		t.Helper()
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		got := st.Statuses["ci/build"]
		if len(st.Statuses) != 1 || got.State != state || got.CreatedAt != createdAt || got.ID != id || got.URL != "https://ci.example.com/ci/build" {
			t.Fatalf("after %s the record keeps %+v, want ci/build in %s created at %s with the id %q", what, st.Statuses, state, createdAt, id)
		}
	}
	for _, step := range []struct {
		what                 string
		status               contracts.StatusObservation
		changed              bool
		state, createdAt, id string
	}{
		{"the first status", h.status("ci/build", "success", t1), true, "success", t1, ""},
		{"a newer status in another state", h.status("ci/build", "failure", t2), true, "failure", t2, ""},
		{"an older status", h.status("ci/build", "success", t0), false, "failure", t2, ""},
		{"the kept status read again", h.status("ci/build", "failure", t2), false, "failure", t2, ""},
		{"a newer status that succeeded", h.status("ci/build", "success", t3), true, "success", t3, ""},
		{"an older error", h.status("ci/build", "error", t1), false, "success", t3, ""},
		{"a newer status with an id", withID(h.status("ci/build", "failure", t4), "11"), true, "failure", t4, "11"},
		{"a status of a lower id at the same time", withID(h.status("ci/build", "success", t4), "10"), false, "failure", t4, "11"},
		{"a status of a higher id at the same time", withID(h.status("ci/build", "success", t4), "12"), true, "success", t4, "12"},
		{"the kept status delivered again", withID(h.status("ci/build", "success", t4), "12"), false, "success", t4, "12"},
		{"a status of no id at the same time", h.status("ci/build", "error", t4), true, "error", t4, ""},
	} {
		changed, err := recordStatus(t, s, step.status)
		if err != nil || changed != step.changed {
			t.Fatalf("%s: changed %v, %v; want changed %v", step.what, changed, err, step.changed)
		}
		kept(t, step.what, step.state, step.createdAt, step.id)
	}

	if observation, ok := contracts.NormalizeStatusObservation(h.status("ci/build", "pending", t5)); ok {
		t.Fatalf("a newer pending status maps to %+v, want no observation for the reconcile to record", observation)
	}
	before := getRecord(t, s, h.key()).revision
	for _, state := range []string{"pending", "expected", "EXPECTED", "SUCCESS", "cancelled", ""} {
		if changed, err := recordStatus(t, s, h.status("ci/build", state, t5)); err == nil || changed {
			t.Fatalf("the store took a status in state %q: changed %v, %v; want it refused", state, changed, err)
		}
	}
	if changed, err := recordStatus(t, s, h.status("", "success", t5)); err == nil || changed {
		t.Fatalf("the store took a status with no context: changed %v, %v; want it refused", changed, err)
	}
	if after := getRecord(t, s, h.key()).revision; after != before {
		t.Fatalf("a refused status wrote the record (revision %d to %d)", before, after)
	}
	kept(t, "the refused statuses", "error", t4, "")
	other := head{h.owner, h.repo, "8", h.sha}
	if _, err := recordStatus(t, s, other.status("ci/build", "pending", t1)); err == nil {
		t.Fatal("the store took a pending status of a head it holds no record of")
	}
	if _, err := s.kv().WatchHandle().Get(testnats.Context(t), other.key()); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("a refused status of a head with no record left a record (%v), want none", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAChangedStatusSettlesAHeadAgain(t *testing.T) {
	t.Parallel()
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
	if want := []StatusRef{{Context: "ci/preview", State: "success", CreatedAt: "2026-11-17T05:01:00Z"}}; !slices.Equal(second.Statuses, want) {
		t.Fatalf("a new context's settlement names statuses %+v, want %+v", second.Statuses, want)
	}
	if !strings.HasSuffix(line, ": 1 passed, 0 failed, 0 cancelled, 0 skipped; statuses: 1 passed, 0 failed (re-settled)") {
		t.Fatalf("a new context's settlement reads %q", line)
	}
	third, line := settleAgain(t, "a newer status in another state", h.status("ci/preview", "failure", "2026-11-17T05:02:00Z"), second)
	if want := []StatusRef{{Context: "ci/preview", State: "failure", CreatedAt: "2026-11-17T05:02:00Z"}}; !slices.Equal(third.Statuses, want) {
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

func TestARecreatedRecordSettlesAStatusChangeWithItsCreatedAt(t *testing.T) {
	t.Parallel()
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
	if want := []StatusRef{{Context: "ci", State: "success", CreatedAt: t3}}; !slices.Equal(before.Statuses, want) {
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
	if want := []StatusRef{{Context: "ci", State: "failure", CreatedAt: t4}}; !slices.Equal(changed.Statuses, want) {
		t.Fatalf("the status change after the recreation settled naming statuses %+v, want %+v, with its later created_at", changed.Statuses, want)
	}
	if changed.Generation > before.Generation {
		t.Fatalf("the status change after the recreation settled at generation %d, past the %d before it: this test proves nothing without a generation an earlier settlement reached",
			changed.Generation, before.Generation)
	}
}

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

// If this test fails because it is brittle, delete it.
func TestASettlementNamesStatusesAndKeepsTodaysFields(t *testing.T) {
	t.Parallel()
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
			"test":       {ID: "4001", Context: "test", State: "failure", CreatedAt: "2026-11-17T06:01:00Z", URL: "https://ci.example.com/test", ObservedAt: 1},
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
		want := []StatusRef{{Context: "ci/license", State: "error", CreatedAt: "2026-11-17T06:01:00Z"}, {Context: "ci/preview", State: "success", CreatedAt: "2026-11-17T06:01:00Z"}, {ID: "4001", Context: "test", State: "failure", CreatedAt: "2026-11-17T06:01:00Z"}}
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
			`{"context":"ci/preview","state":"success","created_at":"2026-11-17T06:01:00Z"},{"id":"4001","context":"test","state":"failure","created_at":"2026-11-17T06:01:00Z"}]` {
			t.Fatalf("the settlement's statuses field is %s", got)
		}
		delete(payload, "statuses")
		delete(payload, "snapshot")
		delete(todays, "snapshot")
		if !reflect.DeepEqual(payload, todays) {
			t.Fatalf("with statuses, every other field of the settlement is not today's:\n%s\nwant\n%s", env.Payload, todaysPayload)
		}
		full := "checks settled on acme/widgets#7 @ 0123456: 1 passed, 1 failed, 1 cancelled, 1 skipped; failing: lint; statuses: 1 passed, 2 failed; failing statuses: ci/license, test (re-settled)"
		if want := contracts.OneLineSummary(full); env.PayloadSummary != want {
			t.Fatalf("the settlement reads %q, want %q", env.PayloadSummary, want)
		}
		short := Summary{
			Repo: "a/w", Number: "7", SHA: "0123456789abcdef", Passed: group([]string{"build"}), Failed: group([]string{"lint"}),
			SupersededSettlement: "true", Statuses: []StatusRef{{Context: "ci/preview", State: "success", CreatedAt: "2026-11-17T06:01:00Z"}, {Context: "x", State: "error", CreatedAt: "2026-11-17T06:01:00Z"}},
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
		if want := []StatusRef{{Context: "ci/license", State: "error", CreatedAt: "2026-11-17T06:01:00Z"}, {Context: "ci/preview", State: "success", CreatedAt: "2026-11-17T06:01:00Z"}, {Context: "test", State: "failure", CreatedAt: "2026-11-17T06:01:00Z"}}; !slices.Equal(withStatuses.Statuses, want) {
			t.Fatalf("the settlement names statuses %+v, want %+v", withStatuses.Statuses, want)
		}
		if !slices.Equal(withStatuses.CheckRuns, withNone.CheckRuns) || !reflect.DeepEqual(withStatuses.Failed, withNone.Failed) || !reflect.DeepEqual(withStatuses.Cancelled, withNone.Cancelled) {
			t.Fatalf("with statuses the settlement names check runs %+v, failed %+v, cancelled %+v; without, %+v, %+v, %+v",
				withStatuses.CheckRuns, withStatuses.Failed, withStatuses.Cancelled, withNone.CheckRuns, withNone.Failed, withNone.Cancelled)
		}
	})
}

func bigText(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat("<", 3000), i) }

func bigCheckName(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i) }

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

func bigCheck(i int) Check {
	return Check{Name: bigCheckName(i), CheckRunID: checkRunID(1000 + i), URL: fmt.Sprintf("https://github.com/acme/widgets/runs/%d", 1000+i),
		Status: "completed", Conclusion: "success", ObservedAt: "2026-11-17T05:00:00Z"}
}

func recordBigCheck(s *Store, h head, i int) error {
	check := bigCheck(i)
	return recordCheck(s, h.owner, h.repo, h.number, h.sha, check.Name, fmt.Sprint(uint64(check.CheckRunID)), check.URL, check.Status, check.Conclusion, check.ObservedAt)
}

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

func withCheck(i int) func(*State) {
	return func(st *State) {
		if st.Checks == nil {
			st.Checks = map[string]Check{}
		}
		st.Checks[bigCheckName(i)] = bigCheck(i)
	}
}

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
