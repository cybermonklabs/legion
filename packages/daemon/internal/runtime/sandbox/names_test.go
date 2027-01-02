package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestSandboxNameIsTheIssueAsALabel(t *testing.T) {
	t.Parallel()
	for token, want := range map[claim.Token]string{
		"legion-omp-legion-208-tester":       "legion-omp-legion-208",
		"legion-legion-legion-208-architect": "legion-legion-legion-208",
		"legion-acme-acme-1-code-checker":    "legion-acme-acme-1",
		"-legion_x..LEGION--9-merger-":       "legion-x-legion-9-merger",
	} {
		if got := SandboxName(token); got != want {
			t.Errorf("SandboxName(%q) = %q, want %q", token, got, want)
		}
	}
}

func TestSandboxNameOfALongTokenIsAnIssuePrefixAndHash(t *testing.T) {
	t.Parallel()
	long := claim.Token("legion-" + strings.Repeat("averyverylongprojectname", 3) + "-legion-208-implementer")
	sibling := claim.Token("legion-" + strings.Repeat("averyverylongprojectname", 3) + "-legion-208-reviewer")
	issueToken := strings.TrimSuffix(string(long), "-implementer")
	name := SandboxName(long)
	sum := sha256.Sum256([]byte(issueToken))
	if want := strings.ToLower(issueToken)[:54] + "-" + hex.EncodeToString(sum[:])[:8]; name != want {
		t.Fatalf("SandboxName = %q, want %q", name, want)
	}
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		t.Fatalf("SandboxName %q is not a DNS-1123 label: %v", name, errs)
	}
	if SandboxName(long) != name || SandboxName(sibling) != name {
		t.Fatal("role siblings do not share their issue Sandbox name")
	}
}

func TestIssueClaimNameIsTheControllersClaimName(t *testing.T) {
	t.Parallel()
	for token, want := range map[claim.Token]string{
		rootToken:       "issue-legion-legion-legion-208",
		workerToken:     "issue-legion-legion-legion-208",
		childToken:      "issue-legion-legion-legion-209",
		controllerToken: "issue-legion-legion-controller",
	} {
		if got := IssueClaimName(token); got != want || got != issueVolume+"-"+SandboxName(token) {
			t.Errorf("IssueClaimName(%q) = %q, want %q", token, got, want)
		}
	}
}

func TestPodSlotNamesAgreeWithKubernetesValidation(t *testing.T) {
	t.Parallel()
	for _, name := range []claim.Agent{"a", "probe", "probe-", "probe--", "probe-2", "probe--2",
		claim.Agent(strings.Repeat("p", 32)), claim.Agent(strings.Repeat("p", 30) + "-2"), "", "-probe", "Probe", "probe_2"} {
		t.Run(string(name), func(t *testing.T) {
			accepted := claim.IsRoleName(string(name))
			for _, prefix := range claim.SlotVolumePrefixes {
				accepted = accepted && len(validation.IsDNS1123Label(claim.SlotVolume(prefix, name))) == 0
			}
			accepted = accepted && len(validation.IsQualifiedName(addressesAnnotation(launcherOf(name)))) == 0
			if got := claim.IsPodSlot(name); got != accepted {
				t.Fatalf("IsPodSlot(%q) = %t, Kubernetes accepts the slot = %t", name, got, accepted)
			}
		})
	}
	if !claim.IsRoleName("probe-") {
		t.Fatal("the shared role grammar was tightened instead of checking the Kubernetes boundary")
	}
}
