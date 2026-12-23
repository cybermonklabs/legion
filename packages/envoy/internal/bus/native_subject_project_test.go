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
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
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

// The context records' subjects, a context's head subject, the sync subject and a
// retirement-request subject, each lie under a family native.Families lists and that a row of
// contracts.SubjectProject holds, and answer no project, a head subject whose session id is a
// project key among them.
//
// Negative control, run when this was written: delete the notifications.envoy.retire.> row from
// subjectProjectRows (internal/contracts/subject_project.go) and this test fails naming that family.
func TestContextRecordFamiliesAnswerNoProject(t *testing.T) {
	t.Parallel()
	head, err := native.ContextSubject("INFRA", "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace")
	if err != nil {
		t.Fatal(err)
	}
	familyOf := map[string]string{
		head:                                subjectspec.ContextPrefix + ">",
		subjectspec.ContextSyncSubject:      subjectspec.ContextPrefix + ">",
		native.RetirementRequestSubject(17): subjectspec.RetirePrefix + ">",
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

// No session may register an interest reaching the daemon's agent-input family, nor
// notifications.legion.>, whichever session asks and whatever controller role it holds: the family
// is under the private stream subject notifications.legion.>, so the legacy path never relays it
// and the native path never matches it against a follow.
func TestTheAgentInputFamilyIsAPrivateStreamSubject(t *testing.T) {
	t.Parallel()
	instruction, err := native.AgentInputSubject("infra", "ses_a", subjectspec.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	control, err := native.AgentInputSubject("infra", "ses_a", subjectspec.AgentInputControl)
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
