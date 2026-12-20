import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { z } from "zod";
import { planRefusal, storedPlanRefusal } from "./plan-refusal";
import type { StoredText } from "./plan-tasks";
import { PLAN_REFUSAL_CAUSES, PlanRefusalCause } from "./scored-runs-contracts";

/** The rig's table of plans, each with the cause for which plan.FromBlocks refuses it whole or
 * null (packages/contracts/fixtures/whole-plan-refusals.json), which the daemon's
 * TestFromBlocksHoldsTheRigsPlanRefusals holds FromBlocks to. */
const table = z
  .strictObject({
    description: z.string(),
    document: z.string(),
    plans: z.array(
      z.strictObject({
        name: z.string(),
        blocks: z.array(
          z.strictObject({
            id: z.string(),
            type: z.string(),
            steps: z.string().optional(),
            parent: z.string().optional(),
          })
        ),
        refused: PlanRefusalCause.nullable(),
      })
    ),
  })
  .parse(
    JSON.parse(
      readFileSync(
        new URL("../../../contracts/fixtures/whole-plan-refusals.json", import.meta.url),
        "utf8"
      )
    )
  );

// Catches: a copy of FromBlocks that, on a plan of the table, refuses what FromBlocks takes, takes
// what it refuses, or names another cause than the first FromBlocks meets: Go's white space, Go's
// percent decoding, a pin, a parent of another document, a role block, a block of another type,
// a word that joins two roles with `+`, which FromBlocks parses (plan.Supported, not FromBlocks,
// refuses the join at registration), or the order of the checks read otherwise than FromBlocks
// reads them. Each cause has plans of the table with it undone, which FromBlocks takes, as the
// controls.
for (const plan of table.plans) {
  test(`the rig's copy of FromBlocks reads ${plan.name} as FromBlocks does`, () => {
    expect(planRefusal(plan.blocks, table.document, plan.name, true) ?? null).toBe(plan.refused);
  });
}

// Catches: a cause of FromBlocks the table holds no plan of, which nothing would hold the copy of
// to FromBlocks.
test("the table refuses a plan for each cause FromBlocks refuses one for", () => {
  expect(new Set(table.plans.flatMap((plan) => plan.refused ?? []))).toEqual(
    new Set(PLAN_REFUSAL_CAUSES)
  );
});

/** A stored state of DEMO-21's plan.md holding `tasks`, its reference `reference`. */
const stored = (reference: string | null, tasks: StoredText["planTasks"]): StoredText => ({
  artifact: "art-plan",
  issue: "DEMO-21",
  name: "plan.md",
  reference,
  markdown: "# Plan\n",
  planTasks: tasks,
});

// Catches: a stored plan whose document's reference the record lacks read as if a parent named
// no block of it (or as if it did), which guesses whether the plan's parents make a cycle; or a
// plan refused for lack of a reference it does not need. A parent that is no single `dispatch://`
// reference is unreadable whatever the document, and a task with no parent needs none; the same
// plans with the reference are the controls.
test("a stored plan whose reference the record lacks is refused by name where a parent needs it, and read where none does", () => {
  const task = (id: string, parent: string | null) => ({
    id,
    steps: "implementer",
    parent,
    body: "The task.",
  });
  const reference = "dispatch://DEMO-21/artifact/plan-md";
  const cycle = [task("a", `${reference}#b-b`), task("b", `${reference}#b-a`)];
  expect(() => storedPlanRefusal(stored(null, cycle), false)).toThrow(
    `DEMO-21's plan.md (art-plan) names no reference of its document, so whether task a's parent "${reference}#b-b" names a block of it`
  );
  expect(storedPlanRefusal(stored(reference, cycle), false)).toBe("parent-cycle");
  expect(storedPlanRefusal(stored(null, [task("a", null), task("b", "#b-a")]), false)).toBe(
    "unreadable-parent"
  );
  expect(storedPlanRefusal(stored(null, [task("a", null)]), false)).toBeUndefined();
});

// The same canonical grammar decides role credit and whole-plan refusal, including keyed parts.
for (const [steps, accepted] of [
  ["implementer tester+reviewer", true],
  ["implementer:builder tester:checks+reviewer:review", true],
  ["implementer+reviewer", true],
  ["implementer tester++reviewer", false],
  ["implementer +reviewer", false],
  ["implementer reviewer+", false],
  ["implementer tester+reviewer:", false],
  ["implementer tester+reviewer:bad_key", false],
  ["implementer tester:two:keys+reviewer", false],
  ["implementer tester+Reviewer", false],
  ["implementer tester+reviewer Bad", false],
] as const) {
  test(`joined grammar ${accepted ? "takes" : "refuses"} the whole plan with ${steps}`, () => {
    const plan = stored(null, [{ id: "a", steps, parent: null, body: "Build it." }]);
    expect(storedPlanRefusal(plan, true)).toBe(accepted ? undefined : "malformed-steps");
    expect(storedPlanRefusal(plan, false)).toBe("malformed-steps");
  });
}
