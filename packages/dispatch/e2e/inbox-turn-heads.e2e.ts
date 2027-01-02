/** @stack real
 *  Each head reads what the server answers for the messages of a thread the row wrote: the issue
 *  or project document each is on, the issue's title and the author's session title, and the
 *  issue page's Conversation reads the same ask back: a read of the row's own write. */
import { type FakeSession, setLiveSessions } from "./agents";
import { createArtifactComment, createIssue, createProject, createProjectDocument } from "./api";
import { literal } from "./dashboard-support";
import { openFootConversation } from "./inbox-pane";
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

function headAround(messages: Locator, body: string, name: string): Locator {
  return messages
    .filter({ hasText: body })
    .getByRole("link", { name, exact: true })
    .locator("xpath=ancestor::*[@data-reply-byline][1]");
}

// SLOW(>=2s): two issues, a live session and a thread are seeded before one cold load of the
test("a thread turn on an issue names that issue's key, titled by the issue, beside an author whose title opens with another key", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const other = await createIssue({ project: "CORE", title: "Mirror snapshot" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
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
test("an ask's reply in the Inbox names the issue it is on, and the issue page's reply head names none", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const reply = "Shipping it tonight.";
  const askId = await seedAskThread(issue.key, "Ship the replay change?", reply);

  const pane = await openThread(page, askId);
  await openFootConversation(pane);
  const inboxReply = pane.locator("[data-held-foot] [data-reply]").filter({ hasText: reply });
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
  await expect(pageReply.locator(":scope > p").last()).toHaveText(
    new RegExp(`^${literal(THREAD_SESSION.title)} · \\S`)
  );
  await expect(pageReply.getByRole("link", { name: named, exact: true })).toHaveCount(0);
});
