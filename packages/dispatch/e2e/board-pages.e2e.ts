/** @stack real the server pages and counts each column's issues, stores a dragged card's rank
 *  and searches; the rows read its list requests, the rank after a reload and the search hits */
import { writeFile } from "node:fs/promises";

import type { Route } from "@playwright/test";

import { TIMING_MARK } from "../web/src/lib/timing-contract";
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { mouseDrag } from "./board-drag";
import { sql } from "./psql";
import { expectMountedRows, readsOf, WINDOW_VIEWPORT } from "./row-window";
import { expect, test } from "./test";
import { asUser } from "./users";

interface BoardFocusSample {
  readonly card: string | null;
  readonly column: string | null;
}

interface BoardFocusWindow extends Window {
  boardFocusSeen: BoardFocusSample[];
}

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
        url.pathname === "/api/v2/projects/BOARD/issues" ||
        (url.pathname === "/api/v1/issues" && url.searchParams.get("project") === "BOARD")
      ) {
        lists.push({
          path: url.pathname + url.search,
          bytes: response.body().then((body) => body.length),
        });
      }
    });
    await page.goto("/projects/BOARD/issues");
    const board = page.getByRole("region", { name: "Project board" });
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
    ).toEqual(["1"]);
    await expect(triage.getByTestId("board-column-header")).toContainText("53");
    await triage.getByRole("button", { name: "Load more Triage cards" }).scrollIntoViewIfNeeded();
    await expect(triage.getByRole("article", { name: "BOARD-53 Visible card 53" })).toBeVisible();
    await expect(triage.getByRole("button", { name: "Load more Triage cards" })).toHaveCount(0);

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
    .locator("[data-board-card]")
    .evaluateAll((cards) => cards.map((card) => card.getAttribute("data-board-card")));
  const at = keys.indexOf("RANK-52");
  expect(at, "RANK-52 is mounted at the end of the column").toBeGreaterThanOrEqual(0);
  expect(keys.slice(at, at + 3)).toEqual(["RANK-52", "RANK-1", "RANK-53"]);

  await page.getByRole("searchbox", { name: "Search issues" }).fill("Needle");
  await expect(progress.getByRole("article")).toHaveText([/Needle source/]);
  const backlog = board.getByRole("region", { name: "Backlog", exact: true });
  await backlog.scrollIntoViewIfNeeded();
  await expect(backlog.getByRole("article")).toHaveText([/Needle control/]);
  await expect(todo.getByRole("article")).toHaveCount(0);
});

const BOARD_CARD_FLOOR_PX = 96;

const BOARD_OVERSCAN = 6;

const NEAR_SIDEWAYS_PX = 640;

const BOARD_PAGE_ROWS = 50;

const MOST_CELL_CARDS =
  Math.ceil(WINDOW_VIEWPORT.height / BOARD_CARD_FLOOR_PX) + 2 * BOARD_OVERSCAN;

// Hold the automatic read so the boundary key arrives before the next card exists.
for (const returnByChoice of [false, true]) {
  const step = returnByChoice
    ? "leaving and returning cancels the step"
    : "one key crosses the page";
  test(`Board while page two is loading: ${step}`, async ({ page }) => {
    await createProject({ key: "WAIT", name: "Board boundary" });
    await sql(`
      insert into issues (key, project_key, number, title, status, created_by, rank)
      select 'WAIT-' || n, 'WAIT', n, 'Card ' || n, 'triage',
             '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
        from generate_series(1, 55) n
    `);
    await page.addInitScript(() =>
      localStorage.setItem("dispatch.project.issue-view:alice", "board")
    );
    await page.setViewportSize(WINDOW_VIEWPORT);
    const resume = Promise.withResolvers<void>();
    let further = 0;
    await page.route("**/api/v2/projects/WAIT/issues?*", async (route) => {
      const params = new URL(route.request().url()).searchParams;
      if (params.get("status") === "triage" && Number(params.get("offset")) > 0) {
        further += 1;
        await resume.promise;
      }
      await route.continue();
    });
    await page.goto("/projects/WAIT/issues");
    const triage = page.getByRole("region", { name: "Triage", exact: true });
    const last = triage.locator(`[data-board-card="WAIT-${BOARD_PAGE_ROWS}"]`);
    const next = triage.locator(`[data-board-card="WAIT-${BOARD_PAGE_ROWS + 1}"]`);
    try {
      await triage.getByRole("button", { name: "Load more Triage cards" }).scrollIntoViewIfNeeded();
      await expect.poll(() => further).toBe(1);
      await expect(triage.getByRole("button", { name: /Loading more Triage/ })).toBeDisabled();
      await expect(next).toHaveCount(0);
      await last.focus();
      await page.keyboard.press("j");
      if (returnByChoice) {
        const other = triage.locator(`[data-board-card="WAIT-${BOARD_PAGE_ROWS - 1}"]`);
        await other.focus();
        await expect(other).toBeFocused();
        await last.focus();
      }
      await expect(last).toBeFocused();
    } finally {
      resume.resolve();
    }
    await expect(next).toBeVisible();
    const chosen = returnByChoice ? last : next;
    await expect(chosen, "the held page lost the reader's keyboard choice").toBeFocused();
    await expect(chosen).toBeInViewport();
    const row = triage.locator('li[data-window-row="WAIT-51"]');
    await expect(row).toHaveAttribute("aria-posinset", "51");
    await expect(row).toHaveAttribute("aria-setsize", "55");
    expect(further).toBe(1);
  });
}

// SLOW(>=2s): 900 issues seeded in SQL and three pages of a column scrolled through.
test("each Board column mounts one window of its cards, and a column far off screen sideways mounts none", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "WIN", name: "Board window" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'WIN-' || n, 'WIN', n, 'Card ' || n,
           (array['triage', 'todo', 'in_progress'])[1 + (n - 1) / 300],
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 900) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize(WINDOW_VIEWPORT);
  const reads = readsOf(page, (request) => {
    const url = new URL(request.url());
    return (
      request.method() === "GET" &&
      url.pathname === "/api/v2/projects/WIN/issues" &&
      url.searchParams.get("status") === "triage"
    );
  });
  await page.goto("/projects/WIN/issues");
  const board = page.getByRole("region", { name: "Project board", exact: true });
  const triage = board.getByRole("region", { name: "Triage", exact: true });
  await expect(triage.getByRole("article", { name: "WIN-1 Card 1" })).toBeVisible();
  await expect(triage.getByTestId("board-column-header")).toContainText("300");
  const order = Array.from({ length: 300 }, (_, index) => `WIN-${index + 1}`);
  const column = { key: "data-board-card", rows: '[data-board-column="triage"] [data-board-card]' };
  const opened = await expectMountedRows(page, { ...column, max: MOST_CELL_CARDS, order });
  expect(reads, "Triage read a page before the reader reached its end").toHaveLength(1);
  const placement = await page.evaluate((margin) => {
    const width = window.innerWidth;
    const columns = [...document.querySelectorAll<HTMLElement>("section[data-board-column]")];
    return columns.map((section) => {
      const { left, right } = section.getBoundingClientRect();
      return {
        cards: section.querySelectorAll("[data-board-card]").length,
        near: right > -margin && left < width + margin,
      };
    });
  }, NEAR_SIDEWAYS_PX);
  const near = placement.filter((entry) => entry.near).length;
  expect(
    placement.filter((entry) => !entry.near).reduce((cards, entry) => cards + entry.cards, 0),
    "a column far off screen sideways mounts cards"
  ).toBe(0);
  expect(
    placement.reduce((cards, entry) => cards + entry.cards, 0),
    "the Board mounts more than one window of cards per column near the screen"
  ).toBeLessThanOrEqual(near * MOST_CELL_CARDS);

  for (const pages of [2, 3]) {
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect.poll(() => reads.length).toBe(pages);
    await expectMountedRows(page, { ...column, max: MOST_CELL_CARDS, order });
  }
  await expect(triage.getByRole("article", { name: "WIN-1 Card 1" })).toHaveCount(0);

  await page.setViewportSize({ height: WINDOW_VIEWPORT.height, width: 700 });
  const sideways = page.getByTestId("board-scroll-container");
  await sideways.evaluate((box) => {
    box.scrollLeft = box.scrollWidth;
  });
  await sideways.evaluate((box) => {
    box.scrollLeft = 400;
  });
  await expect(
    triage.locator("[data-board-card]"),
    "the clipped column mounts nothing, so this state cannot test its reads"
  ).not.toHaveCount(0);
  const readsWhileMounted = reads.length;
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await page.waitForTimeout(1_000);
  expect(
    reads,
    "a column clipped off screen, with its cards still mounted, read its next page"
  ).toHaveLength(readsWhileMounted);
  await sideways.evaluate((box) => {
    box.scrollLeft = box.scrollWidth;
  });
  await expect(triage.locator("[data-board-card]")).toHaveCount(0);
  const readsWhenClipped = reads.length;
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await page.waitForTimeout(1_000);
  expect(reads, "a column far off screen read its next page").toHaveLength(readsWhenClipped);
  await page.evaluate(() => window.scrollTo(0, 0));
  await sideways.evaluate((box) => {
    box.scrollLeft = 0;
  });
  await page.setViewportSize(WINDOW_VIEWPORT);
  const walked = MOST_CELL_CARDS + 2;
  const landed = `WIN-${walked + 1}`;
  expect(opened, "the walk's last card was mounted at the start").not.toContain(landed);
  for (let walk = 1; walk <= 3; walk += 1) {
    await page.evaluate(() => window.scrollTo(0, 0));
    const first = triage.getByRole("article", { name: "WIN-1 Card 1" });
    await first.focus();
    for (let press = 0; press < walked; press += 1) await page.keyboard.press("j");
    const card = triage.getByRole("article", { name: `${landed} Card ${walked + 1}` });
    await expect(card, `walk ${walk} lost a press at the window's edge`).toBeFocused();
    await expect(card).toBeInViewport();
    await expectMountedRows(page, { ...column, max: MOST_CELL_CARDS, order });
  }

  let refusal: Route | undefined;
  await page.route("**/api/v1/issues/WIN-3", async (route) => {
    if (route.request().method() !== "PATCH") {
      await route.fallback();
      return;
    }
    refusal = route;
  });
  await page.evaluate(() => window.scrollTo(0, 0));
  const moved = triage.getByRole("article", { name: "WIN-3 Card 3" });
  await moved.focus();
  await page.evaluate(() => {
    const focusWindow = window as unknown as BoardFocusWindow;
    const seen: BoardFocusSample[] = [];
    focusWindow.boardFocusSeen = seen;
    document.addEventListener(
      "focusin",
      (event) => {
        const node = event.target as Element;
        seen.push({
          card: node.closest("[data-board-card]")?.getAttribute("data-board-card") ?? null,
          column:
            node.closest("section[data-board-column]")?.getAttribute("data-board-column") ?? null,
        });
      },
      true
    );
  });
  await page.keyboard.press("Shift+L");
  await expect.poll(() => refusal !== undefined).toBe(true);
  await expect(board.locator('[data-board-column="icebox"]')).toBeFocused();
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect(page.locator('[data-board-card="WIN-3"]')).toHaveCount(0);
  await expect(triage.locator('[data-board-card="WIN-1"]')).toHaveCount(0);
  await refusal?.fulfill({
    body: JSON.stringify({ code: "RANK_INPUT", error: "the board changed" }),
    contentType: "application/json",
    status: 409,
  });
  const restored = page.locator('[data-board-card="WIN-3"]');
  await expect(restored, "the refused card was drawn nowhere on the board").toHaveCount(1, {
    timeout: 30_000,
  });
  await expect(
    triage.locator('[data-board-card="WIN-3"]'),
    "the refused card was drawn outside the column it returned to"
  ).toHaveCount(1);
  await expect(restored, "the refused move left the focus off the card").toBeFocused();
  await expect(restored, "the card the focus returned to is off screen").toBeInViewport();
  await page.waitForTimeout(1_000);
  await expect(restored, "the focus moved on after the refusal settled").toBeFocused();
  const visited = await page.evaluate(() => {
    const focusWindow = window as unknown as BoardFocusWindow;
    return focusWindow.boardFocusSeen;
  });
  const departure = visited.findIndex(({ column }) => column === "icebox");
  expect(departure, "the move never landed in Icebox").toBeGreaterThanOrEqual(0);
  expect(visited.at(-1), "focus did not end on the returned card").toEqual({
    card: "WIN-3",
    column: "triage",
  });
  expect(
    visited.slice(departure + 1).filter(({ column }) => column === "icebox"),
    `focus returned to Icebox after its initial landing: ${JSON.stringify(visited)}`
  ).toEqual([]);
  await page.unroute("**/api/v1/issues/WIN-3");

  await page.reload();
  await expect(triage.getByRole("article", { name: "WIN-1 Card 1" })).toBeVisible();
  const readsBeforeTheWalk = reads.length;
  await triage.getByRole("article", { name: "WIN-1 Card 1" }).focus();
  for (let press = 1; press < BOARD_PAGE_ROWS; press += 1) await page.keyboard.press("j");
  const lastOfThePage = triage.getByRole("article", {
    name: `WIN-${BOARD_PAGE_ROWS} Card ${BOARD_PAGE_ROWS}`,
  });
  await expect(lastOfThePage, "the walk lost a press inside the first page").toBeFocused();
  await expect
    .poll(() => reads.length, { message: "the walk's end read no further page" })
    .toBeGreaterThan(readsBeforeTheWalk);
  const onTheNextPage = triage.getByRole("article", {
    name: `WIN-${BOARD_PAGE_ROWS + 1} Card ${BOARD_PAGE_ROWS + 1}`,
  });
  await expect(onTheNextPage).toHaveCount(1);
  await page.keyboard.press("j");
  await expect(onTheNextPage, "the step onto the new page lost its focus").toBeFocused();
  await expect(onTheNextPage).toBeInViewport();
  await expectMountedRows(page, { ...column, max: MOST_CELL_CARDS, order });
});

// SLOW(>=2s): a refused move while the reader has chosen somewhere else for themselves.
test("a reader's own choice outlives a move the server refuses", async ({ page }) => {
  test.setTimeout(120_000);
  await createProject({ key: "CHO", name: "Board choice" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'CHO-' || n, 'CHO', n, 'Card ' || n,
           (array['triage', 'todo', 'in_progress'])[1 + (n - 1) / 300],
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 900) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize(WINDOW_VIEWPORT);
  const board = page.getByRole("region", { name: "Project board", exact: true });
  const triage = board.getByRole("region", { name: "Triage", exact: true });

  for (const chooses of [
    "a card of another column",
    "a column itself",
    "a card list itself",
  ] as const) {
    await page.goto("/projects/CHO/issues");
    await expect(triage.getByRole("article", { name: "CHO-1 Card 1" })).toBeVisible();
    let refusal: Route | undefined;
    await page.route("**/api/v1/issues/CHO-3", async (route) => {
      if (route.request().method() !== "PATCH") {
        await route.fallback();
        return;
      }
      refusal = route;
    });
    await page.evaluate(() => window.scrollTo(0, 0));
    await triage.getByRole("article", { name: "CHO-3 Card 3" }).focus();
    await page.keyboard.press("Shift+L");
    await expect.poll(() => refusal !== undefined).toBe(true);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect(page.locator('[data-board-card="CHO-3"]')).toHaveCount(0);

    await page.evaluate(() => window.scrollTo(0, 0));
    const todo = board.getByRole("region", { name: "Todo", exact: true });
    // The old window can still be mounted for a frame after scrollTo. Wait for
    // the top card by key rather than choosing whichever row happens to be first.
    const firstTodo = todo.locator('[data-board-card="CHO-301"]');
    await expect(firstTodo).toBeVisible();
    const chosen = {
      "a card of another column": firstTodo,
      "a column itself": page.locator('section[data-board-column="in_progress"]'),
      "a card list itself": todo.getByRole("list", { name: "Todo cards", exact: true }),
    }[chooses];
    await chosen.scrollIntoViewIfNeeded();
    await expect(chosen).toBeInViewport();
    await chosen.focus();
    await expect(chosen, `the reader's choice of ${chooses} did not take the focus`).toBeFocused();

    await refusal?.fulfill({
      body: JSON.stringify({ code: "RANK_INPUT", error: "the board changed" }),
      contentType: "application/json",
      status: 409,
    });
    await page.waitForTimeout(2_000);
    await expect(
      chosen,
      `the refused move took the focus from the reader's choice of ${chooses}`
    ).toBeFocused();
    await page.unroute("**/api/v1/issues/CHO-3");
  }
});

test("a choice made while a refused Board move reveals its card keeps focus", async ({ page }) => {
  await createProject({ key: "LATE", name: "Late Board choice" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'LATE-' || n, 'LATE', n, 'Card ' || n, 'triage',
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 45) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize(WINDOW_VIEWPORT);
  let refusal: Route | undefined;
  await page.route("**/api/v1/issues/LATE-3", async (route) => {
    if (route.request().method() === "PATCH") refusal = route;
    else await route.fallback();
  });

  await page.goto("/projects/LATE/issues");
  const moved = page.locator('[data-board-card="LATE-3"]');
  await moved.focus();
  await page.keyboard.press("Shift+L");
  await expect.poll(() => refusal !== undefined).toBe(true);
  await expect(page.locator('[data-board-column="icebox"]')).toBeFocused();
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect(moved).toHaveCount(0);
  await expect(page.locator('[data-board-card="LATE-1"]')).toHaveCount(0);
  await expect(page.locator('[data-board-card="LATE-45"]')).toBeInViewport();
  const chosen = page.getByRole("searchbox", { name: "Search issues" });
  await chosen.evaluate((search: HTMLElement) => {
    const scroll = window.scrollTo.bind(window);
    window.scrollTo = (left?: number | ScrollToOptions, top?: number) => {
      if (
        typeof left === "object" &&
        (left.top ?? Infinity) < 1_000 &&
        window.scrollY > window.innerHeight &&
        document.querySelector('[data-board-card="LATE-3"]') === null
      ) {
        window.scrollTo = scroll;
        search.focus({ preventScroll: true });
        search.dataset.focusDuringReveal = String(document.activeElement === search);
      }
      if (typeof left === "number") scroll(left, top ?? 0);
      else scroll(left);
    };
  });
  await refusal?.fulfill({
    body: JSON.stringify({ code: "RANK_INPUT", error: "the board changed" }),
    contentType: "application/json",
    status: 409,
  });
  await expect(chosen, "the reader did not choose while the card was unmounted").toHaveAttribute(
    "data-focus-during-reveal",
    "true"
  );
  await expect(moved).toBeInViewport();
  await expect(chosen, "the pending restoration stole the reader's focus").toBeFocused();
});

test("one sideways key focuses a loaded Board card outside the mounted window", async ({
  page,
}) => {
  await createProject({ key: "SIDE", name: "Sideways Board focus" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'SIDE-' || n, 'SIDE', n,
           case when n <= 30 then 'Card ' || n else repeat('A tall card ', 30) end,
           case when n <= 30 then 'todo' else 'in_progress' end,
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 60) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize({ width: 1800, height: 800 });
  await page.goto("/projects/SIDE/issues");
  await expect(page.locator('[data-board-card="SIDE-31"]')).toBeVisible();
  await page.locator('[data-board-card="SIDE-1"]').focus();
  for (let press = 1; press < 20; press += 1) await page.keyboard.press("j");
  await expect(page.locator('[data-board-card="SIDE-20"]')).toBeFocused();
  const target = page.locator('[data-board-card="SIDE-50"]');
  await expect(target, "the fixture must leave the sideways target undrawn").toHaveCount(0);
  await page.keyboard.press("ArrowRight");
  await expect(target, "one sideways key must draw and focus its target").toBeFocused();
  await expect(target).toBeInViewport();
  await expect(target).toBeFocused();
});

test("sideways Board navigation finishes when its source card leaves the window", async ({
  page,
}) => {
  await createProject({ key: "ROVE", name: "Sideways focus between different card heights" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'ROVE-' || n, 'ROVE', n,
           case when n <= 80 then 'Card ' || n else repeat('A tall card ', 70) end,
           case when n <= 80 then 'todo' else 'in_progress' end,
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 125) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize({ width: 1800, height: 800 });
  await page.goto("/projects/ROVE/issues");
  await expect(page.locator('[data-board-card="ROVE-81"]')).toBeVisible();
  await page.locator('[data-board-card="ROVE-1"]').focus();
  for (let press = 1; press < 31; press += 1) await page.keyboard.press("j");
  const source = page.locator('[data-board-card="ROVE-31"]');
  const target = page.locator('[data-board-card="ROVE-111"]');
  const sourceList = page.locator('[data-board-column="todo"] [data-board-list]');
  await expect(source).toBeFocused();
  await expect(target, "the fixture must leave the target undrawn").toHaveCount(0);
  await sourceList.evaluate((list) => {
    list.addEventListener("focus", () => list.setAttribute("data-held-focus", "true"), {
      once: true,
    });
  });

  await page.keyboard.press("ArrowRight");
  await expect(source, "the source must leave the mounted window during the step").toHaveCount(0);
  await expect(sourceList, "the source list must have taken focus during the step").toHaveAttribute(
    "data-held-focus",
    "true"
  );
  await expect(
    target,
    "a list taking focus while scrolling must not cancel the step"
  ).toBeFocused();
  await expect(target).toBeInViewport();
});

test("a Board card hands focus to its list while it is outside the mounted window", async ({
  page,
}) => {
  await createProject({ key: "OFF", name: "Board focus handoff" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'OFF-' || n, 'OFF', n, 'Card ' || n, 'triage',
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 45) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize(WINDOW_VIEWPORT);
  await page.goto("/projects/OFF/issues");
  const triage = page.getByRole("region", { name: "Triage", exact: true });
  const card = triage.locator('[data-board-card="OFF-1"]');
  await card.focus();
  await expect(card).toBeFocused();
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect(card).toHaveCount(0);
  await expect(
    triage.locator(":is(div, ul):has(> [data-index])"),
    "the column's card list must take focus without scrolling the reader back"
  ).toBeFocused();
  await expect(triage.locator('[data-board-card="OFF-45"]')).toBeInViewport();
  await page.evaluate(() => window.scrollTo(0, 0));
  await expect(card, "the card must take focus back when it returns").toBeFocused();
});

test("a Board card takes focus back after scrolling away while its move is pending", async ({
  page,
}) => {
  await createProject({ key: "HELD", name: "Held Board move" });
  await sql(`
    insert into issues (key, project_key, number, title, status, created_by, rank)
    select 'HELD-' || n, 'HELD', n, 'Card ' || n,
           case when n = 1 then 'todo' else 'in_progress' end,
           '{"kind":"user","id":"alice"}', lpad(n::text, 7, '0')
      from generate_series(1, 45) n
  `);
  await page.addInitScript(() =>
    localStorage.setItem("dispatch.project.issue-view:alice", "board")
  );
  await page.setViewportSize(WINDOW_VIEWPORT);
  let write: Route | undefined;
  await page.route("**/api/v1/issues/HELD-1", async (route) => {
    if (route.request().method() === "PATCH") write = route;
    else await route.fallback();
  });

  await page.goto("/projects/HELD/issues");
  const todo = page.getByRole("region", { name: "Todo", exact: true });
  const progress = page.getByRole("region", { name: "In progress", exact: true });
  const moved = progress.locator('[data-board-card="HELD-1"]');
  await todo.locator('[data-board-card="HELD-1"]').focus();
  await page.keyboard.press("Shift+L");
  await expect.poll(() => write !== undefined).toBe(true);
  await expect(moved).toBeFocused();
  await expect(moved).toBeInViewport();

  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect(moved).toHaveCount(0);
  await expect(progress.locator("[data-board-list]")).toBeFocused();
  await expect(progress.locator('[data-board-card="HELD-45"]')).toBeInViewport();

  await page.evaluate(() => window.scrollTo(0, 0));
  await expect(moved).toBeInViewport();
  await expect(
    moved,
    "the pending move's card must take focus back when it remounts"
  ).toBeFocused();
  await write?.continue();
});
