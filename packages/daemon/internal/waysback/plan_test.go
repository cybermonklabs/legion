package waysback

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func everyAnswer() []ProcedureAnswer {
	var answers []ProcedureAnswer
	for _, feature := range Features {
		answers = append(answers, ProcedureAnswer{File: feature.File, Feature: feature.Commit})
	}
	return answers
}

func TestTheRunnerRefusesAFileThatTheFeaturesOrTheManifestNameAndTheStoreLacks(t *testing.T) {
	t.Parallel()
	const gone = "todo_wake_way_back.sql"
	lacking := store.SQLFiles()
	if _, ok := lacking[gone]; !ok {
		t.Fatalf("UNKNOWN: the store holds no %s, so the test removes nothing", gone)
	}
	delete(lacking, gone)
	extra := append(everyAnswer(), ProcedureAnswer{File: "retired_way_back.sql", Feature: strings.Repeat("2", 40)})
	for _, tc := range []struct {
		name    string
		files   map[string]string
		answers []ProcedureAnswer
		says    string
	}{
		{"a feature whose file the store lacks", lacking, slices.DeleteFunc(everyAnswer(), func(a ProcedureAnswer) bool { return a.File == gone }),
			"waysback.Features names " + gone},
		{"an answer for a file the store lacks", store.SQLFiles(), extra, "answers for retired_way_back.sql"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &runner{o: Options{Manifest: Manifest{Format: ManifestFormat, Revision: strings.Repeat("1", 40), Migrations: []int{1}, OutboxKinds: []string{"notice"}, Procedures: tc.answers}, SQLFiles: tc.files}}
			r.checkFiles()
			if len(r.refusals) != 1 || !strings.Contains(r.refusals[0], tc.says) {
				t.Fatalf("the runner refused %q, want one refusal that says %q", r.refusals, tc.says)
			}
		})
	}
	r := &runner{o: Options{Manifest: Manifest{Format: ManifestFormat, Revision: strings.Repeat("1", 40), Migrations: []int{1}, OutboxKinds: []string{"notice"}, Procedures: everyAnswer()}, SQLFiles: store.SQLFiles()}}
	r.checkFiles()
	if len(r.refusals) != 0 {
		t.Fatalf("with every file and every answer the runner refused %q", r.refusals)
	}
}

func dropOutboxKindsStep(t *testing.T) step {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == dropOutboxKinds })
	if i < 0 {
		t.Fatalf("this release holds no migration %d", dropOutboxKinds)
	}
	s := stepOf(all[i], Kept)
	if s.Refusal != "" || s.WayBack == nil {
		t.Fatalf("the step of %d is refused for %q, or runs no way back", dropOutboxKinds, s.Refusal)
	}
	return s
}

func TestTheRunnerPlansWhatItDoesWithTheQueuedRowsOfEachKindTheTargetDoesNotDecode(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	drop := dropOutboxKindsStep(t)
	agentMessages := stepOf(migrations.Migration{Version: 20261203093000, Name: "20261203093000_agent_message.up.sql",
		SQL: "-- 20261203093000_agent_message.up.sql\n--\n-- It carries no way back.\nselect 1;\n"}, Kept)
	counts := map[string]int64{
		"dispatch_status": 2, "agent_message": 1, "gateway_class": 3, "attestation_record": 4, "kind_of_a_newer_release": 5,
	}
	for _, tc := range []struct {
		name     string
		steps    []step
		applying map[string]bool
		want     map[string]kindAction
		says     []string
	}{
		{
			name: "past drop_outbox_kinds, with agent_message's migration recorded", steps: []step{drop},
			applying: map[string]bool{"attestation_record_way_back.sql": true},
			want: map[string]kindAction{
				"dispatch_status": leaveToTheWaysBack, "agent_message": leaveToTheWaysBack, "gateway_class": deleteRows,
				"attestation_record": takeBackByProcedure, "kind_of_a_newer_release": refuseKind,
			},
			says: []string{"kind_of_a_newer_release", "OutboxRules"},
		},
		{
			name: "past drop_outbox_kinds, after agent_message's migration came off", steps: []step{agentMessages, drop},
			applying: map[string]bool{"attestation_record_way_back.sql": true},
			want: map[string]kindAction{
				"dispatch_status": leaveToTheWaysBack, "agent_message": deleteRows, "gateway_class": deleteRows,
				"attestation_record": takeBackByProcedure, "kind_of_a_newer_release": refuseKind,
			},
		},
		{
			name: "not past drop_outbox_kinds, where the procedure of a kind does not apply", steps: nil,
			applying: map[string]bool{},
			want: map[string]kindAction{
				"dispatch_status": deleteRows, "agent_message": deleteRows, "gateway_class": deleteRows,
				"attestation_record": refuseKind, "kind_of_a_newer_release": refuseKind,
			},
			says: []string{"attestation_record", "attestation_record_way_back.sql"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorded := []recordedVersion{{20261203093000, at}, {dropOutboxKinds, at}}
			plans, refusals := planKinds(counts, tc.steps, recorded, tc.applying)
			got := map[string]kindAction{}
			for _, p := range plans {
				got[p.Kind] = p.Action
				if p.Rows != counts[p.Kind] {
					t.Errorf("the plan of %s counts %d rows, want %d", p.Kind, p.Rows, counts[p.Kind])
				}
				if p.Action == takeBackByProcedure && p.Procedure != OutboxRules[p.Kind].Procedure {
					t.Errorf("the plan of %s runs %q, want %s", p.Kind, p.Procedure, OutboxRules[p.Kind].Procedure)
				}
			}
			for kind, action := range tc.want {
				if got[kind] != action {
					t.Errorf("the plan of %s is %v, want %v", kind, got[kind], action)
				}
			}
			for _, say := range tc.says {
				if !slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(refusal, say) }) {
					t.Errorf("the refusals %q do not say %q", refusals, say)
				}
			}
		})
	}
}
