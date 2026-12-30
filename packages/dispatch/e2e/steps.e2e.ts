/** @stack real the attempt is the server's count of the daemon's writes, and a start written twice
 *  keeps the server's first */
import { readFileSync } from "node:fs";

import { createIssue, createIssueArtifact, createProject, putStep } from "./api";
import { putPlan } from "./issue-page-m";
import { navigateInApp } from "./sends";
import { expect, type Page, test } from "./test";

const runDay = new Date(Date.now() + 86_400_000).toISOString().slice(0, 10);
const at = (time: string) => `${runDay}T${time}:00Z`;
const planCorpus = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus/requirements-tasks-and-checks.md",
    import.meta.url
  ),
  "utf8"
);

// SLOW(>=2s): four writes of three runs through the daemon's route, two issues' tabs read, and one
test("Plan opens only the addressed task and lists each run of its steps @phone", async ({
  page,
}, testInfo) => {
  await createProject({ key: "LEG", name: "Legion" });
  const issue = await createIssue({ project: "LEG", title: "Records its steps" });
  const never = await createIssue({ project: "LEG", title: "Never ran in Legion" });
  const { artifact } = await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  await putPlan(
    issue.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps: ["planner", "implementer", "tester", "reviewer"] },
    ],
    artifact.id
  );
  const identity = (role: string, step: number, type: string) => ({
    agent: `legion-leg-${issue.key.toLowerCase()}-${role}`,
    generation: 1,
    kind: "step" as const,
    role,
    step,
    task: "t2",
    type,
  });
  const implementer = identity("implementer", 2, "implementation");
  const reviewer = identity("reviewer", 4, "review");

  await putStep(issue.key, crypto.randomUUID(), {
    ...implementer,
    ended_at: at("09:40"),
    model: "anthropic/claude-opus-5",
    result: "passed",
    started_at: at("09:00"),
  });
  const review = crypto.randomUUID();
  await putStep(issue.key, review, {
    ...reviewer,
    answers: [
      { calls: 41, model: "openai/gpt-6.1-sol" },
      { calls: 3, model: "anthropic/claude-opus-5" },
    ],
    ended_at: at("10:30"),
    model: "openai/gpt-6.1-sol",
    result: "failed",
    returned_to: 2,
    set_model: "openai/gpt-6.1-sol",
    started_at: at("10:00"),
  });
  await putStep(issue.key, review, { ...reviewer, started_at: at("10:01") });
  await putStep(issue.key, crypto.randomUUID(), { ...implementer, started_at: at("10:31") });

  await page.goto(`/issues/${issue.key}/plan`);
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const task = plan.locator('[data-plan-task="t2"]');
  const docs = plan.locator('[data-plan-task="t1"]');
  await expect(task).toContainText("Sort the drawn asks by urgency");
  await expect(docs).toContainText("Read the issue's open asks");
  await expect(page.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
  await expect(task.getByRole("table")).toBeHidden();
  const disclosure = task.getByText("Steps and runs", { exact: true });
  await disclosure.evaluate((element) => element.scrollIntoView({ block: "end" }));
  await disclosure.click();
  await expect(task.getByRole("list", { name: "Planned steps of task t2" })).toContainText(
    "4 reviewer failed"
  );
  const table = task.getByRole("table", { name: "Steps of task t2" });
  const rows = table.locator("tbody tr");
  await expect(rows).toHaveCount(3);
  await expect(rows.first().getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  await expect(rows.nth(0)).toContainText("implementer");
  await expect(rows.nth(0)).toContainText("anthropic/claude-opus-5");
  await expect(rows.nth(1).getByRole("cell").nth(8)).toHaveText("failed, returned to step 2");
  await expect(rows.nth(1).locator("time").first()).toHaveAttribute("datetime", at("10:00"));
  await expect(rows.nth(2).getByRole("cell").nth(5)).toHaveText("2");
  await expect(rows.nth(2).getByRole("cell").nth(8)).toHaveText("running");
  await expect(rows.nth(1).getByRole("cell").nth(9)).toHaveText("openai/gpt-6.1-sol");
  await expect(rows.nth(1).getByRole("cell").nth(10)).toHaveText(
    "openai/gpt-6.1-sol=41(93%),anthropic/claude-opus-5=3(7%)"
  );
  await expect(rows.nth(0).getByRole("cell").nth(9)).toHaveText("—");
  await expect(rows.nth(0).getByRole("cell").nth(10)).toHaveText("unknown");
  await expect(rows.nth(2).getByRole("cell").nth(10)).toHaveText("running");
  const answeredBy = rows.nth(1).getByRole("cell").nth(10);
  await answeredBy.scrollIntoViewIfNeeded();
  await expect(answeredBy).toBeInViewport({ ratio: 1 });
  await page.screenshot({
    fullPage: true,
    path: testInfo.outputPath("plan-task-runs.png"),
  });

  await page.goto(`/issues/${issue.key}/steps?task=t2#runs`);
  await expect(page.getByRole("tab", { name: "Plan", selected: true })).toBeVisible();
  await expect(page.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
  await expect(task.getByRole("table", { name: "Steps of task t2" })).toBeVisible();
  await expect(task.getByText("Steps and runs", { exact: true })).toBeInViewport();
  await expect(docs.locator("details")).not.toHaveAttribute("open", "");
  await expect(page).toHaveURL(`/issues/${issue.key}/plan?task=t2#runs`);

  const otherRuns = plan.getByText("Other task runs", { exact: true });
  const other = plan.locator("details").filter({
    has: page.getByText("Other task runs", { exact: true }),
  });
  const otherEmpty = other.getByRole("region", { name: "Other task runs empty state" });
  await otherRuns.click();
  await expect(otherEmpty).toBeVisible();
  await expect(other.getByRole("table")).toHaveCount(0);
  await expect(task.getByRole("table", { name: "Steps of task t2" })).toBeVisible();

  let historyUnavailable = true;
  await page.route(`**/api/v1/issues/${issue.key}/steps`, (route) =>
    historyUnavailable
      ? route.fulfill({
          status: 503,
          json: { code: "UNAVAILABLE", error: "history unavailable" },
        })
      : route.fallback()
  );
  await page.goto(`/issues/${issue.key}/steps?task=old-task`);
  await expect(page).toHaveURL(/\/plan\?task=old-task$/);
  const failure = plan.getByRole("alert").filter({ hasText: "history unavailable" });
  await expect(failure).toBeVisible();
  historyUnavailable = false;
  await failure.getByRole("button", { name: "Retry" }).click();
  await expect(failure).toHaveCount(0);
  await expect(otherEmpty).toBeVisible();
  await expect(other.getByRole("table")).toHaveCount(0);

  historyUnavailable = true;
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(failure).toBeVisible();
  historyUnavailable = false;
  await failure.getByRole("button", { name: "Retry" }).click();
  await expect(failure).toHaveCount(0);
  await expect(table).toBeVisible();
  await expect(docs.locator("details")).not.toHaveAttribute("open", "");

  await page.goto(`/issues/${never.key}/steps`);
  await expect(otherEmpty).toBeVisible();
  await expect(other.getByRole("table")).toHaveCount(0);
});

async function manyRequirements(project: string, tasks: readonly string[]) {
  await createProject({ key: project, name: "Many requirements" });
  const issue = await createIssue({ project, title: "Every task serves them all" });
  const served = Array.from({ length: 14 }, (_, index) => `r${index + 1}`);
  const serves = served.map((id) => `dispatch://${issue.key}/artifact/plan-md#b-${id}`).join(" ");
  const { artifact } = await createIssueArtifact(issue.key, {
    content: [
      ...served.map(
        (id) =>
          `:::requirement{#${id}}\nRequirement ${id} keeps what the reader opened inside the window of a phone.\n:::`
      ),
      ...tasks.map(
        (id) => `:::plan_task{#${id} serves="${serves}"}\nMeet every requirement, part ${id}.\n:::`
      ),
    ].join("\n\n"),
    name: "plan.md",
  });
  await putPlan(
    issue.key,
    tasks.map((id) => ({ id, needs: [], steps: ["implementer"] })),
    artifact.id
  );
  await putStep(issue.key, crypto.randomUUID(), {
    agent: `legion-many-${issue.key.toLowerCase()}-implementer`,
    ended_at: at("09:40"),
    generation: 1,
    kind: "step",
    result: "passed",
    role: "implementer",
    started_at: at("09:00"),
    step: 1,
    task: "t1",
    type: "implementation",
  });
  return issue;
}

function taskCard(page: Page, id: string) {
  const card = page.getByRole("tabpanel", { name: "Plan" }).locator(`[data-plan-task="${id}"]`);
  const runs = card.getByText("Steps and runs", { exact: true });
  return {
    fromTheTop: () => runs.evaluate((element) => Math.round(element.getBoundingClientRect().top)),
    runs,
    serves: card.getByTestId("plan-task-serves"),
    table: card.getByRole("table", { name: `Steps of task ${id}` }),
  };
}

// SLOW(>=2s): Opens the runs of one task by hand and then by its address.
test("a task that serves many requirements shows its runs when they open @phone", async ({
  page,
}) => {
  await page.setViewportSize({ height: 664, width: 390 });
  const issue = await manyRequirements("MANY", ["t1", "t2"]);
  const task = taskCard(page, "t1");
  const landed = async () => {
    await expect(task.table).toBeVisible();
    await expect(task.serves).toContainText("Requirement r14 keeps");
    await expect.poll(task.fromTheTop).toBe(16);
  };
  await page.goto(`/issues/${issue.key}/plan`);
  await task.runs.click();
  await landed();
  await page.goto(`/issues/${issue.key}/plan?task=t1`);
  await landed();
});

// SLOW(>=2s): Seeds a plan of four tasks and holds the read of its names.
test("the runs that a reader opens keep the page from the task that the address names", async ({
  page,
}) => {
  await page.setViewportSize({ height: 400, width: 1280 });
  const issue = await manyRequirements("PRESS", ["t1", "t2", "t3", "t4"]);
  const addressed = taskCard(page, "t1");
  const pressed = taskCard(page, "t2");
  const read = Promise.withResolvers<void>();
  await page.route("**/api/v1/reference-targets?*", async (route) => {
    await read.promise;
    await route.continue();
  });
  await page.goto(`/issues/${issue.key}/plan?task=t1`);
  await expect(addressed.table).toBeVisible();
  await pressed.runs.click();
  await expect.poll(pressed.fromTheTop).toBe(16);
  read.resolve();
  await expect(addressed.serves).toContainText("Requirement r14 keeps");
  await expect(pressed.runs).toBeInViewport();

  await addressed.runs.click();
  await expect(addressed.table).toHaveCount(0);
  await addressed.runs.click();
  await expect(addressed.table).toBeVisible();
  await expect.poll(addressed.fromTheTop).toBe(16);
});

async function historicalTask(steps = ["reviewer"]) {
  await createProject({ key: "HIST", name: "Historical runs" });
  const issue = await createIssue({ project: "HIST", title: "A task left the current Plan" });
  const { artifact } = await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  await putPlan(issue.key, [{ id: "old-task", needs: [], steps: ["implementer"] }]);
  const run = {
    agent: `legion-hist-${issue.key.toLowerCase()}-implementer`,
    generation: 1,
    kind: "step" as const,
    result: "passed" as const,
    role: "implementer",
    step: 1,
    type: "implementation",
  };
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: "2026-11-16T09:40:00Z",
    started_at: "2026-11-16T09:00:00Z",
    task: "old-task",
  });
  await putPlan(
    issue.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps },
    ],
    artifact.id
  );
  return { issue, run };
}

async function holdPlanText(page: Page) {
  const text = Promise.withResolvers<void>();
  let reads = 0;
  await page.route("**/api/v1/artifacts/*/text", async (route) => {
    reads += 1;
    await text.promise;
    await route.continue();
  });
  return { reads: () => reads, release: text.resolve };
}

// SLOW(>=2s): Opens both generations of a Plan and waits for the historical document.
test("a saved Steps link opens a historical task instead of the newest run @phone", async ({
  page,
}) => {
  const { issue, run } = await historicalTask();
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const old = plan.getByRole("table", { name: "Steps of task old-task" });
  const current = plan.getByRole("table", { name: "Steps of task t1" });
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(old).toBeVisible();
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: at("10:50"),
    started_at: at("10:45"),
    task: "t1",
  });
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(current).toBeVisible();
  await expect(old).toBeHidden();

  const text = await holdPlanText(page);
  try {
    await page.goto(`/issues/${issue.key}/steps?task=old-task`);
    await expect(old).toBeVisible();
    await expect.poll(text.reads).toBeGreaterThan(0);
  } finally {
    text.release();
  }
  await expect(page).toHaveURL(/\/plan\?task=old-task$/);
  await expect(page.getByRole("tab", { name: "Plan", selected: true })).toBeVisible();
  await expect(plan.locator('[data-plan-task="old-task"]')).toHaveCount(0);
  await expect(plan.getByText("Other task runs", { exact: true })).toBeVisible();
  await expect(old).toBeVisible();
  await expect(old.locator("tbody tr")).toHaveCount(1);
  await expect(old.locator("tbody tr")).toContainText("passed");
  await expect(old.locator("time").first()).toHaveAttribute("datetime", "2026-11-16T09:00:00Z");
  const history = plan.locator("details[open]").filter({
    has: page.locator("summary").filter({ hasText: /^Other task runs$/ }),
  });
  const saved = history.getByRole("table", { name: "Steps of task old-task" });
  const editor = plan.getByRole("article", { name: "Document", exact: true });
  await expect(editor).toContainText("No answered ask is drawn");
  await expect(saved.locator("tbody tr").getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  await expect(current).toBeHidden();
  await expect(plan.locator("[data-plan-task] details[open]")).toHaveCount(0);
});

for (const action of ["scrolls away", "goes Back to Plan"]) {
  // SLOW(>=2s): Hold the document until the saved run opens and the reader leaves it.
  test(`a late Plan document keeps the reader's place after the reader ${action} @phone`, async ({
    page,
  }) => {
    const { issue } = await historicalTask();
    const width = page.viewportSize()?.width ?? 1280;
    await page.setViewportSize({ width, height: 480 });
    const plan = page.getByRole("tabpanel", { name: "Plan" });
    const title = page.getByRole("heading", { name: issue.title, exact: true });
    const old = plan.getByRole("table", { name: "Steps of task old-task" });
    const text = await holdPlanText(page);
    try {
      await page.goto(`/issues/${issue.key}/plan`);
      await expect.poll(text.reads).toBeGreaterThan(0);
      await expect(title).toBeInViewport();
      if (action === "goes Back to Plan") {
        // Browser restoration could put the title back after an unwanted scroll.
        await page.evaluate(() => {
          history.scrollRestoration = "manual";
        });
      }
      await navigateInApp(page, `/issues/${issue.key}/plan?task=old-task`);
      await expect(old).toBeInViewport();
      await expect(title).not.toBeInViewport();
      await page.mouse.move(width / 2, 300);
      await page.mouse.wheel(0, -2000);
      await expect(title).toBeInViewport();
      if (action === "goes Back to Plan") {
        await page.goBack();
        await expect(page).toHaveURL(/\/plan$/);
        await expect(old).toBeVisible();
        await expect.soft(title, "Back scrolled to the unaddressed disclosure").toBeInViewport();
      } else {
        await expect(page).toHaveURL(/\/plan\?task=old-task$/);
      }
    } finally {
      text.release();
    }
    const editor = plan.getByRole("article", { name: "Document", exact: true });
    await expect(editor).toContainText("No answered ask is drawn");
    await expect(old).toBeVisible();
    await expect(title, "the late document scrolled away from the title").toBeInViewport();
    await expect(old).not.toBeInViewport();
  });
}

async function delayedCurrentSteps(page: Page, action: "back" | "scroll" | "stay") {
  // Wrap the planned steps so the first row needs the final scroll even on a phone.
  const { issue, run } = await historicalTask(
    action === "stay" ? ["reviewer", "implementer", "tester", "reviewer", "merger"] : undefined
  );
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: at("10:50"),
    role: "reviewer",
    started_at: at("10:45"),
    task: "t2",
    type: "review",
  });
  const steps = Promise.withResolvers<void>();
  let reads = 0;
  await page.route(`**/api/v1/issues/${issue.key}/steps`, async (route) => {
    reads += 1;
    await steps.promise;
    await route.continue();
  });
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const task = plan.locator('[data-plan-task="t2"]');
  const loading = task.getByText("Loading steps…", { exact: true });
  const title = page.getByRole("heading", { name: issue.title, exact: true });
  const edit = page.getByRole("button", { name: "Edit title", exact: true });
  try {
    await page.goto(`/issues/${issue.key}/plan`);
    const editor = plan.getByRole("article", { name: "Document", exact: true });
    await expect(editor).toContainText("No answered ask is drawn");
    await expect(title).toBeInViewport({ ratio: 1 });
    await page.evaluate(() => {
      history.scrollRestoration = "manual";
    });
    await navigateInApp(page, `/issues/${issue.key}/plan?task=t2`);
    await expect(page).toHaveURL(/\/plan\?task=t2$/);
    await expect.poll(() => reads).toBeGreaterThan(0);
    await expect(loading).toBeVisible();
    await expect(task.getByText("Steps and runs", { exact: true })).toBeInViewport();
    await expect(title).not.toBeInViewport();
    if (action === "back") {
      await page.goBack();
      await expect(page).toHaveURL(/\/plan$/);
      await expect(loading).toBeVisible();
    }
    if (action !== "stay") {
      await page.mouse.move((page.viewportSize()?.width ?? 1280) / 2, 300);
      await page.mouse.wheel(0, -5000);
      await expect(title).toBeInViewport({ ratio: 1 });
      await edit.focus();
      await page.keyboard.press("Tab");
      await expect(edit).not.toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await expect(edit).toBeFocused();
      await expect(loading).toBeVisible();
    }
  } finally {
    steps.resolve();
  }
  const table = task.getByRole("table", { name: "Steps of task t2" });
  await expect(table).toContainText("reviewer");
  await expect(page).toHaveURL(action === "back" ? /\/plan$/ : /\/plan\?task=t2$/);
  if (action === "stay") {
    await expect(table.locator("tbody tr").getByRole("cell").first()).toBeInViewport({ ratio: 1 });
    await expect(title).not.toBeInViewport();
    return;
  }
  await expect(edit).toBeFocused();
  await expect(title, "late Steps moved the reader away from the title").toBeInViewport({
    ratio: 1,
  });
  await expect(table).not.toBeInViewport();
}

// SLOW(>=2s): Wait for the Plan document and hold the current task's Steps across browser Back.
test("Back to Plan keeps the title in view when the current task's steps arrive @phone", async ({
  page,
}) => {
  await delayedCurrentSteps(page, "back");
});

// SLOW(>=2s): Hold the current task's Steps while the reader scrolls back to the title.
test("Late Steps keep the title in view when the reader scrolls away from t2 @phone", async ({
  page,
}) => {
  await delayedCurrentSteps(page, "scroll");
});

// SLOW(>=2s): Load the whole document before revealing the current task's delayed run.
test("Late Steps reveal the first cell when the reader stays on t2 @phone", async ({ page }) => {
  await delayedCurrentSteps(page, "stay");
});
