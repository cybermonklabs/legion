package workflowstore

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEveryNameARecordWriteChangesIsAFieldOfItsRecord(t *testing.T) {
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	commit := strings.Repeat("a", 40)
	fix := StepWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Project: new("LEG"), Task: new("default"), Kind: new(StepKindStep),
		Place: new(1), Role: new("implementer"), Type: new("fix"), Agent: new("omp"), Session: new("session-1"),
		Model: new("model-a"), SetModel: new("model-a"), Profile: new("rebuilt"), Generation: new(int64(1)),
		Answers: &[]StepAnswer{{Model: "model-a", Calls: 2}}, StartedAt: new(at), EndedAt: new(at.Add(time.Minute)),
		StartOrdinal: new(int64(1)),
		Result:       new(ResultFailed), ReturnedTo: new(1), Report: new(uuid.NewString()),
		StartCommit: new(commit), EndCommit: new(commit), FixCheck: new("check-1"),
		Experiment:  &StepExperiment{Experiment: "exp", Variant: "a"},
		PullRequest: &StepPullRequest{Repo: "cybermonklabs/legion", Number: 9599},
	}
	retro := StepWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Task: new("default"), Kind: new(StepKindRetro), Place: new(0),
		Role: new("retro"), Generation: new(int64(1)), Rating: &StepRating{Rating: 4, Reason: "it held"},
	}
	requireEveryFieldStated(t, []any{fix, retro})
	for _, write := range []StepWrite{fix, retro} {
		_, stated, err := write.attributes()
		if err != nil {
			t.Fatalf("state the step write %+v: %v", write, err)
		}
		requireRecordFields(t, "model.StepRecord", reflect.TypeFor[model.StepRecord](), stated, "project", "start_ordinal")
	}

	owner := PlanWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Project: new("LEG"), Source: new(PlanSourceOwner), Generation: new(int64(1)),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 2},
		Tasks:    []PlanTask{{ID: "default", Steps: []string{"implementer"}, Needs: &[]string{}}},
	}
	grouped := PlanWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Group: "owner", Source: new(PlanSourceOwner), Generation: new(int64(1)),
		ProductionCheckRole: new("tester"),
		Document:            PlanDocument{ArtifactID: uuid.NewString(), Version: 2},
		Tasks:               []PlanTask{{ID: "default", Role: "implementer"}},
	}
	edited := grouped
	edited.TextEditBaseVersion = new(1)
	cancelled := grouped
	cancelled.Tasks, cancelled.CancelAll = []PlanTask{}, true
	defaulted := owner
	defaulted.Source, defaulted.Document = new(PlanSourceDefault), PlanDocument{}
	taskPlan := owner
	taskPlan.Group = "owner"
	taskPlan.Tasks = []PlanTask{{ID: "work", Role: "implementer"}}
	requireEveryFieldStated(t, []any{owner, defaulted, taskPlan, grouped, edited, cancelled})
	for _, write := range []PlanWrite{owner, defaulted, taskPlan, grouped, edited, cancelled} {
		_, stated, err := write.attributes()
		if err != nil {
			t.Fatalf("state the plan write %+v: %v", write, err)
		}
		if write.Group != "" && !slices.ContainsFunc(stated, func(a attribute) bool {
			return a.name == "plan_group" && a.value == write.Group
		}) {
			t.Error("a task-form write did not state its plan_group")
		}
		for _, field := range []struct {
			name   string
			stated bool
		}{
			{"production_check_role", write.ProductionCheckRole != nil},
			{"text_edit_receipt", write.TextEditBaseVersion != nil},
		} {
			if got := slices.ContainsFunc(stated, func(a attribute) bool { return a.name == field.name }); got != field.stated {
				t.Errorf("plan write %+v states %s: %t, want %t", write, field.name, got, field.stated)
			}
		}
		// The node keeps the versioned receipt; the record projects its base version, not the receipt.
		requireRecordFields(t, "model.PlanRecord", reflect.TypeFor[model.PlanRecord](), stated, "project", "text_edit_receipt")
	}
}

func requireEveryFieldStated(t *testing.T, writes []any) {
	t.Helper()
	of := reflect.TypeOf(writes[0])
	for index := range of.NumField() {
		if !slices.ContainsFunc(writes, func(write any) bool { return !reflect.ValueOf(write).Field(index).IsZero() }) {
			t.Errorf("no %s here states %s, so its name goes unchecked", of.Name(), of.Field(index).Name)
		}
	}
}

func requireRecordFields(t *testing.T, name string, record reflect.Type, stated []attribute, nodeOnly ...string) {
	t.Helper()
	fields := []string{}
	for index := range record.NumField() {
		fields = append(fields, strings.Split(record.Field(index).Tag.Get("json"), ",")[0])
	}
	names, want := []string{}, []string{}
	for _, field := range stated {
		names = append(names, field.name)
		if !slices.Contains(nodeOnly, field.name) {
			want = append(want, field.name)
		}
	}
	changed := RecordFields(names)
	if !slices.Equal(changed, want) {
		t.Errorf("RecordFields of %v = %v, want %v: every written record field", names, changed, want)
	}
	for _, field := range changed {
		if !slices.Contains(fields, field) {
			t.Errorf("a write can name %q in changed, which is no field of %s: its fields are %v", field, name, fields)
		}
	}
}
