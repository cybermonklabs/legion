package actors

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The atespace of a project's actors is `legion-` and the project key in lowercase: the rule of
// agent-infra's shared/substrate/atespaces, which grants the daemon its atespace by that name.
func TestTheAtespaceOfAProjectIsLegionAndItsKeyInLowercase(t *testing.T) {
	t.Parallel()
	for project, want := range map[string]string{"LEGION": "legion-legion", "INFRA": "legion-infra", "OSS2": "legion-oss2"} {
		if got, err := Atespace(project); err != nil || got != want {
			t.Errorf("Atespace(%q) = %q, %v, want %q", project, got, err, want)
		}
	}
	for _, project := range []string{"", "legion", "LEGION-1", "2LEGION", "LE GION"} {
		if got, err := Atespace(project); err == nil {
			t.Errorf("Atespace(%q) = %q, want a refusal: it is no project key", project, got)
		}
	}
}

func TestAnActorNameIsItsIssueOrControllerAndARandomSuffix(t *testing.T) {
	t.Parallel()
	for range 200 {
		name, err := newActorName(OwnerIssue, "LEGION-208")
		if err != nil {
			t.Fatal(err)
		}
		prefix, suffix, _ := cutLast(name, "-")
		if prefix != "legion-208" || !suffixShape.MatchString(suffix) || len(name) > maxNameLength {
			t.Fatalf("issue actor name %q, want legion-208-<[a-z][a-z2-7]{7}>", name)
		}
		if issue, ok := IssueOfActorName(name); !ok || issue != "LEGION-208" {
			t.Fatalf("IssueOfActorName(%q) = %q, %t, want LEGION-208", name, issue, ok)
		}
		controller, err := newActorName(OwnerController, "LEGION")
		if err != nil {
			t.Fatal(err)
		}
		prefix, suffix, _ = cutLast(controller, "-")
		if prefix != controllerPrefix || !suffixShape.MatchString(suffix) {
			t.Fatalf("controller actor name %q, want controller-<[a-z][a-z2-7]{7}>", controller)
		}
		if issue, ok := IssueOfActorName(controller); ok {
			t.Fatalf("IssueOfActorName(%q) = %q, want no issue: it is the controller's", controller, issue)
		}
	}
	// A suffix drawn from all-zero bytes still begins with a letter.
	if suffix, err := newSuffix(bytes.NewReader(make([]byte, 8))); err != nil || suffix != "aaaaaaaa" {
		t.Fatalf("suffix of zero bytes = %q, %v, want aaaaaaaa", suffix, err)
	}
	if suffix, err := newSuffix(bytes.NewReader(bytes.Repeat([]byte{31}, 8))); err != nil || !suffixShape.MatchString(suffix) {
		t.Fatalf("suffix of byte 31 = %q, %v, want a letter first", suffix, err)
	}
}

func TestAnActorNameOverSixtyThreeCharactersIsRefused(t *testing.T) {
	t.Parallel()
	fits := "L" + strings.Repeat("X", 49) + "-1" // 52 characters, 61 with its suffix
	if name, err := issueActorName(fits, "abcdefgh"); err != nil || len(name) != 61 {
		t.Fatalf("issueActorName(%d characters) = %q, %v, want a 61-character name", len(fits), name, err)
	}
	over := "L" + strings.Repeat("X", 52) + "-1" // 64 characters with its suffix
	if name, err := issueActorName(over, "abcdefgh"); err == nil {
		t.Fatalf("issueActorName(%d characters) = %q, want a refusal over 63 characters", len(over), name)
	}
	for _, bad := range []string{"", "abcdefg", "1bcdefgh", "abcdefg1", "ABCDEFGH", "abcdefghi"} {
		if name, err := issueActorName("LEGION-208", bad); err == nil {
			t.Errorf("issueActorName with suffix %q = %q, want a refusal", bad, name)
		}
	}
	if name, err := issueActorName("legion-208", "abcdefgh"); err == nil {
		t.Errorf("issueActorName of a lowercase key = %q, want a refusal: it is no issue key", name)
	}
}

func TestIssueOfActorNameReadsOnlyAnIssueActorsName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"legion-208-abcdefgh": "LEGION-208", "oss2-1-zzzzzzz2": "OSS2-1"} {
		if issue, ok := IssueOfActorName(name); !ok || issue != want {
			t.Errorf("IssueOfActorName(%q) = %q, %t, want %q", name, issue, ok, want)
		}
	}
	for _, name := range []string{"controller-abcdefgh", "legion-208", "legion-208-abc", "legion-abcdefgh", "abcdefgh", ""} {
		if issue, ok := IssueOfActorName(name); ok {
			t.Errorf("IssueOfActorName(%q) = %q, want no issue", name, issue)
		}
	}
}

func TestAClaimRunsInItsIssuesActorOrItsProjectsControllerActor(t *testing.T) {
	t.Parallel()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	other, err := claim.ProjectToken("INFRA")
	if err != nil {
		t.Fatal(err)
	}
	tester, err := claim.NewToken(project, "LEGION-208", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	if kind, key, err := ownerOf("LEGION", tester); err != nil || kind != OwnerIssue || key != "LEGION-208" {
		t.Fatalf("ownerOf(%s) = %s %s %v, want the issue actor of LEGION-208", tester, kind, key, err)
	}
	if kind, key, err := ownerOf("LEGION", claim.ControllerToken(project)); err != nil || kind != OwnerController || key != "LEGION" {
		t.Fatalf("ownerOf(controller) = %s %s %v, want the controller actor of LEGION", kind, key, err)
	}
	foreign, err := claim.NewToken(other, "INFRA-1", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []claim.Token{foreign, claim.ControllerToken(other)} {
		if kind, key, err := ownerOf("LEGION", token); err == nil {
			t.Errorf("ownerOf(%s) = %s %s, want a refusal", token, kind, key)
		}
	}
}
