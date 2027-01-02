/** @stack real every row opens a row of the command bar in a new page with Ctrl or Cmd: an
 *  index hit, a project and a recent page, and reads that the first page and the bar stay */
import type { BrowserContext, Locator, Page } from "@playwright/test";

import { createIssue, createProject, createProjectDocument } from "./api";
import { bar, box, openBar } from "./going-plan-helpers";
import { expect, test } from "./test";

const WIDE = { height: 900, width: 1440 };

const KEYS = ["Control+Enter", "Meta+Enter"] as const;

const MODIFIERS = ["Control", "Meta"] as const;

async function newPageAt(context: BrowserContext, act: () => Promise<unknown>): Promise<Page> {
  const [opened] = await Promise.all([context.waitForEvent("page"), act()]);
  await opened.waitForLoadState("domcontentloaded");
  return opened;
}

async function openProject(page: Page, key: string): Promise<void> {
  await page.goto(`/projects/${key}`);
  await expect(page, `k-new-tab: /projects/${key} lands on one of its tabs`).toHaveURL(
    new RegExp(`/projects/${key}/[a-z-]+$`)
  );
}

async function opensInNewPage(
  context: BrowserContext,
  page: Page,
  act: () => Promise<unknown>,
  address: RegExp,
  step: string
): Promise<void> {
  const before = page.url();
  const size = await page.evaluate(() => [window.outerWidth, window.outerHeight] as const);
  const opened = await test.step(step, () => newPageAt(context, act));
  const at = new URL(opened.url());
  expect(`${at.pathname}${at.search}`, `${step}: the new page's address`).toMatch(address);
  await opened.close();
  await page.setViewportSize(page.viewportSize() ?? WIDE);
  await page.waitForFunction(
    ([width, height]) => window.outerWidth === width && window.outerHeight === height,
    size
  );
  expect(page.url(), `${step}: the first page keeps its address`).toBe(before);
  await expect(bar(page), `${step}: the bar stays open`).toBeVisible();
  await expect(box(page), `${step}: the focus stays in the bar's box`).toBeFocused();
}

async function highlight(page: Page, row: Locator, step: string): Promise<string> {
  const id = (await row.getAttribute("id")) ?? "";
  await expect
    .poll(
      async () => {
        if ((await box(page).getAttribute("aria-activedescendant")) === id) return true;
        await box(page).press("ArrowDown");
        return (await box(page).getAttribute("aria-activedescendant")) === id;
      },
      { message: step }
    )
    .toBe(true);
  return id;
}

async function everyGesture(
  context: BrowserContext,
  page: Page,
  row: Locator,
  address: RegExp,
  what: string
): Promise<void> {
  const id = await highlight(page, row, `k-new-tab: the arrows highlight ${what}`);
  const words = await box(page).inputValue();
  for (const keys of KEYS) {
    await opensInNewPage(
      context,
      page,
      () => box(page).press(keys),
      address,
      `k-new-tab: ${keys} on ${what}`
    );
    await expect(box(page), `k-new-tab: after ${keys} the bar keeps its words`).toHaveValue(words);
    await expect(box(page), `k-new-tab: after ${keys} the bar keeps its highlight`).toHaveAttribute(
      "aria-activedescendant",
      id
    );
  }
  for (const modifier of MODIFIERS) {
    await opensInNewPage(
      context,
      page,
      () => row.click({ modifiers: [modifier] }),
      address,
      `k-new-tab: a ${modifier}+click on ${what}`
    );
    await expect(
      box(page),
      `k-new-tab: after a ${modifier}+click the bar keeps its words`
    ).toHaveValue(words);
    await expect(
      row,
      `k-new-tab: after a ${modifier}+click the bar keeps its highlight`
    ).toHaveAttribute("aria-selected", "true");
  }
}

test("k-new-tab: in the command bar Ctrl+Enter on an issue's hit and a Ctrl+click on a document's hit open it in a new page, and the first page and the bar stay as they were", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen.\n",
    name: "Runbook",
  });
  await page.setViewportSize(WIDE);
  await openProject(page, "CORE");
  await openBar(page);

  await box(page).fill(issue.key);
  const issueHit = bar(page).locator(`[id="search-option-issue-${issue.key}"]`);
  await expect(issueHit, "k-new-tab: the bar lists the issue").toBeVisible();
  const issueId = await highlight(page, issueHit, "k-new-tab: the issue's hit is highlighted");
  for (const keys of KEYS) {
    await opensInNewPage(
      context,
      page,
      () => box(page).press(keys),
      new RegExp(`^/issues/${issue.key}$`),
      `k-new-tab: ${keys} on the issue's hit`
    );
    await expect(box(page), `k-new-tab: after ${keys} the bar keeps its words`).toHaveValue(
      issue.key
    );
    await expect(box(page), `k-new-tab: after ${keys} the bar keeps its highlight`).toHaveAttribute(
      "aria-activedescendant",
      issueId
    );
  }

  await box(page).fill("reseed");
  const documentHit = bar(page).getByRole("option", { name: /^doc / });
  await expect(documentHit, "k-new-tab: the bar lists the document").toBeVisible();
  for (const modifier of MODIFIERS) {
    await opensInNewPage(
      context,
      page,
      () => documentHit.click({ modifiers: [modifier] }),
      new RegExp(`^/projects/CORE/documents/${runbook.artifact.slug}\\?q=reseed$`),
      `k-new-tab: a ${modifier}+click on the document's hit`
    );
    await expect(
      box(page),
      `k-new-tab: after a ${modifier}+click the bar keeps its words`
    ).toHaveValue("reseed");
  }
});

test("k-new-tab: in the command bar Ctrl+Enter, Cmd+Enter, a Ctrl+click and a Cmd+click on a project open it in a new page, and the first page and the bar stay as they were", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "LEDG", name: "Ledger" });
  await page.setViewportSize(WIDE);
  await openProject(page, "CORE");
  await openBar(page);
  await box(page).fill("Ledger");
  const project = bar(page).locator('[id="search-option-project-LEDG"]');
  await expect(project, "k-new-tab: the bar lists the project").toBeVisible();
  await everyGesture(context, page, project, /^\/projects\/LEDG(\/|$)/, "the project");
});

test("k-new-tab: in the command bar Ctrl+Enter, Cmd+Enter, a Ctrl+click and a Cmd+click on a recent page open it in a new page, and the first page and the bar stay as they were", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  await page.setViewportSize(WIDE);
  await page.goto(`/issues/${issue.key}`);
  await expect(page.getByRole("heading", { name: /Ledger rollout/ }).first()).toBeVisible();
  await openProject(page, "CORE");
  await openBar(page);
  await expect(box(page)).toHaveValue("");
  const recent = bar(page)
    .getByRole("group", { name: "Recent" })
    .getByRole("option", { name: new RegExp(issue.key) });
  await expect(recent, "k-new-tab: the bar lists the issue as a recent page").toBeVisible();
  await everyGesture(context, page, recent, new RegExp(`^/issues/${issue.key}$`), "a recent page");
});

test("k-new-tab: in the command bar Shift or Alt with Ctrl+Enter on a hit opens no new page and leaves the first page and the bar as they were", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ledger rollout" });
  await page.setViewportSize(WIDE);
  await openProject(page, "CORE");
  const before = page.url();
  await openBar(page);
  await box(page).fill(issue.key);
  const issueHit = bar(page).locator(`[id="search-option-issue-${issue.key}"]`);
  await expect(issueHit).toBeVisible();
  await highlight(page, issueHit, "k-new-tab: the issue's hit is highlighted");
  const opened: Page[] = [];
  context.on("page", (one) => opened.push(one));
  await box(page).press("Shift+Control+Enter");
  await box(page).press("Alt+Control+Enter");
  await expect(box(page), "k-new-tab: Shift or Alt adds no line to the box").toHaveValue(issue.key);
  await opensInNewPage(
    context,
    page,
    () => box(page).press("Control+Enter"),
    new RegExp(`^/issues/${issue.key}$`),
    "k-new-tab: Ctrl+Enter after them on the issue's hit"
  );
  expect(opened.length, "k-new-tab: only the plain Ctrl+Enter opened a page").toBe(1);
  expect(page.url(), "k-new-tab: the first page keeps its address").toBe(before);
});

test("k-new-tab: in the command bar a held Ctrl+Enter on a hit opens one new page, and reports the hit as opened as Enter does", async ({
  context,
  page,
}) => {
  await createProject({ key: "HELD", name: "Held" });
  const issue = await createIssue({ project: "HELD", title: "Bilge pump" });
  await page.setViewportSize(WIDE);
  await openProject(page, "HELD");
  await openBar(page);
  const reports: unknown[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (
      request.method() === "POST" &&
      /^\/api\/v2\/search-records\/[^/]+\/opened-hits$/u.test(path)
    ) {
      reports.push(request.postDataJSON());
    }
  });
  const pages: Page[] = [];
  context.on("page", (opened) => pages.push(opened));

  await box(page).fill(issue.key);
  const hit = bar(page).locator(`[id="search-option-issue-${issue.key}"]`);
  await expect(hit, "k-new-tab: the bar lists the issue").toBeVisible();
  await highlight(page, hit, "k-new-tab: the issue's hit is highlighted");
  await page.keyboard.down("Control");
  for (let press = 0; press < 4; press += 1) await page.keyboard.down("Enter");
  await page.keyboard.up("Enter");
  await page.keyboard.up("Control");
  await expect
    .poll(() => pages.length, { message: "k-new-tab: the pages a held Ctrl+Enter opened" })
    .toBe(1);
  await expect
    .poll(() => reports.length, {
      message: "k-new-tab: the reports of the hit opened in a new page",
    })
    .toBe(1);
  await page.waitForTimeout(1_000);
  expect(pages, "k-new-tab: the pages a held Ctrl+Enter opened, a second later").toHaveLength(1);
  for (const opened of pages) await opened.close();

  await box(page).press("Enter");
  await expect(page, "k-new-tab: the page Enter opened").toHaveURL(
    new RegExp(`/issues/${issue.key}$`, "u")
  );
  await expect
    .poll(() => reports.length, { message: "k-new-tab: the reports once Enter opened the hit" })
    .toBe(2);
  expect(reports[0], "k-new-tab: the new page's report is the report Enter sends").toEqual(
    reports[1]
  );
});
