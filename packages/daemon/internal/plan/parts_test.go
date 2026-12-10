package plan

import (
	"crypto/sha256"
	"maps"
	"reflect"
	"slices"
	"testing"
)

// partBlock is the task block id under the block parent ("" for none), with the attributes named
// in pairs and a text of its own.
func partBlock(id, parent string, attributes ...string) Block {
	named := map[string]string{}
	for i := 0; i+1 < len(attributes); i += 2 {
		named[attributes[i]] = attributes[i+1]
	}
	return withParent(Block{ID: id, Type: TaskBlockType, Attributes: named, Text: "What block " + id + " says."}, parent)
}

// A task with a sub-owner has no steps: its work is its parts. Validate refuses a task block that
// names both, with the role of its sub-owner, and takes the same task with its sub-owner alone.
//
// The fault is a task with a sub-owner that walks the steps of its block as well; the control is a
// subOwnerRefusals that answers nothing, under which the first plan is taken.
func TestATaskWithASubOwnerNamesNoSteps(t *testing.T) {
	both := planOf(t, 1, partBlock("f", "", "owner", "architect", "steps", "planner implementer"), partBlock("f1", "f", "steps", "implementer"))
	want := []Refusal{{Task: "f", Reason: "task f names both steps and the sub-owner architect, and a task with a sub-owner has no steps: its work is its parts."}}
	if got := Validate(both, builtin); !reflect.DeepEqual(got, want) {
		t.Fatalf("Validate(f with steps and a sub-owner) =\n%+v\nwant\n%+v", got, want)
	}
	if got := Validate(planOf(t, 1, partBlock("f", "", "owner", "architect"), partBlock("f1", "f", "steps", "implementer")), builtin); got != nil {
		t.Fatalf("Validate(f with its sub-owner alone) = %+v, want none", got)
	}
}

// subOwnerTwins are two task ids of the slug's shape, each kept whole as its slug (TaskSlug), whose
// SHA-256 starts with the same 6 bytes, 00caec75d469, found by a search of ids of this form: each
// is longer than a sub-owner's agent name keeps whole, so both sub-owners' agents take the name of
// that hash (SubOwnerAgent).
var subOwnerTwins = [2]string{"a-part-of-a-long-name-12261211", "a-part-of-a-long-name-35163093"}

// Two tasks with a sub-owner whose sub-owners' agents take one name (SubOwnerAgent) are refused at
// the second in id order, naming the first: one claim cannot be two sub-owners. Each alone is
// taken. Two ids give one agent name only by a collision of the hash a long id's name is made of,
// as subOwnerTwins do.
//
// The fault is the sub-owner of one task taken for the sub-owner of another; the controls are a
// subOwnerRefusals with no test of the names, which answers nothing for the two, and one that
// visits the tasks in the blocks' order, under which second, whose block comes first, is taken and
// first is refused, naming it.
func TestTwoSubOwnersOfOneAgentNameAreRefused(t *testing.T) {
	first, second := subOwnerTwins[0], subOwnerTwins[1]
	if a, b := sha256.Sum256([]byte(first)), sha256.Sum256([]byte(second)); [6]byte(a[:6]) != [6]byte(b[:6]) || TaskSlug(first) == TaskSlug(second) {
		t.Fatalf("%s and %s are no ids of two slugs whose SHA-256 starts with the same 6 bytes", first, second)
	}
	if SubOwnerAgent(first) != SubOwnerAgent(second) {
		t.Fatalf("SubOwnerAgent(%s) = %s and SubOwnerAgent(%s) = %s, want one name", first, SubOwnerAgent(first), second, SubOwnerAgent(second))
	}
	two := planOf(t, 1, partBlock(second, "", "owner", "architect"), partBlock(first, "", "owner", "architect"))
	want := []Refusal{{Task: second, Reason: "task " + second + " names a sub-owner, and its agent takes the name sub-owner-t-00caec75d469, " +
		"which the agent of the sub-owner of task " + first + " takes too: give one of the two tasks another id."}}
	if got := Validate(two, builtin); !reflect.DeepEqual(got, want) {
		t.Fatalf("Validate(two sub-owners of one name) =\n%+v\nwant\n%+v", got, want)
	}
	for _, id := range subOwnerTwins {
		if got := Validate(planOf(t, 1, partBlock(id, "", "owner", "architect")), builtin); got != nil {
			t.Fatalf("Validate(%s alone) = %+v, want none", id, got)
		}
	}
}

// Validate refuses what no release carries out in the tasks with a sub-owner, one row for each
// cause, each naming its task and the cause: a task with both steps and a sub-owner; a sub-owner
// whose role neither the deployment nor the plan defines, merger among them, which no step of a
// plan names; and two sub-owners whose agents take one name. It takes a sub-owner of each role it
// takes for a step or a task: the architect, each of Legion's roles of a step (BuiltinRoles),
// acceptance among them, a role of the deployment and a role the plan defines.
//
// The controls are a subOwnerRefusals that answers nothing, under which each refused row fails;
// and one whose test of the sub-owner's role reads neither the architect nor the plan's role
// blocks, under which the rows of the architect and of a role the plan defines fail.
func TestValidateRefusesWhatNoReleaseCarriesOutOfASubOwner(t *testing.T) {
	f1 := partBlock("f1", "f", "steps", "implementer")
	owned := func(owner string) Block { return partBlock("f", "", "owner", owner) }
	type row struct {
		name   string
		blocks []Block
		d      Deployment
		want   []Refusal
	}
	rows := []row{
		{name: "a task with both steps and a sub-owner", blocks: []Block{partBlock("f", "", "owner", "architect", "steps", "implementer"), f1},
			want: []Refusal{{Task: "f", Reason: "task f names both steps and the sub-owner architect, and a task with a sub-owner has no steps: its work is its parts."}}},
		{name: "a sub-owner of a role nobody defines", blocks: []Block{owned("prober"), f1},
			want: []Refusal{{Task: "f", Reason: "task f names the sub-owner prober, a role that neither the deployment nor the plan defines."}}},
		{name: "a sub-owner of the merger", blocks: []Block{owned("merger"), f1},
			want: []Refusal{{Task: "f", Reason: "task f names the sub-owner merger, a role that neither the deployment nor the plan defines."}}},
		{name: "two sub-owners whose agents take one name",
			blocks: []Block{partBlock(subOwnerTwins[0], "", "owner", "architect"), partBlock(subOwnerTwins[1], "", "owner", "architect")},
			want: []Refusal{{Task: subOwnerTwins[1], Reason: "task " + subOwnerTwins[1] + " names a sub-owner, and its agent takes the name sub-owner-t-00caec75d469, " +
				"which the agent of the sub-owner of task " + subOwnerTwins[0] + " takes too: give one of the two tasks another id."}}},
		{name: "a sub-owner of the architect", blocks: []Block{owned("architect"), f1}},
		{name: "a sub-owner of a role of the deployment", blocks: []Block{owned("checker"), f1}, d: withRole("checker", TypeTesting)},
		{name: "a sub-owner of a role the plan defines", blocks: []Block{{ID: "prober", Type: RoleBlockType}, owned("prober"), f1}},
	}
	for _, role := range slices.Sorted(maps.Keys(BuiltinRoles())) {
		rows = append(rows, row{name: "a sub-owner of the step role " + role, blocks: []Block{owned(role), f1}})
	}
	if !slices.ContainsFunc(rows, func(r row) bool { return r.name == "a sub-owner of the step role acceptance" }) {
		t.Fatal("BuiltinRoles holds no acceptance: the rows take no sub-owner of the owner's acceptance")
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			d := tc.d
			if d.Roles == nil {
				d = builtin
			}
			if got := Validate(planOf(t, 1, tc.blocks...), d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}
