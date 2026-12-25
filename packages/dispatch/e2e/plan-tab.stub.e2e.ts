/** @stack stub
 *  The Plan tab's own drawing of a plan and its review: what the page renders from one fixed
 *  answer, so it runs against a recording (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer").
 */
import { expect, type Response } from "@playwright/test";

import { createIssue, createIssueArtifact, createPlanReview, createProject } from "./api";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "the Plan tab shows each plan task with the requirements it serves and the tasks it needs, and the plan review's approval",
    request: "GET /api/v1/issues/PLN-1/asks?document={uuid}&include_issue_open=1&state=all",
  },
  {
    project: "stub",
    row: "the Plan tab shows each plan task with the requirements it serves and the tasks it needs, and the plan review's approval",
    request: "GET /api/v1/issues/PLN-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "the Plan tab shows each plan task with the requirements it serves and the tasks it needs, and the plan review's approval",
    request: "GET /api/v1/me/replies?issue=PLN-1&state=unread",
  }
);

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

test.use({ abortsUnanswered });

// SLOW(>=2s): 2.0 s on replay - one load of the Plan tab, which opens the plan's live document
test("the Plan tab shows each plan task with the requirements it serves and the tasks it needs, and the plan review's approval", async ({
  page,
  scene,
}, testInfo) => {
  const pointerReads: Response[] = [];
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (
      (url.pathname === "/api/v1/references" &&
        url.searchParams.get("to")?.startsWith(`dispatch://${scene.issue}/`)) ||
      (url.pathname === "/api/v1/reference-targets" &&
        url.searchParams.getAll("ref").some((ref) => ref.startsWith(`dispatch://${scene.issue}/`)))
    ) {
      pointerReads.push(response);
    }
  });
  await page.goto(`/issues/${scene.issue}/plan`);
  await expect(page.getByTestId("plan-tab")).toBeVisible();

  await expect(page.getByTestId("plan-approval")).toContainText("Approved by plan review v1");

  const tasks = page.getByTestId("plan-task");
  await expect(tasks).toHaveCount(2);

  const routes = tasks.nth(0);
  await expect(routes.getByRole("link", { name: "Add the routes.", exact: true })).toBeVisible();
  await expect(
    routes.getByTestId("plan-task-serves").getByRole("link", {
      name: "Every issue page shows a Plan tab.",
      exact: true,
    })
  ).toHaveAttribute("href", `/issues/${scene.issue}/spec#b-r1`);
  await expect(routes.getByTestId("plan-task-needs")).toHaveText("Needsnone");

  const panel = tasks.nth(1);
  await expect(panel.getByRole("link", { name: "Draw the panel.", exact: true })).toBeVisible();
  await expect(
    panel.getByTestId("plan-task-serves").getByRole("link", {
      name: "The Plan tab shows the plan review's approval.",
      exact: true,
    })
  ).toHaveAttribute("href", `/issues/${scene.issue}/spec#b-r2`);
  await expect(
    panel.getByTestId("plan-task-needs").getByRole("link", { name: "Add the routes.", exact: true })
  ).toHaveAttribute("href", `/issues/${scene.issue}/artifacts/plan-md#b-t0`);
  const readBytes = (
    await Promise.all(pointerReads.map(async (r) => (await r.body()).length))
  ).reduce((sum, bytes) => sum + bytes, 0);
  console.log(`Plan names: ${pointerReads.length} requests, ${readBytes} decoded body bytes`);
  expect(pointerReads.map((response) => new URL(response.url()).pathname)).toEqual([
    "/api/v1/reference-targets",
  ]);
  await page.screenshot({ path: testInfo.outputPath("plan-tasks.png") });
});
