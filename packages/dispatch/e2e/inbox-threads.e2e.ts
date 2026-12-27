/** @stack real the drawer's own bar is read after a navigation cancels the first agents read, which
 *  a recording answers with the cancelled entry */
import { openAgents, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject } from "./api";
import { openFilterPanel } from "./filters";
import { openDrawerRow } from "./inbox-drawer";
import { inboxPane, inboxRow, paneScroller, selectRow } from "./inbox-pane";
import {
  asSession,
  replyRowId,
  seedCommentThread,
  seedThirteen,
  THREAD_SESSION,
} from "./inbox-threads";
import { pressOnceTheShellListens } from "./keyboard";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

/**
 * The two rows of the Inbox's thread family that need the real stack, each with the reason it
 * is not a stubbed row above it. The rest - the old Replies address and the Type filter over
 * the one list - is in `inbox-threads.stub.e2e.ts`.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

// It is no stubbed row: it opens the Inbox and then navigates to another page while the shell's
// `GET /api/v1/agents` is still in flight, so a recording of it holds that read cancelled, with
// no body. `routeFromHAR` serves the first entry that matches a URL, so every replay is given
// the empty one and the Agents page draws "Could not load agents" instead of its heading.
test("the drawer's own bar filters the drawer alone, and the Inbox page keeps its list", async ({
  browser,
}) => {
  await seedThirteen();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The Inbox page, narrowed to its Comment and Message rows - the two comment threads and the
    // message thread: the list the drawer must not touch.
    await page.goto("/?type=comment,message");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);

    // The drawer is offered on every page but the Inbox itself, so the reader opens it with `i`
    // from a page of its own.
    await openAgents(page);
    await page.keyboard.press("i");
    const drawer = page.getByTestId("inbox-drawer");
    await expect(drawer).toBeVisible();
    const drawerRows = drawer.locator("[data-inbox-row]");
    await expect(drawerRows).toHaveCount(13);

    // The drawer's row has one filter trigger, and the panel it opens is portalled to the body.
    await openFilterPanel(page, drawer);
    await page.getByRole("button", { name: "Filter by type" }).click();
    const options = page.getByRole("listbox", { name: "Type options" });
    await options.getByRole("option", { name: /^Agent message, / }).click();
    await expect(drawerRows).toHaveCount(4);
    // The drawer's pick is its own: the address under it never moved.
    await expect(page).toHaveURL(/\/agents$/);

    await page.keyboard.press("Escape");
    await drawer.getByRole("button", { name: "Close" }).click();
    await expect(drawer).toHaveCount(0);
    await page.goto("/?type=comment,message");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    await expect(
      page.getByRole("button", { name: "Remove Type: Agent message filter" })
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// ---------------------------------------------------------------------------
// A3: a long reply, shown whole.
// ---------------------------------------------------------------------------

/** Forty lines holding a list, a fenced code block and a table: a reply no surface may clamp. */
const LONG_REPLY = [
  "Here is the whole rollout note, in full.",
  "",
  ...Array.from({ length: 10 }, (_, index) => `- Step ${index + 1} of the mirror replay.`),
  "",
  "```sh",
  ...Array.from({ length: 6 }, (_, index) => `dispatch replay --window ${index + 1}h`),
  "```",
  "",
  "| Window | Attempts |",
  "| --- | --- |",
  ...Array.from({ length: 6 }, (_, index) => `| ${index + 1}h | ${index + 2} |`),
  "",
  ...Array.from({ length: 7 }, (_, index) => `Closing note ${index + 1} on the replay budget.`),
  "",
  "The last line of the reply, which has to be reachable.",
].join("\n");

const LAST_LINE = "The last line of the reply, which has to be reachable.";

/**
 * Whether any element of the drawn message is clamped: a `line-clamp-*` class, or a box that
 * hides what does not fit in it. An element whose overflow is visible hides nothing - an
 * inline link's own hit-box padding (`.dispatch-inline-link`, 6px above and below a 16px line
 * box) paints past its line and cuts no word - so only a box that clips is a fault, and each
 * one names its classes so the clamp can be found.
 */
async function clampedParts(turn: Locator): Promise<string[]> {
  return turn.evaluate((node) => {
    const faults: string[] = [];
    for (const element of [node, ...node.querySelectorAll("*")]) {
      if (!(element instanceof HTMLElement)) continue;
      if (/\bline-clamp-/.test(element.className)) faults.push(`clamped: ${element.tagName}`);
      const clips = getComputedStyle(element).overflowY !== "visible";
      if (clips && element.scrollHeight > element.clientHeight + 1) {
        faults.push(
          `cut: ${element.tagName}.${element.className} ${element.scrollHeight} > ${element.clientHeight}`
        );
      }
    }
    return faults;
  });
}

// It is no stubbed row either: it carries `@phone`, and the `iphone` project runs none.
// SLOW(>=2s): it seeds an issue and a thread with a forty-line reply, signs in, loads the Inbox and
// then the Agents page with the Inbox drawer open, reads the whole reply in each and walks every
// element of it for a clamp.
test("a long reply shows whole in the reading pane and on a card @phone", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const thread = await seedCommentThread(issue.key, "How far does the replay go?", LONG_REPLY);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(inboxRow(page, replyRowId(thread))).toBeVisible();
    // The pane shows the thread of the row the reader picks, beside the list or in its place.
    // In the drawer the reader opens the row before its card draws the thread.
    await selectRow(page, replyRowId(thread));
    await expectWholeReply(inboxPane(page).locator("[data-inbox-thread-body]"));

    await openAgents(page);
    await pressOnceTheShellListens(page, "i");
    const drawer = page.getByRole("dialog", { name: "Inbox" });
    await expect(drawer).toBeVisible();
    const card = await openDrawerRow(page, replyRowId(thread));
    await expectWholeReply(card.locator("[data-inbox-thread-body]"));
  } finally {
    await alice.close();
  }
});

/** The long reply as `body` draws it: as what it is - a list, a code block and a table - with
 *  its last line reachable by scrolling, and nothing of it clamped or cut. */
async function expectWholeReply(body: Locator): Promise<void> {
  await expect(body).toBeVisible();
  const turn = body.locator("[data-inbox-thread-turn]").last();
  await expect(turn.locator("li")).toHaveCount(10);
  await expect(turn.locator("pre")).toHaveCount(1);
  await expect(turn.locator("table")).toHaveCount(1);
  await expect(turn.locator("table td")).toHaveCount(12);
  const last = turn.getByText(LAST_LINE);
  await last.scrollIntoViewIfNeeded();
  await expect(last).toBeInViewport();
  expect(await clampedParts(turn)).toEqual([]);
}

// SLOW(>=2s): open a real question and use its menu without a pointer.
test("the opened Inbox More keeps option and navigation keys inside the menu", async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror plan" });
  const ask = await createAsk(
    issue.key,
    {
      options: [{ label: "Morning" }, { label: "Evening" }],
      question: "Which checkpoint should we keep?",
    },
    asSession()
  );
  await createAsk(issue.key, { question: "What changed in the other reply?" }, asSession());
  await page.setViewportSize({ height: 900, width: 1024 });
  await page.goto("/");
  await selectRow(page, ask.id);
  const card = inboxPane(page);
  const more = card.locator("[data-ask-more]");
  const other = card.getByRole("radio", { exact: true, name: "Other" });
  const copy = card.getByRole("menuitem", { name: /^Copy reference / });
  await expect(other).toBeVisible();
  await expect(more).toHaveCount(1);
  await paneScroller(page).focus();
  await more.evaluate((button) => (button as HTMLButtonElement).click());
  await expect(copy).toBeVisible();
  await expect.soft(more).toBeFocused();
  await more.focus();
  await page.keyboard.press("0");
  await expect.soft(other).not.toBeChecked();
  await expect.soft(more).toBeFocused();
  await copy.focus();
  const address = page.url();
  await page.keyboard.press("j");
  await page.keyboard.press("k");
  await page.keyboard.press("x");
  await expect.soft(page).toHaveURL(address);
  await expect.soft(page.getByRole("toolbar", { name: "Selected rows" })).toHaveCount(0);
  await expect.soft(copy).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(copy).toHaveCount(0);
  await expect(more).toBeFocused();
  await paneScroller(page).focus();
  await page.keyboard.press("0");
  await expect(other).toBeChecked();
  await expect(card.locator("[data-ask-answer]")).toBeFocused();
});
