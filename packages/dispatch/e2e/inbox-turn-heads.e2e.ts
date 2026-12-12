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

/** The head of the message in `messages` that says `body`: its one line naming who wrote it, what
 *  the thread is on and when, read as the line around the link `name` names. */
function headAround(messages: Locator, body: string, name: string): Locator {
  return messages
    .filter({ hasText: body })
    .getByRole("link", { name, exact: true })
    .locator("xpath=..");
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
  await expect(headAround(turns, "One hour, then it gives up.", named)).toHaveText(
    new RegExp(`^${literal(keyed.title)} on ${literal(issue.key)} · \\S`)
  );
  await expect(headAround(turns, "How far back does a replay go?", named)).toHaveText(
    new RegExp(`^alice on ${literal(issue.key)} · \\S`)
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
    const head = headAround(turns, body, name);
    await expect(head).toHaveText(new RegExp(`^${literal(author)} on ${literal(name)} · \\S`));
    await expect(head.getByRole("link", { name, exact: true })).toHaveAttribute(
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
  await expect(headAround(pane.locator("[data-reply]"), reply, named)).toHaveText(
    new RegExp(`^${literal(THREAD_SESSION.title)} on ${literal(issue.key)} · \\S`)
  );

  await page.goto(`/issues/${issue.key}/conversation`);
  const pageReply = conversationTurn(page, "ask", askId)
    .locator("[data-reply]")
    .filter({ hasText: reply });
  await expect(pageReply).toHaveCount(1);
  // The head is the reply's first line, over its body, and its words - the author, what the
  // thread is on and the time - stand in one span after the author's avatar (the design's Part
  // 2, 9.2 row 8). That span is read by its own mark, `data-reply-byline`: the copy control of
  // the reply's own reference stands after it on the line (`inbox/AskThread.tsx`'s `AskReply`,
  // #6310), so the line's last span is that control's and not the byline.
  await expect(pageReply.locator("[data-reply-byline]")).toHaveText(
    new RegExp(`^${literal(THREAD_SESSION.title)} · \\S`)
  );
  await expect(pageReply.getByRole("link", { name: named, exact: true })).toHaveCount(0);
});
