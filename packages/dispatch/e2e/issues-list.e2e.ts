/** @stack real The Issues page lists every project's open issues in the one board order and moves them. */
import { createIssue, createProject, patchIssue } from "./api";
import { afterPress, holdRequests } from "./held-press";
import {
  boardOrder,
  dragOnto,
  everyRow,
  expectContinued,
  grabPoint,
  isMoveOf,
  listReads,
  openOrder,
  readToTheEnd,
  rowsOf,
  seedInOrder,
  seedMany,
  shownOn,
  viewport,
} from "./issues-list-page";
import { sql } from "./psql";
import { expect, type Page, test } from "./test";
import { touchDrag } from "./touch";
import { asUser } from "./users";

test.use({ signedIn: "bob" });

// SLOW(>=2s): it seeds three projects, one private, and moves issues by keyboard, by drag and after a reload.
test("a reader moves issues of two projects by keys and drag, and a hidden project's issue keeps its place", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  await createProject({ key: "HID", name: "Hidden" });
  const first = await createIssue({ project: "AA", title: "First Alpha issue" });
  const hidden = await createIssue({ project: "HID", title: "Secret hidden issue" });
  const beta = await createIssue({ project: "BB", title: "Beta issue" });
  const last = await createIssue({ project: "AA", title: "Last Alpha issue" });
  const closed = await createIssue({ project: "BB", title: "Closed Beta issue" });
  await patchIssue(closed.key, { status: "done" });
  await patchIssue(closed.key, { rank: { after: first.key } });
  await patchIssue(hidden.key, { rank: { after: closed.key } });
  await patchIssue(beta.key, { rank: { after: hidden.key } });
  await patchIssue(last.key, { rank: { after: beta.key } });
  await sql("update projects set visibility = 'private' where key = 'HID'");
  expect(await boardOrder()).toEqual([first.key, closed.key, hidden.key, beta.key, last.key]);

  await page.setViewportSize(viewport);
  await page.goto("/");
  await page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Issues\b/ })
    .click();
  await expect(page).toHaveURL(/\/issues$/);
  const rows = rowsOf(page);
  const shown = shownOn(page);
  await expect.poll(shown).toEqual([first.key, beta.key, last.key]);
  await expect(page.getByText(/^3 open issues in board order/)).toBeVisible();
  await expect(rows.nth(1).getByRole("cell", { name: "BB", exact: true })).toBeVisible();
  const body = page.locator("body");
  await expect(body).not.toContainText(hidden.key);
  await expect(body).not.toContainText("Secret hidden issue");

  const moved = page.waitForRequest(isMoveOf(first.key));
  await rows.nth(0).focus();
  await page.keyboard.press("Shift+J");
  expect((await moved).postDataJSON()).toEqual({ rank: { after: beta.key } });
  await expect.poll(shown).toEqual([beta.key, first.key, last.key]);
  await expect(rows.nth(1)).toBeFocused();
  await expect.poll(boardOrder).toEqual([closed.key, hidden.key, beta.key, first.key, last.key]);

  await page.reload();
  await expect.poll(shown).toEqual([beta.key, first.key, last.key]);

  const dropped = page.waitForRequest(isMoveOf(last.key));
  await dragOnto(page, rows.nth(2).getByRole("cell", { name: "AA", exact: true }), rows.nth(0));
  expect((await dropped).postDataJSON()).toEqual({ rank: { before: beta.key } });
  await expect.poll(shown).toEqual([last.key, beta.key, first.key]);
  await expect.poll(boardOrder).toEqual([closed.key, hidden.key, last.key, beta.key, first.key]);
  await page.reload();
  await expect.poll(shown).toEqual([last.key, beta.key, first.key]);
  await expect(body).not.toContainText(hidden.key);
});

// SLOW(>=2s): it seeds 101 issues so that the list holds more than one page.
test("scrolling the Issues page reads the next page of the continued list and draws each issue once", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "AA", name: "Alpha" });
  await seedMany("AA", 100, "Ranked issue");
  const lastIssue = await createIssue({ project: "AA", title: "Last ranked issue" });
  const reads = listReads(page);
  await page.goto("/issues");
  await expect(page.getByText(/^Showing 100 of 101 open issues in board order/)).toBeVisible();
  await expectContinued(reads, 1);
  await readToTheEnd(page, 101);
  await expectContinued(reads, 2);
  await expect(page.getByRole("row", { name: `${lastIssue.key} Last ranked issue` })).toBeVisible();
  expect(await everyRow(page)).toEqual(await openOrder());
});

async function holdTwoReadersMoves(page: Page, other: Page) {
  await createProject({ key: "AA", name: "Alpha" });
  const [a1, a2, a3, a4] = await seedInOrder("AA", ["One", "Two", "Three", "Four"]);
  if (a1 === undefined || a2 === undefined || a3 === undefined || a4 === undefined) {
    throw new Error("The seed holds fewer than four issues.");
  }
  expect(await boardOrder()).toEqual([a1, a2, a3, a4]);
  await page.setViewportSize(viewport);
  for (const reader of [page, other]) {
    await reader.goto("/issues");
    await expect.poll(shownOn(reader)).toEqual([a1, a2, a3, a4]);
  }
  const aliceMoves = await holdRequests(other, "PATCH", /\/api\/v1\/issues\//);
  const bobMoves = await holdRequests(page, "PATCH", /\/api\/v1\/issues\//);
  const aliceSent = other.waitForRequest(isMoveOf(a2));
  await rowsOf(other).nth(1).focus();
  await other.keyboard.press("Shift+J");
  expect((await aliceSent).postDataJSON()).toEqual({ rank: { after: a3 } });
  const bobSent = page.waitForRequest(isMoveOf(a3));
  await rowsOf(page).nth(2).focus();
  await page.keyboard.press("Shift+J");
  expect((await bobSent).postDataJSON()).toEqual({ rank: { after: a4 } });
  expect([aliceMoves.count(), bobMoves.count()]).toEqual([1, 1]);
  expect(await boardOrder()).toEqual([a1, a2, a3, a4]);
  return {
    a1,
    a2,
    a3,
    a4,
    aliceLanded: other.waitForResponse((response) => isMoveOf(a2)(response.request())),
    aliceMoves,
    bobLanded: page.waitForResponse((response) => isMoveOf(a3)(response.request())),
    bobMoves,
  };
}

// SLOW(>=2s): two readers each move an issue while both moves are held, then the moves land one after the other.
test("two readers who move at nearly the same time both land, and both open pages show the committed order", async ({
  browser,
  page,
}) => {
  const alice = await asUser(browser, "alice", { viewport });
  try {
    const other = await alice.newPage();
    const held = await holdTwoReadersMoves(page, other);
    const { a1, a2, a3, a4 } = held;
    await held.aliceMoves.release();
    expect((await held.aliceLanded).status()).toBe(200);
    expect(await boardOrder()).toEqual([a1, a3, a2, a4]);
    await held.bobMoves.release();
    expect((await held.bobLanded).status()).toBe(200);
    expect(await boardOrder()).toEqual([a1, a2, a4, a3]);
    for (const reader of [page, other]) {
      await expect.poll(shownOn(reader)).toEqual([a1, a2, a4, a3]);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two readers each move an issue while both moves are held, then both moves are let go at once.
test("two readers' held moves let go at once both land, and both open pages converge on the stored order", async ({
  browser,
  page,
}) => {
  const alice = await asUser(browser, "alice", { viewport });
  try {
    const other = await alice.newPage();
    const held = await holdTwoReadersMoves(page, other);
    const { a1, a2, a3, a4 } = held;
    await Promise.all([held.aliceMoves.release(), held.bobMoves.release()]);
    const answers = await Promise.all([held.aliceLanded, held.bobLanded]);
    expect(answers.map((answer) => answer.status())).toEqual([200, 200]);
    const stored = await boardOrder();
    expect([
      [a1, a2, a4, a3],
      [a1, a4, a3, a2],
    ]).toContainEqual(stored);
    test.info().annotations.push({
      description: stored[1] === a2 ? "Alice's move" : "Bob's move",
      type: "landed first",
    });
    for (const reader of [page, other]) {
      await expect.poll(shownOn(reader)).toEqual(stored);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds seven issues, closes two and moves two of the rest by keys.
test("a move next to a neighbour keeps a closed issue right across that neighbour in its place", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const seeded = await seedInOrder("AA", ["M", "N", "C1", "D", "C2", "P", "Q"]);
  const [m, n, c1, d, c2, p, q] = seeded;
  if (q === undefined || m === undefined || n === undefined || c1 === undefined) {
    throw new Error("The seed holds fewer than seven issues.");
  }
  if (d === undefined || c2 === undefined || p === undefined) {
    throw new Error("The seed holds fewer than seven issues.");
  }
  await patchIssue(c1, { status: "done" });
  await patchIssue(c2, { status: "done" });
  expect(await boardOrder()).toEqual([m, n, c1, d, c2, p, q]);

  await page.setViewportSize(viewport);
  await page.goto("/issues");
  const shown = shownOn(page);
  await expect.poll(shown).toEqual([m, n, d, p, q]);

  const down = page.waitForRequest(isMoveOf(m));
  await rowsOf(page).nth(0).focus();
  await page.keyboard.press("Shift+J");
  expect((await down).postDataJSON()).toEqual({ rank: { after: n } });
  await expect.poll(boardOrder).toEqual([n, m, c1, d, c2, p, q]);
  await expect.poll(shown).toEqual([n, m, d, p, q]);

  const up = page.waitForRequest(isMoveOf(q));
  await rowsOf(page).nth(4).focus();
  await page.keyboard.press("Shift+K");
  expect((await up).postDataJSON()).toEqual({ rank: { before: p } });
  await expect.poll(boardOrder).toEqual([n, m, c1, d, c2, q, p]);
  await expect.poll(shown).toEqual([n, m, d, q, p]);

  await page.reload();
  await expect.poll(shown).toEqual([n, m, d, q, p]);
});

// SLOW(>=2s): it opens a project Board in a second tab and moves one of its cards on the Issues page.
test("a project Board open in a second tab follows a move made on the Issues page, and draws only its own project's cards", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const beta = await createIssue({ project: "BB", title: "Beta card" });
  const alphaFirst = await createIssue({ project: "AA", title: "Alpha first card" });
  const alphaSecond = await createIssue({ project: "AA", title: "Alpha second card" });
  for (const { key } of [beta, alphaFirst, alphaSecond]) await patchIssue(key, { status: "todo" });
  expect(await boardOrder()).toEqual([beta.key, alphaFirst.key, alphaSecond.key]);

  await page.setViewportSize(viewport);
  await page.goto("/issues");
  await expect.poll(shownOn(page)).toEqual([beta.key, alphaFirst.key, alphaSecond.key]);
  const tab = await page.context().newPage();
  await tab.setViewportSize(viewport);
  await tab.addInitScript(() => localStorage.setItem("dispatch.project.issue-view:bob", "board"));
  await tab.goto("/projects/AA/issues");
  const board = tab.getByRole("region", { name: "Project board", exact: true });
  const todo = board.getByRole("region", { name: "Todo", exact: true });
  const cards = () =>
    board
      .locator("[data-board-card]")
      .evaluateAll((all) => all.map((card) => card.getAttribute("data-board-card")));
  await expect(todo.getByRole("article")).toHaveText([/Alpha first card/, /Alpha second card/]);
  expect(await cards()).toEqual([alphaFirst.key, alphaSecond.key]);
  await tab.evaluate(() => {
    document.documentElement.dataset.issuesListKept = "yes";
  });

  const moved = page.waitForResponse((response) => isMoveOf(alphaFirst.key)(response.request()));
  await rowsOf(page).nth(1).focus();
  await page.keyboard.press("Shift+J");
  const answer = await moved;
  expect(answer.request().postDataJSON()).toEqual({ rank: { after: alphaSecond.key } });
  expect(answer.status()).toBe(200);
  await expect(todo.getByRole("article")).toHaveText([/Alpha second card/, /Alpha first card/]);
  expect(await cards()).toEqual([alphaSecond.key, alphaFirst.key]);
  await expect(board).not.toContainText(beta.key);
  await expect(board).not.toContainText(beta.title);
  expect(await tab.evaluate(() => document.documentElement.dataset.issuesListKept)).toBe("yes");
});

// SLOW(>=2s): it swipes, drags with a held finger and taps arrows in a touch browser at phone size.
test("on a phone a swipe moves nothing, a press-and-hold drag and the up arrow each name one neighbour, and the end arrows send nothing", async ({
  browser,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const keys = await seedInOrder(
    "AA",
    Array.from({ length: 16 }, (_, index) => `Phone issue ${index + 1}`)
  );
  const [first, second] = keys;
  const [beforeLast, last] = keys.slice(-2);
  if (
    first === undefined ||
    second === undefined ||
    beforeLast === undefined ||
    last === undefined
  ) {
    throw new Error("The seed holds fewer than sixteen issues.");
  }
  const context = await asUser(browser, "bob", {
    hasTouch: true,
    viewport: { height: 844, width: 390 },
  });
  try {
    const phone = await context.newPage();
    const patches: unknown[] = [];
    phone.on("request", (request) => {
      if (request.method() === "PATCH") patches.push(request.postDataJSON());
    });
    await phone.goto("/issues");
    const rows = rowsOf(phone);
    await expect(rows.first()).toHaveAttribute("data-issue-row", first);
    const scrolled = () =>
      phone.evaluate(
        () =>
          window.scrollY +
          (document.querySelector('[data-testid="issues-across-scroll"]')?.scrollTop ?? 0)
      );
    const toTop = () =>
      phone.evaluate(() => {
        window.scrollTo(0, 0);
        document.querySelector('[data-testid="issues-across-scroll"]')?.scrollTo(0, 0);
      });

    const swipe = await grabPoint(rows.nth(3));
    await touchDrag(phone, swipe, { x: swipe.x, y: swipe.y - 320 }, 0);
    await expect.poll(scrolled).toBeGreaterThan(0);
    await toTop();
    await expect.poll(scrolled).toBe(0);

    const dragged = phone.waitForResponse((response) => isMoveOf(first)(response.request()));
    await touchDrag(phone, await grabPoint(rows.nth(0)), await grabPoint(rows.nth(1)), 400);
    const dragAnswer = await dragged;
    expect(dragAnswer.request().postDataJSON()).toEqual({ rank: { after: second } });
    expect(dragAnswer.status()).toBe(200);
    expect(patches).toEqual([{ rank: { after: second } }]);
    await expect(rows.first()).toHaveAttribute("data-issue-row", second);
    expect(await boardOrder()).toEqual([second, first, ...keys.slice(2)]);

    const back = phone.waitForResponse((response) => isMoveOf(first)(response.request()));
    await phone.getByRole("button", { exact: true, name: `Move ${first} up` }).tap();
    expect((await back).request().postDataJSON()).toEqual({ rank: { before: second } });
    await expect(rows.first()).toHaveAttribute("data-issue-row", first);
    expect(await boardOrder()).toEqual(keys);

    const firstUp = phone.getByRole("button", { exact: true, name: `Move ${first} up` });
    await expect
      .soft(firstUp, "the first row's up arrow")
      .toHaveAttribute("aria-disabled", "true", { timeout: 2_000 });
    await firstUp.tap({ force: true });
    await phone.evaluate(() => {
      window.scrollTo(0, document.documentElement.scrollHeight);
      const box = document.querySelector('[data-testid="issues-across-scroll"]');
      box?.scrollTo(0, box.scrollHeight);
    });
    const lastDown = phone.getByRole("button", { exact: true, name: `Move ${last} down` });
    await expect
      .soft(lastDown, "the last row's down arrow")
      .toHaveAttribute("aria-disabled", "true", { timeout: 2_000 });
    await lastDown.tap({ force: true });
    await afterPress(phone);
    const control = phone.waitForResponse((response) => isMoveOf(last)(response.request()));
    await phone.getByRole("button", { exact: true, name: `Move ${last} up` }).tap();
    expect((await control).request().postDataJSON()).toEqual({ rank: { before: beforeLast } });
    expect(patches).toEqual([
      { rank: { after: second } },
      { rank: { before: second } },
      { rank: { before: beforeLast } },
    ]);
  } finally {
    await context.close();
  }
});

test("the shortcut help from a focused Issues row pairs the move keys, and Shift+J in its filter box moves nothing", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const keys = await seedInOrder("AA", ["One", "Two", "Three"]);
  const patches: unknown[] = [];
  page.on("request", (request) => {
    if (request.method() === "PATCH") patches.push(request.postDataJSON());
  });
  await page.setViewportSize(viewport);
  await page.goto("/issues");
  await expect.poll(shownOn(page)).toEqual(keys);

  await rowsOf(page).nth(0).focus();
  await page.keyboard.press("?");
  const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  const issues = help.getByRole("region", { exact: true, name: "Issues" });
  const keyOf = (label: string) =>
    issues
      .locator("li")
      .filter({ has: page.getByText(label, { exact: true }) })
      .locator("kbd");
  await expect(keyOf("Move issue down")).toHaveText(["Shift+J"]);
  await expect(keyOf("Move issue up")).toHaveText(["Shift+K"]);
  const filter = help.getByRole("searchbox", { name: "Filter shortcuts" });
  await expect(filter).toBeFocused();
  await page.keyboard.press("Shift+J");
  await expect(filter).toHaveValue("J");
  await afterPress(page);
  await page.keyboard.press("Escape");
  await expect(help).toHaveCount(0);
  expect(await boardOrder()).toEqual(keys);
  await expect.poll(shownOn(page)).toEqual(keys);

  const control = page.waitForResponse((response) => isMoveOf(keys[0] ?? "")(response.request()));
  await rowsOf(page).nth(0).focus();
  await page.keyboard.press("Shift+J");
  expect((await control).status()).toBe(200);
  expect(patches).toEqual([{ rank: { after: keys[1] } }]);
});

// SLOW(>=2s): it holds one move's answer while the reader queues a second move, opens an issue and comes back.
test("a move queued behind a held move is still sent after the reader opens an issue and comes back, or the page says it was not sent", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const [a, b, c, d] = await seedInOrder("AA", [
    "Write the release notes",
    "Rotate the signing keys",
    "Prune the stale branches",
    "Measure the cold start",
  ]);
  if (a === undefined || b === undefined || c === undefined || d === undefined) {
    throw new Error("The seed is too short.");
  }
  const patches: { body: unknown; key: string }[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() === "PATCH" && path.startsWith("/api/v1/issues/")) {
      patches.push({ body: request.postDataJSON(), key: path.slice("/api/v1/issues/".length) });
    }
  });
  const shown = shownOn(page);
  await page.goto("/issues");
  await expect.poll(shown).toEqual([a, b, c, d]);
  const held = await holdRequests(page, "PATCH", /\/api\/v1\/issues\//);
  await rowsOf(page).nth(0).focus();
  await page.keyboard.press("Shift+J");
  await expect.poll(() => held.count()).toBe(1);
  await expect.poll(shown).toEqual([b, a, c, d]);
  await page.locator(`tr[data-issue-row="${c}"]`).focus();
  await page.keyboard.press("Shift+J");
  await expect.poll(shown, "the queued move is drawn").toEqual([b, a, d, c]);
  expect(patches).toEqual([{ body: { rank: { after: b } }, key: a }]);

  await page.locator(`tr[data-issue-row="${d}"] [data-issue-link]`).click();
  await expect(page).toHaveURL(new RegExp(`/${d}(?:[?#].*)?$`));
  await expect(page.getByText("Measure the cold start").first()).toBeVisible();
  await page.goBack();
  await expect(page).toHaveURL(/\/issues$/);
  await expect(rowsOf(page)).toHaveCount(4);
  await held.release();

  const unsent = page.getByText(/\b1 (?:\w+ )?move was not sent\b/);
  await expect
    .poll(async () => patches.length > 1 || (await unsent.count()) > 0, {
      message: "the second move is sent, or the page says one accepted move was not sent",
      timeout: 15_000,
    })
    .toBe(true);
  if (patches.length > 1) {
    expect(patches).toEqual([
      { body: { rank: { after: b } }, key: a },
      { body: { rank: { after: d } }, key: c },
    ]);
    await expect.poll(boardOrder).toEqual([b, a, d, c]);
  } else {
    await expect(unsent).toBeVisible();
    await expect.poll(boardOrder).toEqual([b, a, c, d]);
  }
  await expect.poll(shown).toEqual(await boardOrder());
});
