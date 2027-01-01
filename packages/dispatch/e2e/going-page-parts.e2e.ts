/** @stack real A waiting plan is drawn where its items are on the page: the issue list, the board,
 *  both issue pages, the Children tab and a document page, with the page's own plan bar that
 *  approves and undoes, and the chip that says how the run stands while the bar is closed. */
import { createIssue, createProject, createProjectDocument, getIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { pressOnceTheShellListens } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";

const RUN_READ = "**/api/v2/going-runs/*";

const FONT = "Dispatch Inter";

interface PlanRowFixture {
  readonly after: Record<string, unknown>;
  readonly arguments: Record<string, unknown>;
  readonly before: Record<string, unknown>;
  readonly class: string;
  readonly editable?: readonly string[];
  readonly fields: readonly string[];
  readonly issue?: string;
  readonly item: string;
  readonly needs: readonly number[];
  readonly row: number;
  readonly state: string;
  readonly tool: string;
  readonly undoable: boolean;
  readonly values?: readonly Record<string, unknown>[];
}

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

function box(page: Page): Locator {
  return bar(page).getByRole("combobox");
}

function pageBar(page: Page): Locator {
  return page.getByTestId("going-page-bar");
}

function chip(page: Page): Locator {
  return page.getByTestId("going-chip");
}

function drawnAt(page: Page, key: string): Locator {
  return page.locator(
    `[data-issue-row="${key}"] [data-testid="going-planned"], ` +
      `[data-board-card="${key}"] [data-testid="going-planned"]`
  );
}

async function openBar(page: Page): Promise<void> {
  await pressOnceTheShellListens(page, `${await modKey(page)}+k`);
  await expect(bar(page), "the bar after Ctrl+K").toBeVisible();
}

async function closeBar(page: Page): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(bar(page), "the bar after Escape").toBeHidden();
}

async function readTheRunAgain(page: Page): Promise<void> {
  const read = page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      /^\/api\/v2\/going-runs\/[^/]+$/u.test(new URL(response.url()).pathname)
  );
  await pressOnceTheShellListens(page, "/");
  await expect(bar(page), "the bar after /").toBeVisible();
  await closeBar(page);
  await read;
}

async function startPlan(page: Page, words: string, rows: number): Promise<void> {
  await openBar(page);
  await box(page).fill(words);
  const doRow = bar(page).getByRole("option").first();
  await expect(doRow, "the first row of the bar for a change").toHaveId("search-option-do");
  await page.keyboard.press("Enter");
  const plan = bar(page).getByRole("region", { name: "Plan" });
  await expect(plan.getByRole("checkbox"), "a tick for each row of the plan").toHaveCount(rows);
}

async function fontOnThePage(page: Page): Promise<{ family: string; loaded: boolean }> {
  return page.evaluate(async (family) => {
    await document.fonts.ready;
    return {
      family: getComputedStyle(document.body).fontFamily,
      loaded: document.fonts.check(`16px "${family}"`),
    };
  }, FONT);
}

async function shoot(page: Page, testInfo: TestInfo, name: string): Promise<void> {
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    const path = testInfo.outputPath(`${name}-${testInfo.project.name}-${colorScheme}.png`);
    await page.screenshot({ fullPage: true, path });
    await testInfo.attach(`${name} ${testInfo.project.name} ${colorScheme}`, {
      contentType: "image/png",
      path,
    });
  }
  await page.emulateMedia({ colorScheme: "light" });
}

async function standIn(
  page: Page,
  change: (run: Record<string, unknown>) => Record<string, unknown>
): Promise<void> {
  await page.route(RUN_READ, async (route) => {
    if (route.request().method() !== "GET") {
      await route.fallback();
      return;
    }
    const answered = await route.fetch();
    if (!answered.ok()) {
      await route.fulfill({ response: answered });
      return;
    }
    const read = (await answered.json()) as Record<string, unknown>;
    await route.fulfill({ json: change(read) });
  });
}

function planOf(run: Record<string, unknown>, rows: readonly PlanRowFixture[]): unknown {
  const plan = run.plan as Record<string, unknown> | null;
  return plan === null || plan === undefined ? plan : { ...plan, rows };
}

test("the issue list draws a waiting plan at its rows, and the page's bar lands and undoes them @phone", async ({
  page,
}, testInfo) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  const rigging = (await createIssue({ project: "CORE", title: "Rigging inspection" })).key;
  await setDecisions({
    picks: { [`priority:${hull}`]: "1", [`priority:${rigging}`]: "1" },
    yes: ["op:priority"],
  });

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Rigging inspection/u })).toBeVisible();
  await startPlan(page, `set ${hull} and ${rigging} to P1`, 2);
  await closeBar(page);

  const drawnHull = drawnAt(page, hull);
  await expect(drawnHull, "the change drawn where the hull issue stands").toContainText(
    "No priority"
  );
  await expect(drawnHull, "the new value drawn at the hull issue").toContainText("P1");
  await expect(drawnAt(page, rigging), "the change drawn at the rigging issue").toContainText("P1");
  await expect(pageBar(page), "the page's plan bar").toContainText("2 changes on 2 issues");
  await expect(page.getByTestId("going-page-bar-drawn"), "what the page says it drew").toHaveText(
    "All 2 drawn on the page; the plan card holds them too"
  );
  await expect(chip(page), "the chip while the page draws the plan").toHaveCount(0);

  const font = await fontOnThePage(page);
  expect(font.family, `the page's font family, which was ${font.family}`).toContain("Inter");
  await shoot(page, testInfo, "page-parts-review");

  const approve = pageBar(page).getByRole("button", { name: /^Approve/u });
  await expect(approve, "Approve on the page bar once the plan can be read").not.toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await approve.click();
  await expect(pageBar(page), "the page bar once the changes landed").toContainText(
    "Made 2 changes"
  );
  await expect(drawnHull, "the drawn change once the plan landed").toHaveCount(0);
  await expect
    .poll(() => getIssue(hull).then((issue) => issue.priority), {
      message: "the hull issue's priority after Approve on the page bar",
    })
    .toBe(1);
  expect(await getIssue(rigging).then((issue) => issue.priority)).toBe(1);
  await shoot(page, testInfo, "page-parts-made");

  await page.mouse.move(2, 2);
  await expect(page.locator("#ref-preview"), "a hover card over the page bar").toHaveCount(0);
  await pageBar(page).getByRole("button", { name: "Undo" }).click();
  await expect(pageBar(page), "the page bar after Undo").toContainText("Undone");
  await expect(pageBar(page), "the page bar after Undo").not.toContainText("Made 2 changes");
  await expect
    .poll(() => getIssue(hull).then((issue) => issue.priority), {
      message: "the hull issue's priority after Undo",
    })
    .toBeNull();
  await shoot(page, testInfo, "page-parts-undone");
});

test("the board and both issue pages draw the plan where the issue stands @phone", async ({
  page,
}) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  await setDecisions({ picks: { [`priority:${hull}`]: "1" }, yes: ["op:priority"] });

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating/u })).toBeVisible();
  await startPlan(page, `set ${hull} to P1`, 1);
  await closeBar(page);
  await expect(drawnAt(page, hull), "the change drawn in the list").toContainText("P1");

  await page.getByRole("button", { name: "Board" }).click();
  await expect(page.locator(`[data-board-card="${hull}"]`), "the board card").toBeVisible();
  await expect(drawnAt(page, hull), "the change drawn on the board card").toContainText("P1");

  await page.getByRole("button", { name: "List" }).click();
  await page
    .getByRole("link", { name: /Hull plating/u })
    .first()
    .click();
  await expect(page.getByRole("heading", { level: 1 })).toContainText("Hull plating survey");
  await expect(
    page.getByTestId("going-planned"),
    "the change drawn under the issue page's header"
  ).toContainText("P1");
  await expect(
    pageBar(page),
    "the page bar on the issue page that drew one of the plan's changes"
  ).toBeVisible();
});

test("the new issue page draws the plan under its header, in Dispatch's own font", async ({
  page,
}) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  await setDecisions({ picks: { [`priority:${hull}`]: "1" }, yes: ["op:priority"] });
  await page.addInitScript(() => {
    window.localStorage.setItem("dispatch.issue.page:alice", "outline");
  });

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating/u })).toBeVisible();
  await startPlan(page, `set ${hull} to P1`, 1);
  await closeBar(page);
  await page
    .getByRole("link", { name: /Hull plating/u })
    .first()
    .click();
  await expect(page.getByRole("heading", { level: 1 })).toContainText("Hull plating survey");
  await expect(
    page.locator("html[data-issue-page-drawn]"),
    "the new issue page, which the reader chose"
  ).toHaveCount(1);
  await expect(
    page.getByTestId("going-planned"),
    "the change drawn on the new issue page"
  ).toContainText("P1");

  await expect
    .poll(async () => (await fontOnThePage(page)).loaded, {
      message: "Dispatch's own font loaded on the new issue page",
    })
    .toBe(true);
  const font = await fontOnThePage(page);
  expect(
    font.family,
    `Dispatch's own font on the new issue page, where the page's family was ${font.family}`
  ).toContain(FONT);
});

test("the Children tab and a document page draw the plan's rows that belong to them", async ({
  page,
}) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  const made = await createProjectDocument("CORE", {
    content: "# The sextant rota\n\nThe rota is on Monday.\n",
    name: "The sextant rota",
  });
  const rota = made.artifact.id;
  const rotaOps = [
    { find: "The rota is on Monday.", op: "replace", with: "The rota moves to Tuesday." },
  ];
  await setDecisions({ picks: { [`priority:${hull}`]: "1" }, yes: ["op:priority"] });

  await standIn(page, (run) => ({
    ...run,
    plan: planOf(run, [
      {
        after: { parent: hull, title: "Parse the footnotes" },
        arguments: {
          body: { parent: hull, project: "CORE", title: "Parse the footnotes" },
          method: "POST",
          path: "/api/v2/issues",
        },
        before: {},
        class: "create_plain",
        editable: ["title"],
        fields: ["issue"],
        item: "CORE",
        needs: [],
        row: 0,
        state: "waiting",
        tool: "dispatch",
        undoable: true,
      },
      {
        after: { ops: rotaOps, summary: "The rota moves to Tuesday." },
        arguments: {
          body: { ops: rotaOps, summary: "The rota moves to Tuesday." },
          method: "POST",
          path: `/api/v2/artifacts/${rota}/edits`,
        },
        before: {},
        class: "call",
        editable: ["summary"],
        fields: ["ops", "summary"],
        item: `/api/v2/artifacts/${rota}/edits`,
        needs: [],
        row: 1,
        state: "waiting",
        tool: "dispatch",
        undoable: true,
        values: [
          {
            editable: false,
            in: "path",
            label: "document",
            name: "id",
            shown: "The sextant rota",
            type: "string",
            value: rota,
          },
          { editable: false, in: "body", label: "change", name: "ops", value: rotaOps },
          {
            editable: true,
            in: "body",
            name: "summary",
            type: "string",
            value: "The rota moves to Tuesday.",
          },
        ],
      },
    ]),
  }));

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating/u })).toBeVisible();
  await startPlan(page, `set ${hull} to P1`, 2);
  await closeBar(page);
  await expect(
    page.getByTestId("going-planned-project"),
    "a new issue with no parent stands above the project's list"
  ).toHaveCount(0);

  await page
    .getByRole("link", { name: /Hull plating/u })
    .first()
    .click();
  await expect(page.getByRole("heading", { level: 1 })).toContainText("Hull plating survey");
  await expect(
    page.getByTestId("going-planned-new"),
    "the issue page leaves its new children to the Children tab"
  ).toHaveCount(0);
  await page.getByRole("tab", { name: /Children/u }).click();
  await expect(
    page.getByTestId("going-planned-new"),
    "the new child drawn on the Children tab"
  ).toContainText("Parse the footnotes");

  await page.getByRole("link", { name: "CORE Core" }).first().click();
  await page.getByRole("tab", { name: /Documents/u }).click();
  await page
    .getByRole("link", { name: /The sextant rota/u })
    .first()
    .click();
  await expect(page.getByTestId("artifact-header")).toBeVisible();
  const drawnDocument = page.getByTestId("going-planned-document");
  await expect(drawnDocument, "the document's change drawn on its page").toContainText(
    "The sextant rota"
  );
  await expect(drawnDocument, "what the change does to the document").toContainText(
    "The rota moves to Tuesday."
  );
  const oldWords = drawnDocument.getByText("The rota is on Monday.");
  await expect(oldWords, "the old words before the change is opened").toBeHidden();
  await drawnDocument.getByText("Show the change: 1 line out, 1 line in").click();
  await expect(oldWords, "the old words of the document's change").toBeVisible();
});

test("a chip on a page that draws no row says how the run stands, and opens it", async ({
  page,
}) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  await setDecisions({ picks: { [`priority:${hull}`]: "1" }, yes: ["op:priority"] });

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating/u })).toBeVisible();
  await startPlan(page, `set ${hull} to P1`, 1);
  await closeBar(page);
  await expect(pageBar(page), "the page that drew the plan").toBeVisible();

  await page.getByRole("link", { name: "Agents" }).first().click();
  await expect(page.getByRole("heading", { level: 1 })).toContainText("Agents");
  await expect(
    pageBar(page),
    "a page that draws none of the plan leaves the whole plan to the bar"
  ).toHaveCount(0);

  for (const [state, word] of [
    ["working", "Working"],
    ["review", "Needs you"],
    ["done", "Done"],
    ["failed", "Failed"],
    ["stopped", "Stopped"],
  ] as const) {
    await standIn(page, (run) => {
      const plan = run.plan as Record<string, unknown> | null;
      if (state === "working") return { ...run, plan: null, state: "working" };
      if (state === "review") return { ...run, state: "working" };
      return {
        ...run,
        plan: plan === null ? plan : { ...plan, state: "done" },
        state,
      };
    });
    await readTheRunAgain(page);
    await expect(chip(page), `the chip for a run that is ${state}`).toHaveAttribute(
      "data-state",
      state === "review" ? "approval" : state
    );
    await expect(
      page.getByTestId("going-chip-text"),
      `the chip's words for ${state}`
    ).toContainText(word);
    await page.unroute(RUN_READ);
  }

  await standIn(page, (run) => {
    const plan = run.plan as Record<string, unknown> | null;
    return { ...run, plan: plan === null ? plan : { ...plan, state: "done" }, state: "stopped" };
  });
  await readTheRunAgain(page);
  await expect(page.getByTestId("going-chip-hide"), "× on a run that ended").toBeVisible();
  await page.getByTestId("going-chip-hide").click();
  await expect(chip(page), "the chip after ×").toHaveCount(0);
  await page.unroute(RUN_READ);

  await startPlan(page, `set ${hull} to P1`, 1);
  await closeBar(page);
  await expect(chip(page), "the chip for the second run").toHaveAttribute("data-state", "approval");
  await chip(page).getByTestId("going-chip-open").click();
  await expect(bar(page), "the bar the chip opened").toBeVisible();
  await expect(bar(page).getByTestId("plan-run"), "the run the chip opened").toBeVisible();
});
