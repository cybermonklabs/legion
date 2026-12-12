//go:build natslive

// The census of Envoy's native families, beside the census of the families the stream carries
// today (subject_project_coverage_test.go). The native families are new protocol subjects that no
// stream of this build captures yet, so the stream census cannot name them; this one holds each to
// a row of contracts.SubjectProject all the same, since SubjectProject reads a family with no row
// as no project too, and only the row's presence says a reader decided it. The file sits behind
// the natslive tag because the contracts' checks name the envoy-go natslive run as their proof.
//
// Negative control, run when this was written: delete the notifications.envoy.fanout.owner.>, the
// notifications.envoy.authority.pass or the notifications.envoy.agentinput.cut row from
// subjectProjectRows (internal/contracts/subject_project.go) and
// TestEveryNativeEnvoyFamilyHasASubjectProjectRow fails naming that family.

package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestEveryNativeEnvoyFamilyHasASubjectProjectRow(t *testing.T) {
	t.Parallel()
	families := native.Families()
	if len(families) < 9 {
		t.Fatalf("native.Families() names %d families, want at least 9: a census over a handful covers nothing", len(families))
	}
	rows := contracts.SubjectProjectFamilies()
	for _, family := range families {
		if !strings.HasPrefix(family, "notifications.envoy.") {
			t.Errorf("native family %q is not under notifications.envoy.", family)
		}
		if !slices.ContainsFunc(rows, func(row string) bool { return SubjectContains(row, family) }) {
			t.Errorf("native family %q has no contracts.SubjectProject row, so every name of it reads as no project by default rather than by decision", family)
		}
		if project, repo, ok := contracts.SubjectProject(family); project != contracts.NoProject || repo != "" || !ok {
			t.Errorf("SubjectProject(%q) = %q, %q, %t; want no project", family, project, repo, ok)
		}
		// A name of the family whose tokens are project keys as written still answers no project:
		// no row reads a project key out of a native family's tokens.
		if prefix, wildcard := strings.CutSuffix(family, ">"); wildcard {
			subject := prefix + "INFRA.INFRA"
			if project, repo, ok := contracts.SubjectProject(subject); project != contracts.NoProject || repo != "" || !ok {
				t.Errorf("SubjectProject(%q) = %q, %q, %t; want no project", subject, project, repo, ok)
			}
		}
	}
}

// No session may register an interest reaching the daemon's agent-input family, nor
// notifications.legion.>, whichever session asks and whatever controller role it holds: the family
// is under the private stream subject notifications.legion.>, so the legacy path never relays it
// and the native path never matches it against a follow.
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
