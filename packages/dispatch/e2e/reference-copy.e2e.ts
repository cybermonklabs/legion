/** @stack real
 *  The drawn citation and the copied address read back the comment the row wrote, its author
 *  named by the live session list, and the pasted reply is a write the server stores and the
 *  thread then reads back and draws: a read of the row's own write. */
import { COPY_REF_SELECTOR } from "../web/src/features/refs/CopyRefButton";
import { setLiveSessions } from "./agents";
import {
  createArtifactComment,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  listMyReplies,
} from "./api";
import { literal, waitingOf } from "./dashboard-support";
import { pressFaults } from "./design-audits";
import { inboxRow, selectRow } from "./inbox-pane";
import {
  asSession,
  OTHER_SESSION,
  openThread,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { conversationTurn } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const LEAD = "The mirror has replayed the ledger to its last entry.";

// SLOW(>=2s): an issue, a live session list and a thread seeded, a copy and paste through the
test("a copied sentence citing a comment holds the comment's address, and pasted into a reply draws a reference to the comment", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay the mirror" });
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
  expect(copied.text).toBe(own.replace(citation, address));
  expect(copied.text).toBe(`${LEAD}\n\n${sentence}`);
  expect(copied.links).toEqual([{ href: new URL(commentPage, page.url()).href, words: citation }]);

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
    const rich = new DOMParser().parseFromString(html, "text/html");
    return {
      links: Array.from(rich.links, (link) => link.getAttribute("href") ?? ""),
      rich: rich.body.textContent ?? "",
      text: await (await item.getType("text/plain")).text(),
    };
  });
  return { ...copied, own };
}

// SLOW(>=2s): an issue, two cited comments, a live session list and a thread seeded, one cold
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

  const letters = (await reply.locator("[data-person-avatar]").textContent()) ?? "";
  expect(letters, "the letters of the badge in the reply's head").toMatch(/^\p{L}+$/u);
  const fromHead = await copyBetween(page, reply, reply.locator(".dispatch-markdown"));
  for (const form of ["own", "text", "rich"] as const) {
    const words = fromHead[form].trimStart();
    expect(words, `${form}: the author's name`).toContain(THREAD_SESSION.title);
    expect(words.startsWith(letters), `${form}: the badge's letters lead "${words}"`).toBe(false);
  }
  expect(fromHead.own).toContain(`Read ${citation} before you ship.`);
  expect(fromHead.text).toContain(`Read ${secondAddress} before you ship.`);
  expect(fromHead.text).not.toContain(citation);
  expect(fromHead.links).toContain(commentPage(second.id));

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
test("a copy of a thread's words on the issue's Dashboard holds the address of each reference in it", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay the mirror" });
  await setLiveSessions([THREAD_SESSION]);
  const cited = await createComment(issue.key, { body: "Hold the deploy." });
  const address = `dispatch://${issue.key}/comment/${cited.id}`;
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
  const link = item.locator(`a[data-row-reference="${address}"]`);
  await expect(link).toHaveText(new RegExp(`^${literal(issue.key)} · comment by \\S`));
  const citation = (await link.textContent()) ?? "";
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

async function expectOwnPresses(page: Page, where: string): Promise<void> {
  const copies = await page.locator(COPY_REF_SELECTOR).filter({ visible: true }).all();
  expect(copies.length, `a copy of a reference stands on ${where}`).toBeGreaterThan(0);
  for (const copy of copies) {
    const name = await copy.getAttribute("aria-label");
    expect
      .soft(await pressFaults(copy, "a, button, input, textarea, summary"), `${name}, ${where}`)
      .toEqual([]);
  }
}

// SLOW(>=2s): an issue with a message, a comment thread, a handoff and a file, a document with a
// comment, and seven pages loaded at three widths
test("by touch every copy of a reference takes a 44 px press of its own beside the controls round it", async ({
  browser,
}) => {
  await createProject({ key: "PRESS", name: "Press areas" });
  const issue = await createIssue({ project: "PRESS", spec: "The plan.", title: "Copies" });
  await setLiveSessions([THREAD_SESSION]);
  const message = await createMessage(issue.key, { body: "The build is green." });
  await createMessage(issue.key, { body: "Thank you.", in_reply_to: message.id });
  const thread = await seedCommentThread(issue.key, "Hold the deploy.", "It is held.");
  await createHandoff(
    issue.key,
    "implement",
    {
      issue: issue.key,
      phase: "implement",
      proof: [{ claim: "types check", command: "bun run typecheck" }],
      schemaVersion: 1,
      summary: "First pass",
      verified: true,
    },
    { id: THREAD_SESSION.session_id, kind: "session" }
  );
  await createIssueArtifact(issue.key, { content: "# Notes\n", name: "notes.md" });
  const document = await createProjectDocument("PRESS", {
    content: "# Runbook\n",
    name: "runbook.md",
  });
  const remark = await createArtifactComment(document.artifact.id, { body: "Is it current?" });
  await createArtifactComment(
    document.artifact.id,
    { body: "It is.", reply_to: remark.id },
    asSession(THREAD_SESSION)
  );

  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    for (const width of [1024, 1280, 1440]) {
      await page.setViewportSize({ height: 900, width });
      for (const [path, ...shown] of [
        [
          `/issues/${issue.key}/conversation`,
          `dispatch://${issue.key}/comment/${message.id}`,
          `dispatch://${issue.key}/comment/${thread}`,
        ],
        [`/issues/${issue.key}/artifacts`, `dispatch://${issue.key}/artifact/notes-md`],
        [`/issues/${issue.key}/spec`, `dispatch://${issue.key}/spec`],
        ["/projects/PRESS/documents", "dispatch://PRESS/artifact/runbook-md"],
        [
          `/projects/PRESS/documents/${document.artifact.slug}`,
          "dispatch://PRESS/artifact/runbook-md",
        ],
        ["/", `dispatch://${issue.key}/comment/${thread}`],
        [`/issues/${issue.key}/threads?threads=1`, `dispatch://${issue.key}/comment/${thread}`],
      ]) {
        await page.goto(path);
        if (path === "/") await selectRow(page, replyRowId(thread));
        for (const reference of shown) {
          const own = page.getByRole("button", {
            exact: true,
            name: `Copy reference ${reference}`,
          });
          await expect.soft(own.first(), `${reference}, ${path} at ${width} px`).toBeVisible();
        }
        await expectOwnPresses(page, `${path} at ${width} px`);
        if (!path.endsWith("?threads=1")) continue;
        await page
          .getByRole("group", { name: "Threads section" })
          .getByRole("button", { exact: true, name: "Agents" })
          .click();
        const handoff = page.getByRole("link", { name: /^implement handoff/i });
        await expect(handoff).toBeVisible();
        await expectOwnPresses(page, `the handoff's row at ${width} px`);
        if (width < 1280) continue;
        await handoff.click();
        await expect(page.locator("[data-issue-threads-handoff] [data-copy-ref]")).toBeVisible();
        await expectOwnPresses(page, `the open handoff at ${width} px`);
      }
    }
  } finally {
    await alice.close();
  }
});
