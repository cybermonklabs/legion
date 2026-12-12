/** @stack real
 *  The drawn citation and the copied address read back the comment the row wrote, its author
 *  named by the live session list, and the pasted reply is a write the server stores and the
 *  thread then reads back and draws: a read of the row's own write. */
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject, listMyReplies } from "./api";
import { literal, waitingOf } from "./dashboard-support";
import { inboxRow, selectRow } from "./inbox-pane";
import { openThread } from "./inbox-read-marks";
import {
  asSession,
  OTHER_SESSION,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { conversationTurn } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";

/**
 * A reader who copies a sentence citing a comment gets the comment's `dispatch://` address in the
 * copy's plain text, where the page draws the comment's citation, and a link to the comment's page
 * in its rich text; pasted into a reply, the text draws a reference to the comment that opens it.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The reply's first paragraph, which holds no reference. */
const LEAD = "The mirror has replayed the ledger to its last entry.";

// SLOW(>=2s): an issue, a live session list and a thread seeded, a copy and paste through the
// system clipboard, and a reply sent from the Inbox and read back there on a fresh load.
test("a copied sentence citing a comment holds the comment's address, and pasted into a reply draws a reference to the comment", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay the mirror" });
  // The session that wrote the cited comment, live under a title, so its citation is certain.
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  const cited = await createComment(
    issue.key,
    { body: "Hold the deploy until the mirror replays the whole ledger." },
    asSession(OTHER_SESSION)
  );
  const address = `dispatch://${issue.key}/comment/${cited.id}`;
  const commentPage = `/issues/${issue.key}/comments/${cited.id}`;
  const citation = `${issue.key} · comment by ${OTHER_SESSION.title}`;
  const sentence = `Read ${address} before you ship.`;
  const root = await seedCommentThread(
    issue.key,
    "Where does the deploy stand?",
    `${LEAD}\n\n${sentence}`
  );

  const pane = await openThread(page, root);
  await page.mouse.move(0, 0);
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

  // Pasted into the thread's reply box and sent, the text draws a reference to the comment. The
  // reply keeps the thread in the Inbox, read; the stored reply is read back in its thread on a
  // fresh load of the Inbox.
  const rowId = replyRowId(root);
  const listed = async () =>
    ((await listMyReplies({ kind: ["reply"], state: "inbox" })).rows ?? []).find(
      (thread) => thread.thread_id === root
    )?.unread;
  expect(await listed(), "alice's row of the thread before her reply").toBe(true);
  const field = pane.getByRole("textbox", { name: "Reply" });
  await field.click();
  await page.keyboard.type("Pasted: ");
  await page.keyboard.press("ControlOrMeta+V");
  await expect(field).toHaveValue(`Pasted: ${copied.text}`);
  await pane.getByRole("button", { name: "Send" }).click();
  await expect.poll(listed, { message: "alice's row of the thread after her reply" }).toBe(false);
  await expect(inboxRow(page, rowId)).toHaveAttribute("data-inbox-selected", "true");
  await page.reload();
  const row = inboxRow(page, rowId);
  await expect(row).toBeVisible();
  await expect(row.getByRole("img", { exact: true, name: "Unread" })).toHaveCount(0);
  await selectRow(page, rowId);
  const pasted = pane.locator("[data-inbox-thread-turn]").filter({ hasText: "Pasted: " });
  await expect(pasted).toHaveCount(1);
  const link = pasted.locator(`a[data-dispatch-ref="${address}"]`);
  await expect(link).toHaveText(citation);
  await expect(link).toHaveAttribute("href", commentPage);
});

/** Selects everything from the start of `from` to the end of `to`, as a drag from one to the
 *  other does (a drag takes the focus off a field the page focused), and copies it with the
 *  platform's shortcut: the browser's own text of the selection, and the clipboard's text/plain
 *  and the address of each link of its text/html. */
async function copyBetween(page: Page, from: Locator, to: Locator) {
  const own = await page.evaluate(
    ([start, end]) => {
      const selection = document.getSelection();
      if (document.activeElement instanceof HTMLElement) {
        document.activeElement.blur();
      }
      if (start === null || end === null || selection === null) {
        throw new Error("Nothing to select.");
      }
      const range = document.createRange();
      range.setStart(start, 0);
      range.setEnd(end, end.childNodes.length);
      selection.removeAllRanges();
      selection.addRange(range);
      return selection.toString();
    },
    [await from.elementHandle(), await to.elementHandle()] as const
  );
  await page.keyboard.press("ControlOrMeta+C");
  const copied = await page.evaluate(async () => {
    const [item] = await navigator.clipboard.read();
    if (item === undefined) {
      throw new Error("The clipboard holds nothing.");
    }
    const html = item.types.includes("text/html")
      ? await (await item.getType("text/html")).text()
      : "";
    const links = Array.from(
      new DOMParser().parseFromString(html, "text/html").links,
      (link) => link.getAttribute("href") ?? ""
    );
    return { links, text: await (await item.getType("text/plain")).text() };
  });
  return { ...copied, own };
}

// SLOW(>=2s): an issue, two cited comments, a live session list and a thread seeded, one cold
// load of the Inbox and its reading pane, and two copies through the system clipboard.
test("a copy that runs past one body, from a reply's head into its body or from one message into the next, holds the address of each reference in it", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay the mirror" });
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  const first = await createComment(
    issue.key,
    { body: "Hold the deploy." },
    asSession(OTHER_SESSION)
  );
  const second = await createComment(
    issue.key,
    { body: "The ledger replays in an hour." },
    asSession(OTHER_SESSION)
  );
  const firstAddress = `dispatch://${issue.key}/comment/${first.id}`;
  const secondAddress = `dispatch://${issue.key}/comment/${second.id}`;
  const citation = `${issue.key} · comment by ${OTHER_SESSION.title}`;
  const root = await seedCommentThread(
    issue.key,
    `Is ${firstAddress} still true?`,
    `Read ${secondAddress} before you ship.`
  );

  const turns = (await openThread(page, root)).locator("[data-inbox-thread-turn]");
  await page.mouse.move(0, 0);
  await expect(turns).toHaveCount(2);
  const asked = turns.filter({ hasText: "still true?" });
  const reply = turns.filter({ hasText: "before you ship." });
  await expect(asked.locator(`a[data-dispatch-ref="${firstAddress}"]`)).toHaveText(citation);
  await expect(reply.locator(`a[data-dispatch-ref="${secondAddress}"]`)).toHaveText(citation);
  const commentPage = (id: string) =>
    new URL(`/issues/${issue.key}/comments/${id}`, page.url()).href;

  // From the reply's head - its author, what it is on and its time - to the end of its body.
  const fromHead = await copyBetween(page, reply, reply.locator(".dispatch-markdown"));
  expect(fromHead.own).toContain(`Read ${citation} before you ship.`);
  expect(fromHead.text).toContain(`Read ${secondAddress} before you ship.`);
  expect(fromHead.text).not.toContain(citation);
  expect(fromHead.links).toContain(commentPage(second.id));

  // From the start of the first message's body to the end of the reply's.
  const acrossTwo = await copyBetween(
    page,
    asked.locator(".dispatch-markdown"),
    reply.locator(".dispatch-markdown")
  );
  expect(acrossTwo.own).toContain(`Is ${citation} still true?`);
  expect(acrossTwo.own).toContain(`Read ${citation} before you ship.`);
  expect(acrossTwo.text).toContain(`Is ${firstAddress} still true?`);
  expect(acrossTwo.text).toContain(`Read ${secondAddress} before you ship.`);
  expect(acrossTwo.text).not.toContain(citation);
  expect(acrossTwo.links).toEqual(
    expect.arrayContaining([commentPage(first.id), commentPage(second.id)])
  );
});

// SLOW(>=2s): an issue, a cited comment, a live session list and a citing comment seeded, one
// cold load of the issue's Conversation, and one copy through the system clipboard.
test("a copy of a comment on the issue page's Conversation holds the address of each reference in it", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay the mirror" });
  await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
  const cited = await createComment(
    issue.key,
    { body: "Hold the deploy." },
    asSession(OTHER_SESSION)
  );
  const address = `dispatch://${issue.key}/comment/${cited.id}`;
  const citation = `${issue.key} · comment by ${OTHER_SESSION.title}`;
  const citing = await createComment(
    issue.key,
    { body: `Read ${address} before you ship.` },
    asSession(THREAD_SESSION)
  );

  await page.goto(`/issues/${issue.key}/conversation`);
  const turn = conversationTurn(page, "comment", citing.id);
  const link = turn.locator(`a[data-dispatch-ref="${address}"]`);
  await expect(link).toHaveText(citation);
  // The inner locator is queried inside each body, so it names the link alone.
  const body = turn
    .locator(".dispatch-markdown")
    .filter({ has: page.locator(`a[data-dispatch-ref="${address}"]`) });
  await expect(body).toHaveCount(1);

  const copied = await copyBetween(page, body, body);
  expect(copied.own).toContain(`Read ${citation} before you ship.`);
  expect(copied.text).toContain(`Read ${address} before you ship.`);
  expect(copied.text).not.toContain(citation);
  expect(copied.links).toContain(
    new URL(`/issues/${issue.key}/comments/${cited.id}`, page.url()).href
  );
});

// SLOW(>=2s): an issue, a cited comment, a live session list and a comment thread seeded, one
// cold load of the issue's Dashboard, and one copy through the system clipboard.
test("a copy of a thread's words on the issue's Dashboard holds the address of each reference in it", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay the mirror" });
  await setLiveSessions([THREAD_SESSION]);
  // The reader's own comment, so its citation names a person: Dashboard's first load reads no
  // agent's name, so a session's comment cites an agent unnamed.
  const cited = await createComment(issue.key, { body: "Hold the deploy." });
  const address = `dispatch://${issue.key}/comment/${cited.id}`;
  // The reader's thread, whose reply they have not read: Dashboard lists it as what waits on them
  // and draws each of its writes through the row's own pass (`ThreadItem`'s `RowText`).
  const root = await seedCommentThread(
    issue.key,
    "Is the mirror ready?",
    `Read ${address} before you ship.`
  );
  await expect
    .poll(
      async () =>
        ((await listMyReplies({ issue: issue.key, state: "unread" })).rows ?? []).map(
          (row) => row.thread_id
        ),
      { message: "the reader's thread is not unread" }
    )
    .toContain(root);

  await page.goto(`/issues/${issue.key}/dashboard`);
  const item = waitingOf(page.locator("#issue-dashboard-panel")).getByTestId(
    `dashboard-item-thread-${root}`
  );
  // The comment reads as its citation (R2), drawn by the row's own pass, which alone marks the
  // link it draws with the reference it names.
  const link = item.locator(`a[data-row-reference="${address}"]`);
  await expect(link).toHaveText(new RegExp(`^${literal(issue.key)} · comment by \\S`));
  const citation = (await link.textContent()) ?? "";
  // The inner locator is queried inside each body, so it names the link alone.
  const words = item
    .locator(".dispatch-markdown")
    .filter({ has: page.locator(`a[data-row-reference="${address}"]`) });
  await expect(words).toHaveCount(1);

  const copied = await copyBetween(page, words, words);
  expect(copied.own).toContain(`Read ${citation} before you ship.`);
  expect(copied.text).toContain(`Read ${address} before you ship.`);
  expect(copied.text).not.toContain(citation);
  expect(copied.links).toContain(
    new URL(`/issues/${issue.key}/comments/${cited.id}`, page.url()).href
  );
});
