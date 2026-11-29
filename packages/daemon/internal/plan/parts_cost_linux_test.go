//go:build linux

package plan

import (
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// partsCheckBound is the most CPU time of its own thread that FromBlocks and Validate may spend
// together on each plan of TestEachShapeOfALongPlanIsCheckedInNearLinearTime.
const partsCheckBound = time.Second

// costOfShapeSize is the count of task blocks of each shape
// TestEachShapeOfALongPlanIsCheckedInNearLinearTime reads: about the most Dispatch's document
// limits let one plan hold.
const costOfShapeSize = 10_000

// chainBlocks is size task blocks, each needing the one before: tasks of the top level t00000,
// t00001, …, or, for parts, task r, which names a sub-owner, and its parts p00000, p00001, ….
func chainBlocks(size int, parts bool) []Block {
	if !parts {
		blocks := []Block{partBlock("t00000", "", "steps", "implementer")}
		for i := 1; i < size; i++ {
			blocks = append(blocks, partBlock(fmt.Sprintf("t%05d", i), "", "steps", "implementer", "needs", fmt.Sprintf("t%05d", i-1)))
		}
		return blocks
	}
	blocks := []Block{partBlock("r", "", "owner", "architect"), partBlock("p00000", "r", "steps", "implementer")}
	for i := 1; i < size-1; i++ {
		blocks = append(blocks, partBlock(fmt.Sprintf("p%05d", i), "r", "steps", "implementer", "needs", fmt.Sprintf("p%05d", i-1)))
	}
	return blocks
}

// nestingBlocks is two nestings of parts under block r, which names a sub-owner, of (size-1)/2
// blocks each: a00000 and b00000 are parts of r, and each a<i> and b<i> after them a part of the
// one before, each naming a sub-owner. Each b<i> needs a<i>, the part of the other nesting at its
// depth. Each such need but b00000's, a need of its sibling, is a need of a part of another task:
// b<i> stands outside a00000, the outermost task above a<i> that does not hold it. The check finds
// a reason for each, naming a00000, in id order, and the refusal names the first MostReasons of
// them and counts the rest in one reason of the whole plan, as it bounds every kind of cause
// (reasons), so want is those reasons.
func nestingBlocks(size int) (blocks []Block, want []Refusal) {
	depth := (size - 1) / 2
	blocks = append(blocks, partBlock("r", "", "owner", "architect"))
	for _, nesting := range []string{"a", "b"} {
		for i := range depth {
			id, parent := fmt.Sprintf("%s%05d", nesting, i), "r"
			if i > 0 {
				parent = fmt.Sprintf("%s%05d", nesting, i-1)
			}
			attributes := []string{"owner", "architect"}
			if nesting == "b" {
				attributes = append(attributes, "needs", fmt.Sprintf("a%05d", i))
			}
			blocks = append(blocks, partBlock(id, parent, attributes...))
		}
	}
	refused := depth - 1
	for i := 1; i <= min(refused, MostReasons); i++ {
		want = append(want, Refusal{Task: fmt.Sprintf("b%05d", i), Reason: fmt.Sprintf(
			"task b%05d needs a%05d, a part of task a00000: a task outside a00000 needs the whole task a00000, and no part of it.", i, i)})
	}
	if left := refused - MostReasons; left > 0 {
		want = append(want, Refusal{Reason: fmt.Sprintf(
			"Legion leaves out %d more of the needs that the rules of parts refuse: this answer names the first %d.", left, MostReasons)})
	}
	return blocks, want
}

// deepSiblings is the count of siblings of the deepest part that siblingsOfADeepPart gives. Each
// sibling's refusal names the whole nesting, so the shape keeps its siblings few and gives the
// rest of its blocks to the nesting's depth, which is what the climb of causes costs.
const deepSiblings = 4

// siblingsOfADeepPart is size task blocks: a nesting of parts under block r, which names a
// sub-owner, a00000 a part of r and each a<i> after it a part of the one before, each naming a
// sub-owner; siblings s00000, s00001, … of the deepest a, parts of the a above it; and t, a task of
// the top level. The deepest a needs each sibling, each sibling needs t, and t needs r. So t is
// done only after each sibling starts (t needs r, r is done only after the nesting down to the
// sibling), and each sibling's need of t is refused with that chain, in id order. The deepest a's
// need of a sibling also waits for its own start, through t, but each task above the deepest a
// holds that sibling, so it causes nothing, and once the siblings' needs are left out it waits for
// nothing. So want is one refusal for each sibling.
func siblingsOfADeepPart(size, siblings int) (blocks []Block, want []Refusal) {
	depth := size - siblings - 2
	deepest, above := fmt.Sprintf("a%05d", depth-1), fmt.Sprintf("a%05d", depth-2)
	ids := make([]string, siblings)
	for i := range ids {
		ids[i] = fmt.Sprintf("s%05d", i)
	}
	blocks = append(blocks, partBlock("r", "", "owner", "architect"))
	for i := range depth {
		id, parent := fmt.Sprintf("a%05d", i), "r"
		if i > 0 {
			parent = fmt.Sprintf("a%05d", i-1)
		}
		attributes := []string{"owner", "architect"}
		if id == deepest {
			attributes = append(attributes, "needs", strings.Join(ids, " "))
		}
		blocks = append(blocks, partBlock(id, parent, attributes...))
	}
	for _, id := range ids {
		blocks = append(blocks, partBlock(id, above, "steps", "implementer", "needs", "t"))
	}
	blocks = append(blocks, partBlock("t", "", "steps", "implementer", "needs", "r"))
	chain := []string{"t needs r", "r is done only after its part a00000"}
	for i := 1; i < depth-1; i++ {
		chain = append(chain, fmt.Sprintf("a%05d is done only after its part a%05d", i-1, i))
	}
	for _, id := range ids {
		want = append(want, Refusal{Task: id, Reason: fmt.Sprintf("task %s needs t, which is done only after %s starts: %s and %s is done only after its part %s.",
			id, id, strings.Join(chain, ", "), above, id)})
	}
	return blocks, want
}

// partsNeedingOneTask is size task blocks: task f, which names a sub-owner, its parts p00000,
// p00001, …, each needing h, and h, a task of the top level that needs f. Each part's need of h
// closes a cycle of waits through f's end (h needs f, and f is done only after each of its parts),
// so every moment of the plan but f's start lies in one component, and each part's need of h is
// refused, in id order: the refusal names the first MostReasons and counts the rest in one reason
// of the whole plan, so want is those reasons. h's need of f waits for nothing once the parts'
// needs are left out.
func partsNeedingOneTask(size int) (blocks []Block, want []Refusal) {
	blocks = append(blocks, partBlock("f", "", "owner", "architect"))
	parts := size - 2
	for i := range parts {
		blocks = append(blocks, partBlock(fmt.Sprintf("p%05d", i), "f", "steps", "implementer", "needs", "h"))
	}
	blocks = append(blocks, partBlock("h", "", "steps", "implementer", "needs", "f"))
	for i := range min(parts, MostReasons) {
		id := fmt.Sprintf("p%05d", i)
		want = append(want, Refusal{Task: id, Reason: fmt.Sprintf("task %s needs h, which is done only after %s starts: h needs f and f is done only after its part %s.", id, id, id)})
	}
	if left := parts - MostReasons; left > 0 {
		want = append(want, Refusal{Reason: fmt.Sprintf(
			"Legion leaves out %d more of the needs that the rules of parts refuse: this answer names the first %d.", left, MostReasons)})
	}
	return blocks, want
}

// Dispatch's document limits let an owner write a plan of about 10,000 task blocks, and a sub-owner
// the parts of its task, and register_plan reads and checks the plan (FromBlocks, then Refusals)
// with no deadline of its own. So the read and the check of parts take time near-linear in the plan
// in each of these shapes:
//   - a chain of 10,000 tasks of the top level, each needing the one before: a plan with no
//     sub-owner and no part, for which the rules of parts build no waits at all;
//   - a chain of 9,999 parts of one task, siblings each needing the one before, whose waits close
//     no cycle, so the rules search no wait for them;
//   - two nestings of 4,999 parts under one task, each part a part of the one before, each part of
//     the second needing the part of the first at its depth: each such need but the first is a need
//     of a part of another task, named at the top of the first nesting;
//   - a nesting of 9,994 parts under one task, the deepest needing each of its 4 siblings, each
//     sibling needing a task of the top level that needs the nesting's task
//     (siblingsOfADeepPart): each sibling's need is refused with the whole nesting, and each need
//     of the deepest part waits for its start, but the task it is a part of holds the sibling it
//     needs, so the rules search no wait above that task;
//   - 9,998 parts of one task, each needing one task of the top level that needs their task
//     (partsNeedingOneTask): each part's need closes a cycle of waits through their task's end, so
//     the plan is one component of waits holding 9,998 refused needs. A 1 MiB document holds 9,809
//     such parts as Dispatch writes their blocks; the row takes this file's size.
//
// Each stays within partsCheckBound of the thread's CPU time, with its refusals as written. The
// faults are a breadth-first search of the waits from every need, quadratic on a chain; a walk up
// the whole nesting from each block or from each need, cubic on a nesting; a search of the waits
// from a need's end to the end of each task above its task in turn, which tests whether that task
// holds the need only after its search, quadratic in the depth for each need of the deepest part;
// and a search of a need's component for each need that lies in it, quadratic in the parts that
// need one task. The controls are needReasons searching the waits of every need across the whole
// plan, with no test that its two moments lie in one component of the waits, quadratic on the
// chain of parts; and needReasons searching a need's component for each need in it, under which
// the parts that need one task spent over a minute. The bound catches those searches at this size;
// it proves no bound of time in general, and the check's bound is waits.needReasons'.
func TestEachShapeOfALongPlanIsCheckedInNearLinearTime(t *testing.T) {
	nesting, nested := nestingBlocks(costOfShapeSize)
	deep, deepWant := siblingsOfADeepPart(costOfShapeSize, deepSiblings)
	needingOne, neededOnce := partsNeedingOneTask(costOfShapeSize)
	for _, tc := range []struct {
		name   string
		blocks []Block
		want   []Refusal
	}{
		{name: "a chain of tasks", blocks: chainBlocks(costOfShapeSize, false)},
		{name: "a chain of parts", blocks: chainBlocks(costOfShapeSize, true)},
		{name: "a nesting of parts", blocks: nesting, want: nested},
		{name: "the siblings of a deep part", blocks: deep, want: deepWant},
		{name: "parts that need one task that needs their task", blocks: needingOne, want: neededOnce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			before := threadCPU(t)
			p, err := FromBlocks("plan-md", planDocument, 1, tc.blocks)
			if err != nil {
				t.Fatalf("FromBlocks(%s, %d blocks): %v", tc.name, len(tc.blocks), err)
			}
			refusals := Validate(p, builtin)
			spent := threadCPU(t) - before
			if len(p.Tasks) != len(tc.blocks) {
				t.Fatalf("FromBlocks(%s) read %d tasks of %d blocks, want each block a task", tc.name, len(p.Tasks), len(tc.blocks))
			}
			if !reflect.DeepEqual(refusals, tc.want) {
				t.Fatalf("Validate(%s) gave %s", tc.name, firstDifference(refusals, tc.want))
			}
			if spent > partsCheckBound {
				t.Fatalf("FromBlocks and Validate(%s) spent %v of CPU, want at most %v", tc.name, spent, partsCheckBound)
			}
			t.Logf("FromBlocks and Validate(%s, %d blocks) spent %v of CPU", tc.name, len(tc.blocks), spent)
		})
	}
}

// A plan whose tasks name no sub-owner and are no part gives the rules of parts nothing to refuse,
// so Validate builds none of their waits for it: no index of the nesting (newWaits) and no
// components of the waits (waits.needReasons). register_plan runs Validate on every plan before
// Supported refuses a sub-owner or a part, so each plan this release takes is such a plan. The
// waits of a chain of 10,000 tasks of the top level hold each task, the index of its nesting and
// the components of each pass, about nine in ten of the objects a check that builds them
// allocates, so Validate allocates fewer than half the objects on the chain that it allocates on
// the same chain whose first task names a sub-owner, for which it does build them.
//
// The count of allocations, not the CPU time, tells the two apart: the waits of this chain cost
// some 20 ms of CPU, which the thread's clock here reads in steps of 10 ms. The fault is a check
// that builds the waits for every plan; the control is partRefusals with no test of the plan's
// sub-owners and parts, under which the two counts are about equal.
func TestAPlanWithNoSubOwnerAndNoPartBuildsNoWaits(t *testing.T) {
	blocks := chainBlocks(costOfShapeSize, false)
	owned := slices.Clone(blocks)
	owned[0] = partBlock("t00000", "", "owner", "architect")
	plans := make([]Plan, 2)
	for i, of := range [][]Block{blocks, owned} {
		p, err := FromBlocks("plan-md", planDocument, 1, of)
		if err != nil {
			t.Fatalf("FromBlocks(a chain of %d tasks): %v", len(of), err)
		}
		if got := Validate(p, builtin); got != nil {
			t.Fatalf("Validate(a chain of %d tasks) = %+v, want none", len(of), got)
		}
		plans[i] = p
	}
	plain := testing.AllocsPerRun(1, func() { Validate(plans[0], builtin) })
	withSubOwner := testing.AllocsPerRun(1, func() { Validate(plans[1], builtin) })
	if 2*plain > withSubOwner {
		t.Fatalf("Validate allocated %.0f objects on a chain of %d tasks with no sub-owner and no part, and %.0f on it with one sub-owner: "+
			"want fewer than half, since only a sub-owner or a part builds the waits", plain, costOfShapeSize, withSubOwner)
	}
	t.Logf("Validate allocated %.0f objects on the chain with no sub-owner and no part, and %.0f on it with one sub-owner", plain, withSubOwner)
}

// firstDifference says where got first differs from want, for a failure whose reasons name a whole
// nesting and are too long to print: the first refusal that differs, by its index and task, and the
// text of each reason around the first byte where the two differ.
func firstDifference(got, want []Refusal) string {
	for i := range min(len(got), len(want)) {
		if got[i] == want[i] {
			continue
		}
		if got[i].Task != want[i].Task {
			return fmt.Sprintf("refusal %d of task %q, want one of task %q", i, got[i].Task, want[i].Task)
		}
		at := 0
		for at < len(got[i].Reason) && at < len(want[i].Reason) && got[i].Reason[at] == want[i].Reason[at] {
			at++
		}
		around := func(reason string) string { return reason[max(0, at-80):min(len(reason), at+80)] }
		return fmt.Sprintf("refusal %d of task %s, whose reason differs at byte %d: %q, want %q", i, got[i].Task, at, around(got[i].Reason), around(want[i].Reason))
	}
	return fmt.Sprintf("%d refusals, want %d", len(got), len(want))
}
