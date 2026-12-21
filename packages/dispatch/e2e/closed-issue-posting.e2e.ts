/** @stack real posts on a closed issue and asserts the server accepted them */
import { type FakeSession, getSentMessages, setLiveSessions, setSessionSendStatus } from "./agents";
import {
  createIssue,
  createMessage,
  createProject,
  getComment,
  getIssueArtifactText,
  listComments,
  patchIssue,
} from "./api";
import {
  actionBar,
  barAction,
  composer,
  documentEditor,
  expectMark,
  marginCard,
  selectEditorQuote,
  typeAtEnd,
} from "./editor";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

// A closed issue still takes comments and messages (dispatch://INFRA-448), so a finished issue's
// agents can be asked from its page: each row closes the issue, then a person, in the browser,
// writes a comment, a message to an agent, a reply and a margin comment, and the API reads each
// back; one row reads the delivery a closed issue's message waits for and then gets.
//
// Fixture: before the close, bob posted a plain message, a message to the live planner, and one
// to the live tester whose listener cannot take it: that listener answers every send 503. A 503
// is an outage status, which the relay tries again on the outbox's back-off for 24 hours rather
// than settling the attempt (dispatch://INFRA-7343, R2: `intentShouldRetry`,
// `api/relay_intent.go:369-381`), so the tester's delivery waits while it stands. A 404 would not
// hold it so, since Dispatch queues a targeted message for a session no store of the listener's
// holds.

const spec = "The quick brown fox jumps over the lazy dog.";

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  session_id: "e2e-closed-planner",
  title: "planner",
};
const tester: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  session_id: "e2e-closed-tester",
  title: "tester",
};

interface Fixture {
  readonly issueKey: string;
  /** Bob's plain message: a thread a person replies to. */
  readonly questionId: string;
  /** Bob's message to the planner, delivered. */
  readonly plannerMessageId: string;
  /** Bob's message to the tester, whose delivery the listener cannot take yet. */
  readonly testerMessageId: string;
}

async function seedClosedIssue(): Promise<Fixture> {
  await setLiveSessions([planner, tester]);
  await setSessionSendStatus(tester.session_id, 503);
  await createProject({ key: "E2E", name: "Closed issues" });
  const issue = await createIssue({ project: "E2E", spec, title: "Asked after it closed" });
  const question = await createMessage(issue.key, { body: "Bob's question" }, { login: "bob" });
  const toPlanner = await createMessage(
    issue.key,
    { body: "Planner, is the fix in?", delivery: "btw", target: `session:${planner.session_id}` },
    { login: "bob" }
  );
  const toTester = await createMessage(
    issue.key,
    { body: "Tester, did it pass?", delivery: "btw", target: `session:${tester.session_id}` },
    { login: "bob" }
  );
  await patchIssue(issue.key, { status: "done" }, { login: "bob" });
  return {
    issueKey: issue.key,
    plannerMessageId: toPlanner.id,
    questionId: question.id,
    testerMessageId: toTester.id,
  };
}

/** The Conversation's card for post `id`, opened on the closed issue's page. */
async function openPost(page: Page, issueKey: string, id: string) {
  await page.goto(`/issues/${issueKey}/conversation`);
  await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
  const card = page.locator(`[data-turn="comment:${id}"]`).first();
  await expect(card).toBeVisible();
  return card;
}

/** The body and the mention targets of each reply to `parent`, oldest first. */
async function repliesTo(issueKey: string, parent: string) {
  return (await listComments(issueKey))
    .filter((comment) => comment.reply_to === parent)
    .map((comment) => [comment.body, (comment.mentions ?? []).map(({ target }) => target)]);
}

/** Sends what the docked composer holds and waits for the server to take it. */
async function send(page: Page, path: string): Promise<void> {
  const form = page.getByRole("form", { name: "Comment composer" });
  const posted = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" && new URL(response.url()).pathname === path
  );
  await form.getByRole("button", { exact: true, name: "Send" }).click();
  expect((await posted).status()).toBe(201);
  await expect(form.getByLabel("Comment")).toHaveValue("");
}

test("a comment written in a closed issue's Conversation posts", async ({ browser }) => {
  const { issueKey } = await seedClosedIssue();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    await expect(field).toBeVisible();
    // A closed issue refuses an ask and a suggestion, so the composer offers neither kind.
    await expect(form.getByRole("button", { name: "Suggest" })).toHaveCount(0);
    await expect(form.getByRole("button", { exact: true, name: "Ask" })).toHaveCount(0);
    await field.fill("Posted after the close");
    await send(page, `/api/v1/issues/${issueKey}/comments`);
    // Bob's three posts from before the close come first.
    expect((await listComments(issueKey)).map((comment) => comment.body)).toEqual([
      "Bob's question",
      "Planner, is the fix in?",
      "Tester, did it pass?",
      "Posted after the close",
    ]);
    await expect(
      page
        .getByRole("list", { name: "Conversation turns" })
        .getByText("Posted after the close", { exact: true })
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

// A person writes to an agent on an issue from that agent's thread there: the reply goes on the
// issue, mentioning the agent, and is delivered to it.
test("a message to an agent written on a closed issue posts and reaches the agent", async ({
  browser,
}) => {
  const { issueKey, plannerMessageId } = await seedClosedIssue();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const card = await openPost(page, issueKey, plannerMessageId);
    const reply = card.getByRole("button", { name: "Reply" }).first();
    await expect(reply).toBeVisible();
    await reply.click();
    await page
      .getByRole("form", { name: "Comment composer" })
      .getByLabel("Comment")
      .fill("Message after the close");
    await send(page, `/api/v1/issues/${issueKey}/comments`);
    await expect
      .poll(() => repliesTo(issueKey, plannerMessageId))
      .toEqual([["Message after the close", [`session:${planner.session_id}`]]]);
    await expect
      .poll(async () =>
        (await getSentMessages()).some(
          (sent) =>
            sent.target_session === planner.session_id &&
            JSON.stringify(sent).includes("Message after the close")
        )
      )
      .toBe(true);
  } finally {
    await alice.close();
  }
});

test("Reply on a closed issue's message thread posts", async ({ browser }) => {
  const { issueKey, questionId } = await seedClosedIssue();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const card = await openPost(page, issueKey, questionId);
    const reply = card.getByRole("button", { name: "Reply" }).first();
    await expect(reply).toBeVisible();
    await reply.click();
    await page
      .getByRole("form", { name: "Comment composer" })
      .getByLabel("Comment")
      .fill("Replied after the close");
    await send(page, `/api/v1/issues/${issueKey}/comments`);
    await expect
      .poll(() => repliesTo(issueKey, questionId))
      .toEqual([["Replied after the close", []]]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the tester's listener refuses every send while the row reads the delivery pending,
// and the row then waits out the relay's back-off for the try that lands it.
test("a delivery on a closed issue waits for the listener and lands once it takes sends again", async ({
  browser,
}) => {
  const { issueKey, testerMessageId } = await seedClosedIssue();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const card = await openPost(page, issueKey, testerMessageId);
    const deliveries = card.getByRole("list", { name: "Mention deliveries" });
    // Nothing has failed: the relay holds the attempt for its next try, so the closed issue's
    // card says the mention is still pending and offers no Retry of it.
    await expect(deliveries).toContainText("pending");
    await expect(card).not.toContainText("Failed:");
    await expect(card.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);

    // The listener takes the tester's sends again: the relay lands that attempt, on the closed
    // issue, and makes no second attempt for it.
    await setSessionSendStatus(tester.session_id, 200);
    await expect
      .poll(
        async () =>
          ((await getComment(testerMessageId)).comment.deliveries ?? []).map(
            ({ attempt, duplicate, state }) => ({ attempt, duplicate, state })
          ),
        {
          message: "the relay did not land the tester's delivery after the listener took sends",
          timeout: 0,
        }
      )
      .toEqual([{ attempt: 1, duplicate: false, state: "sent" }]);
    await expect(deliveries).toContainText("sent");
    await expect(card.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// A closed issue's document takes no edit, so the browser writes no mark: the selection bar offers
// Comment, and Define, which writes nothing either; the comment names its text
// by quote, the server writes the mark, and the thread arrives in the margin.
test("a margin comment on a closed issue's spec posts with its quote @phone", async ({
  browser,
}) => {
  const { issueKey } = await seedClosedIssue();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/spec`);
    await expect(documentEditor(page)).toContainText(spec);
    await selectEditorQuote(page, "brown");
    await expect(actionBar(page).getByRole("button")).toHaveText(["Comment", "Define"]);
    await barAction(page, "Comment");
    const margin = composer(page);
    await expect(margin.locator("blockquote")).toHaveText("brown");
    await expect(documentEditor(page).locator("[data-id]")).toHaveCount(0);
    await margin.getByLabel("Comment").fill("Anchored after the close");
    await margin.getByRole("button", { exact: true, name: "Send" }).click();
    await expect
      .poll(async () =>
        (await listComments(issueKey))
          .filter((comment) => comment.body === "Anchored after the close")
          .map((comment) => comment.anchor?.quote)
      )
      .toEqual(["brown"]);
    const anchored = (await listComments(issueKey)).find(
      (comment) => comment.body === "Anchored after the close"
    );
    if (anchored?.anchor == null) throw new Error("the anchored comment has no anchor");
    await expectMark(page, anchored.anchor.mark_id, "brown");
    await expect(marginCard(page, anchored.id)).toBeAttached();
  } finally {
    await alice.close();
  }
});

// The issue can close while a person has its spec open with the editor focused - the merge closes
// it - and the open page goes over to the closed document's bar, Comment and Define with no mark
// to write. A selection made then is offered those two, as it is on a page loaded after the close,
// on a phone as on a desktop.
test("a margin comment on a spec whose issue closed while the page was open posts with its quote @phone", async ({
  browser,
}) => {
  await createProject({ key: "E2E", name: "Closed issues" });
  const issue = await createIssue({ project: "E2E", spec, title: "Closes while it is open" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText(spec);
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    await selectEditorQuote(page, "brown");
    await expect(
      actionBar(page).getByRole("button", { exact: true, name: "Suggest" })
    ).toBeVisible();

    await patchIssue(issue.key, { status: "done" }, { login: "bob" });
    await expect(page.getByText("This issue is closed.", { exact: true })).toBeVisible();
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");

    await selectEditorQuote(page, "lazy");
    await expect(actionBar(page).getByRole("button")).toHaveText(["Comment", "Define"]);
    await barAction(page, "Comment");
    const margin = composer(page);
    await expect(margin.locator("blockquote")).toHaveText("lazy");
    await margin.getByLabel("Comment").fill("Anchored after a live close");
    await margin.getByRole("button", { exact: true, name: "Send" }).click();
    await expect
      .poll(async () =>
        (await listComments(issue.key))
          .filter((comment) => comment.body === "Anchored after a live close")
          .map((comment) => comment.anchor?.quote)
      )
      .toEqual(["lazy"]);
  } finally {
    await alice.close();
  }
});

// A closed issue's page is admitted to its document read-only. Reopened from that page, the issue
// takes edits again, so its document does too, without a reload: the person who reopened it to
// change its spec can.
test("a spec opened while its issue was closed takes edits once the issue is reopened from its page", async ({
  browser,
}) => {
  const { issueKey } = await seedClosedIssue();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/spec`);
    await expect(documentEditor(page)).toContainText(spec);
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");

    await page.getByRole("button", { name: "Reopen issue" }).click();
    await expect(page.getByText("This issue is closed.", { exact: true })).toHaveCount(0);
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    await selectEditorQuote(page, "brown");
    await expect(
      actionBar(page).getByRole("button", { exact: true, name: "Suggest" })
    ).toBeVisible();
    await typeAtEnd(page, "Edited after the reopen.");
    await expect
      .poll(async () => (await getIssueArtifactText(issueKey, "spec")).markdown)
      .toContain("Edited after the reopen.");
  } finally {
    await alice.close();
  }
});
