import { type FakeSession, setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { inboxPane, selectRow } from "./inbox-pane";
import {
  asSession,
  holdReadMarks,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";

/**
 * Check c-r3 of dispatch://INFRA-6289 (R3): a reader who copies a sentence citing a comment gets
 * the comment's `dispatch://` address in the copy's plain text, where the page draws the comment's
 * citation, and a link to the comment's page in its rich text; pasted into a reply, the text
 * draws a reference to the comment that opens it.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The session that wrote the cited comment, live under a title, so its citation is certain. */
const CITED_AUTHOR: FakeSession = {
  ...THREAD_SESSION,
  session_id: sessionIds.reviewer,
  title: "Mirror reviewer",
};

/** The reply's first paragraph, which holds no reference. */
const LEAD = "The mirror has replayed the ledger to its last entry.";

// SLOW(>=2s): an issue, a live session list and a thread seeded, one cold load of the Inbox and
// its reading pane, a copy and a paste through the system clipboard, and a reply sent and drawn.
test("a copied sentence citing a comment holds the comment's address, and pasted into a reply draws a reference to the comment", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay the mirror" });
  await setLiveSessions([THREAD_SESSION, CITED_AUTHOR]);
  const cited = await createComment(
    issue.key,
    { body: "Hold the deploy until the mirror replays the whole ledger." },
    asSession(CITED_AUTHOR)
  );
  const address = `dispatch://${issue.key}/comment/${cited.id}`;
  const commentPage = `/issues/${issue.key}/comments/${cited.id}`;
  const citation = `${issue.key} · comment by ${CITED_AUTHOR.title}`;
  const sentence = `Read ${address} before you ship.`;
  const root = await seedCommentThread(
    issue.key,
    "Where does the deploy stand?",
    `${LEAD}\n\n${sentence}`
  );

  await holdReadMarks(page);
  await page.goto("/");
  await selectRow(page, replyRowId(root));
  const pane = inboxPane(page);
  const reply = pane.locator("[data-inbox-thread-turn]").filter({ hasText: "before you ship." });
  await expect(reply).toHaveCount(1);
  await expect(reply.locator(`a[data-dispatch-ref="${address}"]`)).toHaveText(citation);

  // The reader selects the reply's words, from its first character to its last, as a drag over
  // them does, and copies them with the platform's shortcut.
  const own = await reply.locator(".dispatch-markdown").evaluate((body) => {
    const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT, (node) =>
      node.textContent === "" ? NodeFilter.FILTER_SKIP : NodeFilter.FILTER_ACCEPT
    );
    const words: Text[] = [];
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      words.push(node as Text);
    }
    const first = words.at(0);
    const last = words.at(-1);
    const selection = document.getSelection();
    if (first === undefined || last === undefined || selection === null) {
      throw new Error("The reply holds no words to select.");
    }
    selection.setBaseAndExtent(first, 0, last, last.data.length);
    return selection.toString();
  });
  // The browser's own text of the selection draws the citation, where the copy writes the address.
  expect(own).toContain(`Read ${citation} before you ship.`);
  await page.keyboard.press("ControlOrMeta+C");
  const copied = await page.evaluate(async () => {
    const [item] = await navigator.clipboard.read();
    if (item === undefined) {
      throw new Error("The clipboard holds nothing.");
    }
    const html = await (await item.getType("text/html")).text();
    const links = Array.from(new DOMParser().parseFromString(html, "text/html").links, (link) => ({
      href: link.getAttribute("href"),
      words: link.textContent,
    }));
    return { links, text: await (await item.getType("text/plain")).text() };
  });
  // The plain text is the browser's own, paragraph break and all, with the comment's address in
  // place of the citation drawn over it.
  expect(copied.text).toBe(own.replace(citation, address));
  expect(copied.text).toBe(`${LEAD}\n\n${sentence}`);
  // The rich text links the comment's page on this Dispatch, under the words the page drew.
  expect(copied.links).toEqual([{ href: new URL(commentPage, page.url()).href, words: citation }]);

  // Pasted into the thread's reply box and sent, the text draws a reference to the comment.
  const field = pane.getByRole("textbox", { name: "Reply" });
  await field.click();
  await page.keyboard.type("Pasted: ");
  await page.keyboard.press("ControlOrMeta+V");
  await expect(field).toHaveValue(`Pasted: ${copied.text}`);
  await pane.getByRole("button", { name: "Send" }).click();
  const pasted = pane.locator("[data-inbox-thread-turn]").filter({ hasText: "Pasted: " });
  await expect(pasted).toHaveCount(1);
  const link = pasted.locator(`a[data-dispatch-ref="${address}"]`);
  await expect(link).toHaveText(citation);
  await expect(link).toHaveAttribute("href", commentPage);
});
