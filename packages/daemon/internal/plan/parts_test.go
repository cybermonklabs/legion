package plan

import (
	"crypto/sha256"
	"maps"
	"reflect"
	"slices"
	"strings"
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

// needingBlock is partBlock of a task with the step implementer that needs each task of needs, each
// written as a reference to its block.
func needingBlock(id, parent string, needs ...string) Block {
	words := make([]string, len(needs))
	for i, need := range needs {
		words[i] = needWord(need)
	}
	return partBlock(id, parent, "steps", "implementer", "needs", strings.Join(words, " "))
}

// A task with a sub-owner has no steps: its work is its parts. Validate refuses a task block that
// names both, with the role of its sub-owner, and takes the same task with its sub-owner alone.
//
// The fault is a task with a sub-owner that walks the steps of its block as well; the control is a
// partRefusals that answers nothing, under which the first plan is taken.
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

// Validate refuses a plan in which a task can never start, so the task it is a part of can never be
// done: a task starts once each task it needs is done and, for a part, once its task has started,
// and a task is done only after each of its parts. Each such need is named once, at the need that
// causes the wait, and not at the needs the wait then holds back:
//   - a part that needs its own task, directly or through its tasks, with the rule that a task is
//     done only after each of its parts;
//   - a part that needs a task whose needs reach its own task, with the chain to that task;
//   - a task that needs a part of its own, which starts only once the task has started;
//   - a task that needs a part of a task it stands outside, with the rule that a task outside a
//     task needs the whole task and no part of it, named at the outermost task above the part that
//     does not hold it;
//   - a part that needs a part of a task above its own task, which is no sibling of it, named at
//     the task the part it needs is a part of: a part needs only the other parts of its own task,
//     or a whole task of the top level.
//
// It takes a part that needs its sibling, and a part that needs a task of the top level that does
// not wait for its own task and that says merges.
//
// The faults are a plan whose part never starts taken, and a part that needs a part of another task
// taken. The controls are a partRefusals that answers nothing, under which each refused row fails;
// needReasons with its second pass alone, which names a's need of f in the row of the ids whose
// task of the top level sorts first; and the need of a part read as a need of a task outside its own
// alone, which takes the part of a part that needs a part of the task above it.
func TestAPlanWhosePartNeverStartsIsRefused(t *testing.T) {
	f, f1 := partBlock("f", "", "owner", "architect"), partBlock("f1", "f", "steps", "implementer")
	for _, tc := range []struct {
		name   string
		blocks []Block
		want   []Refusal
	}{
		{name: "a part that needs its task", blocks: []Block{f, needingBlock("f1", "f", "f")},
			want: []Refusal{{Task: "f1", Reason: "task f1 needs f, which it is a part of, and f is done only after each of its parts."}}},
		{name: "a part of a part that needs the task above its task",
			blocks: []Block{f, partBlock("f1", "f", "owner", "architect"), needingBlock("f1a", "f1", "f")},
			want:   []Refusal{{Task: "f1a", Reason: "task f1a needs f, which it is a part of, and f is done only after each of its parts."}}},
		{name: "a part that needs a task that needs its task", blocks: []Block{f, needingBlock("f1", "f", "h"), needingBlock("h", "", "f")},
			want: []Refusal{{Task: "f1", Reason: "task f1 needs h, which is done only after f1 starts: h needs f and f is done only after its part f1."}}},
		{name: "the chain held back at a sibling is named at its cause",
			blocks: []Block{f, needingBlock("f1", "f", "h"), needingBlock("f2", "f", "f1"), needingBlock("h", "", "f")},
			want:   []Refusal{{Task: "f1", Reason: "task f1 needs h, which is done only after f1 starts: h needs f and f is done only after its part f1."}}},
		{name: "a part of a part that needs a task that needs the task above",
			blocks: []Block{f, partBlock("f1", "f", "owner", "architect"), needingBlock("f1a", "f1", "h"), needingBlock("h", "", "f")},
			want: []Refusal{{Task: "f1a", Reason: "task f1a needs h, which is done only after f1a starts: " +
				"h needs f, f is done only after its part f1 and f1 is done only after its part f1a."}}},
		{name: "the chain named at the part, whatever the order of the ids", blocks: []Block{needingBlock("a", "", "f"), f, needingBlock("f1", "f", "a")},
			want: []Refusal{{Task: "f1", Reason: "task f1 needs a, which is done only after f1 starts: a needs f and f is done only after its part f1."}}},
		{name: "a task that needs a part of its own", blocks: []Block{partBlock("f", "", "owner", "architect", "needs", needWord("f1")), f1},
			want: []Refusal{{Task: "f", Reason: "task f needs f1, which is done only after f starts: f1, a part of f, starts only once f has started."}}},
		{name: "a task outside a task that needs its part", blocks: []Block{f, f1, needingBlock("h", "", "f1")},
			want: []Refusal{{Task: "h", Reason: "task h needs f1, a part of task f: a task outside f needs the whole task f, and no part of it."}}},
		{name: "a task outside a task that needs a part of its part",
			blocks: []Block{f, partBlock("f1", "f", "owner", "architect"), partBlock("f1a", "f1", "steps", "implementer"), needingBlock("h", "", "f1a")},
			want:   []Refusal{{Task: "h", Reason: "task h needs f1a, a part of task f: a task outside f needs the whole task f, and no part of it."}}},
		{name: "a part that needs a part of its sibling",
			blocks: []Block{f, needingBlock("f1", "f", "f2a"), partBlock("f2", "f", "owner", "architect"), partBlock("f2a", "f2", "steps", "implementer")},
			want:   []Refusal{{Task: "f1", Reason: "task f1 needs f2a, a part of task f2: a task outside f2 needs the whole task f2, and no part of it."}}},
		{name: "a part of a part that needs a part of the task above",
			blocks: []Block{f, partBlock("f1", "f", "owner", "architect"), partBlock("f2", "f", "steps", "implementer"), needingBlock("f1a", "f1", "f2")},
			want: []Refusal{{Task: "f1a", Reason: "task f1a needs f2, a part of task f: " +
				"a part needs only the other parts of its own task, or a whole task of the top level."}}},
		{name: "a part that needs a sibling", blocks: []Block{f, f1, needingBlock("f2", "f", "f1")}},
		{name: "a part that needs a task of the top level", blocks: []Block{partBlock("g", "", "steps", "implementer", "merges", "true"), f, needingBlock("f1", "f", "g")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(planOf(t, 1, tc.blocks...), builtin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// A need that the chain of a cycle of needs names, and that is also a need of a part of a task its
// task stands outside, gets one reason, the cycle's: h needs f1, a part of f, and f1 needs h.
// Validate names the cycle once, at f1, its first task in id order, with the chain "f1 needs h, h
// needs f1", and gives h's need no second reason: the rules of parts skip each need of the chains
// of the cycles that cycles found, which the cycles' reasons refuse already.
//
// The fault is one need refused twice, by the cycle and by a rule of parts; the control is
// partRefusals given no cycle, under which h's need, and f1's need of h by the rule of a merge, each
// get a reason of their own beside the cycle's.
func TestANeedOnACycleGetsTheCyclesReasonAlone(t *testing.T) {
	p := planOf(t, 1, partBlock("f", "", "owner", "architect"), needingBlock("f1", "f", "h"), needingBlock("h", "", "f1"))
	want := []Refusal{{Task: "f1", Reason: "task f1 needs itself: f1 needs h, h needs f1."}}
	if got := Validate(p, builtin); !reflect.DeepEqual(got, want) {
		t.Fatalf("Validate =\n%+v\nwant\n%+v", got, want)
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
// The fault is the sub-owner of one task taken for the sub-owner of another; the control is a
// partRefusals with no test of the names, which answers nothing for the two.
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

// Validate refuses what no release carries out in the tasks with a sub-owner and their parts, one
// row for each cause, each naming its task and the cause: a task with both steps and a sub-owner; a
// sub-owner whose role neither the deployment nor the plan defines, merger among them, which no
// step of a plan names; a task that needs a part of another task, and a part that does; a part
// that needs the task it is a part of, directly or through another task; a part's need of a task
// of the top level that does not say merges and that no task of the top level needs, which would
// merge by itself and which the need makes merge no more, once for each part that needs it; two
// sub-owners whose agents take one name; and, in a set of tasks that need each other, each need
// that the chain of the set's cycle does not name and that a rule of parts refuses, beside the
// cycle's reason. It takes a part's need of a sibling, a part's need of a task of the top level
// that merges or that another task of the top level needs, which changes no task's merge, and a
// sub-owner of each role it takes for a step or a task: the architect, each of Legion's roles of a
// step (BuiltinRoles), acceptance among them, a role of the deployment and a role the plan defines.
//
// The controls are a partRefusals that answers nothing, under which each refused row fails; one
// without the rule of a merge, under which its two refused rows fail; and one that leaves to the
// cycle's reason every need between two tasks of its set, not only the needs its chain names,
// under which the row of the cycle gets the cycle's reason alone.
func TestValidateRefusesWhatNoReleaseCarriesOutOfAPart(t *testing.T) {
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
		{name: "a task that needs a part of another task", blocks: []Block{owned("architect"), f1, needingBlock("h", "", "f1")},
			want: []Refusal{{Task: "h", Reason: "task h needs f1, a part of task f: a task outside f needs the whole task f, and no part of it."}}},
		{name: "a part that needs a part of another task",
			blocks: []Block{owned("architect"), needingBlock("f1", "f", "g1"), partBlock("g", "", "owner", "architect"), partBlock("g1", "g", "steps", "implementer")},
			want:   []Refusal{{Task: "f1", Reason: "task f1 needs g1, a part of task g: a task outside g needs the whole task g, and no part of it."}}},
		{name: "a part that needs its task", blocks: []Block{owned("architect"), needingBlock("f1", "f", "f")},
			want: []Refusal{{Task: "f1", Reason: "task f1 needs f, which it is a part of, and f is done only after each of its parts."}}},
		{name: "a part that needs its task through another task", blocks: []Block{owned("architect"), needingBlock("f1", "f", "h"), needingBlock("h", "", "f")},
			want: []Refusal{{Task: "f1", Reason: "task f1 needs h, which is done only after f1 starts: h needs f and f is done only after its part f1."}}},
		// f2 needs f through k, g, g1 and q, and g1 needs g through q, f, f2 and k: each part needs
		// the task it is a part of through other tasks, so each need is refused, whatever the order
		// of the ids, though one cycle of waits holds both.
		{name: "two parts that each need their task through the other",
			blocks: []Block{owned("architect"), needingBlock("f2", "f", "k"), partBlock("g", "", "owner", "architect"), needingBlock("g1", "g", "q"),
				needingBlock("k", "", "g"), needingBlock("q", "", "f")},
			want: []Refusal{
				{Task: "f2", Reason: "task f2 needs k, which is done only after f2 starts: k needs g, g is done only after its part g1, g1 needs q, q needs f and f is done only after its part f2."},
				{Task: "g1", Reason: "task g1 needs q, which is done only after g1 starts: q needs f, f is done only after its part f2, f2 needs k, k needs g and g is done only after its part g1."}}},
		// f needs g, g needs f and f1, and f1, a part of f, needs f: one set of tasks that need
		// each other, whose cycle from f, its first task, names f's need of g and g's need of f.
		// Each other need of the set gets the reason a rule of parts gives it: f1 needs the task
		// it is a part of, and g, a task outside f, needs a part of f.
		{name: "a cycle whose set holds a part that needs its task and a task that needs a part",
			blocks: []Block{partBlock("f", "", "owner", "architect", "needs", needWord("g")), needingBlock("f1", "f", "f"), needingBlock("g", "", "f", "f1")},
			want: []Refusal{
				{Task: "f", Reason: "task f needs itself: f needs g, g needs f."},
				{Task: "f1", Reason: "task f1 needs f, which it is a part of, and f is done only after each of its parts."},
				{Task: "g", Reason: "task g needs f1, a part of task f: a task outside f needs the whole task f, and no part of it."}}},
		{name: "two sub-owners whose agents take one name",
			blocks: []Block{partBlock(subOwnerTwins[0], "", "owner", "architect"), partBlock(subOwnerTwins[1], "", "owner", "architect")},
			want: []Refusal{{Task: subOwnerTwins[1], Reason: "task " + subOwnerTwins[1] + " names a sub-owner, and its agent takes the name sub-owner-t-00caec75d469, " +
				"which the agent of the sub-owner of task " + subOwnerTwins[0] + " takes too: give one of the two tasks another id."}}},
		{name: "a part that needs a task of the top level that only it needs",
			blocks: []Block{partBlock("g", "", "steps", "implementer"), owned("architect"), needingBlock("f1", "f", "g")},
			want: []Refusal{{Task: "f1", Reason: "task f1, a part of task f, needs g, a task of the top level that does not say merges and that no task of the top level needs: " +
				"g would merge by itself, and this need makes it merge no more."}}},
		{name: "two parts that need a task of the top level that only they need",
			blocks: []Block{partBlock("g", "", "steps", "implementer"), owned("architect"), needingBlock("f1", "f", "g"), needingBlock("f2", "f", "g")},
			want: []Refusal{
				{Task: "f1", Reason: "task f1, a part of task f, needs g, a task of the top level that does not say merges and that no task of the top level needs: " +
					"g would merge by itself, and this need makes it merge no more."},
				{Task: "f2", Reason: "task f2, a part of task f, needs g, a task of the top level that does not say merges and that no task of the top level needs: " +
					"g would merge by itself, and this need makes it merge no more."}}},
		{name: "a part that needs a sibling", blocks: []Block{owned("architect"), f1, needingBlock("f2", "f", "f1")}},
		{name: "a part that needs a task of the top level that merges",
			blocks: []Block{partBlock("g", "", "steps", "implementer", "merges", "true"), owned("architect"), needingBlock("f1", "f", "g")}},
		{name: "a part that needs a task of the top level that another task needs",
			blocks: []Block{partBlock("g", "", "steps", "implementer"), needingBlock("h", "", "g"), owned("architect"), needingBlock("f1", "f", "g")}},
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
