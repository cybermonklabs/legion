/** @stack stub
 *  The Plan tab's own drawing of a plan and its review: what the page renders from fixed answers
 *  - the plan, its blocks, its text and the reference graph's reads of each pointer, whose texts
 *  and trees the builders state from `texts.json` - so it runs against typed answers from the
 *  builders in `e2e/stub/answers/` (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { expect } from "@playwright/test";

import type { PlanTabScene } from "./stub/answers/states/plan-tab";
import { stubbed } from "./stub/stub-test";

const test = stubbed<PlanTabScene>();

// The row reads what the Plan tab draws from the plan the server already stored, so it runs
// against typed answers from the builders in `e2e/stub/answers/` rather than against a harness
// (packages/dispatch/e2e/stub/README.md, "The stubbed layer"); its state, with the spec and the
// plan, is `states/plan-tab.ts`.
// SLOW(>=2s): 2.0 s in the stubbed layer - one load of the Plan tab, which opens the plan's live document
// room and resolves the four references the two tasks draw (each task's own block title, both
// `serves` pointers and the one `needs` pointer) before the first assertion can read.
test("the Plan tab shows each plan task with the requirements it serves and the tasks it needs, and the plan review's approval @pr", async ({
  page,
  scene,
}, testInfo) => {
  await page.goto(`/issues/${scene.issue}/plan`);
  await expect(page.getByTestId("plan-tab")).toBeVisible();

  // A plan is approved by its plan review, never by a person, and the chip beside it says so.
  await expect(page.getByTestId("plan-approval")).toContainText("Approved by plan review v1");

  // Only the `plan_task` blocks are tasks; the plan's prose is the document's to draw.
  const tasks = page.getByTestId("plan-task");
  await expect(tasks).toHaveCount(2);

  // The tasks are listed in document order; a task is not picked out by its words, since the
  // task after it draws those same words in its `needs` row.
  const routes = tasks.nth(0);
  await expect(routes).toContainText("Add the routes.");
  await expect(
    routes.getByTestId("plan-task-serves").getByRole("link", {
      name: "Every issue page shows a Plan tab.",
    })
  ).toHaveAttribute("href", `/issues/${scene.issue}/spec#b-r1`);
  // A task nothing comes before says so rather than showing an empty row.
  await expect(routes.getByTestId("plan-task-needs")).toHaveText("Needsnone");

  const panel = tasks.nth(1);
  await expect(panel).toContainText("Draw the panel.");
  await expect(
    panel.getByTestId("plan-task-serves").getByRole("link", {
      name: "The Plan tab shows the plan review's approval.",
    })
  ).toHaveAttribute("href", `/issues/${scene.issue}/spec#b-r2`);
  await expect(
    panel.getByTestId("plan-task-needs").getByRole("link", { name: "Add the routes." })
  ).toHaveAttribute("href", `/issues/${scene.issue}/artifacts/plan-md#b-t0`);
  await page.screenshot({ path: testInfo.outputPath("plan-tasks.png") });
});
