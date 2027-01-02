package copyrules

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

func TestStoredFrameDoor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, data, role, refusal string
	}{
		{"agent_names_role", "notifications.agent.INFRA.ses_reader", `{"topic":"notifications.role.INFRA.reviewer"}`, "", ForgedTopic},
		{"agent_no_project_names_role", "notifications.agent._.ses_reader", `{"topic":"notifications.role.reviewer"}`, "", ForgedTopic},
		{"role_names_agent", "notifications.role.INFRA.reviewer", `{"topic":"notifications.agent.ses_reader"}`, "", ForgedTopic},
		{"team_unreadable_role", "notifications.team.a", `{"topic":"notifications.team.b","role":7}`, "", ForgedTopic},
		{"same_team_unreadable_role", "notifications.team.a", `{"topic":"notifications.team.a","role":7}`, "", ForgedTopic},
		{"role_unreadable_mark", "notifications.role.INFRA.reviewer", `{"topic":"notifications.role.INFRA.reviewer","role":7}`, "", ForgedTopic},
		{"agent_twin", "notifications.agent.INFRA.ses_reader", `{"topic":"notifications.agent.ses_reader"}`, "", ""},
		{"role_alias", "notifications.role.INFRA.legion-infra-infra-8633-reviewer", `{"topic":"notifications.role.legion-infra-infra-8633-reviewer"}`, "legion-infra-infra-8633-reviewer", ""},
		{"kept_service_form", "notifications.envoy.kept.reviewer", `{"topic":"notifications.role.reviewer"}`, "reviewer", ""},
		{"legacy_forward", "notifications.agent.ses_reader", `{"topic":"notifications.role.reviewer"}`, "reviewer", ""},
		{"team_topic_in_another_case", "notifications.team.a", `{"topic":"notifications.team.a","Topic":"notifications.role.INFRA.reviewer"}`, "", ForgedTopic},
		{"role_topic_in_capitals", "notifications.role.INFRA.reviewer", `{"topic":"notifications.role.INFRA.reviewer","TOPIC":"notifications.role.INFRA.planner"}`, "", ForgedTopic},
		{"role_topic_in_capitals_first", "notifications.role.INFRA.reviewer", `{"TOPIC":"notifications.role.INFRA.planner","topic":"notifications.role.INFRA.reviewer"}`, "", ForgedTopic},
		{"agent_role_in_another_case", "notifications.agent.INFRA.ses_reader", `{"topic":"notifications.agent.INFRA.ses_reader","Role":"INFRA.reviewer"}`, "", ForgedTopic},
		{"team_topic_repeated", "notifications.team.a", `{"topic":"notifications.team.b","topic":"notifications.team.a"}`, "", ForgedTopic},
		{"team_role_repeated_as_null", "notifications.team.a", `{"topic":"notifications.team.a","role":"x","role":null}`, "", ForgedTopic},
		{"team_dedupe_key_in_another_case", "notifications.team.a", `{"topic":"notifications.team.a","dedupe_key":"one","Dedupe_Key":"two"}`, "", ForgedTopic},
		{"team_issued_at_in_another_case_alone", "notifications.team.a", `{"topic":"notifications.team.a","Issued_At":1}`, "", ForgedTopic},
		{"team_issued_at_with_a_long_s", "notifications.team.a", `{"topic":"notifications.team.a","issued_at":1,"iſſued_at":2}`, "", ForgedTopic},
		{"team_topic_in_an_escaped_capital", "notifications.team.a", `{"topic":"notifications.team.a","\u0054opic":"notifications.team.b"}`, "", ForgedTopic},
		{"team_format_in_capitals", "notifications.team.a", `{"topic":"notifications.team.a","FORMAT":1}`, "", ForgedTopic},
		{"team_prototype_key", "notifications.team.a", `{"topic":"notifications.team.a","__proto__":{"topic":"notifications.team.b"}}`, "", ForgedTopic},
		{"team_doubled_key_of_no_field", "notifications.team.a", `{"topic":"notifications.team.a","note":1,"Note":2,"note":3}`, "", ""},
		{"kept_service_form_doubled", "notifications.envoy.kept.reviewer", `{"topic":"notifications.role.reviewer","Topic":"notifications.role.planner","__proto__":{}}`, "reviewer", ""},
		{"legacy_agent_doubled", "notifications.agent.ses_reader", `{"topic":"notifications.agent.ses_reader","Topic":"notifications.role.reviewer","topic":"notifications.agent.ses_reader"}`, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			frame, refusal := ReadStoredFrame(row.subject, []byte(row.data))
			if refusal != row.refusal {
				t.Fatalf("stored-frame door refusal = %q, want %q", refusal, row.refusal)
			}
			if refusal != "" {
				return
			}
			parsed, err := frame.RoleFrame()
			if err != nil || parsed.TopicText == "" || frame.Role() != row.role || frame.Subject() != row.subject || string(frame.Data()) != row.data {
				t.Fatalf("checked stored frame = %q, %q, %+v, %v; want %q, %q and its original bytes", frame.Subject(), frame.Role(), parsed, err, row.subject, row.role)
			}
		})
	}
}

func TestStoredFrameDoorKeepsServiceDecodeErrors(t *testing.T) {
	t.Parallel()
	frame, refusal := ReadStoredFrame("notifications.envoy.kept.reviewer", []byte(`{"role":7}`))
	if refusal != "" {
		t.Fatalf("a service form was compared: %q", refusal)
	}
	if _, err := frame.RoleFrame(); err == nil {
		t.Fatal("the kept reader lost its unreadable-frame result")
	}
	if frame.Data() == nil || roleframe.TrimBOM(frame.Data()) == nil {
		t.Fatal("the service frame lost its bytes")
	}
}
