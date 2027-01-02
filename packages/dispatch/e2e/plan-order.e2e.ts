/** @stack real today's Plan tab draws the plan's tasks and its child's as ordered steps: a need
 *  inside the child's plan, a cycle as one line, a size or No estimate, and the words of ?q= */
import type { Locator, Page } from "@playwright/test";

import { changeIssueStatus, createIssue, createIssueArtifact, createProject } from "./api";
import { expectView, viewPanel } from "./issue-views";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";

interface SeedTask {
  readonly id: string;
  readonly label: string;
  readonly needs: readonly string[];
  readonly size?: number;
}

function planText(key: string, tasks: readonly SeedTask[]): string {
  return tasks
    .map(({ id, label, needs, size }) => {
      const refs = needs
        .map((need) => (need.includes("#") ? need : `dispatch://${key}/artifact/plan-md#b-${need}`))
        .join(" ");
      const attributes = `${refs === "" ? "" : ` needs="${refs}"`}${size === undefined ? "" : ` size="${size}"`}`;
      return `:::plan_task{#${id}${attributes}}\n${label}\n:::\n`;
    })
    .join("\n");
}

async function seed(): Promise<{ readonly child: string; readonly parent: string }> {
  await createProject({ key: "PORD", name: "Plan order" });
  const parent = (await createIssue({ project: "PORD", title: "Ship the ordered plan" })).key;
  const child = (await createIssue({ parent, project: "PORD", title: "Build the child's part" }))
    .key;
  await createIssueArtifact(parent, {
    content: planText(parent, [
      { id: "t1", label: "Lay the base.", needs: ["t6"], size: 30 },
      { id: "t2", label: "Finish on the child's work.", needs: [], size: 60 },
      { id: "t3", label: "Agree the wording.", needs: ["t4"], size: 15 },
      { id: "t4", label: "Word the agreement.", needs: ["t3"], size: 15 },
      { id: "t5", label: "Write the notes.", needs: [] },
      { id: "t6", label: "Clear the ground.", needs: [], size: 90 },
    ]),
    name: "plan.md",
  });
  await createIssueArtifact(child, {
    content: planText(child, [
      { id: "c1", label: "Read the child's input.", needs: [], size: 20 },
      { id: "c2", label: "Check the child's output.", needs: ["c1"], size: 40 },
    ]),
    name: "plan.md",
  });
  await changeIssueStatus(
    child,
    { status: "in_progress" },
    { idempotencyKey: `pord-moves-${child}` }
  );
  return { child, parent };
}

function cardKeys(steps: Locator): Promise<(string | null)[]> {
  return steps
    .getByTestId("plan-task")
    .evaluateAll((cards) => cards.map((card) => card.getAttribute("data-plan-task")));
}

async function openPlan(page: Page, path: string): Promise<Locator> {
  await page.goto(path);
  await expectView(page, "Plan");
  return viewPanel(page, "Plan").getByTestId("plan-tasks");
}

// SLOW(>=2s): seeds a parent and a child with two plans, loads today's Plan tab three times.
test("the Plan tab draws the parent's and the child's tasks as ordered steps, each child step naming the child, and ?q= keeps the steps that hold its words @phone", async ({
  page,
}) => {
  const { child, parent } = await seed();
  const steps = await openPlan(page, `/issues/${parent}/plan`);
  await expect
    .poll(() => cardKeys(steps))
    .toEqual(["t6", "t1", "t2", "t3", "t4", "t5", `${child}/c1`, `${child}/c2`]);
  for (const key of [`${child}/c1`, `${child}/c2`]) {
    const named = steps.locator(`[data-plan-task="${key}"]`).getByTestId("plan-task-child");
    await expect(named).toHaveText(child);
    await expect(named).toHaveAttribute("href", `/issues/${child}/plan`);
  }
  await expect(steps.getByTestId("plan-task-child")).toHaveCount(2);
  const cycle = steps.locator("[data-plan-cycle]");
  await expect(cycle).toHaveCount(1);
  await expect(cycle.getByRole("link")).toHaveText(["Agree the wording.", "Word the agreement."]);
  await expect(steps.locator('[data-plan-task="t6"]').getByTestId("plan-task-size")).toHaveText(
    "1h30m"
  );
  await expect(steps.locator('[data-plan-task="t5"]').getByTestId("plan-task-size")).toHaveText(
    "No estimate"
  );
  await assertPageFits(page);

  const kept = await openPlan(page, `/issues/${parent}/plan?q=CHILD`);
  await expect.poll(() => cardKeys(kept)).toEqual(["t2", `${child}/c1`, `${child}/c2`]);

  await page.goto(`/issues/${parent}/plan?q=NOTHING-HOLDS-THIS`);
  await expectView(page, "Plan");
  await expect(viewPanel(page, "Plan").getByTestId("plan-no-match")).toHaveText(
    "Nothing here holds these words."
  );
  await expect(viewPanel(page, "Plan").getByTestId("plan-task")).toHaveCount(0);
});
