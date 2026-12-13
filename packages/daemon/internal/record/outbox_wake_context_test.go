package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func TestWakeContextProvenanceOnlyNamesAnExplanation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic} {
		t.Run(kind, func(t *testing.T) {
			base := SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer,
				Generation: 1, WakeKind: kind, WakeDetail: "target", Task: "saved explanation", WakeContext: &WakeContext{EventID: "original-event"}}
			if err := validateOutboxPayload("LEGION-208", base); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name string
				change func(*SuperviseRequest)
			}{
				{"no content", func(s *SuperviseRequest) { s.Task = "" }},
				{"not a start", func(s *SuperviseRequest) { s.Op = "suspend" }},
				{"phase work", func(s *SuperviseRequest) { s.Phase = phase.Implementing }},
				{"entry work", func(s *SuperviseRequest) { s.Entry = 9 }},
				{"plan work", func(s *SuperviseRequest) { s.PlanTask = "work" }},
				{"retro run", func(s *SuperviseRequest) { s.RetroRun = 1 }},
				{"retro wake", func(s *SuperviseRequest) { s.Role = claim.RoleArchitect; s.RetroWake = true }},
				{"production check", func(s *SuperviseRequest) { s.CheckLook = 1 }},
				{"news", func(s *SuperviseRequest) { s.News = true }},
				{"backstop", func(s *SuperviseRequest) { s.WakeKind = pods.WakeBackstop }},
				{"CI", func(s *SuperviseRequest) { s.WakeKind = pods.WakeChecks }},
				{"pause", func(s *SuperviseRequest) { s.WakeKind = pods.WakePause; s.Pause = 1 }},
				{"release resume", func(s *SuperviseRequest) { s.ReleaseResume = true }},
				{"NUL event", func(s *SuperviseRequest) { s.WakeContext = &WakeContext{EventID: "bad\x00id"} }},
			} {
				t.Run(tc.name, func(t *testing.T) {
					row := base
					tc.change(&row)
					if err := validateOutboxPayload("LEGION-208", row); err == nil {
						t.Fatalf("accepted context provenance on %s", tc.name)
					}
				})
			}
			base.WakeContext = &WakeContext{}
			if err := validateOutboxPayload("LEGION-208", base); err != nil {
				t.Fatalf("an unknown original event must stay absent: %v", err)
			}
		})
	}
}
