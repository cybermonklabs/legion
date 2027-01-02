/** @stack real one Referenced by at the foot of an issue's conversation, as a list and as a
 *  tree, its dashboard, its spec and its children, and none in Threads or on Artifacts, which
 *  has a list of its own, on today's page and on the new page: it stands under the view's first
 *  window in every frame of the load, asks the server for nothing until it is pressed, keeps
 *  its place when it opens, leaves the page where it landed without it, no docked message box
 *  covers it at the page's end, it stands in the new page's column on a wide window, its last
 *  Show more leaves the focused row's facts in Details, its last row keeps the focus and its
 *  place when a change of access has the list read again, and t t and t a take the focus from
 *  it to the view they open; the server writes the rows each press reads */

import { createComment, createIssue, createProject } from "./api";
import { pressFaults } from "./design-audits";
import { nextFrames } from "./frames";
import { issueFootReferences } from "./issue-details";
import { viewportAt } from "./issue-page";
import { expectOpeningLanded } from "./issue-page-g";
import { focusedRowFacts, treeRow } from "./issue-page-m";
import { pressChord } from "./keyboard";
import {
  COUNT_ROUTE,
  LIST_PANEL,
  LIST_ROWS,
  LIST_SHOW_MORE,
  type ListSurface,
  linkOfRow,
  PAGE_ROUTE,
  PAGE_ROWS,
  readAgainForAnAccessChange,
  seedReferencedBy,
  widthOf,
} from "./referenced-by-seed";
import { atRest, topsOf } from "./settled";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

test.use({ conversation: "rule" });

declare global {
  interface Window {
    __footTops?: number[];
  }
}

const VIEWS: Readonly<Record<ListSurface, readonly string[]>> = {
  details: ["conversation", "dashboard", "spec", "artifacts", "threads"].map(
    (view) => `${view}?issue_page=new`
  ),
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
    const footless = /^(?:artifacts|threads)/u.test(view);
    await page.goto(`/issues/${issue}/${view}`);
    await expectQueriesSettled(page, traffic, async () => {
      await expect(page.getByTestId("issue-tabs")).toBeVisible();
      await expect(issueFootReferences(page), view).toHaveCount(footless ? 0 : 1);
    });
    const controls = page.getByRole("button", { name: /^Referenced by/u });
    if (footless) {
      await expect(controls, `${view} draws the foot`).toHaveCount(
        view.startsWith("artifacts") ? 1 : 0
      );
      await expect(
        page.getByText(/^Referenced by/u).filter({ visible: true }),
        `${view} draws not its own lists alone`
      ).toHaveCount(view.startsWith("artifacts") ? 1 : 0);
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
  const before = await topsOf(control);

  await press(control);
  const panel = page.locator(LIST_PANEL);
  const rows = panel.locator(LIST_ROWS);
  await expect(rows).toHaveCount(PAGE_ROWS);
  await expect(control).toHaveText(/^Referenced by \(\d+\)$/u);
  expect(await topsOf(control), "the press moved the control").toEqual(before);

  await press(panel.locator(LIST_SHOW_MORE));
  await expect(rows).toHaveCount(2 * PAGE_ROWS);
  await press(control);
  await expect(panel).toHaveCount(0);
}

for (const [name, surface, conversation] of [
  ["today's page", "header", "today"],
  ["the new page", "details", "rule"],
] as const) {
  test.describe(() => {
    test.use({ conversation });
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
  });
}

test.describe(() => {
  test.use({ conversation: "today" });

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
});

for (const [name, surface, conversation] of [
  ["today's page", "header", "today"],
  ["the new page", "details", "rule"],
] as const) {
  test.describe(() => {
    test.use({ conversation });
    // SLOW(>=2s): an issue with more than 45 links to it written, and every page of its list read twice.
    test(`the last row of the foot of ${name}, at the page's very end, has the focus again where it stood once a change of access has the list read again @phone`, async ({
      page,
    }, testInfo) => {
      test.setTimeout(60_000);
      await page.setViewportSize(viewportAt(widthOf(testInfo)));
      const { issue } = await seedReferencedBy();
      const traffic = watchApiRequests(page);
      await page.goto(`/issues/${issue}/${VIEWS[surface][0]}`);
      await expectQueriesSettled(page, traffic, () => expect(controlOf(page)).toBeVisible());
      await controlOf(page).press("Enter");
      const panel = page.locator(LIST_PANEL);
      const rows = panel.locator(LIST_ROWS);
      const showMore = panel.locator(LIST_SHOW_MORE);
      for (const shown of [PAGE_ROWS, 2 * PAGE_ROWS]) {
        await expect(rows).toHaveCount(shown);
        await showMore.press("Enter");
      }
      await expect(showMore).toHaveCount(0);
      const drawn = await rows.count();
      expect(drawn).toBeGreaterThan(2 * PAGE_ROWS);

      const link = linkOfRow(rows.last());
      await link.focus();
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      await expect(link).toBeInViewport();
      const before = await atRest("the page", () => topsOf(link));

      await readAgainForAnAccessChange(page, rows);
      await expect(rows).toHaveCount(drawn);
      await expect(link, "the focus did not come back to its row").toBeFocused();
      await expect
        .poll(() => topsOf(link), {
          message: "the row with the focus left its place on the screen",
        })
        .toEqual(before);
    });
  });
}

const LAST_ROW = "A row of the page to stand on.";

// SLOW(>=2s): an issue with more than 45 links to it written, one load, and every page of its list.
test("the last Show more at the foot of the new page leaves the focused row's facts in Details", async ({
  page,
}) => {
  await page.setViewportSize(viewportAt(1440));
  const { issue } = await seedReferencedBy();
  const row = await createComment(issue, { body: LAST_ROW, under: `dispatch://${issue}` });
  await page.goto(`/issues/${issue}/conversation?issue_page=new`);
  await expectOpeningLanded(page);
  const facts = await focusedRowFacts(page, `comment/${row.id}`);
  await treeRow(page, `comment/${row.id}`).focus();

  await controlOf(page).press("Enter");
  const panel = page.locator(LIST_PANEL);
  const rows = panel.locator(LIST_ROWS);
  const showMore = panel.locator(LIST_SHOW_MORE);
  await expect(rows).toHaveCount(PAGE_ROWS);
  await expect(showMore).toHaveText(/\d/u);
  await showMore.press("Enter");
  await expect(rows).toHaveCount(2 * PAGE_ROWS);
  await showMore.press("Enter");
  await expect(showMore).toHaveCount(0);
  await expect(panel.locator("a:focus")).toHaveCount(1);
  await expect(facts, "Details let the row go").toHaveAttribute("data-focused-node", row.id);
});

for (const [name, view, key, to, conversation] of [
  ["today's page", "conversation", "a", "Artifacts", "today"],
  ["the new page", "conversation?issue_page=new", "t", "Threads", "rule"],
] as const) {
  test.describe(() => {
    test.use({ conversation });
    // SLOW(>=2s): one issue written and one load of it.
    test(`t ${key} from the foot of ${name} leaves the focus on ${to}`, async ({ page }) => {
      await page.setViewportSize(viewportAt(1440));
      const project = await createProject({ key: "TURN", name: "Turning" });
      const issue = await createIssue({
        project: project.key,
        title: "From the foot to a view without one",
      });
      const traffic = watchApiRequests(page);
      await page.goto(`/issues/${issue.key}/${view}`);
      await expectQueriesSettled(page, traffic, () => expect(controlOf(page)).toBeVisible());
      await controlOf(page).focus();
      await pressChord(page, "t", key);
      await expect(issueFootReferences(page)).toHaveCount(0);
      await expect(page.getByRole("tab", { name: to, selected: true })).toBeFocused();
    });
  });
}

// SLOW(>=2s): one issue written and two loads of it.
test("on a wide window the foot of the new page starts where the page's own column starts", async ({
  page,
}) => {
  await page.setViewportSize({ height: 1000, width: 1920 });
  const project = await createProject({ key: "WIDE", name: "Wide" });
  const issue = await createIssue({ project: project.key, title: "A wide window" });
  const traffic = watchApiRequests(page);
  for (const [view, column] of [
    ["conversation?conversation=tree&issue_page=new", "[data-conversation-tree]"],
    ["dashboard?issue_page=new", "[data-dashboard]"],
  ] as const) {
    await page.goto(`/issues/${issue.key}/${view}`);
    await expectQueriesSettled(page, traffic, () => expect(controlOf(page)).toBeVisible());
    const sides = (at: Locator) =>
      at.evaluate((box) => {
        const { left, right } = box.getBoundingClientRect();
        return [Math.round(left), Math.round(right)];
      });
    expect(await sides(issueFootReferences(page)), view).toEqual(await sides(page.locator(column)));
  }
});
