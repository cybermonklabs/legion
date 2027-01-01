/** @stack real The command bar on a real Dispatch: the level and the approval mode chosen in the bar
 *  go with the run, and a run stopped at its level's step limit offers Continue at the level
 *  chosen when it is pressed. The rows answer the run's own routes at the HTTP boundary. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { pressOnceTheShellListens } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { expect, type Locator, type Page, test } from "./test";

const FIRST = "5b0e7c35-3f49-4b1c-9e3b-0c2f1d7a9e11";
const NEXT = "8d41a2f0-77c3-4e5a-b1d9-2a6f0c3e4b52";
const STEP_STOP =
  "CALL_BUDGET: this run made the 80 model calls a deep run may; Continue starts a follow-up";

function run(id: string, words: string, shape: Record<string, unknown>): Record<string, unknown> {
  return {
    continues: null,
    conversation: "conversation-1",
    created_at: new Date().toISOString(),
    finished_at: null,
    first_step_at: null,
    first_text_at: null,
    id,
    issues: [],
    level: "standard",
    line: "do",
    mode: "ask",
    state: "working",
    stop_reason: null,
    undoable: false,
    used: { calls: 0, tokens: 0, working_ms: 0 },
    words,
    ...shape,
  };
}

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

async function answerRuns(page: Page, words: string): Promise<Record<string, unknown>[]> {
  const sent: Record<string, unknown>[] = [];
  await page.route("**/api/v2/going-runs", async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    const body = route.request().postDataJSON() as Record<string, unknown>;
    sent.push(body);
    const id = sent.length === 1 ? FIRST : NEXT;
    return route.fulfill({
      json: run(id, words, { level: body.level, mode: body.mode ?? "ask" }),
      status: 201,
    });
  });
  await page.route(`**/api/v2/going-runs/${FIRST}`, (route) =>
    route.fulfill({
      json: run(FIRST, words, {
        finished_at: new Date().toISOString(),
        level: "deep",
        mode: "auto_review",
        state: "stopped",
        stop_reason: STEP_STOP,
        used: { calls: 80, tokens: 410000, working_ms: 180000 },
      }),
    })
  );
  await page.route(`**/api/v2/going-runs/${FIRST}/events`, (route) =>
    route.fulfill({
      body: `id: 1\nevent: end\ndata: ${JSON.stringify({ offers: ["continue"], reason: STEP_STOP, state: "stopped" })}\n\n`,
      contentType: "text/event-stream",
    })
  );
  await page.route(`**/api/v2/going-runs/${NEXT}`, (route) =>
    route.fulfill({ json: run(NEXT, words, { continues: FIRST, level: "fast" }) })
  );
  await page.route(`**/api/v2/going-runs/${NEXT}/events`, (route) =>
    route.fulfill({ body: "", contentType: "text/event-stream" })
  );
  await page.route("**/api/v2/going-runs/*/state", (route) =>
    route.fulfill({
      json: run(NEXT, words, { state: "stopped", stop_reason: "STOPPED: its person stopped it" }),
    })
  );
  return sent;
}

test("the level and Approvals chosen in the bar go with the run, and Continue after a step limit carries on at the level chosen then", async ({
  page,
}) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the bar offers changes only where the server has a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  const words = `set ${hull} to P1`;
  await setDecisions({ picks: {}, yes: ["op:priority"] });
  const sent = await answerRuns(page, words);

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating survey/u })).toBeVisible();
  await pressOnceTheShellListens(page, `${await modKey(page)}+k`);
  await expect(bar(page), "the bar after Ctrl+K").toBeVisible();
  const controls = bar(page).getByTestId("run-controls");
  await expect(controls).toContainText("Approvals: Ask");
  const level = controls.getByRole("button", { name: /^Level: /u });
  await expect(level).toHaveText("Level: Standard");
  await bar(page).screenshot({ path: test.info().outputPath("run-controls.png") });

  const chooseLevel = async (name: string) => {
    await level.click();
    const levels = page.getByRole("dialog", { name: "Level" });
    await expect(levels).toContainText("Standard: most questions");
    await levels.getByRole("radio", { name: new RegExp(`^${name}`, "u") }).click();
    await expect(level).toHaveText(`Level: ${name}`);
  };
  await chooseLevel("Deep");
  await controls.getByRole("button", { name: /Approvals/u }).click();
  const menu = page.getByRole("dialog", { name: "Approvals for this conversation" });
  await expect(menu).toContainText("Waits in both modes");
  await expect(menu).toContainText("Also waits in Auto-review");
  await page.screenshot({ path: test.info().outputPath("approvals-menu.png") });
  await menu.getByRole("radio", { name: /^Auto-review/u }).click();
  await expect(controls).toContainText("Approvals: Auto-review");

  const box = bar(page).getByRole("combobox");
  await box.fill(words);
  await expect(
    bar(page).getByRole("option").first(),
    "the Do row, once the server names the line"
  ).toHaveId("search-option-do");
  await box.press("Enter");
  await expect.poll(() => sent.length).toBe(1);
  expect(sent[0]).toEqual(expect.objectContaining({ level: "deep", mode: "auto_review", words }));

  const plan = bar(page).getByTestId("plan-run");
  const end = plan.locator("[data-plan-end]");
  await expect(end).toContainText("Stopped at Deep's step limit");
  await bar(page).screenshot({ path: test.info().outputPath("step-limit-stop.png") });

  await chooseLevel("Fast");
  await end.getByRole("button", { name: "Continue" }).click();
  await expect.poll(() => sent.length).toBe(2);
  expect(sent[1]).toEqual(
    expect.objectContaining({ continues: FIRST, level: "fast", mode: "auto_review" })
  );
});
