/** @stack real the server pages and counts each column's issues, stores a dragged card's rank
 *  and searches; the rows read its list requests, the rank after a reload and the search hits */
import { writeFile } from "node:fs/promises";

import type { Locator, Page, Route } from "@playwright/test";

import { TIMING_MARK } from "../web/src/lib/timing-contract";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { mouseDrag, viewAtRest } from "./board-drag";
import { sql } from "./psql";
import { expectMountedRows, readsOf, WINDOW_VIEWPORT } from "./row-window";
import { expect, test } from "./test";
import { asUser } from "./users";

test("the Board's first load reads pages and counts, not the entire project @phone", async ({
  browser,
}, info) => {
  await createProject({ key: "BOARD", name: "Board page proof" });
  const first = await createIssue({ project: "BOARD", title: "First visible card" });
  for (let index = 0; index < 52; index += 1) {
    await createIssue({ project: "BOARD", title: `Visible card ${index + 2}` });
  }
  for (let index = 0; index < 12; index += 1) {
    const issue = await createIssue({ project: "BOARD", title: `Historical card ${index + 1}` });
    await patchIssue(issue.key, { status: "done" });
  }

  const context = await asUser(browser, "alice");
  try {
    await context.addInitScript(() => {
      localStorage.setItem("dispatch.project.issue-view:alice", "board");
    });
    const page = await context.newPage();
    const lists: { path: string; bytes: Promise<number> }[] = [];
    page.on("response", (response) => {
      const url = new URL(response.url());
      if (
        ["/api/v1/issues", "/api/v2/issues"].includes(url.pathname) &&
        url.searchParams.get("project") === "BOARD"
      ) {
        lists.push({
          path: url.pathname + url.search,
          bytes: response.body().then((body) => body.length),
        });
      }
    });
    await page.goto("/projects/BOARD/issues");
    const board = page.getByRole("region", { exact: true, name: "Project board" });
    const triage = board.getByRole("region", { name: "Triage", exact: true });
    await expect(
      triage.getByRole("article", { name: `${first.key} First visible card` })
    ).toBeVisible();
    await expect(board.getByRole("region", { name: "Done (collapsed)" })).toContainText("12");
    const mark = await page.waitForFunction((name) => {
      const entries = performance.getEntriesByName(name, "mark") as PerformanceMark[];
      return entries.find(({ detail }) => detail?.view === "board")?.detail;
    }, TIMING_MARK.firstLoad);
    const reads = await Promise.all(
      lists.map(async (list) => ({ path: list.path, bytes: await list.bytes }))
    );
    const measured = { firstLoad: await mark.jsonValue(), issueLists: reads };
    const path = info.outputPath("board-first-load.json");
    await writeFile(path, `${JSON.stringify(measured, null, 2)}\n`);
    await info.attach("board-first-load", { path, contentType: "application/json" });
    console.log(`BOARD_FIRST_LOAD ${JSON.stringify(measured)}`);
    const listsRead = reads.map(({ path }) => new URL(path, "https://board.test").searchParams);
    expect(listsRead).toHaveLength(9);
    expect(listsRead.every((params) => params.has("limit"))).toBe(true);
    expect(
      listsRead
        .filter((params) => params.get("status") === "done")
        .map((params) => params.get("limit"))
    ).toEqual(["0"]);
    await expect(triage.getByTestId("board-column-header")).toContainText("53");
    await triage.getByRole("button", { name: "Load more Triage cards" }).scrollIntoViewIfNeeded();
    await expect(triage.getByRole("article", { name: "BOARD-53 Visible card 53" })).toBeVisible();
    await expect(triage.getByRole("button", { name: /more Triage cards/ })).toHaveCount(0);

    await page.getByRole("button", { name: "Show Icebox and Done" }).click();
    const done = board.getByRole("region", { name: "Done", exact: true });
    await done.scrollIntoViewIfNeeded();
    await expect(done.getByTestId("board-column-header")).toContainText("12");
    await expect(done.getByRole("article").first()).toBeVisible();
  } finally {
    await context.close();
  }
});

test("a drag past the first page keeps its rank on reload, and search narrows both columns", async ({
  page,
}) => {
  await createProject({ key: "RANK", name: "Rank across a page" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'RANK-' || n, 'RANK', n,
           case n when 1 then 'Needle source' when 2 then 'Needle control' else 'Position ' || (n - 2) end,
           case n when 1 then 'todo' when 2 then 'backlog' else 'in_progress' end,
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 55) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize({ width: 1800, height: 900 });
  await page.goto("/projects/RANK/issues");
  const board = page.getByRole("region", { name: "Project board", exact: true });
  const todo = board.getByRole("region", { name: "Todo", exact: true });
  const progress = board.getByRole("region", { name: "In progress", exact: true });
  const source = todo.getByRole("article", { name: "RANK-1 Needle source" });
  const neighbour = progress.getByRole("article", { name: "RANK-53 Position 51" });
  const showNextPage = async (cards: number) => {
    await progress.scrollIntoViewIfNeeded();
    await expect(progress.getByTestId("board-column-header")).toContainText(String(cards));
    await expect(neighbour).toHaveCount(0);
    await progress
      .getByRole("button", { name: "Load more In progress cards" })
      .scrollIntoViewIfNeeded();
    await expect(neighbour).toBeVisible();
  };
  await expect(source).toBeVisible();
  await showNextPage(53);
  await page.evaluate(() => window.scrollTo(0, 0));
  await expect(source).toBeVisible();
  await expect(neighbour, "the drop target is mounted before the drag").toHaveCount(0);
  const patch = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === "/api/v1/issues/RANK-1"
  );
  await mouseDrag(page, source, neighbour, 4, () =>
    page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight))
  );
  expect((await patch).status()).toBe(200);
  expect((await getIssue("RANK-1")).status).toBe("in_progress");

  await page.reload();
  await showNextPage(54);
  const keys = await progress
    .getByRole("article")
    .evaluateAll((cards) => cards.map((card) => card.getAttribute("data-board-card")));
  const at = keys.indexOf("RANK-52");
  expect(at, "RANK-52 is not mounted at the end of the column").toBeGreaterThanOrEqual(0);
  expect(keys.slice(at, at + 3)).toEqual(["RANK-52", "RANK-1", "RANK-53"]);

  await page.getByRole("searchbox", { name: "Search issues" }).fill("Needle");
  await expect(progress.getByRole("article")).toHaveText([/Needle source/]);
  const backlog = board.getByRole("region", { name: "Backlog", exact: true });
  await backlog.scrollIntoViewIfNeeded();
  await expect(backlog.getByRole("article")).toHaveText([/Needle control/]);
  await expect(todo.getByRole("article")).toHaveCount(0);
});

const CARD_FLOOR_PX = 96;
const OVERSCAN = 6;
const NEAR_SIDEWAYS_PX = 640;
const PAGE_ROWS = 50;
const MOST_CARDS = Math.ceil(WINDOW_VIEWPORT.height / CARD_FLOOR_PX) + 2 * OVERSCAN;

const TRIAGE_CARDS = {
  key: "data-board-card",
  rows: '[data-board-column="triage"] [data-board-card]',
};

const cardsOf = (project: string, count: number) =>
  Array.from({ length: count }, (_, index) => `${project}-${index + 1}`);

async function openSeededBoard(
  page: Page,
  project: string,
  cards: number,
  status: string,
  title = "'Card ' || n"
): Promise<Locator> {
  await createProject({ key: project, name: `Board ${project}` });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select '${project}-' || n, '${project}', n, ${title}, ${status},
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, ${cards}) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.goto(`/projects/${project}/issues`);
  const board = page.getByRole("region", { exact: true, name: "Project board" });
  await expect(board.locator(`[data-board-card="${project}-1"]`)).toBeVisible();
  return board;
}

// SLOW(>=2s): 900 issues seeded in SQL, three pages scrolled through, and a second for a read that must not come.
test("each Board column mounts one window of its cards, a column far off the screen mounts none, and a column off the screen reads no page", async ({
  page,
}) => {
  await page.setViewportSize(WINDOW_VIEWPORT);
  const reads = readsOf(page, (request) => {
    const url = new URL(request.url());
    return (
      url.pathname === "/api/v2/issues" &&
      url.searchParams.get("project") === "WIN" &&
      url.searchParams.get("status") === "triage"
    );
  });
  const board = await openSeededBoard(
    page,
    "WIN",
    900,
    "(array['triage', 'todo', 'in_progress'])[1 + (n - 1) / 300]"
  );
  const triage = board.getByRole("region", { exact: true, name: "Triage" });
  const order = cardsOf("WIN", 300);
  await expectMountedRows(page, { ...TRIAGE_CARDS, max: MOST_CARDS, order });
  expect(reads, "Triage read a page before the reader reached its end").toHaveLength(1);
  const cards = page.locator("section[data-board-column]").locator("[data-board-card]");
  expect(await cards.count(), "a column mounts more than one window").toBeLessThanOrEqual(
    3 * MOST_CARDS
  );

  for (const pages of [2, 3]) {
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect.poll(() => reads.length).toBe(pages);
    const firstNew = order[(pages - 1) * PAGE_ROWS];
    await expect(triage.locator(`[data-board-card="${firstNew}"]`)).toBeAttached();
    await expectMountedRows(page, { ...TRIAGE_CARDS, max: MOST_CARDS, order });
  }

  await page.setViewportSize({ height: WINDOW_VIEWPORT.height, width: 700 });
  const sideways = page.getByTestId("board-scroll-container");
  const scrollSideways = (left: number) =>
    sideways.evaluate((box, to) => {
      box.scrollLeft = to;
    }, left);
  await scrollSideways(400);
  await viewAtRest(sideways);
  const mounted = triage.locator("[data-board-card]");
  await expect(mounted, "a column just off the screen mounts no card").not.toHaveCount(0);
  const before = reads.length;
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await page.waitForTimeout(1_000);
  expect(reads, "a column off the screen read its next page").toHaveLength(before);

  await scrollSideways(100_000);
  await expect
    .poll(() => triage.evaluate((column) => column.getBoundingClientRect().right))
    .toBeLessThan(-NEAR_SIDEWAYS_PX);
  await expect(mounted, "a column far off the screen mounts cards").toHaveCount(0);
});

for (const returnByChoice of [false, true]) {
  const step = returnByChoice
    ? "leaving and coming back cancels the step"
    : "one j crosses the page";
  test(`Board while a column's second page is out: ${step}`, async ({ page }) => {
    await page.setViewportSize(WINDOW_VIEWPORT);
    const resume = Promise.withResolvers<void>();
    let further = 0;
    await page.route("**/api/v2/issues?*", async (route) => {
      const params = new URL(route.request().url()).searchParams;
      if (
        params.get("project") === "WAIT" &&
        params.get("status") === "triage" &&
        params.has("page_token")
      ) {
        further += 1;
        await resume.promise;
      }
      await route.continue();
    });
    const board = await openSeededBoard(page, "WAIT", 55, "'triage'");
    const triage = board.getByRole("region", { exact: true, name: "Triage" });
    const card = (number: number) => triage.locator(`[data-board-card="WAIT-${number}"]`);
    try {
      await triage.getByRole("button", { name: "Load more Triage cards" }).scrollIntoViewIfNeeded();
      await expect.poll(() => further).toBe(1);
      await expect(triage.getByRole("button", { name: /Loading more Triage/ })).toBeDisabled();
      await card(PAGE_ROWS).focus();
      await page.keyboard.press("j");
      if (returnByChoice) {
        await card(PAGE_ROWS - 1).focus();
        await card(PAGE_ROWS).focus();
      }
      await expect(card(PAGE_ROWS)).toBeFocused();
      await expect(card(PAGE_ROWS + 1)).toHaveCount(0);
    } finally {
      resume.resolve();
    }
    await expect(card(PAGE_ROWS + 1)).toBeVisible();
    await expect(card(returnByChoice ? PAGE_ROWS : PAGE_ROWS + 1)).toBeFocused();
    const row = triage.locator(`li[data-window-row="WAIT-${PAGE_ROWS + 1}"]`);
    await expect(row).toHaveAttribute("aria-posinset", String(PAGE_ROWS + 1));
    await expect(row).toHaveAttribute("aria-setsize", "55");
    expect(further, "the key sent a second read of the page").toBe(1);
  });
}

test("a focused Board card keeps the focus while it is far off the screen, and j goes on from it and past the window", async ({
  page,
}) => {
  await page.setViewportSize(WINDOW_VIEWPORT);
  const board = await openSeededBoard(page, "OFF", 45, "'triage'");
  const card = (number: number) => board.locator(`[data-board-card="OFF-${number}"]`);
  const order = cardsOf("OFF", 45);
  await card(1).focus();
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect(card(45)).toBeInViewport();
  await expect(card(2), "the next card is mounted, so j proves nothing").toHaveCount(0);
  await expect(card(1)).toBeFocused();
  await expectMountedRows(page, {
    ...TRIAGE_CARDS,
    kept: ["OFF-1"],
    max: MOST_CARDS + 1,
    order,
  });

  await page.keyboard.press("j");
  await expect(card(2)).toBeFocused();
  await expect(card(2)).toBeInViewport();
  const landed = MOST_CARDS + 3;
  await expect(card(landed), "the walk's last card is mounted at its start").toHaveCount(0);
  for (let at = 2; at < landed; at += 1) await page.keyboard.press("j");
  await expect(card(landed)).toBeFocused();
  await expect(card(landed)).toBeInViewport();
  await expectMountedRows(page, { ...TRIAGE_CARDS, max: MOST_CARDS, order });
});

test("one sideways key focuses a loaded Board card outside the window", async ({ page }) => {
  await page.setViewportSize({ height: 800, width: 1800 });
  const board = await openSeededBoard(
    page,
    "SIDE",
    60,
    "case when n <= 30 then 'todo' else 'in_progress' end",
    "case when n <= 30 then 'Card ' || n else repeat('A tall card ', 30) end"
  );
  const card = (number: number) => board.locator(`[data-board-card="SIDE-${number}"]`);
  await expect(card(31)).toBeVisible();
  await card(1).focus();
  for (let press = 1; press < 20; press += 1) await page.keyboard.press("j");
  await expect(card(20)).toBeFocused();
  await expect(card(50), "the target is mounted, so the key proves nothing").toHaveCount(0);
  await page.keyboard.press("ArrowRight");
  await expect(card(50)).toBeFocused();
  await expect(card(50)).toBeInViewport();
});

test("a Board move the server refuses while the reader has scrolled away puts the focus back on the card and leaves the reader's place", async ({
  page,
}) => {
  await page.setViewportSize(WINDOW_VIEWPORT);
  let write: Route | undefined;
  await page.route("**/api/v1/issues/LATE-3", async (route) => {
    if (route.request().method() === "PATCH") write = route;
    else await route.fallback();
  });
  const board = await openSeededBoard(
    page,
    "LATE",
    90,
    "case when n <= 45 then 'todo' else 'in_progress' end"
  );
  const moved = board.locator('[data-board-card="LATE-3"]');
  const last = board.locator('[data-board-card="LATE-45"]');
  const movedIn = (status: string) =>
    board.locator(`[data-board-column="${status}"] [data-board-card="LATE-3"]`);
  await moved.focus();
  await page.keyboard.press("Shift+L");
  await expect.poll(() => write !== undefined).toBe(true);
  await expect(movedIn("in_progress")).toBeFocused();
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect(last).toBeInViewport();
  await expect(moved).not.toBeInViewport();
  await write?.fulfill({
    body: JSON.stringify({ code: "RANK_INPUT", error: "the board changed" }),
    contentType: "application/json",
    status: 409,
  });
  await expect(movedIn("todo")).toBeFocused();
  await expect(last, "the refusal took the reader back up the page").toBeInViewport();
  await expect(moved).not.toBeInViewport();
});

const MIXED_TITLES = "'Card ' || n || repeat(' and the Board keeps its place', (n * 7 / 3) % 4)";
const THREE_COLUMNS = "(array['triage', 'todo', 'in_progress'])[1 + (n - 1) / 150]";
const COMPARED = ["triage", "todo"];

const cardTops = (page: Page) =>
  page.evaluate(
    (statuses) =>
      statuses.map((status) =>
        Object.fromEntries(
          [
            ...document.querySelectorAll<HTMLElement>(
              `[data-board-column="${status}"] [data-board-card]`
            ),
          ].flatMap((card) => {
            const { bottom, top } = card.getBoundingClientRect();
            return bottom > 0 && top < window.innerHeight
              ? [[card.dataset.boardCard ?? "", Math.round(top)] as const]
              : [];
          })
        )
      ),
    COMPARED
  );

test("scrolling up after a jump down the page moves the Board's cards on the screen with the page alone @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize(WINDOW_VIEWPORT);
  const board = await openSeededBoard(page, "JUMP", 450, THREE_COLUMNS, MIXED_TITLES);
  await page.evaluate(() => window.scrollTo(0, 4_000));
  await viewAtRest(board);
  const step = 120;
  const steps = 25;
  const compared = COMPARED.map(() => 0);
  const astray: string[] = [];
  for (let at = 0; at < steps; at += 1) {
    const before = await cardTops(page);
    await page.evaluate((by) => window.scrollBy(0, -by), step);
    await viewAtRest(board);
    const after = await cardTops(page);
    for (const [column, cards] of before.entries()) {
      for (const [card, top] of Object.entries(cards)) {
        if (top + step >= WINDOW_VIEWPORT.height) continue;
        compared[column] = (compared[column] ?? 0) + 1;
        const now = after[column]?.[card];
        if (now === undefined || Math.abs(now - top - step) > 2) {
          astray.push(`${card} went from ${top} to ${now ?? "off the screen"}`);
        }
      }
    }
  }
  expect(astray).toEqual([]);
  for (const count of compared) expect(count, "a column was not compared").toBeGreaterThan(steps);
});

test("Back from an issue draws the cards of a scrolled Board where they were @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize(WINDOW_VIEWPORT);
  const board = await openSeededBoard(page, "BACK", 450, THREE_COLUMNS, MIXED_TITLES);
  for (let top = 400; top <= 4_000; top += 400) {
    await page.evaluate((to) => window.scrollTo(0, to), top);
    await viewAtRest(board);
  }
  const before = await cardTops(page);
  for (const cards of before) {
    expect(Object.keys(cards).length, "a column shows no card").toBeGreaterThan(1);
  }
  const opened = Object.entries(before[1] ?? {}).find(([, top]) => top > 200 && top < 500)?.[0];
  expect(opened, "no Todo card is in the middle of the screen").toBeDefined();
  await board.locator(`[data-board-card="${opened}"] [data-issue-link]`).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${opened}$`));
  await expect(board).toHaveCount(0);
  await page.goBack();
  await expect(board).toBeVisible();
  await expect.poll(() => cardTops(page)).toEqual(before);
});

test("a card that arrives above the reader leaves the Board's cards on the screen where they were", async ({
  page,
}) => {
  await page.setViewportSize(WINDOW_VIEWPORT);
  const board = await openSeededBoard(
    page,
    "ABOVE",
    46,
    "case when n <= 45 then 'triage' else 'todo' end"
  );
  const seen = board.locator('[data-board-card="ABOVE-20"]');
  await page.mouse.move(WINDOW_VIEWPORT.width / 4, WINDOW_VIEWPORT.height / 2);
  await expect(async () => {
    await page.mouse.wheel(0, 200);
    await expect(seen).toBeInViewport({ ratio: 1, timeout: 100 });
  }).toPass();
  await viewAtRest(seen);
  const top = () => seen.evaluate((card) => Math.round(card.getBoundingClientRect().top));
  const before = await top();
  await patchIssue("ABOVE-46", { rank: { before: "ABOVE-1" }, status: "triage" });
  await expect(
    board.getByRole("region", { exact: true, name: "Triage" }).getByTestId("board-column-header")
  ).toContainText("46");
  await viewAtRest(seen);
  expect(await top()).toBe(before);
});
