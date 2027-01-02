package runs_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchops/runs"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestABindingWithoutAMemberIsTaken holds what Legion's daemon encodes to the schema that Huma checks: the daemon
// builds each body from report.Binding, and a member that it has no value for must be absent, since a 0 or a null
// is refused.
func TestABindingWithoutAMemberIsTaken(t *testing.T) {
	registry := routing.NewRegistry(nil)
	member, _ := reflect.TypeFor[runs.BindLaunchInput]().FieldByName("Body")
	schema := registry.Schema(member.Type, true, "")
	routing.FinishSchemas(registry, 2, routing.SchemaSets{Requests: []reflect.Type{member.Type}})
	faults := func(encoded []byte) []error {
		var read any
		if err := json.Unmarshal(encoded, &read); err != nil {
			t.Fatal(err)
		}
		result := huma.ValidateResult{}
		huma.Validate(registry, schema, huma.NewPathBuffer(nil, 0), huma.ModeWriteToServer, read, &result)
		return result.Errors
	}
	key := strings.Repeat("k", 43)
	full := func() *report.Binding {
		return &report.Binding{
			Session: "ses_worker", Start: 1, BindingID: "b1", TeamRun: "team-1", AgentKey: "agent", Repository: "owner/repo",
			Revision: strings.Repeat("a", 40), PullRequest: 7, ReadinessRevision: 4, RoleType: "testing", WorkerKey: &key,
			TaskText: &report.TaskText{Text: "Do it.", PlanID: "p1", PlanVersion: 2, ReviewBase: strings.Repeat("b", 40),
				ReviewComparison: &report.ReviewComparison{Repository: "owner/repo", PullRequest: 7, Head: strings.Repeat("c", 40), State: "proved"}},
		}
	}
	tried := 0
	without := func(of string, pick func(*report.Binding) reflect.Value) {
		for at := range pick(full()).NumField() {
			binding := full()
			field := pick(binding).Field(at)
			field.SetZero()
			encoded, err := json.Marshal(binding)
			if err != nil {
				t.Fatal(err)
			}
			if refused := faults(encoded); len(refused) > 0 {
				t.Errorf("%s without %s, %s, is refused: %v", of, pick(binding).Type().Field(at).Name, encoded, refused)
			}
			tried++
		}
	}
	without("a binding", func(b *report.Binding) reflect.Value { return reflect.ValueOf(b).Elem() })
	without("a task's text", func(b *report.Binding) reflect.Value { return reflect.ValueOf(b.TaskText).Elem() })
	if tried == 0 {
		t.Fatal("no member was left out")
	}
	for _, written := range []string{
		`{"binding_id":"b1","start":0}`, `{"binding_id":"b1","readiness_revision":0}`, `{"session":"ses_worker"}`,
		`{"binding_id":"b1","task_text":{"text":"Do it.","plan_version":0}}`, `{"binding_id":"b1","task_text":{}}`,
	} {
		if len(faults([]byte(written))) == 0 {
			t.Errorf("%s is taken, so the schema checks nothing here", written)
		}
	}
}
