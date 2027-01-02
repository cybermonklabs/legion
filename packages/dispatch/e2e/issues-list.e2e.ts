/** @stack real The Issues page lists every project's open issues in the one board order and moves them. */
import { createIssue, createProject, patchIssue } from "./api";
import { afterPress, holdRequests } from "./held-press";
import {
  among,
  boardOrder,
  dragOnto,
  everyRow,
  expectContinued,
  grabPoint,
  holdLiveEvents,
  isMoveOf,
  listReads,
  openOrder,
  readToTheEnd,
  rowsOf,
  seedInOrder,
  seedMany,
  shownOn,
  storedRanks,
  viewport,
} from "./issues-list-page";
import { sql } from "./psql";
import { expect, type Page, test } from "./test";
import { touchDrag } from "./touch";
import { asUser } from "./users";

test.use({ signedIn: "bob" });

// SLOW(>=2s): it seeds three projects, one private, and moves issues by keyboard, by drag and after a reload.
test("a reader moves issues of two projects by keys and drag, and a hidden project's issue between the two shown neighbours keeps its stored rank", async ({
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
  await patchIssue(closed.key, { rank: { after: beta.key } });
  await patchIssue(hidden.key, { rank: { after: closed.key } });
  await sql("update projects set visibility = 'private' where key = 'HID'");
  expect(await boardOrder()).toEqual([first.key, beta.key, closed.key, hidden.key, last.key]);
  const between = [closed.key, hidden.key];
  const kept = await storedRanks(between);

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

  const moved = page.waitForResponse((response) => isMoveOf(first.key)(response.request()));
  await rows.nth(0).focus();
  await page.keyboard.press("Shift+J");
  const answer = await moved;
  expect(answer.request().postDataJSON()).toEqual({
    rank: { after: beta.key, before: last.key },
  });
  expect(answer.status()).toBe(200);
  await expect.poll(shown).toEqual([beta.key, first.key, last.key]);
  await expect(rows.nth(1)).toBeFocused();
  const afterKeys = await boardOrder();
  expect(among(afterKeys, [beta.key, first.key, last.key])).toEqual([
    beta.key,
    first.key,
    last.key,
  ]);
  expect(among(afterKeys, [beta.key, ...between, last.key])).toEqual([
    beta.key,
    ...between,
    last.key,
  ]);
  expect(await storedRanks(between), "the closed and hidden issues' stored ranks").toEqual(kept);

  await page.reload();
  await expect.poll(shown).toEqual([beta.key, first.key, last.key]);

  const dropped = page.waitForRequest(isMoveOf(last.key));
  await dragOnto(page, rows.nth(2).getByRole("cell", { name: "AA", exact: true }), rows.nth(0));
  expect((await dropped).postDataJSON()).toEqual({ rank: { before: beta.key } });
  await expect.poll(shown).toEqual([last.key, beta.key, first.key]);
  await expect.poll(async () => (await boardOrder()).slice(0, 2)).toEqual([last.key, beta.key]);
  expect(await storedRanks(between), "the closed and hidden issues' stored ranks").toEqual(kept);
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
  const seeded = await seedInOrder("AA", ["One", "Two", "Three", "Four", "Five", "Six"]);
  const [a1, a2, a3, a4, a5, a6] = seeded;
  if (a1 === undefined || a2 === undefined || a3 === undefined || a4 === undefined) {
    throw new Error("The seed holds fewer than six issues.");
  }
  if (a5 === undefined || a6 === undefined)
    throw new Error("The seed holds fewer than six issues.");
  expect(await boardOrder()).toEqual(seeded);
  await page.setViewportSize(viewport);
  for (const reader of [page, other]) {
    await reader.goto("/issues");
    await expect.poll(shownOn(reader)).toEqual(seeded);
  }
  const aliceMoves = await holdRequests(other, "PATCH", /\/api\/v1\/issues\//);
  const bobMoves = await holdRequests(page, "PATCH", /\/api\/v1\/issues\//);
  const aliceSent = other.waitForRequest(isMoveOf(a2));
  await rowsOf(other).nth(1).focus();
  await other.keyboard.press("Shift+J");
  expect((await aliceSent).postDataJSON()).toEqual({ rank: { after: a3, before: a4 } });
  const bobSent = page.waitForRequest(isMoveOf(a5));
  await rowsOf(page).nth(4).focus();
  await page.keyboard.press("Shift+J");
  expect((await bobSent).postDataJSON()).toEqual({ rank: { after: a6 } });
  expect([aliceMoves.count(), bobMoves.count()]).toEqual([1, 1]);
  expect(await boardOrder()).toEqual(seeded);
  return {
    a1,
    a2,
    a3,
    a4,
    a5,
    a6,
    aliceLanded: other.waitForResponse((response) => isMoveOf(a2)(response.request())),
    aliceMoves,
    bobLanded: page.waitForResponse((response) => isMoveOf(a5)(response.request())),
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
    const { a1, a2, a3, a4, a5, a6 } = held;
    await held.aliceMoves.release();
    expect((await held.aliceLanded).status()).toBe(200);
    expect(await boardOrder()).toEqual([a1, a3, a2, a4, a5, a6]);
    await held.bobMoves.release();
    expect((await held.bobLanded).status()).toBe(200);
    expect(await boardOrder()).toEqual([a1, a3, a2, a4, a6, a5]);
    for (const reader of [page, other]) {
      await expect.poll(shownOn(reader)).toEqual([a1, a3, a2, a4, a6, a5]);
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
    const { a1, a2, a3, a4, a5, a6 } = held;
    await Promise.all([held.aliceMoves.release(), held.bobMoves.release()]);
    const answers = await Promise.all([held.aliceLanded, held.bobLanded]);
    expect(answers.map((answer) => answer.status())).toEqual([200, 200]);
    expect(await boardOrder()).toEqual([a1, a3, a2, a4, a6, a5]);
    for (const reader of [page, other]) {
      await expect.poll(shownOn(reader)).toEqual([a1, a3, a2, a4, a6, a5]);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds seven issues, closes two and moves two of the rest by keys.
test("a move between two shown neighbours keeps a closed issue that lies between them at its stored rank", async ({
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
  const closedRanks = await storedRanks([c1, c2]);

  await page.setViewportSize(viewport);
  await page.goto("/issues");
  const shown = shownOn(page);
  await expect.poll(shown).toEqual([m, n, d, p, q]);

  const down = page.waitForResponse((response) => isMoveOf(m)(response.request()));
  await rowsOf(page).nth(0).focus();
  await page.keyboard.press("Shift+J");
  const downAnswer = await down;
  expect(downAnswer.request().postDataJSON()).toEqual({ rank: { after: n, before: d } });
  expect(downAnswer.status()).toBe(200);
  await expect.poll(shown).toEqual([n, m, d, p, q]);
  const afterDown = await boardOrder();
  expect(among(afterDown, [n, m, d, p, q])).toEqual([n, m, d, p, q]);
  expect(among(afterDown, [n, c1, d, c2, p])).toEqual([n, c1, d, c2, p]);
  expect(await storedRanks([c1, c2]), "the closed issues' stored ranks").toEqual(closedRanks);

  const up = page.waitForResponse((response) => isMoveOf(q)(response.request()));
  await rowsOf(page).nth(4).focus();
  await page.keyboard.press("Shift+K");
  const upAnswer = await up;
  expect(upAnswer.request().postDataJSON()).toEqual({ rank: { after: d, before: p } });
  expect(upAnswer.status()).toBe(200);
  await expect.poll(shown).toEqual([n, m, d, q, p]);
  const afterUp = await boardOrder();
  expect(among(afterUp, [n, m, d, q, p])).toEqual([n, m, d, q, p]);
  expect(among(afterUp, [n, c1, d, c2, p])).toEqual([n, c1, d, c2, p]);
  expect(await storedRanks([c1, c2]), "the closed issues' stored ranks").toEqual(closedRanks);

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
test("on a phone a swipe moves nothing, a press-and-hold drag and the up arrows name the shown neighbours, and the end arrows send nothing", async ({
  browser,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const keys = await seedInOrder(
    "AA",
    Array.from({ length: 16 }, (_, index) => `Phone issue ${index + 1}`)
  );
  const [first, second, third] = keys;
  const [twoBeforeLast, beforeLast, last] = keys.slice(-3);
  if (first === undefined || second === undefined || third === undefined) {
    throw new Error("The seed holds fewer than sixteen issues.");
  }
  if (twoBeforeLast === undefined || beforeLast === undefined || last === undefined) {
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
    let resting = -1;
    await expect
      .poll(
        async () => {
          const now = await scrolled();
          const still = now === resting;
          resting = now;
          return still;
        },
        { intervals: [300], message: "the swipe's scroll comes to rest" }
      )
      .toBe(true);
    await toTop();
    await expect.poll(scrolled).toBe(0);

    const dragged = phone.waitForResponse((response) => isMoveOf(first)(response.request()));
    await touchDrag(phone, await grabPoint(rows.nth(0)), await grabPoint(rows.nth(1)), 400);
    const dragAnswer = await dragged;
    expect(dragAnswer.request().postDataJSON()).toEqual({ rank: { after: second, before: third } });
    expect(dragAnswer.status()).toBe(200);
    expect(patches).toEqual([{ rank: { after: second, before: third } }]);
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
    expect((await control).request().postDataJSON()).toEqual({
      rank: { after: twoBeforeLast, before: beforeLast },
    });
    expect(patches).toEqual([
      { rank: { after: second, before: third } },
      { rank: { before: second } },
      { rank: { after: twoBeforeLast, before: beforeLast } },
    ]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): it opens the shortcut help from a focused row and types in its filter box, then moves by key.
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
  expect(patches).toEqual([{ rank: { after: keys[1], before: keys[2] } }]);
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
  expect(patches).toEqual([{ body: { rank: { after: b, before: c } }, key: a }]);

  await page.locator(`tr[data-issue-row="${d}"] [data-issue-link]`).click();
  await expect(page).toHaveURL(new RegExp(`/${d}(?:[?#].*)?$`));
  await expect(page.getByText("Measure the cold start").first()).toBeVisible();
  await page.goBack();
  await expect(page).toHaveURL(/\/issues$/);
  await expect(page.getByRole("heading", { level: 1, name: "Issues" })).toBeVisible();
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
      { body: { rank: { after: b, before: c } }, key: a },
      { body: { rank: { after: d } }, key: c },
    ]);
    await expect.poll(boardOrder).toEqual([b, a, d, c]);
  } else {
    await expect(unsent).toBeVisible();
    await expect.poll(boardOrder).toEqual([b, a, c, d]);
  }
  await expect.poll(shown).toEqual(await boardOrder());
});

// SLOW(>=2s): Alice reorders two issues through the API while Bob's page hears no event, then Bob moves an issue between them and the list read after the refusal is held.
test("a move whose two shown neighbours were reordered under the page is refused, puts the order back, says why, and reads the list again", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const [x, a, b] = await seedInOrder("AA", [
    "Draft the migration plan",
    "Book the design review",
    "Ship the audit log",
  ]);
  if (x === undefined || a === undefined || b === undefined) {
    throw new Error("The seed holds fewer than three issues.");
  }
  const events = await holdLiveEvents(page);
  const shown = shownOn(page);
  await page.setViewportSize(viewport);
  await page.goto("/issues");
  await expect.poll(shown).toEqual([x, a, b]);
  const kept = await storedRanks([x]);

  events.hold();
  await patchIssue(b, { rank: { before: a } });
  expect(await boardOrder()).toEqual([x, b, a]);
  const reread = await holdRequests(page, "GET", /\/api\/v2\/issues\?/);
  const refused = page.waitForResponse((response) => isMoveOf(x)(response.request()));
  await rowsOf(page).nth(0).focus();
  await page.keyboard.press("Shift+J");
  const answer = await refused;
  expect(answer.request().postDataJSON()).toEqual({ rank: { after: a, before: b } });
  expect(answer.status()).toBe(400);
  const problem = await answer.text();
  expect(JSON.parse(problem).code).toBe("RANK_INPUT");
  expect(problem).toMatch(/rank neighbou?rs are not ordered/);
  await expect(
    page.getByRole("alert").filter({ hasText: /rank neighbou?rs are not ordered/ })
  ).toBeVisible();
  await expect
    .poll(() => reread.count(), { message: "the list read after the refusal" })
    .toBeGreaterThan(0);
  await expect.poll(shown, "the order put back while the new read is held").toEqual([x, a, b]);
  expect(await storedRanks([x]), "the refused issue's stored rank").toEqual(kept);

  await reread.release();
  await expect.poll(shown, "the order the new read answers").toEqual([x, b, a]);
  events.release();
  await afterPress(page);
  await expect.poll(shown).toEqual([x, b, a]);
  expect(await boardOrder()).toEqual([x, b, a]);
  expect(await storedRanks([x]), "the refused issue's stored rank").toEqual(kept);
});
