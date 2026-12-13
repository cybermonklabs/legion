/** @stack real the server commits a held Reply, takes a dismissal from another tab, and the page
 *  reads its Inbox back live */
import { inboxThreadRow } from "@legion/contracts";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, dismissInbox, listComments, listMyReplies } from "./api";
import { row } from "./dismissed-view";
import { holdFirstRequest } from "./editor";
import { frameAndTask, tabWalk } from "./focus";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { inboxList, inboxPane, paneScroller, selectedRow } from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const REPLY = "Then I take it from six.";
const PAGER = "Who holds the pager?";
const RUNBOOK = "Is the runbook current?";

async function selectWithKeys(page: Page, id: string): Promise<void> {
  await expect(selectedRow(page)).toHaveCount(1);
  const ids = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((drawn) => drawn.getAttribute("data-inbox-row")));
  // The selection is settled on one row, and no write or live event changes the seeded Inbox
  // before these keys, so this read is the row their moves start from.
  const from = ids.indexOf(await selectedRow(page).getAttribute("data-inbox-row"));
  const to = ids.indexOf(id);
  expect(from).toBeGreaterThanOrEqual(0);
  expect(to, `${id} among the rows ${ids.join(", ")}`).toBeGreaterThanOrEqual(0);
  for (let at = from; at !== to; at += to > from ? 1 : -1) {
    await page.keyboard.press(to > from ? "j" : "k");
  }
  await expect(row(page, id)).toHaveAttribute("data-inbox-selected", "true");
}

async function dismissElsewhere(thread: string): Promise<void> {
  const { rows } = await listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  const listed = (rows ?? []).map(inboxThreadRow).find((entry) => entry.thread_id === thread);
  if (listed === undefined || listed.kind === "agent") {
    throw new Error(`alice's Inbox does not list the comment thread ${thread}`);
  }
  await dismissInbox({
    seen_replies: { [replyRowId(thread)]: { version: listed.version } },
    threads: [replyRowId(thread)],
  });
}

/** Resolves once a read of the Inbox's rows that the page asked for after `after` resolved has
 *  answered, so a live read made while the Reply's response was held does not count. */
async function inboxReadAfter(page: Page, after: Promise<unknown>): Promise<void> {
  let answered = false;
  void after.then(() => {
    answered = true;
  });
  const request = await page.waitForRequest((request) => {
    const url = new URL(request.url());
    return (
      answered &&
      request.method() === "GET" &&
      url.pathname === "/api/v1/me/replies" &&
      url.searchParams.get("state") === "inbox"
    );
  });
  const response = await request.response();
  expect(response?.ok(), "the page read its Inbox back after the Reply's response").toBe(true);
  await response?.finished();
}

const cases = [
  {
    dismissWhilePending: true,
    title:
      "another tab dismissing a thread while its Inbox Reply is pending leaves the focus on the body and scrolls nothing once the Reply lands @webkit",
  },
  {
    dismissWhilePending: false,
    title:
      "an Inbox Reply keeps its Send focused through its read-back, and another tab's dismissal after it leaves the focus on the body and scrolls nothing @webkit",
  },
] as const;

for (const { dismissWhilePending, title } of cases) {
  // @webkit: the column's switch takes the focused Send away, the focus fixup WebKit makes with
  // no `focusout` (e2e/README.md, `webkit`).
  // SLOW(>=2s): seed two threads, commit a Reply whose response is held, then dismiss elsewhere.
  test(title, async ({ browser }) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
    const thread = await seedCommentThread(issue.key, PAGER, "I do, until six.");
    const next = await seedCommentThread(issue.key, RUNBOOK, "It was checked last week.");
    const commentsPath = `/api/v1/issues/${issue.key}/comments`;
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto("/");
      await expect(inboxList(page).locator("[data-inbox-row]")).toHaveCount(2);
      await expect(row(page, replyRowId(thread))).toBeVisible();
      await expect(row(page, replyRowId(next))).toBeVisible();
      // The pointer leaves the list, so it holds no row under it, and the keymap takes the keys
      // from the body.
      await page.mouse.move(0, 0);
      await page.locator("body").focus();
      await selectWithKeys(page, replyRowId(thread));
      await page.keyboard.press("l");
      await expect(paneScroller(page)).toBeFocused();
      const pane = inboxPane(page);
      const box = pane.getByRole("textbox", { name: "Reply" });
      const tab = tabWalk(page, 40);
      await tab(box, "Tab reaches the reply box");
      await page.keyboard.type(REPLY);
      const send = pane.getByRole("button", { name: /^(Send|Sending…)$/ });
      await tab(send, "Tab reaches the reply box's Send");
      const post = await holdFirstRequest(page, new RegExp(`${commentsPath}$`), {
        method: "POST",
      });
      await page.keyboard.press("Enter");
      const held = await post.held;
      const committed = await held.fetch();
      let released = false;
      try {
        expect(committed.ok(), "the server committed the Reply whose response is held").toBe(true);
        await expect(send).toHaveText("Sending…");
        await expect(send).toHaveAttribute("aria-disabled", "true");
        await expect(send).not.toHaveAttribute("disabled");
        await expect(send).toBeFocused();

        const releaseReply = async () => {
          const answered = page.waitForResponse(
            (response) =>
              response.request().method() === "POST" &&
              new URL(response.url()).pathname === commentsPath
          );
          const readBack = inboxReadAfter(page, answered);
          released = true;
          await held.fulfill({ response: committed });
          expect((await answered).ok()).toBe(true);
          await readBack;
          expect(
            await listComments(issue.key),
            "the server keeps the reader's Reply"
          ).toContainEqual(expect.objectContaining({ body: REPLY, reply_to: thread }));
        };

        if (!dismissWhilePending) {
          await releaseReply();
          await frameAndTask(page);
          await expect(row(page, replyRowId(thread))).toHaveAttribute(
            "data-inbox-selected",
            "true"
          );
          await expect(pane).toContainText(PAGER);
          await expect(box).toHaveValue("");
          await expect(send).toHaveText("Send");
          await expect(send).not.toHaveAttribute("aria-disabled", "true");
          await expect(send).toBeFocused();
        }

        const focused = await send.evaluateHandle((node) => node);
        const offsets = await scrollOffsets(page);
        const before = await offsets();
        await dismissElsewhere(thread);
        await expect(row(page, replyRowId(thread))).toHaveCount(0);
        if (dismissWhilePending) {
          await frameAndTask(page);
          await expect(pane).toContainText(PAGER);
          await expect(send).toHaveText("Sending…");
          await expect(send).toHaveAttribute("aria-disabled", "true");
          expect(
            await focused.evaluate((node) => node === document.activeElement),
            "the retained composer's held Send keeps the focus after the live removal"
          ).toBe(true);
          expect(await offsets(), "nothing scrolled as the row left").toEqual(before);
          await releaseReply();
        }

        await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", replyRowId(next));
        await expect(pane).toContainText(RUNBOOK);
        await expect(pane).not.toContainText(PAGER);
        expect(
          await focused.evaluate((node) => node.isConnected),
          "the focused Send left the page, so the row reads a real loss"
        ).toBe(false);
        await expectStillOnBody(
          page,
          offsets,
          before,
          "another tab's dismissal took the Reply's thread and the column showed the next thread"
        );
      } finally {
        if (!released) await held.fulfill({ response: committed });
      }
    } finally {
      await alice.close();
    }
  });
}
