/** @stack real drag writes a rank, read back after a reload; rank writes; the server's rank
 *  rejection is the assertion */
import { setTimeout as sleep } from "node:timers/promises";

import { selectedCardBorder, unreadDotBg } from "../web/src/theme/classes";
import { createIssue, createProject, getIssue, listIssues, patchIssue, putIssueState } from "./api";
import { mouseDrag, viewAtRest } from "./board-drag";
import { expectTimeout } from "./expect-timeout";
import { listOf, listTrigger, pickFilterOption, pickFromList } from "./filters";
import { nextFrames } from "./frames";
import { isLiveSocketUrl } from "./live-socket-watch";
import {
  expectReadWhileHeld,
  holdIssuePatches,
  lastEventSeq,
  logReads,
  pagePicker,
  readAnsweredSince,
  savesAtRoute,
  savesEnded,
  storedValues,
  watchShown,
} from "./pick-writes";
import { expectClearPresses } from "./press-areas";
import {
  expectBoxIsNamedStop,
  expectNoUnnamedScrollStop,
  expectRunsPast,
  walkTabStops,
} from "./scroll-box-stops";
import { navigateInApp } from "./sends";
import { expandedState } from "./settled";
import { pickBoardLabel } from "./table-controls";
import { expect, type Locator, type Page, test } from "./test";
import { centerOf, pressFinger, touchDrag, touchHold } from "./touch";
import { asUser } from "./users";

function priorityBadge(scope: Locator, label: string): Locator {
  return scope.getByRole("button", { name: new RegExp(`^Priority level of \\S+ ${label}$`) });
}

function patchOf(page: Page, key: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === `/api/v1/issues/${key}`
  );
}

// SLOW(>=2s): four whole-card drags, each paying dnd-kit's own 200 ms landing, plus the board's
test("the board is the kanban: whole-card drag orders List and Board alike, Icebox and Done collapse behind a toggle", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const first = await createIssue({ project: "CORE", title: "First card" });
  const second = await createIssue({ project: "CORE", title: "Second card" });
  const third = await createIssue({ project: "CORE", title: "Third card" });
  await Promise.all([
    patchIssue(first.key, { status: "todo" }),
    patchIssue(second.key, { priority: 0 }),
    patchIssue(third.key, { priority: 3 }),
  ]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.setViewportSize({ width: 1920, height: 900 });
  try {
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    const board = page.getByRole("region", { exact: true, name: "Project board" });
    const triage = page.getByRole("region", { name: "Triage" });
    await expect(triage.getByRole("article")).toHaveText([/Second card/, /Third card/]);

    await expect(board.getByRole("button", { name: /Reorder/ })).toHaveCount(0);
    const thirdCard = triage.getByRole("article", { name: `${third.key} Third card` });
    await expect(thirdCard).not.toContainText("Triage");
    await expect(board.getByTestId("board-column-header")).toHaveCount(7);
    await expect(board.getByTestId("board-column-rail")).toHaveCount(2);
    await expect(page.getByRole("region", { name: "Icebox (collapsed)" })).toBeVisible();
    const doneRail = page.getByRole("region", { name: "Done (collapsed)" });
    await expect(doneRail).toContainText("Done");

    const secondCard = triage.getByRole("article", { name: `${second.key} Second card` });
    const reorderPatch = patchOf(page, third.key);
    await mouseDrag(page, thirdCard, secondCard, 4);
    expect((await reorderPatch).status()).toBe(200);
    await expect(triage.getByRole("article")).toHaveText([/Third card/, /Second card/]);
    await expect(priorityBadge(thirdCard, "P3")).toBeVisible();
    await expect(priorityBadge(secondCard, "P0")).toBeVisible();

    await page.reload();
    await expect(triage.getByRole("article")).toHaveText([/Third card/, /Second card/]);
    await page.getByRole("button", { name: "List" }).click();
    await page.getByRole("button", { name: "Triage 2", exact: true }).click();
    await expect(page.locator("[data-issue-row]")).toHaveText([/Third card/, /Second card/]);
    expect((await listIssues("CORE")).map((issue) => issue.key)).toEqual([
      third.key,
      second.key,
      first.key,
    ]);

    await page.getByRole("button", { name: "Board" }).click();
    const todoColumn = page.getByRole("region", { name: "Todo" });
    const inProgressColumn = page.getByRole("region", { name: "In progress" });
    const movePatch = patchOf(page, first.key);
    await mouseDrag(
      page,
      todoColumn.getByRole("article", { name: `${first.key} First card` }),
      inProgressColumn
    );
    expect((await movePatch).status()).toBe(200);
    await expect(todoColumn).not.toContainText("First card");
    await expect(inProgressColumn).toContainText("First card");
    await expect.poll(() => getIssue(first.key)).toMatchObject({ status: "in_progress" });

    await patchIssue(third.key, { status: "retro" });
    const retroColumn = page.getByRole("region", { name: "Retro" });
    const retroCard = retroColumn.getByRole("article", { name: `${third.key} Third card` });
    await expect(retroCard).toBeVisible();
    const closePatch = patchOf(page, third.key);
    await mouseDrag(page, retroCard, doneRail);
    const closeResponse = await closePatch;
    expect(closeResponse.status()).toBe(200);
    expect(closeResponse.request().postDataJSON()).toEqual({ status: "done", rank: {} });
    await expect(retroColumn).not.toContainText("Third card");
    await expect(doneRail).toContainText("1");
    await expect.poll(() => getIssue(third.key)).toMatchObject({ status: "done" });
    expect((await getIssue(third.key)).closed_at).not.toBeNull();

    const showEdges = page.getByRole("button", { name: "Show Icebox and Done" });
    await expect(showEdges).toHaveAttribute("aria-pressed", "false");
    await showEdges.click();
    const hideEdges = page.getByRole("button", { name: "Hide Icebox and Done" });
    await expect(hideEdges).toHaveAttribute("aria-pressed", "true");
    await expect(board.getByTestId("board-column-header")).toHaveCount(9);
    await expect(board.getByTestId("board-column-rail")).toHaveCount(0);
    const doneColumn = page.getByRole("region", { name: "Done" });
    await doneColumn.scrollIntoViewIfNeeded();
    await expect(doneColumn.getByRole("article")).toHaveText(/Third card/);
    await page.reload();
    await expect(hideEdges).toHaveAttribute("aria-pressed", "true");
    await doneColumn.scrollIntoViewIfNeeded();
    await expect(doneColumn.getByRole("article")).toHaveText(/Third card/);

    const backlogColumn = page.getByRole("region", { name: "Backlog" });
    const reopenPatch = patchOf(page, third.key);
    await mouseDrag(
      page,
      doneColumn.getByRole("article", { name: `${third.key} Third card` }),
      backlogColumn
    );
    expect((await reopenPatch).status()).toBe(200);
    await expect(backlogColumn.getByRole("article")).toHaveText(/Third card/);
    await expect.poll(() => getIssue(third.key)).toMatchObject({ closed_at: null });

    await hideEdges.click();
    await expect(board.getByTestId("board-column-rail")).toHaveCount(2);
    await expect(page.getByRole("region", { name: "Done (collapsed)" })).toContainText("0");
  } finally {
    await context.close();
  }
});

test("v toggles List and Board; Shift+J/K rank a focused card through the one move path; o, Enter, p and Escape work the card; Space lifts nothing", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cards = [];
  for (const title of ["Alpha", "Bravo", "Charlie"]) {
    cards.push(await createIssue({ project: "CORE", title }));
  }
  const [alpha, bravo, charlie] = cards;
  if (alpha === undefined || bravo === undefined || charlie === undefined) {
    throw new Error("seed produced fewer cards than expected");
  }
  await Promise.all(cards.map((issue) => patchIssue(issue.key, { status: "todo" })));

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ width: 1920, height: 900 });
    const patches: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH") {
        patches.push(request.url());
      }
    });
    const viewPreference = () =>
      page.evaluate(() => window.localStorage.getItem("dispatch.project.issue-view:alice"));

    await page.goto("/projects/CORE");
    const listButton = page.getByRole("button", { name: "List" });
    const boardButton = page.getByRole("button", { name: "Board" });
    await expect(listButton).toHaveAttribute("aria-pressed", "true");
    await page.locator("body").focus();
    await page.keyboard.press("v");
    await expect(boardButton).toHaveAttribute("aria-pressed", "true");
    expect(await viewPreference()).toBe("board");
    await page.keyboard.press("v");
    await expect(listButton).toHaveAttribute("aria-pressed", "true");
    expect(await viewPreference()).toBe("list");
    await page.getByRole("tab", { name: "Artifacts" }).click();
    await expect(page).toHaveURL(/\/projects\/CORE\/documents$/);
    await page.locator("body").focus();
    await page.keyboard.press("v");
    await nextFrames(page);
    expect(await viewPreference()).toBe("list");
    await expect(page.getByRole("button", { name: "Board" })).toHaveCount(0);
    await page.getByRole("tab", { name: "Issues" }).click();
    await page.locator("body").focus();
    await page.keyboard.press("v");
    await expect(boardButton).toHaveAttribute("aria-pressed", "true");
    await page.getByRole("button", { name: "Show lanes" }).focus();
    await page.keyboard.press("v");
    await expect(listButton).toHaveAttribute("aria-pressed", "true");
    await expect(
      page.locator("main :focus"),
      "the focus after the List took Show lanes away"
    ).toBeVisible();
    await page.keyboard.press("v");
    await expect(boardButton).toHaveAttribute("aria-pressed", "true");

    const todo = page.getByRole("region", { name: "Todo" });
    await expect(todo.getByRole("article")).toHaveText([/Alpha/, /Bravo/, /Charlie/]);
    const alphaCard = todo.getByRole("article", { name: `${alpha.key} Alpha` });
    const charlieCard = todo.getByRole("article", { name: `${charlie.key} Charlie` });
    const live = page.getByRole("status", { name: "Board announcements" });

    await alphaCard.focus();
    await expect(alphaCard).toBeFocused();
    const movePatch = patchOf(page, alpha.key);
    await page.keyboard.press("Shift+J");
    const moveResponse = await movePatch;
    expect(moveResponse.status()).toBe(200);
    expect(moveResponse.request().postDataJSON()).toEqual({
      rank: { after: bravo.key, before: charlie.key },
    });
    await expect(todo.getByRole("article")).toHaveText([/Bravo/, /Alpha/, /Charlie/]);
    await expect(alphaCard).toBeFocused();
    await expect(live).toHaveText(`${alpha.key} → Todo, position 2 of 3`);
    expect((await listIssues("CORE")).map((issue) => issue.key)).toEqual([
      bravo.key,
      alpha.key,
      charlie.key,
    ]);

    const backPatch = patchOf(page, alpha.key);
    await page.keyboard.press("Shift+K");
    expect((await backPatch).request().postDataJSON()).toEqual({ rank: { before: bravo.key } });
    await expect(todo.getByRole("article")).toHaveText([/Alpha/, /Bravo/, /Charlie/]);
    await expect(alphaCard).toBeFocused();
    await expect(live).toHaveText(`${alpha.key} → Todo, position 1 of 3`);

    patches.length = 0;
    await page.keyboard.press("Shift+K");
    await charlieCard.focus();
    await page.keyboard.press("Shift+J");
    await expect(charlieCard).toBeFocused();
    await expect(live).toHaveText(`${alpha.key} → Todo, position 1 of 3`);
    const witness = patchOf(page, charlie.key);
    await page.keyboard.press("Shift+K");
    expect(patches).toEqual([(await witness).url()]);

    await alphaCard.focus();
    await page.keyboard.press("o");
    await expect(page).toHaveURL(new RegExp(`/issues/${alpha.key}$`));
    await page.goBack();
    await expect(page).toHaveURL(/\/projects\/CORE\/issues$/);
    await expect(alphaCard).toBeVisible();

    let navigations = 0;
    page.on("framenavigated", (frame) => {
      if (frame === page.mainFrame()) {
        navigations += 1;
      }
    });
    await alphaCard.focus();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/issues/${alpha.key}$`));
    await page.goBack();
    await expect(page).toHaveURL(/\/projects\/CORE\/issues$/);
    expect(navigations).toBe(2);

    await alphaCard.focus();
    await page.keyboard.press("p");
    const priority = listTrigger(alphaCard, `Priority level of ${alpha.key}`);
    await expect(priority).toBeFocused();
    await page.keyboard.press("j");
    const typed = listOf(priority).getByRole("combobox");
    await expect(typed).toHaveValue("j");
    await expect(typed).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(priority).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(alphaCard).toBeFocused();
    await page.keyboard.press("Escape");
    await expect
      .poll(() => page.evaluate(() => document.activeElement === document.body))
      .toBe(true);

    patches.length = 0;
    await alphaCard.focus();
    await page.keyboard.press("Space");
    await nextFrames(page);
    await expect(alphaCard).not.toHaveClass(/opacity-50/);
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Space");
    await nextFrames(page);
    await expect(page.locator("article.opacity-50")).toHaveCount(0);
    await alphaCard.focus();
    const ranked = patchOf(page, alpha.key);
    await page.keyboard.press("Shift+J");
    expect(patches).toEqual([(await ranked).url()]);
    expect(new URL(page.url()).pathname).toBe("/projects/CORE/issues");
  } finally {
    await context.close();
  }
});

test("a stale board refreshes and says so when the server rejects the rank", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cards = [];
  for (const title of ["Alpha", "Bravo", "Charlie"]) {
    cards.push(await createIssue({ project: "CORE", title }));
  }
  const [alpha, bravo, charlie] = cards;
  if (alpha === undefined || bravo === undefined || charlie === undefined) {
    throw new Error("seed produced fewer cards than expected");
  }
  await Promise.all(cards.map((issue) => patchIssue(issue.key, { status: "todo" })));

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    let intercepted = 0;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      intercepted += 1;
      return route.close({ code: 1011, reason: "test network drop" });
    });
    await page.setViewportSize({ width: 1920, height: 900 });
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await expect
      .poll(() => intercepted, { message: "the live socket the route closed" })
      .toBeGreaterThan(0);
    const todo = page.getByRole("region", { name: "Todo" });
    await expect(todo.getByRole("article")).toHaveText([/Alpha/, /Bravo/, /Charlie/]);

    await patchIssue(alpha.key, { rank: { after: charlie.key } });
    expect((await listIssues("CORE")).map((issue) => issue.key)).toEqual([
      bravo.key,
      charlie.key,
      alpha.key,
    ]);
    await expect(todo.getByRole("article")).toHaveText([/Alpha/, /Bravo/, /Charlie/]);

    const stalePatch = patchOf(page, charlie.key);
    await mouseDrag(
      page,
      todo.getByRole("article", { name: `${charlie.key} Charlie` }),
      todo.getByRole("article", { name: `${bravo.key} Bravo` }),
      4
    );
    const staleResponse = await stalePatch;
    expect(staleResponse.status()).toBe(400);
    expect(staleResponse.request().postDataJSON()).toEqual({
      rank: { after: alpha.key, before: bravo.key },
    });
    await expect(page.getByRole("alert")).toHaveText(
      "The board changed while you were moving this card - refreshed, try again."
    );
    await expect(todo.getByRole("article")).toHaveText([/Bravo/, /Charlie/, /Alpha/]);
    expect((await listIssues("CORE")).map((issue) => issue.key)).toEqual([
      bravo.key,
      charlie.key,
      alpha.key,
    ]);

    const retryPatch = patchOf(page, charlie.key);
    await mouseDrag(
      page,
      todo.getByRole("article", { name: `${charlie.key} Charlie` }),
      todo.getByRole("article", { name: `${bravo.key} Bravo` }),
      4
    );
    expect((await retryPatch).status()).toBe(200);
    await expect(todo.getByRole("article")).toHaveText([/Charlie/, /Bravo/, /Alpha/]);
    await expect(page.getByRole("alert")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

function paintedColour(element: Element): string {
  return getComputedStyle(element).backgroundColor;
}

test("board cards carry the unread dot the project list shows", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const unread = await createIssue({ project: "CORE", title: "Unread card" });
  const read = await createIssue({ project: "CORE", title: "Read card" });
  await putIssueState(read.key, { last_read_seq: (await getIssue(read.key)).last_seq });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/projects/CORE");
    const unreadRow = page.getByRole("row", { name: `${unread.key} Unread card`, exact: true });
    const mark = { exact: true, name: "Unread" } as const;
    await expect(unreadRow.getByRole("img", mark)).toHaveAttribute("title", "Unread");
    const accent = await page.evaluate((colour) => {
      const probe = document.body.appendChild(document.createElement("i"));
      probe.className = colour;
      const painted = getComputedStyle(probe).backgroundColor;
      probe.remove();
      return painted;
    }, unreadDotBg);
    expect(await unreadRow.getByRole("img", mark).evaluate(paintedColour)).toBe(accent);
    await page.getByRole("button", { name: "Board" }).click();
    const unreadCard = page.getByRole("article", { name: `${unread.key} Unread card` });
    const readCard = page.getByRole("article", { name: `${read.key} Read card` });
    await expect(unreadCard.getByRole("img", mark)).toHaveAttribute("title", "Unread");
    expect(await unreadCard.getByRole("img", mark).evaluate(paintedColour)).toBe(accent);
    await expect(readCard).toBeVisible();
    await expect(readCard.getByRole("img", mark)).toHaveCount(0);
    await page.emulateMedia({ forcedColors: "active" });
    const system = await page.evaluate(() => {
      const probe = document.body.appendChild(document.createElement("i"));
      const painted = (colour: string) => {
        probe.style.color = colour;
        return getComputedStyle(probe).color;
      };
      const colours = { ground: painted("Canvas"), text: painted("CanvasText") };
      probe.remove();
      return colours;
    });
    expect(system.text, "the system's text has the colour of its ground").not.toBe(system.ground);
    expect(
      await unreadCard.getByRole("img", mark).evaluate(paintedColour),
      "the unread dot under forced colours"
    ).toBe(system.text);
  } finally {
    await context.close();
  }
});

test("a board card's title with no break in it wraps inside the card", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const title = `https://example.com/${"platform".repeat(9)}`;
  const issue = await createIssue({ project: "CORE", title });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    const cardOf = page.locator(`[data-board-card="${issue.key}"]`);
    const words = cardOf.getByText(title, { exact: true });
    await expect(words).toBeVisible();
    const read = await words.evaluate((element) => {
      const box = element.getBoundingClientRect();
      const holder = element.closest("[data-board-card]");
      const edge = holder?.getBoundingClientRect();
      return {
        cardFits: holder !== null && holder.scrollWidth <= holder.clientWidth + 1,
        inside: edge !== undefined && box.right <= edge.right + 0.5,
      };
    });
    expect(read).toEqual({ cardFits: true, inside: true });
  } finally {
    await context.close();
  }
});

test("project list rows and board cards set an issue's priority in place", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Prioritized card" });
  await patchIssue(issue.key, { priority: 1 });
  const unset = await createIssue({ project: "CORE", title: "Unprioritized card" });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE");
    const listRow = page.getByRole("row", { name: `${issue.key} Prioritized card`, exact: true });
    const listControl = listTrigger(listRow, `Priority level of ${issue.key}`);
    await expect(priorityBadge(listRow, "P1")).toBeVisible();
    const listBox = await listControl.boundingBox();
    expect(listBox?.height ?? 0).toBeGreaterThanOrEqual(32);
    const listPatch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await pickFromList(listControl, "P3");
    expect((await listPatch).postDataJSON()).toEqual({ priority: 3 });
    await expect(priorityBadge(listRow, "P3")).toBeVisible();
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 3 });

    await page.getByRole("button", { name: "Board" }).click();
    const card = page.getByRole("article", { name: `${issue.key} Prioritized card` });
    await expect(priorityBadge(card, "P3")).toBeVisible();
    const cardControl = listTrigger(card, `Priority level of ${issue.key}`);
    await cardControl.focus();
    const cardPatch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await pickFromList(cardControl, "P2");
    expect((await cardPatch).postDataJSON()).toEqual({ priority: 2 });
    await expect(priorityBadge(card, "P2")).toBeVisible();
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 2 });
    expect(new URL(page.url()).pathname).toBe("/projects/CORE/issues");
    await expect(card).not.toHaveClass(/opacity-50/);
    await expect(page.getByRole("region", { name: "Triage" }).getByRole("article")).toHaveText([
      /Prioritized card/,
      /Unprioritized card/,
    ]);

    const unsetCard = page.getByRole("article", { name: `${unset.key} Unprioritized card` });
    await expect(priorityBadge(unsetCard, "No priority level")).toBeVisible();
    const unsetPatch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${unset.key}`
    );
    await pickFromList(listTrigger(unsetCard, `Priority level of ${unset.key}`), "P0");
    expect((await unsetPatch).postDataJSON()).toEqual({ priority: 0 });
    await expect(priorityBadge(unsetCard, "P0")).toBeVisible();
    await expect.poll(() => getIssue(unset.key)).toMatchObject({ priority: 0 });

    await unsetCard.focus();
    await page.keyboard.press("Tab");
    await expect(unsetCard.getByRole("link")).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(listTrigger(unsetCard, `Priority level of ${unset.key}`)).toBeFocused();
    const shot = testInfo.outputPath(`board-priority-${testInfo.project.name}.png`);
    await page.screenshot({ path: shot });
    await testInfo.attach(`board priority (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });

    await page.reload();
    await expect(priorityBadge(card, "P2")).toBeVisible();
    await expect(priorityBadge(unsetCard, "P0")).toBeVisible();
  } finally {
    await context.close();
  }
});

test("board scrolls horizontally inside its own container at 1100px", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Board scrolls without widening the page" });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();

  try {
    await page.setViewportSize({ width: 1100, height: 800 });
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    const boardScroller = page.getByTestId("board-scroll-container");
    await expect(boardScroller).toBeVisible();
    const dimensions = await boardScroller.evaluate((element) => ({
      clientWidth: element.clientWidth,
      pageWidth: document.documentElement.scrollWidth,
      scrollWidth: element.scrollWidth,
      viewportWidth: window.innerWidth,
    }));
    expect(dimensions.scrollWidth).toBeGreaterThan(dimensions.clientWidth);
    expect(dimensions.pageWidth).toBeLessThanOrEqual(dimensions.viewportWidth);
  } finally {
    await context.close();
  }
});

async function snapOffsets(scroller: Locator): Promise<{ lefts: number[]; scrollLeft: number }> {
  return scroller.evaluate((element) => {
    const origin = element.getBoundingClientRect().left - element.scrollLeft;
    return {
      lefts: [...element.querySelectorAll("section")].map(
        (section) => section.getBoundingClientRect().left - origin
      ),
      scrollLeft: element.scrollLeft,
    };
  });
}

async function armScrollEnd(scroller: Locator): Promise<() => Promise<void>> {
  const armed = await scroller.evaluateHandle((element) => {
    const ended = Promise.withResolvers<void>();
    element.addEventListener("scrollend", () => ended.resolve(), { once: true });
    return { ended: ended.promise };
  });
  return () => armed.evaluate((scroll) => scroll.ended);
}

async function armPageScrollEnd(page: Page): Promise<() => Promise<void>> {
  const armed = await page.evaluateHandle(() => {
    const ended = Promise.withResolvers<void>();
    document.addEventListener("scrollend", () => ended.resolve(), { once: true });
    return { ended: ended.promise };
  });
  return () => armed.evaluate((scroll) => scroll.ended);
}

async function armLift(card: Locator): Promise<() => Promise<void>> {
  const armed = await card.evaluateHandle((element) => {
    const seen = Promise.withResolvers<void>();
    const check = () => {
      if (element.classList.contains("opacity-50")) {
        observer.disconnect();
        seen.resolve();
      }
    };
    const observer = new MutationObserver(check);
    observer.observe(element, { attributeFilter: ["class"], attributes: true });
    check();
    return { seen: seen.promise };
  });
  return () => armed.evaluate((lift) => lift.seen);
}

async function columnArrived(column: Locator, within: number): Promise<number> {
  return column.evaluate(
    async (element, { boundMs, within }) => {
      const deadline = performance.now() + boundMs;
      for (;;) {
        const left = element.getBoundingClientRect().left;
        if (left <= within || performance.now() >= deadline) {
          return left;
        }
        const frame = Promise.withResolvers<void>();
        requestAnimationFrame(() => frame.resolve());
        await frame.promise;
      }
    },
    { boundMs: expectTimeout, within }
  );
}

async function scrollToColumn(scroller: Locator, index: number): Promise<void> {
  await viewAtRest(scroller);
  const target = await scroller.evaluate((element, index) => {
    const section = element.querySelectorAll("section")[index];
    if (section === undefined) {
      throw new Error("no such column");
    }
    const left =
      section.getBoundingClientRect().left -
      (element.getBoundingClientRect().left - element.scrollLeft);
    return element.scrollLeft === left ? undefined : left;
  }, index);
  if (target === undefined) {
    return;
  }
  const ended = await armScrollEnd(scroller);
  await scroller.evaluate((element, target) => {
    element.scrollLeft = target;
  }, target);
  await ended();
}

// SLOW(>=2s): a real finger: per-frame touch steps, two snap-scroll flings, the sensor's own
test("on the phone a finger drives the board: hold lifts, tap opens, swipes scroll and snap @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cards = [];
  for (const title of ["Alpha", "Bravo", "Charlie", "Delta", "Echo", "Foxtrot", "Golf"]) {
    cards.push(await createIssue({ project: "CORE", title }));
  }
  const [alpha, bravo] = cards;
  if (alpha === undefined || bravo === undefined) {
    throw new Error("seed produced fewer cards than expected");
  }
  await Promise.all(cards.map((issue) => patchIssue(issue.key, { status: "todo" })));

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const patches: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "PATCH") {
      patches.push(new URL(request.url()).pathname);
    }
  });
  try {
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    const scroller = page.getByTestId("board-scroll-container");
    const todo = page.getByRole("region", { name: "Todo" });
    await expect(todo.getByRole("article")).toHaveCount(7);

    const start = await snapOffsets(scroller);
    expect(start.scrollLeft).toBe(0);
    await expect(scroller).toBeVisible();
    const box = await scroller.boundingBox();
    if (box === null) {
      throw new Error("board scroller is not visible");
    }
    const swipeY = box.y + 30;
    const swipeEnded = await armScrollEnd(scroller);
    await touchDrag(page, { x: box.x + 340, y: swipeY }, { x: box.x + 60, y: swipeY }, 0, 8);
    await swipeEnded();
    const landed = await snapOffsets(scroller);
    expect(landed.scrollLeft).toBeGreaterThan(100);
    expect(landed.lefts.some((left) => Math.abs(left - landed.scrollLeft) <= 2)).toBe(true);

    await scrollToColumn(scroller, 3);
    const atTodo = await snapOffsets(scroller);
    expect(atTodo.scrollLeft).toBe(atTodo.lefts[3]);
    const inProgress = page.getByRole("region", { name: "In progress" });

    const alphaCard = todo.getByRole("article", { name: `${alpha.key} Alpha` });
    const alphaCenter = await centerOf(alphaCard);
    const swipeSettled = await armPageScrollEnd(page);
    await touchDrag(page, { x: alphaCenter.x, y: 600 }, { x: alphaCenter.x, y: 250 }, 0, 6);
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(0);
    await swipeSettled();
    await expect(todo.locator("article.opacity-50")).toHaveCount(0);
    expect(patches).toEqual([]);
    const backAtTop = await armPageScrollEnd(page);
    await page.evaluate(() => window.scrollTo(0, 0));
    await backAtTop();

    const priority = listTrigger(alphaCard, `Priority level of ${alpha.key}`);
    await priority.tap();
    await expect(priority).toHaveAttribute("aria-expanded", "true");
    await expect(alphaCard).not.toHaveClass(/opacity-50/);
    await page.keyboard.press("Escape");
    await expect(priority).toHaveAttribute("aria-expanded", "false");
    await touchHold(page, await centerOf(priority), 300);
    await expect(alphaCard).not.toHaveClass(/opacity-50/);
    await sleep(100);
    expect(patches).toEqual([]);
    expect(new URL(page.url()).pathname).toBe("/projects/CORE/issues");
    if ((await expandedState("the priority list", priority)) === "open") {
      await page.keyboard.press("Escape");
      await expect(priority).toHaveAttribute("aria-expanded", "false");
    }

    await alphaCard.getByRole("link").tap();
    await expect(page).toHaveURL(new RegExp(`/issues/${alpha.key}$`));
    await page.goBack();
    await expect(todo.getByRole("article")).toHaveCount(7);

    const link = alphaCard.getByRole("link");
    const lifted = await armLift(alphaCard);
    await touchHold(page, await centerOf(link), 250);
    await lifted();
    await expect(alphaCard).not.toHaveClass(/opacity-50/);
    await sleep(100);
    expect(new URL(page.url()).pathname).toBe("/projects/CORE/issues");
    expect(patches).toEqual([]);

    const bravoCard = todo.getByRole("article", { name: `${bravo.key} Bravo` });
    const from = await centerOf(bravoCard);
    const finger = await pressFinger(page, from);
    await expect(bravoCard).toHaveClass(/opacity-50/);
    await expect(scroller).toBeVisible();
    const scrollerBox = await scroller.boundingBox();
    if (scrollerBox === null) {
      throw new Error("board scroller is not visible");
    }
    const edge = scrollerBox.x + scrollerBox.width;
    await finger.moveTo({ x: edge - scrollerBox.width * 0.2 + 20, y: from.y }, 16);
    expect(await columnArrived(inProgress, 150)).toBeLessThanOrEqual(150);
    const drop = scrollerBox.x + scrollerBox.width / 2;
    await finger.moveTo({ x: drop, y: from.y }, 1);
    await viewAtRest(scroller);
    const landing = await inProgress.boundingBox();
    if (landing === null || landing.x > drop - 40 || landing.x + landing.width < drop + 40) {
      throw new Error(
        `In progress is not under the touch drop at ${drop}: ${JSON.stringify(landing)}`
      );
    }
    await expect(inProgress.getByTestId("board-column-header")).toHaveClass(
      new RegExp(`(^|\\s)${selectedCardBorder}(\\s|$)`)
    );
    const movePatch = patchOf(page, bravo.key);
    await finger.lift();
    const moveResponse = await movePatch;
    expect(moveResponse.status()).toBe(200);
    expect(moveResponse.request().postDataJSON()).toEqual({
      status: "in_progress",
      rank: {},
    });
    await expect(inProgress).toContainText("Bravo");
    await expect(todo).not.toContainText("Bravo");
  } finally {
    await context.close();
  }
});

test("URL-backed labels drive the List table and Board strip and survive a reload", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Plain card" });
  const labelled = await createIssue({ project: "CORE", title: "Labelled card" });
  await patchIssue(labelled.key, { labels: ["frontend"] });
  await createIssue({ project: "CORE", title: "Another plain" });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/projects/CORE");
    await expect(page.getByText("Plain card")).toBeVisible();
    await pickFilterOption(page, "Labels", "frontend");
    await expect(page).toHaveURL(/[?&]label=frontend(?:&|$)/);
    await expect(page.getByText("Labelled card")).toBeVisible();
    await expect(page.getByText("Plain card")).toBeHidden();

    await page.getByRole("button", { name: "Board" }).click();
    const board = page.getByRole("region", { exact: true, name: "Project board" });
    await expect(board.getByRole("article")).toHaveText([/Labelled card/]);
    await expect(page).toHaveURL(/[?&]label=frontend(?:&|$)/);

    await page.reload();
    await expect(board.getByRole("article")).toHaveText([/Labelled card/]);
    await expect(page.getByRole("button", { name: "Filter · 1", exact: true })).toBeVisible();

    await pickBoardLabel(page, "frontend");
    await expect(board.getByRole("article")).toHaveCount(3);
    await expect(page).not.toHaveURL(/[?&]label=/);
  } finally {
    await context.close();
  }
});

test("a filtered drag names the visible neighbours and the hidden card interleaves without error", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const seedCard = async (title: string, labels?: string[]) => {
    const card = await createIssue({ project: "CORE", title });
    await patchIssue(
      card.key,
      labels === undefined ? { status: "todo" } : { labels, status: "todo" }
    );
    return card;
  };
  const alpha = await seedCard("Alpha", ["keep"]);
  const bravo = await seedCard("Bravo");
  const charlie = await seedCard("Charlie", ["keep"]);
  const delta = await seedCard("Delta", ["keep"]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.setViewportSize({ width: 1920, height: 900 });
  try {
    await page.goto("/projects/CORE?label=keep");
    await page.getByRole("button", { name: "Board" }).click();
    const todo = page.getByRole("region", { name: "Todo" });
    await expect(todo.getByRole("article")).toHaveText([/Alpha/, /Charlie/, /Delta/]);

    const deltaCard = todo.getByRole("article", { name: `${delta.key} Delta` });
    const charlieCard = todo.getByRole("article", { name: `${charlie.key} Charlie` });
    const movePatch = patchOf(page, delta.key);
    await mouseDrag(page, deltaCard, charlieCard, 4);
    const moveResponse = await movePatch;
    expect(moveResponse.status()).toBe(200);
    expect(moveResponse.request().postDataJSON()).toEqual({
      rank: { after: alpha.key, before: charlie.key },
    });
    await expect(todo.getByRole("article")).toHaveText([/Alpha/, /Delta/, /Charlie/]);

    await pickBoardLabel(page, "keep");
    await expect(todo.getByRole("article")).toHaveCount(4);
    await expect(todo.getByRole("article").first()).toHaveText(/Alpha/);
    await expect(todo.getByRole("article").last()).toHaveText(/Charlie/);
    await expect(todo.getByRole("article", { name: `${bravo.key} Bravo` })).toBeVisible();
    await expect(page.getByRole("alert")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("the board groups into priority swimlanes on a toggle that persists per signed-in user, and dragging across lanes reassigns priority", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const p0 = await createIssue({ project: "CORE", title: "P0 card" });
  const p3 = await createIssue({ project: "CORE", title: "P3 card" });
  const none = await createIssue({ project: "CORE", title: "No priority card" });
  await Promise.all([
    patchIssue(p0.key, { status: "todo", priority: 0 }),
    patchIssue(p3.key, { status: "todo", priority: 3 }),
    patchIssue(none.key, { status: "todo" }),
  ]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.setViewportSize({ width: 1920, height: 900 });
  try {
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();

    const lanesToggle = page.getByRole("button", { name: "Show lanes" });
    await expect(lanesToggle).toHaveAttribute("aria-pressed", "false");
    const flatTodo = page.getByRole("region", { name: "Todo" });
    await expect(flatTodo.getByRole("article")).toHaveCount(3);

    await lanesToggle.click();
    await expect(page.getByRole("button", { name: "Hide lanes" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    const p0Lane = page.getByRole("region", { name: "P0 lane" });
    const p3Lane = page.getByRole("region", { name: "P3 lane" });
    const noPriorityLane = page.getByRole("region", { name: "No priority level lane" });
    await expect(p0Lane.getByRole("region", { name: "Todo" }).getByRole("article")).toHaveText([
      /P0 card/,
    ]);
    await expect(p3Lane.getByRole("region", { name: "Todo" }).getByRole("article")).toHaveText([
      /P3 card/,
    ]);
    await expect(
      noPriorityLane.getByRole("region", { name: "Todo" }).getByRole("article")
    ).toHaveText([/No priority card/]);

    await page.reload();
    await expect(page.getByRole("button", { name: "Hide lanes" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect(page.getByRole("region", { name: "P0 lane" })).toBeVisible();

    const noPriorityCard = page
      .getByRole("region", { name: "No priority level lane" })
      .getByRole("article", { name: `${none.key} No priority card` });
    const p0Todo = page.getByRole("region", { name: "P0 lane" }).getByRole("region", {
      name: "Todo",
    });
    const reassignPatch = patchOf(page, none.key);
    await mouseDrag(page, noPriorityCard, p0Todo.getByRole("article").first());
    const reassignResponse = await reassignPatch;
    expect(reassignResponse.status()).toBe(200);
    expect(reassignResponse.request().postDataJSON()).toEqual({
      priority: 0,
      rank: { before: p0.key },
    });
    await expect(p0Todo.getByRole("article")).toHaveText([/No priority card/, /P0 card/]);
    await expect(
      page.getByRole("region", { name: "No priority level lane" }).getByRole("article")
    ).toHaveCount(0);
    await expect.poll(() => getIssue(none.key)).toMatchObject({ priority: 0 });

    await page.getByRole("button", { name: "Hide lanes" }).click();
    await expect(page.getByRole("region", { name: "P0 lane" })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

for (const width of [1280, 800, 390]) {
  // SLOW(>=2s): a sign-in on a touch screen, and the project opened as a list and as a Board.
  test(`by touch at ${width} px, List, Board and the two choices of the Board each take a 44 px press that covers no words and meets no other control${width === 390 ? " @phone" : ""}`, async ({
    browser,
  }) => {
    await createProject({
      key: "CORE",
      name: "A project whose long name leaves its tabs and its views no room on one line",
    });
    await createIssue({ project: "CORE", title: "Toggle card" });
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await context.newPage();
      await page.goto("/projects/CORE/issues");
      const view = page.getByRole("group", { exact: true, name: "Issue view" });
      const choices = page.getByRole("button", { name: /^(Show|Hide) (lanes|Icebox and Done)$/ });
      const expectClear = async (count: number, where: string) => {
        const controls = view.getByRole("button").or(choices);
        await expect(controls, where).toHaveCount(count);
        await expectClearPresses(controls, where);
      };
      await expectClear(2, "beside the list");
      await view.getByRole("button", { name: "Board" }).tap();
      await expectClear(4, "beside the Board");
      for (const name of ["Show Icebox and Done", "Show lanes"]) {
        await page.getByRole("button", { exact: true, name }).tap();
      }
      await expect(choices.and(page.locator("[aria-pressed=true]"))).toHaveText([
        "Hide Icebox and Done",
        "Hide lanes",
      ]);
      await expectClear(4, "with both choices on");
    } finally {
      await context.close();
    }
  });
}

async function boardWithIssueAtP3(): Promise<{ key: string; other: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Priority under a held save" });
  const other = await createIssue({ project: "CORE", title: "Another issue of the project" });
  await Promise.all([
    patchIssue(issue.key, { priority: 3, status: "todo" }),
    patchIssue(other.key, { status: "todo" }),
  ]);
  return { key: issue.key, other: other.key };
}

async function openBoard(page: Page): Promise<void> {
  await page.getByRole("button", { name: "Board" }).click();
  await expect(page.getByRole("region", { exact: true, name: "Project board" })).toBeVisible();
}

const todoBoardRead = (url: URL) =>
  url.pathname === "/api/v2/projects/CORE/issues" && url.searchParams.get("status") === "todo";

// SLOW(>=2s): a save held three seconds while the board reads its list again.
test("picker keeps a pick on screen: the priority on the project board, over a list read that answers while its save is out", async ({
  browser,
}) => {
  const { key, other } = await boardWithIssueAtP3();
  const renamed = "Another issue, renamed while a save is out";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority level of ${key}`);
    const held = await holdIssuePatches(page, key);
    const reads = logReads(page, todoBoardRead);
    await page.goto("/projects/CORE");
    await openBoard(page);
    const picker = listTrigger(page, `Priority level of ${key}`);
    await expect(picker).toHaveAccessibleName(`Priority level of ${key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const renamedAt = Date.now();
    await patchIssue(other, { title: renamed });
    await expect(page.getByRole("article", { name: `${other} ${renamed}` })).toBeVisible();
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, renamedAt);

    expect(shown.values.slice(fromPick), "every value the card showed from the pick on").toEqual([
      "P1",
    ]);
    expect(await getIssue(key)).toMatchObject({ priority: 1 });
    await expect(picker).toHaveAccessibleName(`Priority level of ${key} P1`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three saves each held three seconds, two drags across lanes, dnd-kit's landings and
test("picker keeps a pick on screen: a card dragged to another priority lane while its pick is out stays in that lane", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const anchor = await createIssue({ project: "CORE", title: "P0 card" });
  const issue = await createIssue({ project: "CORE", title: "Picked card" });
  await Promise.all([
    patchIssue(anchor.key, { priority: 0, status: "todo" }),
    patchIssue(issue.key, { priority: 3, status: "todo" }),
  ]);
  const seq = await lastEventSeq(issue.key);
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.setViewportSize({ width: 1920, height: 900 });
  try {
    const shown = await watchShown(page, `Priority level of ${issue.key}`);
    const held = await holdIssuePatches(page, issue.key);
    await page.goto("/projects/CORE");
    await openBoard(page);
    await page.getByRole("button", { name: "Show lanes" }).click();
    const card = page.getByRole("article", { name: `${issue.key} Picked card` });
    const picker = listTrigger(card, `Priority level of ${issue.key}`);
    await expect(picker).toHaveAccessibleName(`Priority level of ${issue.key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const p1Lane = page.getByRole("region", { name: "P1 lane" });
    await expect(p1Lane.getByRole("article", { name: `${issue.key} Picked card` })).toBeVisible();

    const p0Todo = page.getByRole("region", { name: "P0 lane" }).getByRole("region", {
      name: "Todo",
    });
    await mouseDrag(page, card, p0Todo.getByRole("article").first());
    await expect.poll(() => shown.values.at(-1)).toBe("P0");
    const fromDrop = shown.values.length - 1;
    await expect(p0Todo.getByRole("article", { name: `${issue.key} Picked card` })).toBeVisible();
    expect(
      savesAtRoute(held),
      "the saves of the issue at the route once the card is in the P0 lane, and whether each is held"
    ).toEqual([{ body: { priority: 1 }, held: true }]);
    const p2Todo = page.getByRole("region", { name: "P2 lane" }).getByRole("region", {
      name: "Todo",
    });
    await mouseDrag(page, card, p2Todo);
    await expect.poll(() => shown.values.at(-1)).toBe("P2");
    const fromSecondDrop = shown.values.length - 1;
    await expect(p2Todo.getByRole("article", { name: `${issue.key} Picked card` })).toBeVisible();
    expect(
      savesAtRoute(held),
      "the saves of the issue at the route once the card is in the P2 lane, and whether each is held"
    ).toEqual([{ body: { priority: 1 }, held: true }]);
    held.release();
    await savesEnded(page, held);

    expect(
      held.sent.map(({ body }) => body),
      "the pick's save and each drag's, as they reached the route"
    ).toHaveLength(3);

    expect(
      shown.values.slice(fromPick, fromDrop).some((value) => value.split("|").includes("P3")),
      `every value the card showed from the pick to the first drop: ${JSON.stringify(shown.values.slice(fromPick, fromDrop))}`
    ).toBe(false);
    expect(
      shown.values.slice(fromDrop, fromSecondDrop),
      "every value the card showed from the first drop to the second"
    ).toEqual(["P0"]);
    expect(
      shown.values.slice(fromSecondDrop),
      "every value the card showed from the second drop on"
    ).toEqual(["P2"]);
    await expect(p2Todo.getByRole("article", { name: `${issue.key} Picked card` })).toBeVisible();
    expect(await storedValues(issue.key, "priority", seq)).toEqual([1, 0, 2]);
    expect(await getIssue(issue.key)).toMatchObject({ priority: 2 });
    await page.reload();
    await expect(p2Todo.getByRole("article", { name: `${issue.key} Picked card` })).toBeVisible();
    await expect(picker).toHaveAccessibleName(`Priority level of ${issue.key} P2`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a save held three seconds while the project's board is opened and read, and read
test("picker keeps a pick on screen: a pick made on the issue page shows on the board opened while its save is out", async ({
  browser,
}) => {
  const { key, other } = await boardWithIssueAtP3();
  const renamed = "Another issue, renamed while the board shows the pick";
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const shown = await watchShown(page, `Priority level of ${key}`);
    const held = await holdIssuePatches(page, key);
    const reads = logReads(page, todoBoardRead);
    await page.goto(`/issues/${key}`);
    const picker = pagePicker(page, `Priority level of ${key}`);
    await expect(picker).toHaveAccessibleName(`Priority level of ${key} P3`);

    await pickFromList(picker, "P1");
    await expect.poll(() => shown.values.at(-1)).toBe("P1");
    const fromPick = shown.values.length - 1;
    await expect.poll(() => held.sent.length).toBe(1);
    const leftAt = Date.now();
    await navigateInApp(page, "/projects/CORE");
    await openBoard(page);
    const card = page.getByRole("article", { name: `${key} Priority under a held save` });
    await expect(listTrigger(card, `Priority level of ${key}`)).toHaveAccessibleName(
      `Priority level of ${key} P1`
    );
    await expect.poll(() => reads.some((read) => read.answeredAt !== undefined)).toBe(true);
    const renamedAt = Date.now();
    await patchIssue(other, { title: renamed });
    await expect(page.getByRole("article", { name: `${other} ${renamed}` })).toBeVisible();
    await expect.poll(() => readAnsweredSince(reads, renamedAt)).toBe(true);
    await nextFrames(page);
    await expect(listTrigger(card, `Priority level of ${key}`)).toHaveAccessibleName(
      `Priority level of ${key} P1`
    );
    held.release();
    await savesEnded(page, held);

    expectReadWhileHeld(reads, held, leftAt);
    expectReadWhileHeld(reads, held, renamedAt);

    expect(
      [...new Set(shown.values.slice(fromPick).filter((value) => value !== "(none)"))],
      `every value shown from the pick on: ${JSON.stringify(shown.values.slice(fromPick))}`
    ).toEqual(["P1"]);
    expect(await getIssue(key)).toMatchObject({ priority: 1 });
    await expect(listTrigger(card, `Priority level of ${key}`)).toHaveAccessibleName(
      `Priority level of ${key} P1`
    );
  } finally {
    await context.close();
  }
});
// SLOW(>=2s): opening the board in swimlanes and walking every Tab stop on the page.
test("a board lane box that draws no card is a Tab stop with a name @firefox", async ({
  browser,
  browserName,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const closed = await createIssue({ project: "CORE", title: "Done in P0" });
  const active = await createIssue({ project: "CORE", title: "Open in P2" });
  await Promise.all([
    patchIssue(closed.key, { priority: 0, status: "done" }),
    patchIssue(active.key, { priority: 2, status: "todo" }),
  ]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 800, width: 1280 });
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await page.getByRole("button", { name: "Show lanes" }).click();

    const p0Lane = page.getByRole("region", { name: "P0 lane" });
    const laneBox = p0Lane.getByTestId("board-lane-scroll-container");
    await expect(laneBox, "the P0 lane scroll box is not drawn").toBeVisible();
    await expect(
      p0Lane.getByRole("region", { name: "Done (collapsed)" }),
      "the P0 issue is not in the collapsed Done rail"
    ).toContainText("1");
    await expect(
      laneBox.getByRole("article"),
      "the P0 lane drew a card instead of holding only collapsed issues"
    ).toHaveCount(0);
    await expectRunsPast(laneBox, "the P0 lane columns box", { axis: "x" });

    const stops = await walkTabStops(page, { bound: 300 });
    if (browserName === "firefox") {
      await expectBoxIsNamedStop(stops, laneBox, "the P0 lane columns box");
    }
    expectNoUnnamedScrollStop({ "board swimlanes at 1280": stops });
    await expect(laneBox).toHaveRole("group");
    await expect(laneBox).toHaveAccessibleName("P0 lane columns");
  } finally {
    await context.close();
  }
});
