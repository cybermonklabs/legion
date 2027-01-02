package plan

import (
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestASlugIsTheIdOrAHashOfIt(t *testing.T) {
	hashShape := regexp.MustCompile(`^t-[0-9a-f]{12}$`)
	if got := TaskSlug("d"); got != "d" {
		t.Fatalf("TaskSlug(d) = %q", got)
	}
	uuid := "3f2c1a9e-6b7d-4e1f-9a2b-0c4d5e6f7a8b"
	if got := TaskSlug(uuid); got != uuid {
		t.Fatalf("a lower-case UUID is a slug: got %q", got)
	}
	for _, id := range []string{"D", "a/b", "a..b", strings.Repeat("a", 41), "", "lock", "removing", "join"} {
		got := TaskSlug(id)
		if !hashShape.MatchString(got) {
			t.Errorf("TaskSlug(%q) = %q, want t- and 12 hex", id, got)
		}
	}
	if TaskSlug("D") == TaskSlug("E") {
		t.Fatal("two ids gave one slug")
	}
	hashOfD := TaskSlug("D")
	if got, ofD := claim.TaskBranch("ACME-1", TaskSlug(hashOfD)), claim.TaskBranch("ACME-1", hashOfD); got == ofD {
		t.Fatalf("the task %s, D's hash, has the branch %s, which is D's", hashOfD, got)
	}
	if got := TaskSlug(hashOfD); !hashShape.MatchString(got) {
		t.Fatalf("TaskSlug(%q) = %q, want t- and 12 hex", hashOfD, got)
	}
	for _, id := range []string{"t-d", "t-0123456789a", "t-0123456789abc"} {
		if got := TaskSlug(id); got != id {
			t.Errorf("TaskSlug(%q) = %q, want the id itself", id, got)
		}
	}
}
