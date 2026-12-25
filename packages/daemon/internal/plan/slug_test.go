package plan

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

func TestAPlaceSlugNamesTheWholePlaceKey(t *testing.T) {
	shape := regexp.MustCompile(`^([a-z0-9]+(-[a-z0-9]+)*-)?[0-9a-f]{12}$`)
	key := "SNCNY4BTIO-1/SNCNY4BTIO-1/plan-md#a@1"
	slug := PlaceSlug(key)
	if !shape.MatchString(slug) || !claim.IsTaskSlug(slug) {
		t.Errorf("PlaceSlug(%q) = %q, want a readable name before 12 hex that is a task slug", key, slug)
	}
	if again := PlaceSlug(key); again != slug {
		t.Errorf("PlaceSlug(%q) = %q and then %q, want one name for one key", key, slug, again)
	}
	if want := "sncny4btio-1-sncny4btio-1-"; !strings.HasPrefix(slug, want) {
		t.Errorf("PlaceSlug(%q) = %q, want it to open with %q, the key a person reads", key, slug, want)
	}
	ahead := strings.Repeat("ab/", 12)
	if first, second := PlaceSlug(ahead+"one"), PlaceSlug(ahead+"two"); first == second {
		t.Errorf("two keys that differ only past the readable part gave the one slug %q", first)
	}
	for _, key := range []string{"", "/", "#@/", "LOCK", "join", "removing", strings.Repeat("A-1/b#", 500),
		"S1-2/build", "S1-3/build", strings.Repeat("z", 500)} {
		got := PlaceSlug(key)
		if !shape.MatchString(got) || !claim.IsTaskSlug(got) {
			t.Errorf("PlaceSlug(%q) = %q, want a task slug of a readable name and 12 hex", key, got)
		}
	}
	if PlaceSlug("S1-2/build") == PlaceSlug("S1-3/build") {
		t.Error("one task id taken from two issues gave one slug")
	}
}
