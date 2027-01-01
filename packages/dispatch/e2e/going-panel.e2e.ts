/** @stack real The pages and the sign-in are the real Dispatch; the going run, its answer and the
 *  capability are fixed at the HTTP boundary, so these rows measure the panel at the side. */
import type { GoingPlan } from "@legion/contracts/dispatch-api-v2";
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { panel } from "./going-agent-helpers";
import { bar, box, openBar, storedRun } from "./going-plan-helpers";
import { modKey } from "./keyboard-palette";
import { expect, type Page, test } from "./test";

const RUN = "run-at-the-side";

async function fixedCapability(page: Page): Promise<void> {
  await page.route("**/api/v1/going/capability", (route) =>
    route.fulfill({
      json: {
        answer: { configured: true, kind: "anthropic", model: "fixture" },
        can_answer: true,
        can_change: true,
        decision: { configured: true },
        model_configured: true,
      },
    })
  );
}

async function fixedRun(page: Page, answer: string, issues: readonly string[]): Promise<string[]> {
  const asked: string[] = [];
  await fixedCapability(page);
  await page.route("**/api/v2/going-runs", async (route) => {
    const body = route.request().postDataJSON() as { words?: string };
    asked.push(body.words ?? "");
    await route.fulfill({
      status: 201,
      json: storedRun({ id: RUN, issues: [...issues], words: body.words ?? "" }),
    });
  });
  await page.route(`**/api/v2/going-runs/${RUN}/events*`, (route) =>
    route.fulfill({
      headers: { "cache-control": "no-store", "content-type": "text/event-stream" },
      body:
        `id: 1\nevent: reply\ndata: ${JSON.stringify({ text: answer })}\n\n` +
        `id: 2\nevent: end\ndata: ${JSON.stringify({ reason: "", state: "done" })}\n\n`,
    })
  );
  await page.route(`**/api/v2/going-runs/${RUN}`, (route) =>
    route.fulfill({
      json: storedRun({
        finished_at: new Date().toISOString(),
        id: RUN,
        issues: [...issues],
        state: "done",
        words: asked.at(-1) ?? "",
      }),
    })
  );
  return asked;
}

async function askInTheBar(page: Page, words: string): Promise<void> {
  await openBar(page);
  await box(page).fill(words);
  await expect(
    bar(page).getByRole("option", { name: /^Ask: /u }),
    "the Ask row for a question"
  ).toBeVisible();
  await page.keyboard.press("Enter");
}

test("the bar's Ask opens the conversation at the side, and the page beside it stays usable", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar log" })).key;
  const asked = await fixedRun(page, `Two are open: ${quasar} and the hull survey.`, [quasar]);
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Quasar log/u })).toBeVisible();

  await askInTheBar(page, "what is open in Core");
  await expect(bar(page), "the bar after Enter on Ask").toBeHidden();
  await expect(panel(page), "the conversation at the side").toBeVisible();
  await expect(panel(page).getByTestId("plan-run")).toContainText("Two are open");
  expect(asked, "the question the panel ran once").toEqual(["what is open in Core"]);

  const page_box = panel(page).getByRole("textbox", { name: "Ask the command bar" });
  await expect(page_box, "the box of the panel").toBeVisible();
  const column = page.getByRole("main");
  await expect(column, "the page beside the conversation").toBeVisible();
  await column.getByRole("link", { name: /Quasar log/u }).click();
  await expect(page, "the page the link opened").toHaveURL(new RegExp(`${quasar}`, "u"));
  await expect(panel(page), "the conversation after the page moved").toBeVisible();
  await expect(panel(page).getByTestId("plan-run")).toContainText("Two are open");
});

test("a link in the answer opens its item in the page, and the conversation stays", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar log" })).key;
  await fixedRun(
    page,
    `Three are open in Core, and two of them wait for a reviewer.\n\n` +
      `| Issue | State | Priority |\n| --- | --- | --- |\n` +
      `| ${quasar} | In review | P1 |\n\n${quasar} is the oldest of the three.`,
    [quasar]
  );
  await page.goto("/projects/CORE/issues");
  await askInTheBar(page, "what is open in Core");
  await expect(panel(page).getByTestId("plan-run")).toContainText("Three are open");
  await expect(panel(page).getByRole("table"), "a table in the answer").toBeVisible();

  const link = panel(page)
    .getByRole("link", { name: new RegExp(quasar, "u") })
    .first();
  await expect(link, "the link to the item the answer used").toBeVisible();
  await link.click();
  await expect(page, "the page the answer's link opened").toHaveURL(new RegExp(quasar, "u"));
  await expect(panel(page), "the conversation after its link was followed").toBeVisible();
});

for (const height of [520, 900]) {
  test(`the docked conversation stays in the window while the page beside it scrolls to its end, ${height} px high`, async ({
    page,
  }) => {
    await page.setViewportSize({ height, width: 1440 });
    await createProject({ key: "CORE", name: "Core" });
    const watches = Array.from(
      { length: 60 },
      (_, at) => `Watch ${at + 1}: the ferry kept its lamps lit.`
    );
    const quasar = (
      await createIssue({ project: "CORE", spec: watches.join("\n\n"), title: "Quasar log" })
    ).key;
    await fixedRun(page, `${quasar} is open.`, [quasar]);
    await page.goto(`/issues/${quasar}`);
    await expect(page.getByText(watches.at(-1) ?? ""), "the end of the long spec").toBeAttached();
    await askInTheBar(page, "what is open in Core");
    const side = panel(page);
    await expect(side.getByTestId("plan-run")).toContainText(`${quasar} is open`);
    await expect(side, "the docked conversation").toHaveAttribute("data-width", "side");

    const column = await page.getByRole("main").boundingBox();
    expect(column, "the page beside the conversation").not.toBeNull();
    await page.mouse.move((column?.x ?? 0) + 40, Math.round(height / 2));
    await expect
      .poll(
        async () => {
          await page.mouse.wheel(0, 2000);
          return page.evaluate(
            () => window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1
          );
        },
        { message: "the wheel scrolled the page to its end" }
      )
      .toBe(true);
    expect(await page.evaluate(() => window.scrollY), "the page scrolled").toBeGreaterThan(200);

    await expect(
      side.getByRole("heading", { level: 2 }).first(),
      "the panel's title"
    ).toBeInViewport();
    await expect(
      side.getByRole("button", { name: "Close the panel" }),
      "the panel's header"
    ).toBeInViewport();
    await expect(
      side.getByRole("textbox", { name: "Ask the command bar" }),
      "the panel's box"
    ).toBeInViewport();
    await expect(side.getByTestId("plan-run"), "the answer").toBeInViewport({ ratio: 0.5 });
  });
}

async function fixedChange(page: Page, issue: string): Promise<string[]> {
  const asked: string[] = [];
  const plan: GoingPlan = {
    mode: "ask",
    plan: 1,
    rows: [
      {
        after: { priority: 1 },
        arguments: { body: { priority: 1 }, method: "PATCH", path: `/api/v2/issues/${issue}` },
        before: { priority: null, priority_from: null, resolved_priority: null },
        class: "field",
        editable: ["priority"],
        fields: ["priority"],
        issue,
        item: issue,
        needs: [],
        row: 0,
        state: "waiting",
        tool: "dispatch",
        undoable: true,
      },
    ],
    run: RUN,
    state: "waiting",
    summary: "The plan sets the priority.",
    titles: { [issue]: "Quasar log" },
    version: "v1",
  };
  await fixedCapability(page);
  const body = (words: string) =>
    storedRun({ id: RUN, issues: [issue], line: "do", plan, state: "waiting", words });
  await page.route("**/api/v2/going-runs", async (route) => {
    const sent = route.request().postDataJSON() as { words?: string };
    asked.push(sent.words ?? "");
    await route.fulfill({ status: 201, json: body(sent.words ?? "") });
  });
  await page.route(`**/api/v2/going-runs/${RUN}/events*`, (route) =>
    route.fulfill({
      headers: { "cache-control": "no-store", "content-type": "text/event-stream" },
      body: `id: 1\nevent: plan\ndata: ${JSON.stringify({ plan: 1, state: "waiting" })}\n\n`,
    })
  );
  await page.route(`**/api/v2/going-runs/${RUN}`, (route) =>
    route.fulfill({ json: body(asked.at(-1) ?? "") })
  );
  return asked;
}

async function planInTheBar(page: Page, words: string): Promise<void> {
  await setDecisions({ picks: {}, yes: ["op:priority"] });
  await openBar(page);
  await box(page).fill(words);
  await expect(bar(page).getByRole("option").first(), "the Do row for a change").toHaveId(
    "search-option-do"
  );
  await page.keyboard.press("Enter");
  await expect(
    bar(page).getByRole("region", { name: "Plan" }),
    "the plan the bar drew"
  ).toBeVisible();
}

test("a control widens the conversation over the page and another docks it back, and the page under it is never unmounted", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar log" })).key;
  await fixedRun(page, "Two are open.", [quasar]);
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Quasar log/u })).toBeVisible();
  const column = page.getByRole("main");
  await column.evaluate((node) => Reflect.set(node, "markedBefore", "the page nobody unmounted"));

  await askInTheBar(page, "what is open in Core");
  await expect(panel(page)).toHaveAttribute("data-width", "side");
  const viewport = page.viewportSize();
  const docked = await panel(page).boundingBox();
  expect(docked?.width ?? 0, "the docked panel beside the page").toBeLessThan(
    (viewport?.width ?? 0) / 2
  );

  const navigation = await page.getByRole("complementary", { name: "Navigation" }).boundingBox();
  await panel(page).getByRole("button", { name: "Widen to the whole page" }).click();
  await expect(panel(page)).toHaveAttribute("data-width", "wide");
  const over = await panel(page).boundingBox();
  expect(over?.x ?? 0, "the widened panel starts where the navigation ends").toBeGreaterThanOrEqual(
    (navigation?.x ?? 0) + (navigation?.width ?? 0) - 1
  );
  expect(
    (over?.x ?? 0) + (over?.width ?? 0),
    "the widened panel reaches the edge of the page"
  ).toBeGreaterThanOrEqual((viewport?.width ?? 0) - 1);
  await expect(column, "the page under the widened panel, still mounted").toHaveCount(1);
  await expect(column, "the page under the widened panel, out of reach").toHaveAttribute(
    "inert",
    ""
  );

  await panel(page).getByRole("button", { name: "Dock at the side" }).click();
  await expect(panel(page)).toHaveAttribute("data-width", "side");
  await expect(column, "the page after the panel docked again").not.toHaveAttribute("inert", "");
  expect(
    await column.evaluate((node) => Reflect.get(node, "markedBefore")),
    "the very page element that stood there before the panel widened"
  ).toBe("the page nobody unmounted");
});

test("Keep at the side moves the bar's open plan to the panel, and starts no second run", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar log" })).key;
  const asked = await fixedChange(page, quasar);
  await page.goto("/projects/CORE/issues");
  await planInTheBar(page, `set ${quasar} to P1`);
  await bar(page).getByRole("button", { name: "Keep at the side" }).click();
  await expect(bar(page), "the bar after Keep at the side").toBeHidden();
  await expect(panel(page), "the conversation at the side").toBeVisible();
  await expect(
    panel(page).getByRole("region", { name: "Plan" }),
    "the plan the panel took over"
  ).toBeVisible();
  expect(asked, "the one run the bar started").toEqual([`set ${quasar} to P1`]);
});

test("the key for Keep at the side moves the bar's open plan to the panel @firefox", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar log" })).key;
  const asked = await fixedChange(page, quasar);
  await page.goto("/projects/CORE/issues");
  await planInTheBar(page, `set ${quasar} to P1`);
  await page.keyboard.press(`${await modKey(page)}+Shift+KeyK`);
  await expect(bar(page), "the bar after the key").toBeHidden();
  await expect(panel(page), "the conversation the key moved to the side").toBeVisible();
  await expect(
    panel(page).getByRole("region", { name: "Plan" }),
    "the plan the key handed over"
  ).toBeVisible();
  expect(asked, "the one run the bar started").toEqual([`set ${quasar} to P1`]);
});

test("on a phone the conversation covers the page and closes back to it @phone-only", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar log" })).key;
  await fixedRun(page, "Two are open.", [quasar]);
  await page.goto("/projects/CORE/issues");
  await askInTheBar(page, "what is open in Core");
  await expect(panel(page), "the conversation on a phone").toBeVisible();
  await expect(panel(page).getByTestId("plan-run")).toContainText("Two are open");
  const shown = await panel(page).boundingBox();
  const viewport = page.viewportSize();
  expect(
    [shown?.x ?? -1, shown?.y ?? -1],
    "the panel from the top left corner of the phone"
  ).toEqual([0, 0]);
  expect(shown?.width ?? 0, "the panel over the width of the phone").toBeGreaterThanOrEqual(
    (viewport?.width ?? 0) - 1
  );
  expect(shown?.height ?? 0, "the panel over the height of the phone").toBeGreaterThanOrEqual(
    (viewport?.height ?? 0) - 1
  );
  await panel(page).getByRole("button", { name: "Close the panel" }).click();
  await expect(panel(page), "the phone's page after Close").toBeHidden();
  await expect(page.getByRole("link", { name: /Quasar log/u })).toBeVisible();
});
