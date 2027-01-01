package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

var listenerFields = map[string]string{
	"AppRun":          "check_run_id conclusion observed_at status",
	"Attempt":         "ended_at number started_at",
	"CIOKRun":         "check_run_id conclusion observed_at started_at url",
	"Check":           "app_id before_ci_ok_end check_run_id completed_at concluded conclusion merge_bot merge_window name observed_at run_attempt started_at status suite_id url",
	"ConcludedRun":    "check_run_id conclusion observed_at url",
	"SettlementClaim": "claimed_at generation hash id verify",
	"State":           "checks checks_by_app claim dropped_runs emitted_count generation job_attempts last_event_at number overflowed owner refused_hash repo repository_id repository_node_id runs runs_whole schema settled_emitted settled_hash settled_runs_hash sha statuses suite_facts suites verified_rev verified_stream verify_held_at verify_held_rev verify_held_stream verify_retry_at verify_stopped verify_stops webhook webhook_at",
	"Status":          "context created_at description id observed_at state url",
	"Suite":           "app_id completed_attempt conclusion id latest_runs no_pull_request observed_at status trimmed_attempt trimmed_through",
	"SuiteFacts":      "attempts event listed name path run_id",
}

var earlierListenerDrops = []string{"Attempt.ended_at", "State.refused_hash", "State.settled_runs_hash", "SuiteFacts.name"}

func storedMembers(of reflect.Type) map[string]reflect.Type {
	members := map[string]reflect.Type{}
	for _, field := range reflect.VisibleFields(of) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.IsExported() && !field.Anonymous && name != "-" {
			members[name] = field.Type
		}
	}
	return members
}

func storedFields() []string {
	fields := map[string]bool{}
	var walk func(of reflect.Type)
	walk = func(of reflect.Type) {
		switch of.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice:
			walk(of.Elem())
		case reflect.Struct:
			for name, member := range storedMembers(of) {
				if field := of.Name() + "." + name; !fields[field] {
					fields[field] = true
					walk(member)
				}
			}
		}
	}
	walk(reflect.TypeFor[State]())
	return slices.Sorted(maps.Keys(fields))
}

func dropFields(value any, of reflect.Type, lost []string) (dropped bool) {
	switch of.Kind() {
	case reflect.Pointer:
		return dropFields(value, of.Elem(), lost)
	case reflect.Map:
		held, _ := value.(map[string]any)
		for _, item := range held {
			dropped = dropFields(item, of.Elem(), lost) || dropped
		}
	case reflect.Slice:
		held, _ := value.([]any)
		for _, item := range held {
			dropped = dropFields(item, of.Elem(), lost) || dropped
		}
	case reflect.Struct:
		held, _ := value.(map[string]any)
		for name, member := range storedMembers(of) {
			if !slices.Contains(lost, of.Name()+"."+name) {
				dropped = dropFields(held[name], member, lost) || dropped
				continue
			}
			item := held[name]
			dropped = dropped || item != nil && !reflect.ValueOf(item).IsZero()
			delete(held, name)
		}
	}
	return dropped
}

func asEarlierListenerWrites(t *testing.T, st State, lost ...string) (earlier State, dropped bool) {
	t.Helper()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	dropped = dropFields(record, reflect.TypeFor[State](), lost)
	if raw, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &earlier); err != nil {
		t.Fatal(err)
	}
	return earlier, dropped
}

type wholeRead struct {
	runs, suites []contracts.CIObservation
	flows        []contracts.SuiteEventObservation
}

func (read wholeRead) write(t *testing.T, s *Store, h head) {
	t.Helper()
	writer := &Writer{store: s}
	of := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	_, flows := writer.RecordWorkflowRuns(t.Context(), of, read.flows, nil)
	_, runs := writer.RecordHeadRuns(t.Context(), of, HeadListing{Runs: read.runs, Suites: read.suites})
	_, suites := writer.RecordHeadEvidence(t.Context(), of, read.suites, nil)
	if err := errors.Join(flows, runs, suites); err != nil {
		t.Fatalf("write Dispatch's read of %s: %v", h.key(), err)
	}
}

type claimedHead struct {
	name  string
	h     head
	reads []wholeRead
}

func claimedHeads() []claimedHead {
	flow := func(h head, suite string, attempt int, started, ended string) contracts.SuiteEventObservation {
		return contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: suite, Event: "pull_request",
			Name: "CI", Path: ".github/workflows/ci.yaml", RunID: "9" + suite, Attempt: attempt,
			RunStartedAt: "2026-11-19T15:" + started + "Z", RunEndedAt: "2026-11-19T15:" + ended + "Z"}
	}
	run := func(h head, name string, id uint64, suite string, attempt int, conclusion, started, ended string) contracts.CIObservation {
		concluded := concludedRun(h, name, id, suite, conclusion, started, ended)
		concluded.RunAttempt = attempt
		return concluded
	}
	failed := func(h head) wholeRead {
		suite := completedSuite(h, "501", 2, "2026-11-19T15:36:00Z")
		suite.Conclusion = "failure"
		return wholeRead{
			runs:   []contracts.CIObservation{run(h, "build", 101, "501", 1, "success", "31:00", "34:00"), run(h, "test", 102, "501", 1, "failure", "31:00", "35:00")},
			suites: []contracts.CIObservation{suite},
			flows:  []contracts.SuiteEventObservation{flow(h, "501", 1, "30:00", "36:00")},
		}
	}
	rerun := head{recordRunsOwner, recordRunsRepo, "42", strings.Repeat("a", 40)}
	again := head{recordRunsOwner, recordRunsRepo, "43", strings.Repeat("b", 40)}
	return []claimedHead{
		{"a second attempt that keeps a job", rerun, []wholeRead{failed(rerun), {
			runs:   append(failed(rerun).runs, run(rerun, "build", 201, "501", 2, "success", "31:00", "34:00"), run(rerun, "test", 202, "501", 2, "success", "51:00", "55:00")),
			suites: []contracts.CIObservation{completedSuite(rerun, "501", 2, "2026-11-19T15:56:00Z")},
			flows:  []contracts.SuiteEventObservation{flow(rerun, "501", 2, "50:00", "56:00")},
		}}},
		{"a second run of a workflow", again, []wholeRead{failed(again), {
			runs:   append(failed(again).runs, run(again, "build", 301, "502", 1, "success", "51:00", "54:00"), run(again, "test", 302, "502", 1, "success", "51:00", "55:00")),
			suites: append(failed(again).suites, completedSuite(again, "502", 2, "2026-11-19T15:56:00Z")),
			flows:  append(failed(again).flows, flow(again, "502", 1, "50:00", "56:00")),
		}}},
	}
}

const unsetField = "no record of claimedHeads sets this field, so nothing shows whether losing it voids a claim: add a record that sets it"

func lossesOf(t *testing.T, fields []string) map[string]string {
	t.Helper()
	losses := map[string]string{}
	for _, field := range fields {
		losses[field] = unsetField
	}
	r := newMissedRig(t, WithVerify(true))
	for _, record := range claimedHeads() {
		h := record.h
		for _, read := range record.reads {
			read.write(t, r.store, h)
		}
		ready := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		claimed, held, err := r.store.ClaimSettlement(h.key(), ready.Hash(), ready.Generation, r.fake.Now().UnixMilli(), 0)
		if err != nil || !held {
			t.Fatalf("the listener did not claim the record of %s: %v, %+v", record.name, err, ready)
		}
		for field := range losses {
			earlier, dropped := asEarlierListenerWrites(t, claimed, field)
			if !dropped {
				continue
			}
			r.put(h, func(st *State) { *st = earlier })
			r.fake.Advance(time.Minute)
			record.reads[len(record.reads)-1].write(t, r.store, h)
			after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if !reflect.DeepEqual(after.Claim, earlier.Claim) || after.Generation != earlier.Generation || after.LastEventAt != earlier.LastEventAt {
				losses[field] = fmt.Sprintf("a listener that does not know this field drops it from each record it writes, and with %s, Dispatch's write that puts it back voids the listener's claim (generation %d to %d, last_event_at %d to %d): "+
					"make that write leave the claim alone; where that is not possible, roll the listener out before Dispatch, and only then add the field to listenerFields",
					record.name, earlier.Generation, after.Generation, earlier.LastEventAt, after.LastEventAt)
			} else if losses[field] == unsetField {
				losses[field] = ""
			}
		}
	}
	maps.DeleteFunc(losses, func(_, loss string) bool { return loss == "" })
	return losses
}

func TestPuttingBackAFieldTheListenerDropsKeepsItsClaim(t *testing.T) {
	t.Parallel()
	unknown := slices.DeleteFunc(storedFields(), func(field string) bool {
		of, name, _ := strings.Cut(field, ".")
		return slices.Contains(strings.Fields(listenerFields[of]), name)
	})
	losses := lossesOf(t, unknown)
	for _, field := range slices.Sorted(maps.Keys(losses)) {
		t.Errorf("%s: %s", field, losses[field])
	}
}

func TestLosingAnAttemptsEndIsReportedToVoidTheClaim(t *testing.T) {
	t.Parallel()
	losses := lossesOf(t, earlierListenerDrops)
	ended := losses["Attempt.ended_at"]
	delete(losses, "Attempt.ended_at")
	if want := map[string]string{"State.refused_hash": unsetField, "State.settled_runs_hash": unsetField}; !strings.Contains(ended, "voids the listener's claim") || !maps.Equal(losses, want) {
		t.Fatalf("losing an attempt's end reports %q, and the other fields %v; want a voided claim and %v", ended, losses, want)
	}
}
