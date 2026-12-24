/** @stack stub
 *  The Plan tab's own drawing of a plan and its review: what the page renders from one fixed
 *  answer, so it runs against a recording (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer").
 */
import { expect } from "@playwright/test";

import { createIssue, createIssueArtifact, createPlanReview, createProject } from "./api";
import { stubbed } from "./stub/stub-test";

const spec = `:::requirement{#r1}
Every issue page shows a Plan tab.
:::

:::requirement{#r2}
The Plan tab shows the plan review's approval.
:::
`;

const test = stubbed(async () => {
  await createProject({ key: "PLN", name: "Planning" });
  const issue = await createIssue({ project: "PLN", spec, title: "Plan tab" });
  const plan = await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is built.

:::plan_task{#t0 serves="dispatch://${issue.key}/spec#b-r1"}
Add the routes.
:::

:::plan_task{#t1 serves="dispatch://${issue.key}/spec#b-r2" needs="dispatch://${issue.key}/artifact/plan-md#b-t0"}
Draw the panel.
:::
`,
    name: "plan.md",
  });
  expect(plan.artifact.slug).toBe("plan-md");
  await createPlanReview(plan.artifact.id, 1);
  return { issue: issue.key };
});

// SLOW(>=2s): 2.0 s on replay - one load of the Plan tab, which opens the plan's live document
test("the Plan tab shows each plan task with the requirements it serves and the tasks it needs, and the plan review's approval", async ({
  page,
  scene,
}, testInfo) => {
  await page.goto(`/issues/${scene.issue}/plan`);
  await expect(page.getByTestId("plan-tab")).toBeVisible();

  await expect(page.getByTestId("plan-approval")).toContainText("Approved by plan review v1");

  const tasks = page.getByTestId("plan-task");
  await expect(tasks).toHaveCount(2);

  const routes = tasks.nth(0);
  await expect(routes).toContainText("Add the routes.");
  await expect(
    routes.getByTestId("plan-task-serves").getByRole("link", {
      name: "Every issue page shows a Plan tab.",
    })
  ).toHaveAttribute("href", `/issues/${scene.issue}/spec#b-r1`);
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
