/** @stack real the Conversation outline keeps the focus where the reader is: a read that takes
 *  away the focused row with no act of the reader's leaves the focus on the page's body and
 *  scrolls nothing; a held Conversation chord yields to a control the reader moved to, also when a
 *  live update takes that control away; Conversation opens on the first open question that waits
 *  on the reader in the tree's order, inside the window at 1440 and 390 px, else on its first row;
 *  and Conversation shown again after another tab has the focus on a tree row in the window, where
 *  the page stands as before */

import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import {
  answerAsk,
  baseUrl,
  createIssue,
  createProject,
  e2eAgentToken,
  handAskOn,
  patchIssue,
  userHeaders,
} from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { heldFrameCount, holdFrames, releaseFrames } from "./held-frames";
import { detailsControl, gotoIssue, marginShell, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { historyPanel } from "./issue-page-m";
import { expectView, viewTab } from "./issue-views";
import { onBody } from "./keyboard-issue";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "TREEFOCUS";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const DESK = { height: 900, width: 1440 } as const;

const PHONE = { height: 844, width: 390 } as const;

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string, parent?: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "Where the focus stands" });
    made = true;
  }
  return (
    await createIssue({ project: PROJECT, title, ...(parent === undefined ? {} : { parent }) })
  ).key;
}

async function send(path: string, body: object, as: string): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function comment(key: string, under: string, body: string, as: string): Promise<string> {
  const response = await send(`/api/v2/issues/${key}/comments`, { body, under }, as);
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function ask(key: string, under: string, question: string): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: [{ label: "Left" }, { label: "Right" }], question, under },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  const asked: { readonly id: string } = await response.json();
  return asked.id;
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

function focusedRow(page: Page): Promise<string | null> {
  return page.evaluate(() => document.activeElement?.getAttribute("data-tree-row") ?? null);
}

function firstRow(page: Page): Promise<string | null> {
  return page.evaluate(
    () =>
      document.querySelector("[role=tree] [data-tree-row]")?.getAttribute("data-tree-row") ?? null
  );
}

function wholeInWindow(row: Locator): Promise<boolean> {
  return row.evaluate((element) => {
    const box = element.getBoundingClientRect();
    return box.top >= 0 && box.bottom <= window.innerHeight;
  });
}

function startsInWindow(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const top = document.activeElement?.getBoundingClientRect().top ?? Number.NaN;
    return top >= 0 && top < window.innerHeight;
  });
}

function placeOf(row: Locator): Promise<number> {
  return row.evaluate((element) => Math.round(element.getBoundingClientRect().top));
}

async function landed(page: Page): Promise<void> {
  await expect
    .poll(() => focusedRow(page), { message: "the tree opened with the focus on no row" })
    .not.toBeNull();
}

// SLOW(>=2s): one page load, and a post its writer deletes, read again from the live feed.
test("tree-focus-taken: a read that takes away the focused row with no act of the reader's leaves the focus on the page's body and scrolls nothing", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const key = await newIssue("A row another person takes away");
  const kept = await comment(key, `dispatch://${key}`, "A post that stays.", "alice");
  const gone = await comment(key, `dispatch://${key}`, "A post its writer takes away.", "bob");
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const goneRow = rowOf(page, `comment/${gone}`);
  await expect(goneRow).toBeVisible();
  await landed(page);
  await goneRow.focus();
  await expect(goneRow).toBeFocused();
  await nextFrames(page);
  const offsets = await scrollOffsets(page);
  const before = await offsets();
  const deleted = await fetch(new URL(`/api/v2/comments/${gone}`, baseUrl), {
    body: "{}",
    headers: { ...(await userHeaders("bob")), "Content-Type": "application/json" },
    method: "DELETE",
  });
  expect(deleted.ok, `the writer deletes the post: ${await deleted.clone().text()}`).toBe(true);
  await expect(goneRow, "the live read still draws the deleted post").toHaveCount(0);
  await expect(rowOf(page, `comment/${kept}`)).toBeVisible();
  await expectStillOnBody(
    page,
    offsets,
    before,
    "another person's write took the focused row away"
  );
});

// SLOW(>=2s): a Conversation chord held across a parent link that a live update takes away.
test("tree-focus-held-chord: a held Conversation chord yields after the reader moves to a parent link that a live update removes @webkit", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const parentKey = await newIssue("The reader's later place");
  const key = await newIssue("Conversation waits for its frame", parentKey);
  const post = await comment(key, `dispatch://${key}`, "A row for the chord to reach.", "alice");
  await gotoIssue(page, `/issues/${key}/activity?conversation=tree`);
  await expect(historyPanel(page)).toBeVisible();
  await openDetails(page);
  const details = marginShell(page);
  const parent = detailsRow(page, PROPERTY_LABELS.parent).getByRole("link", {
    exact: true,
    name: parentKey,
  });
  await expect(parent).toBeVisible();
  const opener = detailsControl(page);
  await opener.focus();
  await expect(opener).toBeFocused();
  await nextFrames(page);
  await holdFrames(page);
  try {
    await page.keyboard.press("t");
    await page.keyboard.press("c");
    await expect(page).toHaveURL(`/issues/${key}/conversation?conversation=tree`);
    const row = rowOf(page, `comment/${post}`);
    await expect(row, "the chord's landing chose no row").toHaveAttribute("aria-selected", "true");
    expect(await heldFrameCount(page), "the chord's landing asked for no frame").toBeGreaterThan(0);
    await parent.focus();
    await expect(parent).toBeFocused();
    await page.keyboard.press("Shift");
    const cleared = await patchIssue(key, { parent: null }, { login: "bob" });
    expect(cleared.parent, "another person did not clear the parent").toBeNull();
    await expect(parent, "a cleared parent still draws the parent's link").toHaveCount(0);
    await expect(details, "the live update closed Details").toBeVisible();
    await expect
      .poll(() => onBody(page), {
        message: "the parent's link went and the focus stayed off the body",
      })
      .toBe(true);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    await releaseFrames(page);
    await nextFrames(page);
    await expectStillOnBody(page, offsets, before, "the held Conversation landing ran");
  } finally {
    await releaseFrames(page);
  }
});

// SLOW(>=2s): forty posts and two questions written, then six page loads at two sizes.
test("tree-focus-landing: Conversation opens on the first open question that waits on the reader in the tree's order, whole in the window at 1440 and 390 px, not on the one under the reader's own post; with that one asked back, on the next that waits on the reader; with none waiting, on the first row, unscrolled", async ({
  page,
}) => {
  const key = await newIssue("Where Conversation opens");
  for (let older = 1; older <= 40; older += 1) {
    await comment(key, `dispatch://${key}`, `Older words, number ${older}.`, "session");
  }
  const waiting = await ask(key, `dispatch://${key}`, "Which of the two ships first?");
  const own = await comment(key, `dispatch://${key}`, "A post of the reader's own.", "alice");
  const near = await ask(key, `dispatch://${key}/comment/${own}`, "And which one under it?");
  for (const size of [DESK, PHONE]) {
    await test.step(`${size.width} px, a question waits`, async () => {
      await page.setViewportSize(size);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const row = rowOf(page, `ask/${waiting}`);
      await expect
        .poll(() => focusedRow(page), {
          message: "Conversation did not open on the first question that waits on the reader",
        })
        .toBe(`ask/${waiting}`);
      await expect(row).toHaveAttribute("aria-selected", "true");
      await expect(row, "the question that waits first carries no ring").toHaveAttribute(
        "data-tree-here",
        ""
      );
      await expect
        .poll(() => wholeInWindow(row), {
          message: "the first waiting question is not in the window",
        })
        .toBe(true);
      const top = rowOf(page, (await firstRow(page)) ?? "");
      expect(
        await top.evaluate((element) => element.getBoundingClientRect().bottom <= 0),
        "the seed put the question on the first screen"
      ).toBe(true);
    });
  }
  for (const [person, opens] of [
    ["bob", near],
    ["alice", waiting],
  ] as const) {
    await handAskOn(waiting, person);
    for (const size of [DESK, PHONE]) {
      await test.step(`${size.width} px, the first question waits on ${person}`, async () => {
        await page.setViewportSize(size);
        await page.goto(`/issues/${key}/conversation?conversation=tree`);
        await expect
          .poll(() => focusedRow(page), {
            message: `with the first question waiting on ${person}, Conversation opened on another row`,
          })
          .toBe(`ask/${opens}`);
        await expect(rowOf(page, `ask/${opens}`)).toHaveAttribute("data-tree-here", "");
      });
    }
  }
  await comment(key, `dispatch://${key}/ask/${waiting}`, "Which two do you mean?", "alice");
  for (const size of [DESK, PHONE]) {
    await test.step(`${size.width} px, the first question asked back`, async () => {
      await page.setViewportSize(size);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await expect
        .poll(() => focusedRow(page), {
          message: "Conversation opened on a question that waits on its asker",
        })
        .toBe(`ask/${near}`);
      await expect(
        rowOf(page, `ask/${near}`),
        "the question that waits on the reader carries no ring"
      ).toHaveAttribute("data-tree-here", "");
    });
  }
  await answerAsk(waiting, { expected_edited_at: null, selected: ["Left"] });
  await answerAsk(near, { expected_edited_at: null, selected: ["Right"] });
  for (const size of [DESK, PHONE]) {
    await test.step(`${size.width} px, no question waits`, async () => {
      await page.setViewportSize(size);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await expect(rowOf(page, `ask/${near}`)).toBeAttached();
      await landed(page);
      expect(await focusedRow(page), "Conversation did not open on the tree's first row").toBe(
        await firstRow(page)
      );
      expect(await page.evaluate(() => window.scrollY), "Conversation opened scrolled").toBe(0);
    });
  }
});

// SLOW(>=2s): forty posts, one page load, and Conversation shown again three times.
test("tree-focus-shown-again: after t s then t c, and after a press on Spec then on Conversation, the focus is on the row the reader had, where it stood; with that row scrolled away, on a row in the window, and the page stands as before", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const key = await newIssue("Conversation shown again");
  const posts: string[] = [];
  for (let at = 1; at <= 40; at += 1) {
    posts.push(await comment(key, `dispatch://${key}`, `Thought ${at} about the log.`, "session"));
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${posts[39]}`)).toBeAttached();
  await landed(page);
  const had = rowOf(page, `comment/${posts[35]}`);
  await had.evaluate((element) => {
    element.scrollIntoView({ block: "center" });
    element.focus({ preventScroll: true });
  });
  await expect(had).toBeFocused();
  await nextFrames(page);
  const read = await placeOf(had);

  await had.evaluate((element) => element.blur());
  await expect(page.locator("body")).toBeFocused();
  await page.keyboard.press("t");
  await page.keyboard.press("s");
  await expectView(page, "Spec");
  await page.keyboard.press("t");
  await page.keyboard.press("c");
  await expectView(page, "Conversation");
  await expect(had, "t s then t c left the focus off the row the reader had").toBeFocused();
  expect(await placeOf(had), "the row moved when Conversation came back").toBe(read);

  for (const view of ["Spec", "Conversation"] as const) {
    await viewTab(page, view).evaluate((tab) => tab.focus({ preventScroll: true }));
    await page.keyboard.press("Enter");
    await expectView(page, view);
  }
  await expect(
    had,
    "a press on Conversation left the focus off the row the reader had"
  ).toBeFocused();
  expect(await placeOf(had), "the row moved when Conversation came back").toBe(read);

  await rowOf(page, `comment/${posts[0]}`).evaluate((element) =>
    element.scrollIntoView({ block: "start" })
  );
  await nextFrames(page);
  expect(await wholeInWindow(had), "the reader's row is still in the window").toBe(false);
  const offsets = await scrollOffsets(page);
  const before = await offsets();
  await had.evaluate((element) => element.blur());
  await expect(page.locator("body")).toBeFocused();
  await page.keyboard.press("t");
  await page.keyboard.press("s");
  await expectView(page, "Spec");
  await page.keyboard.press("t");
  await page.keyboard.press("c");
  await expectView(page, "Conversation");
  await expect
    .poll(() => focusedRow(page), { message: "Conversation came back with the focus on no row" })
    .not.toBeNull();
  expect(await startsInWindow(page), "the focused row is not in the window").toBe(true);
  await nextFrames(page);
  expect(await offsets(), "Conversation came back scrolled").toEqual(before);
});

// SLOW(>=2s): three posts, one page load, and Conversation shown again once.
test("tree-focus-shown-again-low: in a window too low for any row, Conversation shown again leaves the focus on its tab", async ({
  page,
}) => {
  await page.setViewportSize(DESK);
  const key = await newIssue("Conversation in a low window");
  for (const thought of ["First", "Second", "Third"]) {
    await comment(key, `dispatch://${key}`, `${thought} thought about the log.`, "session");
  }
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await landed(page);
  await page.evaluate(() => window.scrollTo(0, 0));
  const rowsTop = await page.evaluate(
    () => document.querySelector("[role=tree] [data-tree-row]")?.getBoundingClientRect().top ?? 0
  );
  const tab = viewTab(page, "Conversation");
  const tabFoot = await tab.evaluate((element) => element.getBoundingClientRect().bottom);
  expect(rowsTop, "no room between the tab and the first row").toBeGreaterThan(tabFoot + 2);
  await page.setViewportSize({
    height: Math.floor((rowsTop + tabFoot) / 2),
    width: DESK.width,
  });
  await nextFrames(page);
  for (const view of ["Spec", "Conversation"] as const) {
    await viewTab(page, view).evaluate((element) => element.focus({ preventScroll: true }));
    await page.keyboard.press("Enter");
    await expectView(page, view);
  }
  await nextFrames(page);
  expect(
    await page.evaluate(() =>
      [...document.querySelectorAll("[role=tree] [data-tree-row]")].every(
        (row) => row.getBoundingClientRect().top >= window.innerHeight
      )
    ),
    "a row stands in the window"
  ).toBe(true);
  await expect(tab, "a row below the window took the focus").toBeFocused();
});
