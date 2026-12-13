/** @stack real
 *  Each head reads what the server answers for the messages of a thread the row wrote: the issue
 *  or project document each is on, the issue's title and the author's session title, and the
 *  issue page's Conversation reads the same ask back: a read of the row's own write. */
import { type FakeSession, setLiveSessions } from "./agents";
import { createArtifactComment, createIssue, createProject, createProjectDocument } from "./api";
import { literal } from "./dashboard-support";
import {
  asSession,
  openThread,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { conversationTurn } from "./reference-surfaces";
import { sessionIds } from "./session-ids";
import { expect, type Locator, test } from "./test";

/**
 * What each message of an Inbox thread says it is on: its head reads the author, then "on" and
 * the issue's key - a link to the issue, named by the key and then the issue's title, which
 * shows on hover - or the project document's name, then the time. A session's title can open
 * with another issue's key, so the key beside it is the one the reader goes by. Only the Inbox
 * says it: an ask's reply on the issue page keeps the head it had.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** Checks the foundation CardHeader's author and time plus the ThreadOn line naming `on <label>`. */
async function expectTurnHead(item: Locator, author: string, onText: string | null): Promise<void> {
  await expect(item.locator('[data-place="who"]')).toContainText(author);
  await expect(item.locator('[data-place="time"] time')).toHaveText(/\S/u);
  if (onText !== null) {
    await expect(item.locator("[data-inbox-thread-on], [data-reply-head]")).toHaveText(
      new RegExp(`^\\s*on ${literal(onText)}\\s*$`, "u")
    );
  }
}

// SLOW(>=2s): two issues, a live session and a thread are seeded before one cold load of the
// Inbox and its reading pane; measured at 2.1 s on one run in an issue pod on one worker.
test("a thread turn on an issue names that issue's key, titled by the issue, beside an author whose title opens with another key", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const other = await createIssue({ project: "CORE", title: "Mirror snapshot" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  // The session works on the other issue and titles itself by it, as an agent does.
  const keyed: FakeSession = {
    ...THREAD_SESSION,
    session_id: sessionIds.reviewer,
    title: `${other.key}: Investigate the mirror snapshot`,
  };
  await setLiveSessions([keyed]);
  const root = await seedCommentThread(
    issue.key,
    "How far back does a replay go?",
    "One hour, then it gives up.",
    keyed
  );

  const pane = await openThread(page, root);
  const turns = pane.locator("[data-inbox-thread-turn]");
  await expect(turns).toHaveCount(2);
  const reply = turns.filter({ hasText: "One hour, then it gives up." });
  // The author's own name, which opens with the other issue's key, is on the head.
  await expect(reply).toContainText(keyed.title);
  const named = `${issue.key} ${issue.title}`;
  const key = reply.getByRole("link", { name: named, exact: true });
  await expect(key).toHaveText(issue.key);
  await expect(key).toHaveAttribute("href", `/issues/${issue.key}`);
  await expect(key).toHaveAttribute("title", issue.title);
  await expectTurnHead(reply, keyed.title, issue.key);
  await expectTurnHead(
    turns.filter({ hasText: "How far back does a replay go?" }),
    "alice",
    issue.key
  );
});

test("a thread turn on a project document names the document as a link to it", async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const document = await createProjectDocument("CORE", {
    content: "# Mirror runbook\n\nThe mirror replays the ledger on a cold start.\n",
    name: "mirror-runbook.md",
  });
  const root = await createArtifactComment(document.artifact.id, {
    body: "How far back does a cold start replay?",
  });
  await createArtifactComment(
    document.artifact.id,
    { body: "One hour, then it gives up.", reply_to: root.id },
    asSession()
  );

  const pane = await openThread(page, root.id);
  const turns = pane.locator("[data-inbox-thread-turn]");
  await expect(turns).toHaveCount(2);
  const name = document.artifact.name;
  for (const [body, author] of [
    ["How far back does a cold start replay?", "alice"],
    ["One hour, then it gives up.", THREAD_SESSION.title],
  ] as const) {
    const turn = turns.filter({ hasText: body });
    await expectTurnHead(turn, author, name);
    await expect(turn.getByRole("link", { name, exact: true })).toHaveAttribute(
      "href",
      `/projects/CORE/documents/${document.artifact.slug}`
    );
  }
});

// SLOW(>=2s): two page loads - the Inbox's reading pane over the ask's thread, then the issue's
// Conversation, which draws the same ask's card.
test("an ask's reply in the Inbox names the issue it is on, and the issue page's reply head names none", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const reply = "Shipping it tonight.";
  const askId = await seedAskThread(issue.key, "Ship the replay change?", reply);

  const pane = await openThread(page, askId);
  const inboxReply = pane.locator("[data-reply]").filter({ hasText: reply });
  await expect(inboxReply).toHaveCount(1);
  const named = `${issue.key} ${issue.title}`;
  const key = inboxReply.getByRole("link", { name: named, exact: true });
  await expect(key).toHaveText(issue.key);
  await expect(key).toHaveAttribute("href", `/issues/${issue.key}`);
  await expect(key).toHaveAttribute("title", issue.title);
  await expectTurnHead(inboxReply, THREAD_SESSION.title, issue.key);

  await page.goto(`/issues/${issue.key}/conversation`);
  const pageReply = conversationTurn(page, "ask", askId)
    .locator("[data-reply]")
    .filter({ hasText: reply });
  await expect(pageReply).toHaveCount(1);
  await expectTurnHead(pageReply, THREAD_SESSION.title, null);
  await expect(pageReply.getByRole("link", { name: named, exact: true })).toHaveCount(0);
});
