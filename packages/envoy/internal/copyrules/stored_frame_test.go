package copyrules

import (
	"testing"

	"github.com/sjawhar/envoy/internal/roleframe"
)

func TestStoredFrameDoor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, data, role, refusal string
	}{
		{"agent_names_role", "notifications.agent.INFRA.ses_reader", `{"topic":"notifications.role.INFRA.reviewer"}`, "", ForgedTopic},
		{"agent_no_project_names_role", "notifications.agent._.ses_reader", `{"topic":"notifications.role.reviewer"}`, "", ForgedTopic},
		{"team_unreadable_role", "notifications.team.a", `{"topic":"notifications.team.b","role":7}`, "", ForgedTopic},
		{"same_team_unreadable_role", "notifications.team.a", `{"topic":"notifications.team.a","role":7}`, "", ForgedTopic},
		{"role_unreadable_mark", "notifications.role.INFRA.reviewer", `{"topic":"notifications.role.INFRA.reviewer","role":7}`, "", ForgedTopic},
		{"agent_twin", "notifications.agent.INFRA.ses_reader", `{"topic":"notifications.agent.ses_reader"}`, "", ""},
		{"role_alias", "notifications.role.INFRA.legion-infra-infra-8633-reviewer", `{"topic":"notifications.role.legion-infra-infra-8633-reviewer"}`, "legion-infra-infra-8633-reviewer", ""},
		{"kept_service_form", "notifications.envoy.kept.reviewer", `{"topic":"notifications.role.reviewer"}`, "reviewer", ""},
		{"legacy_forward", "notifications.agent.ses_reader", `{"topic":"notifications.role.reviewer"}`, "reviewer", ""},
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
