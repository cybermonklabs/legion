/** @stack real delivery through the fake Envoy and the listener's own refusals */
import { NO_LIVE_SESSION } from "@legion/contracts";

import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { KEYSTROKE_DEBOUNCE_MS } from "../web/src/features/search/useTieredSearch";

import {
  type FakeSession,
  getSentMessages,
  setLiveSessions,
  setSessionLive,
  setSessionRecord,
  setSessionSendStatus,
} from "./agents";
import {
  attemptsOf,
  createComment,
  createIssue,
  createMessage,
  createProject,
  createProjectDocument,
  getIssueEvents,
  listComments,
  patchIssue,
  resolveComment,
  retryCommentDelivery,
} from "./api";
import { barAction, documentEditor, selectEditorText } from "./editor";
import { watchWrites } from "./keyed-writes";
import { pauseClock } from "./page-clock";
import { pickReference } from "./ref-picker";
import { holdPosts, refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/w/planner",
  last_seen: 1_700_000_000_000,
  machine_id: "e2e",
  roles: ["role-x"],
  session_id: "planner",
  title: "Planner",
};

async function issueCommentPayload(page: Page, issueKey: string): Promise<Record<string, unknown>> {
  const response = page.waitForResponse(
    (candidate) =>
      candidate.request().method() === "POST" &&
      candidate.url().endsWith(`/api/v1/issues/${issueKey}/comments`) &&
      candidate.status() === 201
  );
  await page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("button", { name: "Send" })
    .click();
  return (await response).request().postDataJSON() as Record<string, unknown>;
}

async function sendBesideReply(page: Page, issueKey: string, parent: string): Promise<void> {
  const form = page.getByRole("form", { name: "Comment composer" });
  const field = form.getByLabel("Comment");
  const cancelReply = form.getByRole("button", { name: "Cancel reply" });
  const refuse = await refusePosts(page, `**/api/v1/issues/${issueKey}/{comments,messages}`);
  const sent = page.waitForRequest(
    (request) =>
      request.method() === "POST" &&
      /^\/api\/v1\/issues\/[^/]+\/(comments|messages)$/.test(new URL(request.url()).pathname)
  );
  const reply = await page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ hasText: parent })
    .getByRole("button", { name: "Reply" })
    .elementHandle();
  await field.fill("Status please");
  await form.evaluate((node, replyButton) => {
    const send = node.querySelector<HTMLButtonElement>('button[type="submit"]');
    if (send === null || !(replyButton instanceof HTMLButtonElement))
      throw new Error("expected Send and the turn's Reply");
    send.click();
    replyButton.click();
  }, reply);

  const request = await sent;
  expect(new URL(request.url()).pathname).toBe(`/api/v1/issues/${issueKey}/comments`);
  expect(request.postDataJSON()).toEqual({ body: "Status please" });
  await expect(field).toHaveValue("Status please");
  await expect(cancelReply).toHaveCount(0);
  refuse();
  await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
  await expect(field).toHaveValue("Status please");
  await expect(cancelReply).toHaveCount(0);
}

test("E1 and E2: explicit role mentions deliver once while /btw without a mention stays a plain comment", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mention behavior" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
    await pickReference(field, "/btw @", "role-x");
    expect(await issueCommentPayload(page, issue.key)).toEqual({
      body: "[@role-x](dispatch://role/role-x)",
      delivery: "btw",
    });
    await expect
      .poll(async () =>
        (await getSentMessages()).map((sent) => {
          const { delivery } = JSON.parse(String(sent.payload)) as { delivery: { mode: string } };
          return { mode: delivery.mode, session: sent.target_session };
        })
      )
      .toEqual([{ mode: "btw", session: "planner" }]);

    await page
      .getByRole("form", { name: "Comment composer" })
      .getByLabel("Comment")
      .fill("/btw plain");
    expect(await issueCommentPayload(page, issue.key)).toEqual({ body: "/btw plain" });
  } finally {
    await alice.close();
  }
});

for (const { bottom, name, thread, width } of [
  { bottom: false, name: "the top-sticky desktop composer", thread: false, width: 1440 },
  { bottom: false, name: "the top-sticky 720 px composer", thread: false, width: 720 },
  { bottom: true, name: "the bottom-fixed phone composer", thread: false, width: 390 },
  { bottom: true, name: "the bottom-fixed phone thread", thread: true, width: 390 },
]) {
  // SLOW(>=2s): warms a real reference pick before splitting a native press at its preview timer.
  test(`a native Send press survives a delayed reference preview in ${name}`, async ({
    browser,
  }) => {
    await setLiveSessions([planner]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Send under a reference preview" });
    const parent = thread ? await createComment(issue.key, { body: "Earlier comment" }) : undefined;
    const alice = await asUser(browser, "alice");

    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width });
      await page.clock.install();
      const posts = watchWrites(page, "POST", `/api/v1/issues/${issue.key}/comments`);
      await page.goto(`/issues/${issue.key}/conversation`);
      if (parent !== undefined) {
        await page
          .locator(`[data-turn="comment:${parent.id}"]`)
          .getByRole("button", { exact: true, name: "Reply" })
          .click();
      }
      const host = thread ? page.getByRole("dialog", { name: "Thread" }) : page;
      const form = host.getByRole("form", { name: "Comment composer" });
      await expect(form).toHaveCount(1);
      const field = form.getByRole("textbox", { exact: true, name: "Comment" });
      const send = form.getByRole("button", { exact: true, name: "Send" });
      const previews = form.getByRole("region", { name: "References" });
      const links = previews.getByRole("link");
      await pickReference(field, "Heads up @", "role-x");
      const body = await field.inputValue();
      expect(body).toBe("Heads up [@role-x](dispatch://role/role-x)");
      await expect(previews).toHaveCount(1);
      await expect(links).toHaveText(["@role-x"]);
      await field.press("Tab");
      const firstTab = await (bottom ? links : send).evaluate(
        (node) => node === document.activeElement
      );
      await page.keyboard.press("Tab");
      const secondTab = await (bottom ? send : links).evaluate(
        (node) => node === document.activeElement
      );

      await pauseClock(page);
      await field.fill("No reference now");
      await expect(previews).toHaveCount(1);
      const beforeRemoval = await send.boundingBox();
      await page.clock.runFor(KEYSTROKE_DEBOUNCE_MS);
      await expect(previews).toHaveCount(0);
      const afterRemoval = await send.boundingBox();
      await expect(send).toBeEnabled();

      await field.fill(body);
      await expect(previews).toHaveCount(0);
      const beforeAppearance = await send.boundingBox();
      await page.clock.runFor(KEYSTROKE_DEBOUNCE_MS);
      await expect(previews).toHaveCount(1);
      await expect(links).toHaveText(["@role-x"]);
      const afterAppearance = await send.boundingBox();
      await field.fill("No reference now");
      await page.clock.runFor(KEYSTROKE_DEBOUNCE_MS);
      await expect(previews).toHaveCount(0);

      await field.fill(body);
      await page.clock.runFor(KEYSTROKE_DEBOUNCE_MS - 1);
      await expect(previews).toHaveCount(0);
      await expect(send).toBeEnabled();
      const beforePress = await send.boundingBox();
      if (beforePress === null) throw new Error("expected a visible Send before the native press");
      await page.mouse.move(
        beforePress.x + beforePress.width / 2,
        beforePress.y + beforePress.height / 2
      );
      await page.mouse.down();
      let duringPress: typeof beforePress | null;
      try {
        await page.clock.runFor(1);
        await expect(previews).toHaveCount(0);
        await expect(send).toBeEnabled();
        duringPress = await send.boundingBox();
        expect(posts).toHaveLength(0);
      } finally {
        await page.mouse.up();
      }
      await page.clock.resume();
      expect(duringPress).toEqual(beforePress);
      await expect.poll(() => posts.length).toBe(1);
      await expect
        .poll(async () =>
          (await listComments(issue.key))
            .filter((comment) => comment.body === body)
            .map((comment) => ({ body: comment.body, reply_to: comment.reply_to }))
        )
        .toEqual([{ body, reply_to: parent?.id ?? null }]);
      await expect.poll(() => getSentMessages()).toMatchObject([{ target_session: "planner" }]);
      expect(posts).toHaveLength(1);
      expect(firstTab, "the first Tab follows visual order").toBe(true);
      expect(secondTab, "the second Tab follows visual order").toBe(true);
      expect(beforeRemoval).not.toBeNull();
      expect(afterRemoval).toEqual(beforeRemoval);
      expect(beforeAppearance).not.toBeNull();
      expect(afterAppearance).toEqual(beforeAppearance);
    } finally {
      await alice.close();
    }
  });
}

test("E2b: a project-document comment preserves the canonical mention and strips /aside", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  await createProjectDocument("CORE", { content: "# Notes\n\nMention this.", name: "Notes" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto("/projects/CORE/documents/notes");
    await expect(documentEditor(page)).toContainText("Mention this.");
    await selectEditorText(page, "Mention this");
    await barAction(page, "Comment");
    const composer = page.getByRole("form", { name: "Comment composer" });
    await pickReference(composer.getByLabel("Comment"), "/aside @", "Planner");
    const response = page.waitForResponse(
      (candidate) =>
        candidate.request().method() === "POST" &&
        /\/api\/v1\/artifacts\/[^/]+\/comments$/.test(candidate.url()) &&
        candidate.status() === 201
    );
    await composer.getByRole("button", { name: "Send" }).click();
    expect((await response).request().postDataJSON()).toMatchObject({
      body: "[@Planner](dispatch://agent/planner)",
      delivery: "aside",
    });
  } finally {
    await alice.close();
  }
});

test("a conversation send holds Reply from the same task", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Held conversation" });
  await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const reply = page.getByRole("button", { name: "Reply" }).first();
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Status please");
    await form.evaluate((node) => {
      const sendButton = node.querySelector<HTMLButtonElement>('button[type="submit"]');
      if (sendButton === null) throw new Error("expected conversation controls");
      sendButton.click();
    });

    await expect(reply).toBeDisabled();
    send.release();
    await expect(field).toHaveValue("");
  } finally {
    await alice.close();
  }
});

test("a same-task Reply cannot make a conversation comment a reply", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Held conversation" });
  await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await sendBesideReply(page, issue.key, "Earlier comment");
  } finally {
    await alice.close();
  }
});

test("a same-task Reply cannot send a conversation comment to an agent's message thread", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Held conversation" });
  await createMessage(issue.key, {
    body: "Can this ship?",
    delivery: "btw",
    target: `session:${planner.session_id}`,
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await sendBesideReply(page, issue.key, "Can this ship?");
  } finally {
    await alice.close();
  }
});

test("a conversation thread's own reply holds Collapse thread while it is out", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Held thread" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page.locator(`[data-turn="comment:${earlier.id}"]`);
    await turn.getByRole("button", { name: "Expand thread" }).click();
    const form = turn.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const collapse = turn.getByRole("button", { name: "Collapse thread" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Thread reply");
    const collapseButton = await collapse.elementHandle();
    await form.evaluate((node, collapseControl) => {
      const sendButton = node.querySelector<HTMLButtonElement>('button[type="submit"]');
      if (sendButton === null || !(collapseControl instanceof HTMLButtonElement))
        throw new Error("expected Send and the thread's Collapse");
      sendButton.click();
      collapseControl.click();
    }, collapseButton);

    await expect(field).toHaveValue("Thread reply");
    await expect(field).toBeDisabled();
    await expect(collapse).toBeDisabled();
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Thread reply");
    await expect(collapse).toBeEnabled();
  } finally {
    await alice.close();
  }
});

test("a docked send out when its issue closes posts", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Closed under a send" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Before the close");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await patchIssue(issue.key, { status: "done" }, { login: "bob" });
    await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
    await expect(field).toHaveValue("Before the close");
    await expect(field).toBeDisabled();

    const posted = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith(`/api/v1/issues/${issue.key}/comments`)
    );
    send.release();
    expect((await posted).status()).toBe(201);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turns.getByText("Before the close", { exact: true })).toBeVisible();
    await expect(field).toHaveValue("");
    await expect(field).toBeEnabled();
    expect((await listComments(issue.key)).map((comment) => comment.body)).toEqual([
      "Before the close",
    ]);
  } finally {
    await alice.close();
  }
});

test("a docked send the server answers at 35 s is one keyed write and shows once, with no Retry at the deadline", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Slow server" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Slow but sure");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await page.clock.fastForward(30_500);
    await expect(form.getByText(/^Still sending/)).toBeVisible();
    await expect(form.getByRole("button", { name: "Retry" })).toHaveCount(0);
    await expect(field).toHaveValue("Slow but sure");
    await expect(field).toBeDisabled();

    await page.clock.fastForward(4_500);
    send.release();
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turns.getByText("Slow but sure", { exact: true })).toHaveCount(1);
    await expect(field).toHaveValue("");
    await expect(form.getByText(/^Still sending/)).toHaveCount(0);
    const keys = send.keys();
    expect(keys.length).toBeGreaterThan(1);
    expect(new Set(keys).size).toBe(1);
    expect(keys[0]).toMatch(/^[0-9a-f-]{36}$/);
    await send.settled();
    expect(
      (await getIssueEvents(issue.key)).filter((event) => event.type === "comment.created")
    ).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

test("a docked send refused while its issue closes offers Retry, which posts on the closed issue", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Closed under a refusal" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const pattern = `**/api/v1/issues/${issue.key}/comments`;
    const refuse = await refusePosts(page, pattern);
    await field.fill("Through the close");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await patchIssue(issue.key, { status: "done" }, { login: "bob" });
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();

    await expect(field).toHaveValue("Through the close");
    await expect(field).toBeDisabled();

    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Through the close");
    await expect(form.getByRole("button", { name: "Discard draft" })).toHaveCount(0);
    await page.unroute(pattern);
    const posted = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith(`/api/v1/issues/${issue.key}/comments`)
    );
    await form.getByRole("button", { name: "Retry" }).click();
    expect((await posted).status()).toBe(201);
    await expect(field).toHaveValue("");
    expect((await listComments(issue.key)).map((comment) => comment.body)).toEqual([
      "Through the close",
    ]);
  } finally {
    await alice.close();
  }
});

test("a thread resolved while its own reply is out stays open with the reply and its refusal", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Resolved under a reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page.locator(`[data-turn="comment:${earlier.id}"]`);
    await turn.getByRole("button", { name: "Expand thread" }).click();
    const form = turn.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Reply under a resolve");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await resolveComment(earlier.id, { login: "bob" });
    await expect(turn.getByText(/^Resolved by bob/)).toBeVisible();
    await expect(field).toHaveValue("Reply under a resolve");

    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Reply under a resolve");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

test("a thread's own reply out when the viewport narrows to a phone keeps its draft and refusal", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Narrowed under a reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page.locator(`[data-turn="comment:${earlier.id}"]`);
    await turn.getByRole("button", { name: "Expand thread" }).click();
    const form = turn.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Reply through a narrowing");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await page.setViewportSize({ height: 844, width: 390 });
    await expect(field).toHaveValue("Reply through a narrowing");
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Reply through a narrowing");
  } finally {
    await alice.close();
  }
});

test("E7b and Retry: removing a prefilled mention creates a plain reply, and retries name their target", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await setSessionSendStatus("planner", 404);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reply behavior" });
  const parent = await createComment(
    issue.key,
    { body: "Parent" },
    { actor: { id: planner.session_id, kind: "session" }, as: "agent" }
  );
  const named = await createComment(issue.key, {
    body: "Take a look",
    mentions: [{ target: "session:planner" }],
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");
    await turns.filter({ hasText: "Parent" }).getByRole("button", { name: "Reply" }).click();
    const composer = page.getByRole("form", { name: "Comment composer" });
    await expect(composer.getByLabel("Comment")).toHaveValue(
      "[@Planner](dispatch://agent/planner) "
    );
    await composer.getByLabel("Comment").fill("Plain reply");
    expect(await issueCommentPayload(page, issue.key)).toEqual({
      body: "Plain reply",
      reply_to: parent.id,
    });
    const retry = page.waitForResponse(
      (candidate) =>
        candidate.request().method() === "POST" &&
        candidate.url().endsWith(`/api/v1/comments/${named.id}/deliveries`)
    );
    await turns
      .filter({ hasText: "Take a look" })
      .getByRole("button", { exact: true, name: "Retry" })
      .click();
    expect((await retry).request().postDataJSON()).toEqual({
      delivery: "steer",
      target: "session:planner",
    });
  } finally {
    await alice.close();
  }
});

test("a Retry of a delivered mention reaches the session again", async ({ browser }) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Retried mention" });
  const comment = await createComment(issue.key, {
    body: "@Planner take a look",
    delivery: "steer",
    mentions: [{ target: "session:planner" }],
  });
  const attempts = async () =>
    attemptsOf((await listComments(issue.key)).find(({ id }) => id === comment.id)).map(
      ({ attempt, duplicate, state }) => ({ attempt, duplicate, state })
    );
  const first = { attempt: 1, duplicate: false, state: "sent" };
  await expect
    .poll(attempts, { message: "the mention's first attempt was not recorded sent", timeout: 0 })
    .toEqual([first]);
  await retryCommentDelivery(comment.id, { delivery: "steer", target: "session:planner" });
  await expect
    .poll(attempts, { message: "the Retry's attempt was not recorded sent", timeout: 0 })
    .toEqual([first, { attempt: 2, duplicate: false, state: "sent" }]);
  const key = `${comment.id}:session:planner:steer`;
  await expect
    .poll(() => getSentMessages())
    .toMatchObject([
      { idempotency_key: key, target_session: "planner" },
      { idempotency_key: `${key}:2`, target_session: "planner" },
    ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const deliveries = page.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries.getByRole("listitem")).toHaveCount(2);
    await expect(deliveries).toContainText("sent");
    await expect(deliveries).not.toContainText("Already sent");
    await expect(deliveries.getByRole("button", { name: "Retry" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a mention reaches a session the listener's list has dropped while its record stands", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mention through a refilling cache" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
    await pickReference(field, "/btw @", "Planner");
    await setSessionLive("planner", false);
    expect(await issueCommentPayload(page, issue.key)).toEqual({
      body: "[@Planner](dispatch://agent/planner)",
      delivery: "btw",
    });
    await expect.poll(() => getSentMessages()).toMatchObject([{ target_session: "planner" }]);
    const deliveries = page.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText("sent");
    await expect(deliveries).not.toContainText(NO_LIVE_SESSION);
  } finally {
    await alice.close();
  }
});

test("a mention of a session the listener holds no record of is still refused as no live session", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mention of an ended session" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
    await pickReference(field, "/btw @", "Planner");
    await setSessionRecord("planner", "absent");
    expect(await issueCommentPayload(page, issue.key)).toEqual({
      body: "[@Planner](dispatch://agent/planner)",
      delivery: "btw",
    });
    await expect(page.getByRole("list", { name: "Mention deliveries" })).toContainText(
      "no live session planner"
    );
    expect(await getSentMessages()).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a write whose mention the relay first tries through a silent bus, then delivers on
test("a mention of a session the listener could not read stays pending, not refused as no live session, and is delivered when the bus answers", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mention through a silent bus" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
    await pickReference(field, "/btw @", "Planner");
    await setSessionRecord("planner", "unreadable");
    expect(await issueCommentPayload(page, issue.key)).toEqual({
      body: "[@Planner](dispatch://agent/planner)",
      delivery: "btw",
    });
    await expect
      .poll(() => listComments(issue.key), {
        message: "the relay's try through the silent bus was not recorded on the attempt",
      })
      .toMatchObject([
        {
          deliveries: [
            {
              attempts: [
                {
                  attempt: 1,
                  resolve_error:
                    "envoy listener: GET /v1/registry/planner returned 503: envoy: the message bus did not answer: nats: no responders available",
                  state: "pending",
                },
              ],
            },
          ],
        },
      ]);
    const deliveries = page.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText("pending");
    await expect(deliveries).not.toContainText("failed");
    await expect(deliveries).not.toContainText(NO_LIVE_SESSION);
    expect(await getSentMessages()).toEqual([]);

    await setSessionRecord("planner", "present");
    await expect
      .poll(() => getSentMessages(), {
        message: "the relay did not deliver the mention after the bus answered again",
        timeout: 0,
      })
      .toMatchObject([{ target_session: "planner" }]);
    await expect(deliveries).toContainText("sent");
  } finally {
    await alice.close();
  }
});
