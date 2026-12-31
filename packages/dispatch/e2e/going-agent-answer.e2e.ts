/** @stack real The bar searches a real Dispatch. The card rows supply fixed answer frames at the
 *  HTTP boundary; the panel rows run the server's agent with the stand-in models. */
import { createIssue, createProject, patchIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { CARD_ASKED, cardReply, panel, startedRuns, writerCalls } from "./going-agent-helpers";
import { bar, box, needsStandIns, openBar } from "./going-plan-helpers";
import { modKey } from "./keyboard-palette";
import { sql } from "./psql";
import { searchable } from "./search";
import { expect, type Page, test } from "./test";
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
