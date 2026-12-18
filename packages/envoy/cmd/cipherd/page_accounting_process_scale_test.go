//go:build hotreadsprocess

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

func TestPageAccountingCrossScaleLists(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	original := pageAccountingOracle{
		keys:    []membershipListKey{{ID: "visible", CreatedAt: at}, {ID: "hidden", CreatedAt: at.Add(-time.Second)}},
		visible: []wire.PendingEntry{{RecordID: "visible", RequestedAt: at, State: "pending", Reason: "original"}},
	}
	for _, row := range []struct {
		name                                string
		change                              func(map[string]pageAccountingOracle)
		candidates, visible, missing, extra []string
	}{
		{name: "identical"},
		{name: "hidden_candidate_added", change: func(lists map[string]pageAccountingOracle) {
			o := lists["alice/pending"]
			o.keys = append(o.keys, membershipListKey{ID: "another-hidden", CreatedAt: at.Add(-2 * time.Second)})
			lists["alice/pending"] = o
		}, candidates: []string{"alice/pending"}},
		{name: "candidate_key_changed", change: func(lists map[string]pageAccountingOracle) {
			lists["alice/pending"].keys[1].CreatedAt = at.Add(-3 * time.Second)
		}, candidates: []string{"alice/pending"}},
		{name: "candidate_state_family_changed", change: func(lists map[string]pageAccountingOracle) {
			lists["alice/pending"].keys[1].Expired = true
		}, candidates: []string{"alice/pending"}},
		{name: "candidate_order_changed", change: func(lists map[string]pageAccountingOracle) {
			slices.Reverse(lists["alice/pending"].keys)
		}, candidates: []string{"alice/pending"}},
		{name: "visible_payload_changed", change: func(lists map[string]pageAccountingOracle) {
			lists["alice/pending"].visible[0].Reason = "changed"
		}, visible: []string{"alice/pending"}},
		{name: "list_missing", change: func(lists map[string]pageAccountingOracle) {
			delete(lists, "alice/pending")
		}, missing: []string{"alice/pending"}},
		{name: "list_added", change: func(lists map[string]pageAccountingOracle) {
			lists["other/pending"] = pageAccountingOracle{}
		}, extra: []string{"other/pending"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := map[string]pageAccountingOracle{"alice/pending": original, "empty/expired": {}}
			got := map[string]pageAccountingOracle{
				"alice/pending": {keys: slices.Clone(original.keys), visible: slices.Clone(original.visible)},
				"empty/expired": {keys: []membershipListKey{}, visible: []wire.PendingEntry{}},
			}
			if row.change != nil {
				row.change(got)
			}
			comparison := pageAccountingCompareLists(want, got)
			if !reflect.DeepEqual(comparison.CandidateChanges, row.candidates) || !reflect.DeepEqual(comparison.VisibleChanges, row.visible) || !reflect.DeepEqual(comparison.Missing, row.missing) || !reflect.DeepEqual(comparison.Extra, row.extra) {
				t.Fatalf("comparison=%+v", comparison)
			}
			fixed := row.change == nil
			if comparison.fixed() != fixed {
				t.Fatalf("selected_stream_fixed=%t want %t", comparison.fixed(), fixed)
			}
		})
	}
	if pageAccountingCompareLists(nil, nil).fixed() {
		t.Fatal("an absent comparison established fixed lists")
	}
}

func TestPageAccountingAddedRecordCause(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	before := pageAccountingOracle{keys: []membershipListKey{{ID: "original", CreatedAt: at}}, visible: []wire.PendingEntry{{RecordID: "original", Reason: "unchanged"}}}
	for _, row := range []struct {
		name    string
		keys    []membershipListKey
		visible []wire.PendingEntry
		want    bool
	}{
		{"one_eligible_record", []membershipListKey{{ID: "added", CreatedAt: at}, {ID: "original", CreatedAt: at}}, []wire.PendingEntry{{RecordID: "added"}, {RecordID: "original", Reason: "unchanged"}}, true},
		{"hidden_only", []membershipListKey{{ID: "added", CreatedAt: at}, {ID: "original", CreatedAt: at}}, []wire.PendingEntry{{RecordID: "original", Reason: "unchanged"}}, false},
		{"unrelated_payload_change", []membershipListKey{{ID: "added", CreatedAt: at}, {ID: "original", CreatedAt: at}}, []wire.PendingEntry{{RecordID: "added"}, {RecordID: "original", Reason: "changed"}}, false},
		{"wrong_added_identity", []membershipListKey{{ID: "other", CreatedAt: at}, {ID: "original", CreatedAt: at}}, []wire.PendingEntry{{RecordID: "other"}, {RecordID: "original", Reason: "unchanged"}}, false},
		{"unchanged", before.keys, before.visible, false},
		{"candidate_disappeared", []membershipListKey{{ID: "added", CreatedAt: at}}, []wire.PendingEntry{{RecordID: "added"}, {RecordID: "original", Reason: "unchanged"}}, false},
		{"duplicate_added_identity", []membershipListKey{{ID: "added", CreatedAt: at}, {ID: "added", CreatedAt: at}}, []wire.PendingEntry{{RecordID: "added"}, {RecordID: "original", Reason: "unchanged"}}, false},
		{"visible_identity_wrong", []membershipListKey{{ID: "added", CreatedAt: at}, {ID: "original", CreatedAt: at}}, []wire.PendingEntry{{RecordID: "other"}, {RecordID: "original", Reason: "unchanged"}}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := pageAccountingAddedRecord(before, pageAccountingOracle{keys: row.keys, visible: row.visible}, "added"); got != row.want {
				t.Fatalf("intended added-record cause=%t want %t", got, row.want)
			}
		})
	}
}

func TestPageAccountingScaleControlCauses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		label, reason string
		causes        []string
	}{
		{"changed_tenfold_stream", "cross_scale_fixed_list", []string{"changed_record/eligible", "changed_record/oracle_mismatch", "cross_scale/primary", "cross_scale/anyone_queue"}},
		{"dropped_membership_indexes", "selection_budget", []string{
			"indexes_dropped/one_times", "indexes_dropped/tenfold",
			"page/one_times/post_write_pre_vacuum", "page/one_times/post_vacuum", "page/tenfold/post_write_pre_vacuum", "page/tenfold/post_vacuum",
			"budget/one_times/post_write_pre_vacuum/force_custom_plan/0", "budget/one_times/post_write_pre_vacuum/force_generic_plan/0", "budget/one_times/post_write_pre_vacuum/auto/0", "budget/one_times/post_write_pre_vacuum/auto/5",
			"budget/one_times/post_vacuum/force_custom_plan/0", "budget/one_times/post_vacuum/force_generic_plan/0", "budget/one_times/post_vacuum/auto/0", "budget/one_times/post_vacuum/auto/5",
			"budget/tenfold/post_write_pre_vacuum/force_custom_plan/0", "budget/tenfold/post_write_pre_vacuum/force_generic_plan/0", "budget/tenfold/post_write_pre_vacuum/auto/0", "budget/tenfold/post_write_pre_vacuum/auto/5",
			"budget/tenfold/post_vacuum/force_custom_plan/0", "budget/tenfold/post_vacuum/force_generic_plan/0", "budget/tenfold/post_vacuum/auto/0", "budget/tenfold/post_vacuum/auto/5",
		}},
	} {
		t.Run(row.label, func(t *testing.T) {
			fresh := func() *pageAccountingEvidence {
				e := &pageAccountingEvidence{label: row.label, manifest: pageAccountingInput{MustFail: row.reason}, failed: map[string]bool{row.reason: true}, causes: map[string]bool{}}
				for _, name := range row.causes {
					e.causes[name] = true
				}
				return e
			}
			if !fresh().controlCaught() {
				t.Fatal("complete intended cause was not caught")
			}
			for _, name := range row.causes {
				for _, absent := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s/absent=%t", name, absent), func(t *testing.T) {
						e := fresh()
						if absent {
							delete(e.causes, name)
						} else {
							e.causes[name] = false
						}
						if e.controlCaught() {
							t.Fatal("missing or wrong causal observation caught a control")
						}
					})
				}
			}
			for _, change := range []func(*pageAccountingEvidence){
				func(e *pageAccountingEvidence) { e.smoke = true },
				func(e *pageAccountingEvidence) { e.failed = map[string]bool{"http_page": true} },
				func(e *pageAccountingEvidence) { e.failed["http_page"] = true },
				func(e *pageAccountingEvidence) { e.failed = nil },
				func(e *pageAccountingEvidence) { e.causes["unexpected"] = true },
			} {
				e := fresh()
				change(e)
				if e.controlCaught() {
					t.Fatal("smoke, unrelated failure or surviving control was caught")
				}
			}
		})
	}
}

func TestPageAccountingCrossScaleEvidence(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name, label    string
		add, unrelated bool
		fixed, caught  bool
	}{
		{"head_fixed", "head", false, false, true, false},
		{"head_changed", "head", true, false, false, false},
		{"eligible_tenfold_addition", "changed_tenfold_stream", true, false, false, true},
		{"unchanged_control", "changed_tenfold_stream", false, false, true, false},
		{"unrelated_payload_change", "changed_tenfold_stream", true, true, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, err := os.Create(filepath.Join(t.TempDir(), "evidence.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
			manifest := pageAccountingInput{}
			if row.label != "head" {
				manifest.MustFail = "cross_scale_fixed_list"
			}
			e := &pageAccountingEvidence{file: f, label: row.label, manifest: manifest, failed: map[string]bool{}, rows: map[string]bool{}}
			s := &pageAccountingSuite{e: e, scale: "one_times", configuration: "primary", changedRecord: "added"}
			before, after := map[string]pageAccountingOracle{}, map[string]pageAccountingOracle{}
			for _, filter := range []string{"both", "no_state", "pending"} {
				original := pageAccountingOracle{keys: []membershipListKey{{ID: "original", CreatedAt: at}}, visible: []wire.PendingEntry{{RecordID: "original", Reason: "unchanged"}}}
				before["alice@example.com/"+filter] = original
				observed := pageAccountingOracle{keys: slices.Clone(original.keys), visible: slices.Clone(original.visible)}
				if row.add {
					observed.keys = append([]membershipListKey{{ID: "added", CreatedAt: at.Add(time.Second)}}, observed.keys...)
					observed.visible = append([]wire.PendingEntry{{RecordID: "added"}}, observed.visible...)
				}
				if row.unrelated && filter == "no_state" {
					observed.visible[len(observed.visible)-1].Reason = "unrelated"
				}
				after["alice@example.com/"+filter] = observed
			}
			s.recordScaleLists(t, before)
			s.scale = "tenfold"
			s.recordScaleLists(t, after)
			if row.label != "head" {
				s.configuration, s.scale = "anyone_queue", "one_times"
				s.recordScaleLists(t, map[string]pageAccountingOracle{"queue-viewer@example.com/pending": {}})
				s.scale = "tenfold"
				s.recordScaleLists(t, map[string]pageAccountingOracle{"queue-viewer@example.com/pending": {}})
			}
			if e.controlCaught() != row.caught {
				t.Fatalf("control caught=%t want %t; failures=%v causes=%v", e.controlCaught(), row.caught, e.failed, e.causes)
			}
			if row.fixed && len(e.failed) != 0 || !row.fixed && (len(e.failed) != 1 || !e.failed["cross_scale_fixed_list"]) {
				t.Fatalf("failures=%v", e.failed)
			}
			raw, err := os.ReadFile(f.Name())
			if err != nil {
				t.Fatal(err)
			}
			seen := 0
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				var evidence struct {
					Kind, Configuration string
					Fixed               *bool `json:"selected_stream_fixed"`
					Passed              bool
				}
				if err := json.Unmarshal([]byte(line), &evidence); err != nil {
					t.Fatal(err)
				}
				if evidence.Kind == "cross-scale-lists" && evidence.Configuration == "primary" {
					seen++
					if evidence.Fixed == nil || *evidence.Fixed != row.fixed || evidence.Passed != row.fixed {
						t.Fatalf("comparison evidence=%s; want fixed=%t", line, row.fixed)
					}
				}
			}
			if seen != 1 {
				t.Fatalf("primary cross-scale comparisons=%d want 1", seen)
			}
		})
	}
}
