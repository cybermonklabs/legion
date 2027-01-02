/** @stack real The Issues page lists every project's open issues in the one board order and moves them. */
import { createIssue, createProject, patchIssue } from "./api";
import { holdRequests } from "./held-press";
import {
  boardOrder,
  dragOnto,
  everyRow,
  expectContinued,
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
import { expect, test } from "./test";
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

// SLOW(>=2s): two readers each move an issue while both moves are held, then the moves land one after the other.
test("two readers who move at nearly the same time both land, and both open pages show the committed order", async ({
  browser,
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  const [a1, a2, a3, a4] = await seedInOrder("AA", ["One", "Two", "Three", "Four"]);
  if (a1 === undefined || a2 === undefined || a3 === undefined || a4 === undefined) {
    throw new Error("The seed holds fewer than four issues.");
  }
  expect(await boardOrder()).toEqual([a1, a2, a3, a4]);
  const alice = await asUser(browser, "alice", { viewport });
  try {
    const other = await alice.newPage();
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

    const aliceLanded = other.waitForResponse((response) => isMoveOf(a2)(response.request()));
    await aliceMoves.release();
    expect((await aliceLanded).status()).toBe(200);
    expect(await boardOrder()).toEqual([a1, a3, a2, a4]);
    const bobLanded = page.waitForResponse((response) => isMoveOf(a3)(response.request()));
    await bobMoves.release();
    expect((await bobLanded).status()).toBe(200);
    expect(await boardOrder()).toEqual([a1, a2, a4, a3]);
    for (const reader of [page, other]) {
      await expect.poll(shownOn(reader)).toEqual([a1, a2, a4, a3]);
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
