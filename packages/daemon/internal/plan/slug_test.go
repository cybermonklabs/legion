package plan

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A task's slug, which goes into its branch and its directory, is the task's id when the id is a
// short lower-case word, and otherwise a name made from a hash of the id: an id of any other shape,
// a capital letter, a slash, two dots or 41 characters, would make no valid branch or no stable
// directory, and neither would a word no slug may be (claim's notSlugs), `lock`, `removing` and
// `join`. An id of the hash's own shape, `t-` and 12 hexadecimal characters, is hashed too: one
// that is the hash of another id of the plan would otherwise take that id's slug, and the two
// tasks one branch and one working copy. The fault is that id passed through; the control is a
// TaskSlug that passes every id of a slug's shape through, under which the id that is D's hash
// gets D's branch.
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
	// Only the hash's own shape is hashed: an id that starts with t- and is no hash stays whole.
	for _, id := range []string{"t-d", "t-0123456789a", "t-0123456789abc"} {
		if got := TaskSlug(id); got != id {
			t.Errorf("TaskSlug(%q) = %q, want the id itself", id, got)
		}
	}
}

// Each task with a sub-owner has an agent of its own, named for the task (SubOwnerAgent):
// `sub-owner-` and the task's slug (TaskSlug), or, where that would be longer than an agent's name
// may be, `sub-owner-` and the slug of the id's hash, `t-` and the first 12 hexadecimal characters
// of its SHA-256, as TaskSlug hashes an id. So a slug of 22 bytes is the longest kept whole, and the
// name of one of 23 bytes, or of an id of 40, is 24 bytes. Each name is of the agent grammar, it
// makes the claim token of that task's sub-owner on an issue (claim.AgentToken), whose slot is the
// name (claim.Token.Slot), and it reads as a sub-owner's (IsSubOwnerAgent), where an ordinary
// agent's name (`implementer`, `implementer-2`, `architect`) and a name without the prefix
// (`sub-owner`, `subowner-f`) do not. The fault is a name past the grammar's bound of 32 bytes,
// which no claim token takes, or a name that reads as an ordinary agent's; the control is a
// SubOwnerAgent with no hashed name, under which the long ids' names are 33 and 50 bytes.
func TestEachTaskWithASubOwnerHasAnAgentOfItsOwn(t *testing.T) {
	agentName := regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	for _, tc := range []struct {
		task string
		want claim.Agent
	}{
		{task: "f", want: "sub-owner-f"},
		{task: "a-slug-of-twenty-two-b", want: "sub-owner-a-slug-of-twenty-two-b"},
		// The SHA-256 of the id is b783248aac0c404a….
		{task: "a-slug-of-twenty-three-", want: "sub-owner-t-b783248aac0c"},
		// The SHA-256 of the id is d6796c45cce506c8….
		{task: "a-task-id-of-forty-characters-0123456789", want: "sub-owner-t-d6796c45cce5"},
		// The SHA-256 of the id is f67ab10ad4e4c531…, which TaskSlug gives as its slug.
		{task: "F", want: "sub-owner-t-f67ab10ad4e4"},
	} {
		got := SubOwnerAgent(tc.task)
		if got != tc.want {
			t.Errorf("SubOwnerAgent(%q) = %q, want %q", tc.task, got, tc.want)
		}
		if !agentName.MatchString(string(got)) {
			t.Errorf("SubOwnerAgent(%q) = %q (%d bytes), which is no agent's name: %s", tc.task, got, len(got), agentName)
		}
		if !IsSubOwnerAgent(got) {
			t.Errorf("IsSubOwnerAgent(%q) = false, want true: it is the agent of the sub-owner of task %q", got, tc.task)
		}
		token, err := claim.AgentToken("legion", "I-1", got)
		if err != nil {
			t.Errorf("AgentToken(legion, I-1, SubOwnerAgent(%q)): %v", tc.task, err)
			continue
		}
		if slot, ok := token.Slot(); !ok || slot != got {
			t.Errorf("the slot of %s = %q, %t; want the sub-owner's agent %q", token, slot, ok, got)
		}
	}
	if token, err := claim.AgentToken("legion", "I-1", SubOwnerAgent("f")); err != nil || token != "legion-legion-i-1-sub-owner-f" {
		t.Errorf("AgentToken(legion, I-1, SubOwnerAgent(f)) = %q, %v; want legion-legion-i-1-sub-owner-f", token, err)
	}
	for _, name := range []claim.Agent{"implementer", "implementer-2", "architect", "sub-owner", "subowner-f"} {
		if IsSubOwnerAgent(name) {
			t.Errorf("IsSubOwnerAgent(%q) = true, want false: it is no sub-owner's agent", name)
		}
	}
}
