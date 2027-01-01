/** @stack real The bar searches a real Dispatch. The card rows supply fixed answer frames at the
 *  HTTP boundary; the panel rows run the server's agent with the stand-in models. */
import { createIssue, createProject, patchIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { releaseModelCalls, setModelRules } from "./fake-model-helpers";
import {
  CARD_ASKED,
  cardReply,
  familyOf,
  NOT_WORDS,
  openedSteps,
  panel,
  startedRuns,
  writerCalls,
} from "./going-agent-helpers";
import { bar, box, needsStandIns, openBar } from "./going-plan-helpers";
import { modKey } from "./keyboard-palette";
import { sql } from "./psql";
import { searchable } from "./search";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

async function toPanel(page: Page, words: string, how: "Open in panel" | "Enter on Ask") {
  await openBar(page);
  await box(page).fill(words);
  if (how === "Open in panel") {
    const card = bar(page).getByTestId("going-answer");
    await expect(card, "the card's answer").toHaveAttribute("data-state", "ended", {
      timeout: 8000,
    });
    await card.getByRole("button", { name: "Open in panel" }).click();
  } else {
    await expect(bar(page).getByRole("option").first(), "the Ask row on top").toHaveId(
      "search-option-ask"
    );
    await expect(
      bar(page).locator("#search-option-ask"),
      "the Ask row chosen for Enter"
    ).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("Enter");
  }
  await expect(bar(page), `the bar after ${how}`).toBeHidden();
  await expect(panel(page), "the conversation at the side").toBeVisible();
}

for (const how of ["Open in panel", "Enter on Ask"] as const) {
  test(`${how} starts one run in the panel, whose steps show while it works and whose long answer links what it read and ends whole`, async ({
    page,
  }) => {
    needsStandIns();
    await createProject({ key: "CORE", name: "Core" });
    const quasar = (await createIssue({ project: "CORE", title: "Quasar sightings log" })).key;
    const words = "quasar sightings";
    await searchable(words, "issue", quasar);
    await setDecisions({ picks: {}, yes: ["asks"] });
    await setModelRules([
      { contains: CARD_ASKED, reply: { text: cardReply("The log holds the sightings.") } },
      {
        contains: `Question: ${words}\n`,
        reply: {
          held: true,
          text: `${"The quasar log is ready. ".repeat(24)}[${quasar}](1) holds the final entry.`,
        },
      },
    ]);
    const started = startedRuns(page);
    await page.goto("/projects/CORE/issues");
    await expect(page.getByRole("link", { name: /Quasar sightings log/u })).toBeVisible();

    await toPanel(page, words, how);
    const run = panel(page).getByTestId("plan-run");
    await expect(run, "a step of the run while it works").toContainText(
      `Searched Dispatch for “${words}”`
    );
    await expect(run, "the run before its writer answers").not.toContainText(
      "holds the final entry"
    );
    await expect
      .poll(async () => (await writerCalls(words)).length, { message: "the writer's call, held" })
      .toBe(1);
    expect(await releaseModelCalls(), "the writer's calls the row let go").toBe(1);
    const drawn = run.locator("[data-plan-answer]");
    await expect(drawn, "the end of the long answer").toHaveText(/holds the final entry\.$/u);
    expect(
      ((await drawn.textContent()) ?? "").split("The quasar log is ready.").length - 1,
      "the sentences of the long answer, none cut"
    ).toBe(24);
    await expect(
      drawn.getByRole("link", { name: new RegExp(quasar, "u") }).first(),
      "the link to the item the answer read"
    ).toBeVisible();
    await expect(bar(page), "the bar after the answer").toBeHidden();
    expect(started, "the runs the bar started").toHaveLength(1);
    expect(started[0], "the run's line and words").toMatchObject({ line: "ask", words });
    expect(await writerCalls(words), "the writer's calls for the answer").toHaveLength(1);
  });
}

test("a chart of issues closed each week draws the server's counts, not the number the writer wrote", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const closed: string[] = [];
  for (const title of ["Hull plating survey", "Sextant calibration", "Mast varnish"]) {
    const { key } = await createIssue({ project: "CORE", title });
    await patchIssue(key, { status: "done" });
    closed.push(key);
  }
  await sql(
    `update issues set created_at = created_at - interval '20 days',
       closed_at = closed_at - interval '14 days' where key = '${closed[2]}'`
  );
  await createIssue({ project: "CORE", title: "Rigging inspection" });
  const words = "chart the issues closed each week";
  await setDecisions({
    picks: { group: "closed_week", shape: "chart", span: "none", status: "done", when: "closed" },
    yes: ["asks", "chart"],
  });
  await setModelRules([
    { contains: CARD_ASKED, reply: { text: cardReply("Issues were closed this week.") } },
    { contains: `Question: ${words}\n`, reply: { text: "The chart shows 9 issues closed." } },
  ]);
  const started = startedRuns(page);
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Rigging inspection/u })).toBeVisible();

  await toPanel(page, words, "Open in panel");
  const run = panel(page).getByTestId("plan-run");
  const chart = run.locator('[data-testid="going-block"][data-kind="chart"]');
  await expect(chart, "the chart the server drew").toBeVisible();
  const marks = chart.getByTestId("going-block-chart-mark");
  await expect(marks, "the two weeks with closed issues").toHaveCount(2);
  await expect(marks.nth(0), "the server's count for the earlier week").toHaveAttribute(
    "aria-label",
    /: 1$/u
  );
  await expect(marks.nth(1), "the server's count for this week").toHaveAttribute(
    "aria-label",
    /: 2$/u
  );
  await expect(run, "the run's words after the server's check").not.toContainText("9 issues");
  expect(started, "the runs the bar started").toHaveLength(1);
});

for (const [name, text] of [
  ["brief", "The quasar log is ready."],
  ["longer", `${"The quasar log is ready. ".repeat(24)}The final entry is here.`],
] as const) {
  // SLOW(>=2s): waits for a pass of the search worker, then streams an answer above its hits.
  test(`a ${name} answer streams above the hits without opening a panel`, async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Quasar log" });
    await searchable("quasar", "issue", issue.key);
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const writes: string[] = [];
      page.on("request", (request) => {
        if (
          request.method() === "POST" &&
          new URL(request.url()).pathname === "/api/v2/going-runs"
        ) {
          writes.push(request.url());
        }
      });
      await page.route("**/api/v1/going/capability", (route) =>
        route.fulfill({
          json: {
            answer: { configured: true, kind: "anthropic", model: "fixture" },
            decision: { configured: false },
          },
        })
      );
      await page.route("**/api/v2/going-requests", (route) =>
        route.fulfill({
          status: 201,
          json: {
            id: "919ab0e4-3578-4b86-aa7d-3b7ac98459d0",
            created_at: new Date().toISOString(),
          },
        })
      );
      const resumed: (string | undefined)[] = [];
      await page.route("**/api/v2/going-requests/*/stream", (route) => {
        const after = route.request().headers()["last-event-id"];
        resumed.push(after);
        const frame = (sequence: number, part: string) =>
          `id: ${sequence}\nevent: text\ndata: ${JSON.stringify({ text: part })}\n\n`;
        const end = 'id: 3\nevent: end\ndata: {"items":0}\n\n';
        return route.fulfill({
          body:
            name === "longer"
              ? after === "1"
                ? frame(2, text.slice(20)) + end
                : frame(1, text.slice(0, 20))
              : frame(1, text) + end,
          contentType: "text/event-stream",
        });
      });
      await page.goto("/projects/CORE/issues");
      await expect(page.getByRole("link", { name: /Quasar log/u })).toBeVisible();
      await page.locator("body").focus();
      await page.keyboard.press(`${await modKey(page)}+k`);
      const bar = page.getByRole("dialog", { name: "Search" });
      const box = bar.getByRole("combobox", { name: "Search" });
      await box.fill("quasar");
      const hit = bar.locator(`[id^="search-option-issue-${issue.key}"]`);
      await expect(hit).toBeVisible();
      const card = bar.getByTestId("going-answer");
      await expect(card.getByTestId("going-answer-text")).toHaveText(text.trim(), {
        timeout: 8000,
      });
      await expect(card).toHaveAttribute("data-state", "ended");
      expect(resumed).toEqual(name === "longer" ? ["0", "1"] : ["0"]);
      const cardBox = await card.boundingBox();
      const hitBox = await hit.boundingBox();
      if (cardBox === null || hitBox === null) throw new Error("the card or the hit drew no box");
      expect(cardBox.y + cardBox.height).toBeLessThanOrEqual(hitBox.y);
      await expect(bar.locator("#search-option-line")).toHaveCount(0);
      await expect(card.getByRole("button", { name: "Open in panel" })).toBeVisible();
      await expect(page.getByTestId("going-side-panel")).toHaveCount(0);
      expect(writes).toEqual([]);
      await box.press("Enter");
      await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}$`));
      expect(writes).toEqual([]);
    } finally {
      await context.close();
    }
  });
}

async function widthsIn(what: Locator): Promise<{ narrow: number; wide: number }> {
  return what.evaluate((node) => {
    const style = getComputedStyle(node);
    const pen = document.createElement("canvas").getContext("2d");
    if (pen === null) throw new Error("the page gave no canvas to measure text on");
    pen.font = `${style.fontSize} ${style.fontFamily}`;
    return { narrow: pen.measureText("iiiiii").width, wide: pen.measureText("MMMMMM").width };
  });
}

test("the box, the answer card and the panel draw in the page's own font, and the box in no monospace face", async ({
  page,
}) => {
  needsStandIns();
  await page.setViewportSize({ height: 900, width: 1_440 });
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar sightings log" })).key;
  const words = "quasar sightings";
  await searchable(words, "issue", quasar);
  await setDecisions({ picks: {}, yes: ["asks"] });
  await setModelRules([
    { contains: CARD_ASKED, reply: { text: cardReply("The log holds the sightings.") } },
    { contains: `Question: ${words}\n`, reply: { text: "The quasar log is ready." } },
  ]);
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Quasar sightings log/u })).toBeVisible();
  const pageFont = await familyOf(page.getByRole("main"));

  await openBar(page);
  await box(page).fill(words);
  expect(await familyOf(box(page)), "the font of the box").toBe(pageFont);
  const inTheBox = await widthsIn(box(page));
  expect(inTheBox.narrow, "“iiiiii” in the box's font, against “MMMMMM”").toBeLessThan(
    inTheBox.wide
  );
  const card = bar(page).getByTestId("going-answer");
  await expect(card, "the card's answer").toHaveAttribute("data-state", "ended", {
    timeout: 8000,
  });
  expect(await familyOf(card), "the font of the answer card").toBe(pageFont);
  await card.getByRole("button", { name: "Open in panel" }).click();
  await expect(panel(page), "the conversation at the side").toBeVisible();
  expect(await familyOf(panel(page)), "the font of the panel").toBe(pageFont);
});

test("a chart of the project's issues by status draws with its answer in the panel, and its steps are words", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  for (const title of ["Hull plating survey", "Sextant calibration"]) {
    await createIssue({ project: "CORE", title });
  }
  const varnish = (await createIssue({ project: "CORE", title: "Mast varnish" })).key;
  await patchIssue(varnish, { status: "done" });
  const words = "chart the issues by status";
  await setDecisions({
    picks: { group: "status", shape: "chart", span: "none", status: "any" },
    yes: ["asks", "chart"],
  });
  await setModelRules([
    { contains: CARD_ASKED, reply: { text: cardReply("Most of the issues are still open.") } },
    { contains: `Question: ${words}\n`, reply: { text: "Most of the issues are still open." } },
  ]);
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Mast varnish/u })).toBeVisible();

  await toPanel(page, words, "Open in panel");
  const run = panel(page).getByTestId("plan-run");
  const chart = run.locator('[data-testid="going-block"][data-kind="chart"]');
  await expect(chart, "the chart in the panel's run").toBeVisible();
  const marks = chart.getByTestId("going-block-chart-mark");
  await expect
    .poll(
      async () =>
        (await marks.evaluateAll((all) => all.map((mark) => mark.getAttribute("aria-label"))))
          .map((label) => /: (\d+)$/u.exec(label ?? "")?.[1])
          .filter((count) => count !== undefined && count !== "0")
          .sort(),
      { message: "the counts of the statuses that hold issues" }
    )
    .toEqual(["1", "2"]);
  await expect(run.locator("[data-plan-answer]"), "the chart's answer").toHaveText(/\S/u);
  expect(await openedSteps(run), "the chart run's steps, in words").not.toMatch(NOT_WORDS);
});

test("a change of an issue's labels and priority asked in the panel is planned there, with its labels as chips, P3 → P2 and Approve", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ labels: ["frontend"], project: "CORE", title: "Chart tooltips" });
  const rigging = (
    await createIssue({
      labels: ["backend"],
      priority: 3,
      project: "CORE",
      title: "Rigging inspection",
    })
  ).key;
  const question = "what does the rigging need";
  await setDecisions({ picks: {}, yes: ["asks"] });
  await setModelRules([
    { contains: CARD_ASKED, reply: { text: cardReply("The rigging needs an inspection.") } },
    { contains: `Question: ${question}\n`, reply: { text: "The rigging needs an inspection." } },
  ]);
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Rigging inspection/u })).toBeVisible();
  await toPanel(page, question, "Enter on Ask");
  await expect(
    panel(page).getByTestId("plan-run").last().locator("[data-plan-answer]"),
    "the answer to the first question"
  ).toContainText("needs an inspection");

  await setDecisions({
    picks: { [`add:${rigging}`]: "frontend", [`priority:${rigging}`]: "2" },
    yes: ["op:label_add", "op:priority"],
  });
  const follow = panel(page).getByRole("textbox", { name: "Ask the command bar" });
  await follow.fill(`label ${rigging} frontend and make it P2`);
  await follow.press("Enter");
  const plan = panel(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox"), "a row for each change").toHaveCount(2);
  const priority = plan.locator("[data-plan-row]").filter({ hasText: "Priority" });
  await expect(priority, "the priority row, now and after").toContainText(/P3\s*→\s*P2/u);
  const labels = plan.locator("[data-plan-row]").filter({ hasText: "Labels" });
  await expect(labels, "the labels row's field").toContainText("Labels");
  await expect(labels, "the label it holds now").toContainText("backend");
  await expect(labels.locator('[data-plan-part-mark="added"]'), "the label to add").toContainText(
    "frontend"
  );
  for (const name of ["backend", "frontend"]) {
    const chip = labels.getByText(name, { exact: true }).first();
    expect(
      await chip.evaluate((node) => {
        const style = getComputedStyle(node);
        return {
          filled: style.backgroundColor !== "rgba(0, 0, 0, 0)",
          round: style.borderTopLeftRadius !== "0px",
        };
      }),
      `the label “${name}”, drawn as a chip`
    ).toEqual({ filled: true, round: true });
  }
  await expect(plan.getByRole("button", { name: "Approve 2 changes" })).toBeEnabled();
  expect(
    await openedSteps(panel(page).getByTestId("plan-run").last()),
    "the plan run's steps, in words"
  ).not.toMatch(NOT_WORDS);
});

test("an answer in the panel grows without taking back its words, names its item once, and its steps are words", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const title = "Quasar sightings log";
  const quasar = (await createIssue({ project: "CORE", title })).key;
  const words = "quasar sightings";
  await searchable(words, "issue", quasar);
  await setDecisions({ picks: {}, yes: ["asks"] });
  await setModelRules([
    { contains: CARD_ASKED, reply: { text: cardReply("The log holds the sightings.") } },
    {
      contains: `Question: ${words}\n`,
      reply: {
        chunkMs: 60,
        held: true,
        text: `The sightings are in [${quasar}](1). The log lists each night in turn, and it holds the final entry.`,
      },
    },
  ]);
  await page.addInitScript(() => {
    const seen: string[] = [];
    Reflect.set(window, "answerTexts", seen);
    new MutationObserver(() => {
      for (const words of document.querySelectorAll("[data-plan-words]")) {
        const copy = words.cloneNode(true) as Element;
        for (const link of copy.querySelectorAll("a")) link.remove();
        const text = (copy.textContent ?? "").replace(/\s+/gu, " ").trim();
        if (text !== "" && seen.at(-1) !== text) seen.push(text);
      }
    }).observe(document, { characterData: true, childList: true, subtree: true });
  });
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Quasar sightings log/u })).toBeVisible();

  await toPanel(page, words, "Enter on Ask");
  const run = panel(page).getByTestId("plan-run");
  const live = run.locator("[data-plan-steps]");
  await expect(live, "a step of the run while it works").toContainText("Searched Dispatch");
  expect(await live.innerText(), "the live steps, in words").not.toMatch(NOT_WORDS);
  await expect
    .poll(async () => (await writerCalls(words)).length, { message: "the writer's call, held" })
    .toBe(1);
  expect(await releaseModelCalls(), "the writer's calls the row let go").toBe(1);
  const drawn = run.locator("[data-plan-answer]");
  await expect(drawn, "the end of the answer").toHaveText(/holds the final entry\.$/u);
  await expect(
    drawn.getByRole("link", { name: new RegExp(quasar, "u") }),
    "the one link to the item the answer read"
  ).toHaveCount(1);
  expect(
    ((await drawn.textContent()) ?? "").split(title).length - 1,
    "the item's title, drawn once at most"
  ).toBeLessThanOrEqual(1);
  const texts = (await page.evaluate(() => Reflect.get(window, "answerTexts"))) as string[];
  const whole = texts.at(-1) ?? "";
  expect(texts.length, "the answer, drawn in more than one piece").toBeGreaterThan(1);
  expect(
    texts.filter((text) => !whole.startsWith(text.slice(0, Math.max(0, text.length - 20)))),
    "a drawn answer whose words a later one took back"
  ).toEqual([]);
  expect(await openedSteps(run), "the answer run's steps, in words").not.toMatch(NOT_WORDS);
});
