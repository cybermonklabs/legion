/** @stack real one Referenced by at the foot of an issue's conversation, as a list and as a tree,
 *  its dashboard, its spec and its children, and none in Threads or on Artifacts, which has a list
 *  of its own, on today's page and on the new page: it stands under the view's first window in every frame of the load, asks the server for
 *  nothing until it is pressed, keeps its place when it opens, leaves the page where it landed
 *  without it, and no docked message box covers it at the page's end; the server writes the rows
 *  each press reads */

import { createComment, createIssue, createProject } from "./api";
import { pressFaults } from "./design-audits";
import { nextFrames } from "./frames";
import { issueFootReferences } from "./issue-details";
import { viewportAt } from "./issue-page";
import {
  COUNT_ROUTE,
  LIST_PANEL,
  LIST_SHOW_MORE,
  type ListSurface,
  PAGE_ROUTE,
  PAGE_ROWS,
  seedReferencedBy,
  widthOf,
} from "./referenced-by-seed";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

declare global {
  interface Window {
    __footTops?: number[];
  }
}

const VIEWS: Readonly<Record<ListSurface, readonly string[]>> = {
  details: ["conversation", "dashboard", "spec", "threads"].map((view) => `${view}?issue_page=new`),
  header: [
    "conversation",
    "conversation?conversation=tree",
    "dashboard",
    "spec",
    "children",
    "artifacts",
    "threads?conversation=tree",
  ],
};

const controlOf = (page: Page): Locator =>
  issueFootReferences(page).getByRole("button", { name: /^Referenced by/u });

async function watchTheFoot(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const tops: number[] = [];
    window.__footTops = tops;
    const read = () => {
      const foot = document.querySelector<HTMLElement>('[data-testid="issue-foot-references"]');
      if (foot?.checkVisibility()) {
        tops.push(Math.round(foot.getBoundingClientRect().top + window.scrollY));
      }
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  });
}

async function expectBelowTheFirstWindow(page: Page, view: string): Promise<void> {
  const { drawn, height, highest } = await page.evaluate(() => {
    const tops = window.__footTops ?? [];
    return { drawn: tops.length, height: window.innerHeight, highest: Math.min(...tops) };
  });
  expect(drawn, `${view}: no frame drew the foot`).toBeGreaterThan(0);
  expect(highest, `${view}: a frame drew the foot inside the first window`).toBeGreaterThanOrEqual(
    height
  );
}

async function coveredAtTheEnd(page: Page): Promise<string | null> {
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await nextFrames(page);
  return controlOf(page).evaluate((button) => {
    const box = button.getBoundingClientRect();
    for (const y of [box.top + 1, box.top + box.height / 2, box.bottom - 1]) {
      const over = document.elementFromPoint(box.left + box.width / 2, y);
      if (over === null) return `nothing at ${Math.round(y)} of ${window.innerHeight}`;
      if (!button.contains(over)) return over.outerHTML.slice(0, 160);
    }
    return null;
  });
}

function readsReferences(path: string, issue: string): boolean {
  const { pathname, searchParams } = new URL(path, "http://dispatch");
  return (
    [PAGE_ROUTE, COUNT_ROUTE, "/api/v1/references"].includes(pathname) &&
    searchParams.get("to") === `dispatch://${issue}`
  );
}

async function expectTheFootOfEachView(
  page: Page,
  surface: ListSurface,
  testInfo: TestInfo
): Promise<void> {
  await page.setViewportSize(viewportAt(widthOf(testInfo)));
  const { issue } = await seedReferencedBy();
  await watchTheFoot(page);
  const traffic = watchApiRequests(page);
  for (const view of VIEWS[surface]) {
    await page.goto(`/issues/${issue}/${view}`);
    await expectQueriesSettled(page, traffic, () =>
      expect(issueFootReferences(page), `${view} draws no foot`).toHaveCount(1)
    );
    const controls = page.getByRole("button", { name: /^Referenced by/u });
    if (/^(?:artifacts|threads)/u.test(view)) {
      await expect(controls, `${view} draws the foot`).toHaveCount(0);
      await expect(
        page.getByText(/^Referenced by/u).filter({ visible: true }),
        `${view} draws not its own lists alone`
      ).toHaveCount(view === "artifacts" ? 1 : 0);
      continue;
    }
    await expect(controls, `${view} draws not one control`).toHaveCount(1);
    await expectBelowTheFirstWindow(page, view);
    await expect
      .poll(() => coveredAtTheEnd(page), { message: `${view}: covered at the page's end` })
      .toBeNull();
  }
  expect(
    traffic.requests.map(({ path }) => path).filter((path) => readsReferences(path, issue)),
    "a closed foot read what references the issue"
  ).toEqual([]);
}

async function expectTheFootOpensInPlace(
  page: Page,
  surface: ListSurface,
  testInfo: TestInfo
): Promise<void> {
  const touch = testInfo.project.use.hasTouch === true;
  const press = (control: Locator) => (touch ? control.tap() : control.click());
  await page.setViewportSize(viewportAt(widthOf(testInfo)));
  const { issue } = await seedReferencedBy();
  const traffic = watchApiRequests(page);
  await page.goto(`/issues/${issue}/${VIEWS[surface][0]}`);
  const control = controlOf(page);
  await expectQueriesSettled(page, traffic, () => expect(control).toBeVisible());
  if (touch) expect(await pressFaults(control, "main button")).toEqual([]);
  await expect
    .poll(() => coveredAtTheEnd(page), { message: "covered at the page's end" })
    .toBeNull();
  const top = () => control.evaluate((button) => Math.round(button.getBoundingClientRect().top));
  const before = await top();

  await press(control);
  const panel = page.locator(LIST_PANEL);
  const rows = panel.locator(":scope > ul > li > ul > li");
  await expect(rows).toHaveCount(PAGE_ROWS);
  await expect(control).toHaveText(/^Referenced by \(\d+\)$/u);
  expect(await top(), "the press moved the control").toBe(before);

  await press(panel.locator(LIST_SHOW_MORE));
  await expect(rows).toHaveCount(2 * PAGE_ROWS);
  await press(control);
  await expect(panel).toHaveCount(0);
}

for (const [name, surface] of [
  ["today's page", "header"],
  ["the new page", "details"],
] as const) {
  // SLOW(>=2s): an issue with more than 45 links to it written, and up to seven loads of it.
  test(`${name} ends with one Referenced by, but not in Threads or on Artifacts, below the first window and under no docked box, that reads nothing until it is pressed @phone`, async ({
    page,
  }, testInfo) => {
    test.setTimeout(90_000);
    await expectTheFootOfEachView(page, surface, testInfo);
  });

  // SLOW(>=2s): an issue with more than 45 links to it written, one load, and two pages of its list.
  test(`the foot of ${name} opens its list where it stands, and its next page, from a press or a touch @phone`, async ({
    page,
  }, testInfo) => {
    await expectTheFootOpensInPlace(page, surface, testInfo);
  });
}

// SLOW(>=2s): an issue with one comment written, and one load of it.
test("a closed foot leaves today's short conversation where it landed without one @phone", async ({
  page,
}, testInfo) => {
  await page.setViewportSize(viewportAt(widthOf(testInfo)));
  const project = await createProject({ key: "LAND", name: "Landing" });
  const issue = await createIssue({ project: project.key, title: "A short conversation" });
  await createComment(issue.key, { body: "The only comment." });
  const traffic = watchApiRequests(page);
  await page.goto(`/issues/${issue.key}/conversation`);
  await expectQueriesSettled(page, traffic, () =>
    expect(page.getByText("The only comment.")).toBeVisible()
  );
  await nextFrames(page);
  const foot = issueFootReferences(page);
  const added = await foot.evaluate((box) => {
    const list = document.querySelector('[aria-label="Conversation"]');
    if (list === null) throw new Error("the page draws no conversation");
    return box.getBoundingClientRect().bottom - list.getBoundingClientRect().bottom;
  });
  expect(added, "the foot adds no height to the page").toBeGreaterThan(0);
  const { end, landed } = await page.evaluate(() => ({
    end: document.documentElement.scrollHeight - window.innerHeight,
    landed: window.scrollY,
  }));
  expect(landed, "the page landed in the room that the foot adds").toBeLessThanOrEqual(
    Math.max(Math.ceil(end - added), 0)
  );
});
