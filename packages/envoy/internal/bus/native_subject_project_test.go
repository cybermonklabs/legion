package bus

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestContextRecordFamiliesAnswerNoProject(t *testing.T) {
	t.Parallel()
	head, err := native.ContextSubject("INFRA", "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace")
	if err != nil {
		t.Fatal(err)
	}
	familyOf := map[string]string{
		head:                                native.ContextPrefix + ">",
		native.ContextSyncSubject:           native.ContextPrefix + ">",
		native.RetirementRequestSubject(17): native.RetirePrefix + ">",
	}
	families := native.Families()
	rows := contracts.SubjectProjectFamilies()
	for subject, family := range familyOf {
		if !SubjectContains(family, subject) {
			t.Errorf("%q is not under its family %q", subject, family)
		}
		if !slices.Contains(families, family) {
			t.Errorf("native.Families() names no %q, the family of %q", family, subject)
		}
		if !slices.Contains(rows, family) {
			t.Errorf("contracts.SubjectProject has no row %q, so %q reads as no project by default rather than by decision", family, subject)
		}
		if project, repo, ok := contracts.SubjectProject(subject); project != contracts.NoProject || repo != "" || !ok {
			t.Errorf("SubjectProject(%q) = %q, %q, %t; want no project", subject, project, repo, ok)
		}
	}
}

func TestTheAgentInputFamilyIsAPrivateStreamSubject(t *testing.T) {
	t.Parallel()
	instruction, err := native.AgentInputSubject("infra", "ses_a", native.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	control, err := native.AgentInputSubject("infra", "ses_a", native.AgentInputControl)
	if err != nil {
		t.Fatal(err)
	}
	topics := []string{
		instruction,
		control,
		"notifications.legion.infra.input.v1.ses_a.*",
		"notifications.legion.infra.input.v1.>",
		"notifications.legion.infra.input.>",
		"notifications.legion.*.input.v1.ses_a.instruction",
		"notifications.legion.>",
	}
	sessions := []string{"ses_a", "ses_b", "01a2672e-af01-788a-8b88-caa4ee824007", "*", ">"}
	roleSets := [][]string{nil, {contracts.ControllerRoleToken("infra")}}
	for _, topic := range topics {
		for _, session := range sessions {
			for _, roles := range roleSets {
				if !ReachesPrivateStreamSubject(session, topic, roles) {
					t.Errorf("ReachesPrivateStreamSubject(%q, %q, %q) = false, want true", session, topic, roles)
				}
			}
		}
	}
}

// The mark sources and the owner lanes are fan-out's and the owners' own: no session registers an
// interest that reaches either family, by a literal subject of each or a wildcard over it, and a
// literal stored subject of either is named private where a wildcard or a public topic is not.
func TestTheMarkFamiliesArePrivateSubjects(t *testing.T) {
	t.Parallel()
	mark, err := native.MarkSubject("owner-a", "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	lane := native.OwnerWakePrefix + "owner-a"
	topics := []string{mark, lane, "notifications.envoy.mark.>", "notifications.envoy.ownerwake.>", "notifications.envoy.>"}
	sessions := []string{"ses_a", "ses_b", "owner-a", "01a2672e-af01-788a-8b88-caa4ee824007", "*", ">"}
	roleSets := [][]string{nil, {contracts.ControllerRoleToken("infra")}}
	for _, topic := range topics {
		for _, session := range sessions {
			for _, roles := range roleSets {
				if !ReachesPrivateStreamSubject(session, topic, roles) {
					t.Errorf("ReachesPrivateStreamSubject(%q, %q, %q) = false, want true", session, topic, roles)
				}
			}
		}
	}
	for subject, want := range map[string]bool{
		mark:                                 true,
		lane:                                 true,
		"notifications.team.kept":            false,
		"notifications.dispatch.issue.K-1.x": false,
		"notifications.envoy.mark.>":         false,
		"notifications.envoy.ownerwake.*":    false,
	} {
		if got := IsPrivateNativeSubject(subject); got != want {
			t.Errorf("IsPrivateNativeSubject(%q) = %v, want %v", subject, got, want)
		}
	}
	if got, want := PrivateNativeSubjects(), []string{native.MarkOwnerPrefix + ">", native.OwnerWakePrefix + ">"}; !slices.Equal(got, want) {
		t.Errorf("PrivateNativeSubjects() = %q, want %q", got, want)
	}
}
