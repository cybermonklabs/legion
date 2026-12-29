/** @stack real each mark is the server's record of an edit or a delete, written through the API and
 *  then read back on four pages */
import { type FakeSession, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  deleteComment,
  deleteMessage,
  editComment,
  editMessage,
  getCommentHistory,
  getMessageHistory,
} from "./api";
import { marginCard, openSpec } from "./editor";
import { answerEntries, inboxPane, openAnswered, selectRow } from "./inbox-pane";
import {
  holdReadMarks,
  replyRowId,
  seedCommentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { modKey } from "./keyboard-palette";
import { searchable } from "./search";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const spec = "The quick brown fox jumps over the lazy dog.";

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  roles: [],
  session_id: "e2e-corrections-planner",
  title: "Release bot",
};

const asPlanner = {
  actor: { id: planner.session_id, kind: "session" as const },
  as: "agent" as const,
};

function deletedLine(within: Locator): Locator {
  return within.locator("[data-post-deleted]");
}

test("the issue page and the document margin mark an edited message and a deleted comment", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title: "The export window" });
  const message = await createMessage(
    issue.key,
    { body: "The export runs at 02:00 local." },
    asPlanner
  );
  await editMessage(message.id, { body: "Corrected: the export runs at 02:00 UTC." }, asPlanner);
  const comment = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "The ledger replays twice at 02:00.",
  });
  await createComment(
    issue.key,
    { body: "I will read the replay window.", reply_to: comment.id },
    asPlanner
  );
  await deleteComment(comment.id);
  const citing = await createMessage(
    issue.key,
    {
      body: `The replay was dispatch://${issue.key}/comment/${comment.id} and the window is dispatch://${issue.key}/message/${message.id} now.`,
    },
    asPlanner
  );

  const edits = await getMessageHistory(message.id);
  expect(edits.entries?.map((entry) => entry.body)).toEqual(["The export runs at 02:00 local."]);
  const withdrawn = await getCommentHistory(comment.id);
  expect(withdrawn.deleted_at).not.toBeNull();
  expect(withdrawn.entries?.map((entry) => entry.body)).toEqual([""]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    const messageTurn = page.locator(`[data-turn="message:${message.id}"]`);
    await expect(messageTurn).toContainText("Corrected: the export runs at 02:00 UTC.");
    await expect(messageTurn.getByText("edited")).toBeVisible();
    await expect(page.getByText("The export runs at 02:00 local.")).toHaveCount(0);

    const commentTurn = page.locator(`[data-turn="comment:${comment.id}"]`);
    await expect(deletedLine(commentTurn)).toHaveText(/^Deleted by alice · /);
    await commentTurn.getByRole("button", { name: "Expand thread" }).click();
    const replies = commentTurn.getByRole("list", { name: "Replies" });
    await expect(replies.getByText("I will read the replay window.")).toBeVisible();
    await expect(page.getByText("The ledger replays twice at 02:00.")).toHaveCount(0);

    const citingTurn = page.locator(`[data-turn="message:${citing.id}"]`);
    const deletedLink = citingTurn.locator(
      `a[data-dispatch-ref="dispatch://${issue.key}/comment/${comment.id}"]`
    );
    await expect(deletedLink).toHaveText(`${issue.key} · comment by alice · Deleted by alice`);
    await expect(deletedLink).toBeVisible();
    await expect(
      citingTurn.locator(`a[data-dispatch-ref="dispatch://${issue.key}/message/${message.id}"]`)
    ).toHaveText(`${issue.key} · message by ${planner.title} · edited`);

    await openSpec(page, issue.key, spec);
    const card = marginCard(page, comment.id);
    await expect(deletedLine(card)).toHaveText(/^Deleted by alice · /);
    await expect(page.getByText("The ledger replays twice at 02:00.")).toHaveCount(0);
    await expect(card.getByText(/^1 reply · last reply/)).toBeVisible();

    const linking = await createIssue({ project: "CORE", title: "The replay audit" });
    await createMessage(
      linking.key,
      {
        body: `The audit reads dispatch://${issue.key}/comment/${comment.id} and dispatch://${issue.key}/message/${message.id} again.`,
      },
      asPlanner
    );
    await page.goto(`/issues/${linking.key}/artifacts`);
    await page.getByText("References (2)", { exact: true }).click();
    const references = page.getByRole("region", { exact: true, name: "References" });
    await expect(references.getByRole("listitem")).toHaveCount(2);
    const deletedRow = references.locator(`a[href="/issues/${issue.key}/comments/${comment.id}"]`);
    await expect(deletedLine(deletedRow)).toHaveText(/^Deleted by alice · /);
    await expect(page.getByText("The ledger replays twice at 02:00.")).toHaveCount(0);
    await expect(
      references.locator(`a[href="/issues/${issue.key}/messages/${message.id}"]`)
    ).toHaveText("Corrected: the export runs at 02:00 UTC. · edited");
  } finally {
    await alice.close();
  }
});

test("the Inbox thread of a reply to a deleted comment reads that comment as deleted", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The replay window" });
  const root = await seedCommentThread(
    issue.key,
    "How far back does the replay go?",
    "Seven days, and the eighth is dropped."
  );
  await deleteComment(root);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const row = page.locator(`[data-inbox-row="${replyRowId(root)}"]`);
    await expect(row).toBeVisible();
    await selectRow(page, replyRowId(root));
    const body = inboxPane(page).locator("[data-inbox-thread-body]");
    await expect(body).toBeVisible();

    const rootTurn = body.locator(`[data-inbox-thread-turn="${root}"]`);
    await expect(deletedLine(rootTurn)).toHaveText(/^Deleted by alice · /);
    await expect(body.getByText("Seven days, and the eighth is dropped.")).toBeVisible();
    await expect(page.getByText("How far back does the replay go?")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two posts written, edited and deleted through the API on top of the sign-in, and
test("an open Inbox marks a thread's root edited and then deleted without a reload", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The replay window" });
  const comment = await seedCommentThread(
    issue.key,
    "How far back does the replay go?",
    "Seven days, and the eighth is dropped."
  );
  const message = await seedMessageThread(
    issue.key,
    "Is the mirror caught up?",
    "Two hours behind, replaying."
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/");
    const commentRow = page.locator(`[data-inbox-row="${replyRowId(comment)}"]`);
    const messageRow = page.locator(`[data-inbox-row="${replyRowId(message)}"]`);
    await expect(commentRow).toContainText("How far back does the replay go?");
    await expect(messageRow).toContainText("Is the mirror caught up?");
    await expect(commentRow).not.toContainText("edited");

    await editComment(comment, { body: "How far back does the nightly replay go?" });
    await editMessage(message, { body: "Is the mirror caught up yet?" });
    await expect(commentRow).toContainText("How far back does the nightly replay go? · edited");
    await expect(messageRow).toContainText("Is the mirror caught up yet? · edited");

    await deleteComment(comment);
    await deleteMessage(message);
    await expect(deletedLine(commentRow)).toHaveText("Deleted by alice");
    await expect(deletedLine(messageRow)).toHaveText("Deleted by alice");
    await expect(commentRow).not.toContainText("replay go");
    await expect(messageRow).not.toContainText("caught up");
    await expect(page.getByText(/replay go\?|caught up/)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an ask and a reply written, then edited and deleted through the API on top of the
test("an open Done marks a reply edited and then deleted without a reload", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Build question" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Nightly" }, { label: "Release" }], question: "Which build ships?" },
    asPlanner
  );
  const reply = await createComment(issue.key, { ask_id: ask.id, body: "Does nightly count?" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openAnswered(page, ask.id);
    const row = answerEntries(page, ask.id, "reply");
    await expect(row).toContainText("Replied: Does nightly count?");

    await editComment(reply.id, { body: "Does the nightly build count?" });
    await expect(row).toContainText("Replied · edited: Does the nightly build count?");

    await deleteComment(reply.id);
    await expect(deletedLine(row)).toHaveText(/^Deleted by alice · /);
    await expect(row).not.toContainText("count?");
    await expect(row).not.toContainText("edited");
  } finally {
    await alice.close();
  }
});

test("the agent conversation page marks an edited issue message", async ({ browser }) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The nightly export" });
  const message = await createMessage(
    issue.key,
    {
      body: "Planner, the export failed at 02:00 local.",
      delivery: "btw",
      target: `session:${planner.session_id}`,
    },
    { login: "bob" }
  );
  await editMessage(
    message.id,
    { body: "Planner, the export failed at 02:00 UTC." },
    { login: "bob" }
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/agents/${planner.session_id}/live`);
    const sent = page.getByTestId("agent-message-other");
    await expect(sent).toContainText("Planner, the export failed at 02:00 UTC.");
    await expect(sent.getByText("edited")).toBeVisible();
    await expect(page.getByText("Planner, the export failed at 02:00 local.")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a comment written and found by the API search before the palette opens, then
test("an open search palette prints none of a comment its author deletes", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The palette window" });
  const comment = await createComment(issue.key, {
    body: "The zarquonpalette window closes at noon.",
  });
  await searchable("zarquonpalette", "comment", comment.id);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.getByRole("button", { name: /^search/i })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const box = page.getByRole("combobox", { name: "Search" });
    const dialog = page.getByRole("dialog", { name: "Search" });
    await expect(box).toBeFocused();
    const paused = page.waitForResponse(
      (response) =>
        /\/api\/v1\/search(\/results)?\?/.test(response.url()) &&
        response.url().includes("zarquonpalette") &&
        !response.url().includes("keywords_only")
    );
    await box.pressSequentially("zarquonpalette", { delay: 25 });
    await paused;
    await expect(dialog).toContainText("window closes at noon");

    await deleteComment(comment.id);
    await expect(dialog).not.toContainText("window closes at noon", { timeout: 15_000 });

    await page.keyboard.press("Escape");
    await page.keyboard.press(`${await modKey(page)}+k`);
    await expect(box).toBeFocused();
    await box.fill("zarquonpalette");
    await expect(dialog).toContainText('No results for "zarquonpalette"');
    await expect(dialog).not.toContainText("window closes at noon");
  } finally {
    await alice.close();
  }
});
