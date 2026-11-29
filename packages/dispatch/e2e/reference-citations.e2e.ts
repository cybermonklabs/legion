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
 * Check c-r2 of dispatch://INFRA-6289 (R2): an address of a comment that stands alone in a body
 * reads as a citation, `<KEY> · comment by <author>`, never as the comment's own first
 * characters, which read as a cut quote; the comment's opening words are its peek's, the hover
 * card over the citation.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The cited comment's words, none of which its citation holds. */
const CITED_WORDS = "Hold the deploy until the mirror replays the whole ledger.";

/** The session that wrote the cited comment, live under a title, so its name is certain. */
const CITED_AUTHOR: FakeSession = {
  ...THREAD_SESSION,
  session_id: sessionIds.reviewer,
  title: "Mirror reviewer",
};

// SLOW(>=2s): an issue, a live session list and a thread seeded, then one cold load of the Inbox
// and its reading pane and a hover card; measured at 3.7 s on one run in an issue pod on one
// worker.
test("a reply citing a comment by its bare address reads as the comment's citation, and its peek shows the comment's opening words", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay the mirror" });
  await setLiveSessions([THREAD_SESSION, CITED_AUTHOR]);
  const cited = await createComment(issue.key, { body: CITED_WORDS }, asSession(CITED_AUTHOR));
  const address = `dispatch://${issue.key}/comment/${cited.id}`;
  // The reader's question, and the reply that cites the comment by its bare address.
  const root = await seedCommentThread(
    issue.key,
    "Where does the deploy stand?",
    `Read ${address} before you ship.`
  );

  await holdReadMarks(page);
  await page.goto("/");
  await selectRow(page, replyRowId(root));
  const reply = inboxPane(page)
    .locator("[data-inbox-thread-turn]")
    .filter({ hasText: "before you ship." });
  await expect(reply).toHaveCount(1);
  const link = reply.locator(`a[data-dispatch-ref="${address}"]`);
  const citation = `${issue.key} · comment by ${CITED_AUTHOR.title}`;
  // The line reads the citation in the sentence, and none of the comment's words.
  await expect(link).toHaveText(citation);
  await expect(reply).toContainText(`Read ${citation} before you ship.`);
  await expect(reply).not.toContainText("Hold the deploy");
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/comments/${cited.id}`);

  // The peek over the citation shows the comment's opening words.
  await link.hover();
  const card = page.locator("#ref-preview");
  await expect(card).toBeVisible();
  await expect(card).toContainText(CITED_WORDS);
});
