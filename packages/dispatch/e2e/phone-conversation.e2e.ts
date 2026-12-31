/** @stack real sends held, refused and retried, and read marks written from a thread */
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { PHONE_VIEWPORT_QUERY } from "../web/src/features/shell/useDialog";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import {
  createComment,
  createIssue,
  createMessage,
  createProject,
  getComment,
  getIssue,
  getMyState,
  patchIssue,
  resolveComment,
} from "./api";
import { setDefaultFont } from "./default-font";
import { expectUncovered } from "./layout";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { answeredPost, holdPosts, refusePosts, WRITE_REFUSED, WRITE_REFUSED_TEXT } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const phone = { height: 844, width: 390 };
const session = {
  actor: { kind: "session" as const, id: "e2e-phone-conversation" },
  as: "agent" as const,
};

const PROBE = { intervals: [50, 50, 100, 200, 500] };

async function reconnected(page: Page, pill: Locator): Promise<void> {
  await expect
    .poll(async () => {
      await page.clock.fastForward(RECONNECT_SPREAD_MS);
      return pill.count();
    }, PROBE)
    .toBe(0);
}

async function pauseClock(page: Page): Promise<void> {
  await page.clock.pauseAt(Date.now() + 1000);
}

async function drawn(locator: Locator, count: number, step = 1): Promise<void> {
  await expect
    .poll(async () => {
      await locator.page().clock.runFor(step);
      return locator.count();
    }, PROBE)
    .toBe(count);
}

const LAZY_ROUTE_REVEAL_MS = 300;

function commentTurn(page: Page, commentId: string): Locator {
  return page.locator(`[data-turn="comment:${commentId}"]`);
}

function threadView(page: Page): Locator {
  return page.getByRole("dialog", { name: "Thread" });
}

async function openThread(page: Page, commentId: string): Promise<Locator> {
  await commentTurn(page, commentId).getByRole("button", { name: "Expand thread" }).click();
  const thread = threadView(page);
  await expect(thread).toBeVisible();
  return thread;
}

async function leaveThread(page: Page): Promise<void> {
  await threadView(page).getByRole("button", { name: "Back" }).click();
  await expect(threadView(page)).toHaveCount(0);
}

async function resizeAcrossPhoneWidth(
  page: Page,
  size: { readonly height: number; readonly width: number }
): Promise<void> {
  const query = PHONE_VIEWPORT_QUERY;
  const change = await page.evaluateHandle((query) => {
    const list = window.matchMedia(query);
    const seen = Promise.withResolvers<void>();
    list.addEventListener("change", () => setTimeout(seen.resolve, 0), { once: true });
    return { list, seen: seen.promise };
  }, query);
  await page.setViewportSize(size);
  await change.evaluate(({ seen }) => seen);
}

async function pageNetwork(
  page: Page
): Promise<{ offline: () => Promise<void>; online: () => Promise<void> }> {
  let away = false;
  await page.routeWebSocket(isLiveSocketUrl, async (route) => {
    if (away) {
      await route.close({ code: 1006, reason: "the network is down" });
      return;
    }
    route.connectToServer();
  });
  return {
    offline: async () => {
      away = true;
      await page.context().setOffline(true);
    },
    online: async () => {
      away = false;
      await page.context().setOffline(false);
    },
  };
}

async function scrollToOldest(page: Page): Promise<void> {
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
}

test("on a phone, a docked send keeps its composer through a thread and back, which then takes typing @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone thread round trip" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("First message");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await openThread(page, earlier.id);
    await leaveThread(page);
    await expect(field).toHaveValue("First message");
    await expect(field).toBeDisabled();

    send.release();
    await expect(field).toHaveValue("");
    await field.click();
    await page.keyboard.type("Second");
    await expect(field).toHaveValue("Second");
  } finally {
    await alice.close();
  }
});

test("on a phone, Expand thread while a send is out keeps the draft and its refusal @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone thread refusal" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Keep this draft");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await openThread(page, earlier.id);
    const refused = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith(`/api/v1/issues/${issue.key}/comments`) &&
        response.status() === WRITE_REFUSED.status
    );
    refuse();
    await refused;
    await leaveThread(page);

    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Keep this draft");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread reply keeps its composer through Back, and reopening the thread finds it @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone thread reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    await commentTurn(page, earlier.id).getByRole("button", { exact: true, name: "Reply" }).click();
    const thread = threadView(page);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    await expect(form.getByRole("button", { name: "Cancel reply" })).toBeVisible();
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Thread reply");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await leaveThread(page);
    await openThread(page, earlier.id);
    await expect(field).toHaveValue("Thread reply");
    await expect(field).toBeDisabled();

    send.release();
    await expect(thread.getByRole("list", { name: "Replies" })).toContainText("Thread reply");
    const next = thread
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Reply" });
    await next.click();
    await page.keyboard.type("And another");
    await expect(next).toHaveValue("And another");
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread reply leaves the docked composer's own reply and draft where they were @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone thread and docked replies" });
  await createMessage(issue.key, { body: "Agent status" }, session);
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const docked = page.getByRole("form", { name: "Comment composer" });
    const dockedField = docked.getByLabel("Comment");
    await page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li", { hasText: "Agent status" })
      .getByRole("button", { exact: true, name: "Reply" })
      .click();
    await expect(docked.getByText(/^Replying to .+ — Agent status$/)).toBeVisible();
    await dockedField.fill("Docked draft");

    await commentTurn(page, earlier.id).getByRole("button", { exact: true, name: "Reply" }).click();
    const thread = threadView(page);
    const threadForm = thread.getByRole("form", { name: "Comment composer" });
    await expect(threadForm.getByText(/^Replying to .+ — Earlier comment$/)).toBeVisible();
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await threadForm.getByLabel("Comment").fill("Thread reply");
    await threadForm.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(threadForm.getByLabel("Comment")).toBeDisabled();

    await leaveThread(page);
    await expect(docked.getByText(/^Replying to .+ — Agent status$/)).toBeVisible();
    await expect(dockedField).toHaveValue("Docked draft");

    send.release();
    await openThread(page, earlier.id);
    await expect(thread.getByRole("list", { name: "Replies" })).toContainText("Thread reply");
    await leaveThread(page);
    await expect(docked.getByText(/^Replying to .+ — Agent status$/)).toBeVisible();
    await expect(dockedField).toHaveValue("Docked draft");
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread's own reply holds the thread's Reply while it is out @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone thread inline reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, earlier.id);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const rootReply = thread.getByRole("button", { exact: true, name: "Reply" });
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Inline reply");
    const replyButton = await rootReply.elementHandle();
    await form.evaluate((node, reply) => {
      const sendButton = node.querySelector<HTMLButtonElement>('button[type="submit"]');
      if (sendButton === null || !(reply instanceof HTMLButtonElement))
        throw new Error("expected Send and the thread's Reply");
      sendButton.click();
      reply.click();
    }, replyButton);

    await expect(thread).toBeVisible();
    await expect(field).toHaveValue("Inline reply");
    await expect(field).toBeDisabled();
    await expect(rootReply).toBeDisabled();

    send.release();
    await expect(thread.getByRole("list", { name: "Replies" })).toContainText("Inline reply");
    await expect(field).toHaveValue("");
    await expect(rootReply).toBeEnabled();
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread's own reply holds Back and Escape while it is out, and its refusal stays in the thread @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone thread inline refusal" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, earlier.id);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const back = thread.getByRole("button", { name: "Back" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Inline reply");
    const backButton = await back.elementHandle();
    await form.evaluate((node, backControl) => {
      const sendButton = node.querySelector<HTMLButtonElement>('button[type="submit"]');
      if (sendButton === null || !(backControl instanceof HTMLButtonElement))
        throw new Error("expected Send and the thread's Back");
      sendButton.click();
      backControl.click();
    }, backButton);

    await expect(thread).toBeVisible();
    await expect(field).toBeDisabled();
    await expect(back).toBeDisabled();
    await thread.getByRole("button", { name: /^Copy reference/ }).focus();
    await page.keyboard.press("Escape");
    await expect(thread).toBeVisible();

    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Inline reply");
    await expect(back).toBeEnabled();
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread's Reply over its card's refused reply keeps that draft and refusal for after @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reply over a refused reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, earlier.id);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Card reply");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();

    await thread.getByRole("button", { exact: true, name: "Reply" }).click();
    const threadForm = thread.getByRole("form", { name: "Comment composer" });
    await expect(threadForm.getByText(/^Replying to .+ — Earlier comment$/)).toBeVisible();
    await expect(field).toHaveCount(0);
    await threadForm.getByRole("button", { name: "Cancel reply" }).click();

    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Card reply");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

test("on a phone, Back and Escape from a thread reply's refusal keep its draft and refusal for the thread's return @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Leaving a refused thread reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = threadView(page);
    const threadForm = thread.getByRole("form", { name: "Comment composer" });
    const field = threadForm.getByRole("textbox", { name: "Comment" });
    const refusal = thread.getByText(WRITE_REFUSED_TEXT);
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    refuse();
    const draft = "Refused, then Back";
    const expectHeld = async () => {
      await expect(field).toHaveValue(draft);
      await expect(refusal).toBeVisible();
    };

    await commentTurn(page, earlier.id).getByRole("button", { exact: true, name: "Reply" }).click();
    await expect(field).toHaveValue("");
    await field.fill(draft);
    await threadForm.getByRole("button", { exact: true, name: "Send" }).click();
    await expectHeld();
    await leaveThread(page);
    await openThread(page, earlier.id);
    await expectHeld();

    await thread.getByRole("button", { name: /^Copy reference/ }).focus();
    await page.keyboard.press("Escape");
    await expect(threadView(page)).toHaveCount(0);
    await openThread(page, earlier.id);
    await expectHeld();

    await field.press("Escape");
    await expect(thread).toBeVisible();
    await expect(field).toHaveCount(0);
    await expect(refusal).toHaveCount(0);
    await expect(threadForm.getByRole("textbox", { name: "Reply" })).toHaveValue("");
    await leaveThread(page);
    const docked = page.getByRole("form", { name: "Comment composer" });
    await expect(docked.getByRole("textbox", { name: "Comment" })).toHaveValue(draft);
    await expect(docked.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("on a phone, the reader's own Resolve keeps a thread reply's refusal and its comment @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Resolved over a refused reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = threadView(page);
    const field = thread
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const refusal = thread.getByText(WRITE_REFUSED_TEXT);
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    refuse();
    await commentTurn(page, earlier.id).getByRole("button", { exact: true, name: "Reply" }).click();
    await field.fill("Refused, then resolved");
    await thread.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(refusal).toBeVisible();

    await thread.getByRole("button", { exact: true, name: "Resolve" }).click();
    await expect(threadView(page)).toHaveCount(0);
    await expect(commentTurn(page, earlier.id)).toBeVisible();
    await openThread(page, earlier.id);
    await expect(refusal).toBeVisible();
    await expect(field).toHaveValue("Refused, then resolved");
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread reply refused after Back comes back in its own thread on another Reply @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Refused after Back" });
  const first = await createComment(issue.key, { body: "First comment" });
  const second = await createComment(issue.key, { body: "Second comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = threadView(page);
    const field = thread
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await commentTurn(page, first.id).getByRole("button", { exact: true, name: "Reply" }).click();
    await field.fill("Meant for the first");
    await thread.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();
    await leaveThread(page);
    const refused = answeredPost(
      page,
      `/api/v1/issues/${issue.key}/comments`,
      WRITE_REFUSED.status
    );
    refuse();
    await refused;

    await commentTurn(page, second.id).getByRole("button", { exact: true, name: "Reply" }).click();
    await expect(thread.locator(`[data-turn="comment:${first.id}"]`)).toBeVisible();
    await expect(thread.locator(`[data-turn="comment:${second.id}"]`)).toHaveCount(0);
    await expect(thread.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Meant for the first");
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread's own reply out when the viewport widens keeps its thread, draft and refusal @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Widened under a reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, earlier.id);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const back = thread.getByRole("button", { name: "Back" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Reply through a widening");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await resizeAcrossPhoneWidth(page, { height: 900, width: 1280 });
    await expect(thread).toBeVisible();
    await expect(field).toHaveValue("Reply through a widening");
    await expect(back).toBeDisabled();

    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Reply through a widening");
    await expect(back).toBeEnabled();
    await back.click();
    await expect(threadView(page)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread resolved while its own reply is out stays open with the reply and its refusal @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Resolved under a phone reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, earlier.id);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Reply under a resolve");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await resolveComment(earlier.id, { login: "bob" });
    await expect(thread.getByText(/^Resolved by bob/)).toBeVisible();
    await expect(field).toHaveValue("Reply under a resolve");

    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Reply under a resolve");
    await expect(thread.getByRole("button", { name: "Back" })).toBeEnabled();
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread reply the server never answers lets Back go at the deadline @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Hung thread reply" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, earlier.id);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const back = thread.getByRole("button", { name: "Back" });
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Reply into the void");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();
    await expect(back).toBeDisabled();

    await page.clock.fastForward(29_000);
    await expect(back).toBeDisabled();
    await page.clock.fastForward(1_500);
    await expect(form.getByText(/^Still sending/)).toBeVisible();
    await expect(form.getByRole("button", { name: "Retry" })).toHaveCount(0);
    await expect(field).toHaveValue("Reply into the void");
    await expect(field).toBeDisabled();
    await expect(back).toBeEnabled();
    const keys = send.keys();
    expect(keys.length).toBeGreaterThan(1);
    expect(new Set(keys).size).toBe(1);
    await back.click();
    await expect(threadView(page)).toHaveCount(0);

    const landed = answeredPost(page, `/api/v1/issues/${issue.key}/comments`, 201);
    send.release();
    await landed;
    await send.settled();
    const { replies } = await getComment(earlier.id);
    expect((replies ?? []).filter((reply) => reply.body === "Reply into the void")).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

test("on a phone, Jump to latest covers none of the docked composer's Retry @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pill over a refusal" });
  for (let index = 0; index < 15; index += 1) {
    await createMessage(issue.key, { body: `Older turn ${index}` }, session);
  }
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Older turn 14")).toBeVisible();
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const jump = page.getByTestId("jump-to-latest");
    const comments = `**/api/v1/issues/${issue.key}/comments`;
    const refuse = await refusePosts(page, comments);
    await field.fill("Kept through every refusal");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();

    await scrollToOldest(page);
    await expect(jump).toBeVisible();
    await expectUncovered(jump, form);
    await page.unroute(comments);
    const send = await holdPosts(page, comments);
    await form.getByRole("button", { name: "Retry" }).click();
    await expect(field).toBeDisabled();
    expect(send.posts()).toBe(1);
    await patchIssue(issue.key, { status: "done" }, { login: "bob" });
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
    const posted = answeredPost(page, `/api/v1/issues/${issue.key}/comments`, 201);
    send.release();
    await posted;
    await expect(form.getByText("Couldn't send — the server is down")).toHaveCount(0);
    await expect(field).toHaveValue("");

    await scrollToOldest(page);
    await expect(jump).toBeVisible();
    await expectUncovered(jump, form);
  } finally {
    await alice.close();
  }
});

test("on a phone, the shell's status corner covers none of Jump to latest @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Status corner over the pill" });
  for (let index = 0; index < 15; index += 1) {
    await createMessage(issue.key, { body: `Older turn ${index}` }, session);
  }
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.clock.install();
    const network = await pageNetwork(page);
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Older turn 14")).toBeVisible();
    const jump = page.getByTestId("jump-to-latest");
    const pill = page.getByTestId("connection-pill");
    const pendingWrites = page.getByRole("region", { name: "Pending changes" });

    await network.offline();
    await expect(pill).toHaveText("Reconnecting…");
    await page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li")
      .filter({ has: page.getByText("Older turn 14", { exact: true }) })
      .getByRole("button", { name: "Pin" })
      .click();
    await expect(pendingWrites).toBeVisible();

    await scrollToOldest(page);
    await expect(jump).toBeVisible();
    await expectUncovered(pill, jump);
    await expectUncovered(pendingWrites, jump);

    await network.online();
    await reconnected(page, pill);
  } finally {
    await alice.close();
  }
});

test("on a phone, Jump to latest covers none of the docked composer while the status corner shows @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pill over the composer" });
  for (let index = 0; index < 15; index += 1) {
    await createMessage(issue.key, { body: `Older turn ${index}` }, session);
  }
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.routeWebSocket(isLiveSocketUrl, async (route) => {
      await route.close({ code: 1006, reason: "the network is down" });
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Older turn 14")).toBeVisible();
    const pill = page.getByTestId("connection-pill");
    await expect(pill).toHaveText("Reconnecting…");
    const form = page.getByRole("form", { name: "Comment composer" });
    const jump = page.getByTestId("jump-to-latest");

    await scrollToOldest(page);
    await expect(jump).toBeVisible();
    await expectUncovered(jump, form);

    const comments = `**/api/v1/issues/${issue.key}/comments`;
    const refuse = await refusePosts(page, comments);
    await form.getByLabel("Comment").fill("Kept through every refusal");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();

    await scrollToOldest(page);
    await expect(jump).toBeVisible();
    await expectUncovered(jump, form);
  } finally {
    await alice.close();
  }
});

test("on a phone, the connection pill covers none of the docked composer @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Connection pill over a refusal" });
  const alice = await asUser(browser, "alice");
  const narrow = { height: 568, width: 320 };

  try {
    const page = await alice.newPage();
    const network = await pageNetwork(page);
    await page.setViewportSize(narrow);
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const pill = page.getByTestId("connection-pill");
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await form.getByLabel("Comment").fill("A draft\nover\nfour lines\nof text");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();

    await network.offline();
    await expect(pill).toHaveText("Reconnecting…");
    await expectUncovered(pill, form);
    await page.setViewportSize(phone);
    await expectUncovered(pill, form);
    await page.setViewportSize(narrow);
    await expectUncovered(pill, form);

    await network.online();
    await expect(pill).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("on a phone, the stuck live-updates pill covers none of the docked composer @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Stuck pill over a refusal" });
  const alice = await asUser(browser, "alice");
  const narrow = { height: 568, width: 320 };

  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.setViewportSize(narrow);
    let opens = 0;
    await page.routeWebSocket(isLiveSocketUrl, async (route) => {
      opens += 1;
      await route.close({ code: 1006, reason: "the opening handshake failed" });
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const pill = page.getByTestId("connection-pill");
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await form.getByLabel("Comment").fill("A draft\nover\nfour lines\nof text");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(pill).toHaveText("Reconnecting…");

    await page.clock.fastForward(120_000);
    await expect(pill).toContainText("Live updates are not reaching this page");
    const reload = pill.getByRole("button", { name: "Reload" });
    await expect(reload).toBeVisible();
    await expect.poll(() => opens).toBeGreaterThan(1);
    await expectUncovered(pill, form);
    await expectUncovered(reload, form);
    await page.setViewportSize(phone);
    await expectUncovered(pill, form);
    await expectUncovered(reload, form);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two composers each filled and refused, and two rounds offline and back, whose
test("on a phone, the connection pill covers none of a thread's composers @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Connection pill over a thread" });
  const root = await createComment(issue.key, { body: "Thread root" });
  const alice = await asUser(browser, "alice");
  const narrow = { height: 568, width: 320 };

  try {
    const page = await alice.newPage();
    await page.clock.install();
    const network = await pageNetwork(page);
    await page.setViewportSize(narrow);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, root.id);
    const pill = page.getByTestId("connection-pill");
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);

    await thread.getByRole("button", { exact: true, name: "Reply" }).click();
    const threadForm = thread
      .getByRole("form", { name: "Comment composer" })
      .filter({ has: page.getByRole("textbox", { name: "Comment" }) });
    await threadForm.getByLabel("Comment").fill("A draft\nover\nfour lines\nof text");
    await threadForm.getByRole("button", { exact: true, name: "Send" }).click();
    refuse();
    await expect(threadForm.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await network.offline();
    await expect(pill).toHaveText("Reconnecting…");
    await expectUncovered(pill, threadForm);
    await network.online();
    await reconnected(page, pill);

    await threadForm.getByRole("button", { name: "Cancel reply" }).click();
    const cardForm = thread
      .getByRole("form", { name: "Comment composer" })
      .filter({ has: page.getByRole("textbox", { name: "Reply" }) });
    await cardForm.getByRole("textbox", { name: "Reply" }).fill("A reply\nover\nfour lines");
    await cardForm.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(cardForm.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await network.offline();
    await expect(pill).toHaveText("Reconnecting…");
    await expectUncovered(pill, cardForm);
    await page.setViewportSize(phone);
    await expectUncovered(pill, cardForm);
    await network.online();
    await reconnected(page, pill);
  } finally {
    await alice.close();
  }
});

test("on a phone, Jump to latest stays off a thread opened over the Conversation @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pill over a thread" });
  const oldest = await createComment(issue.key, { body: "Oldest comment" });
  for (let index = 0; index < 15; index += 1) {
    await createMessage(issue.key, { body: `Newer turn ${index}` }, session);
  }
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Newer turn 14")).toBeVisible();
    const jump = page.getByTestId("jump-to-latest");
    await scrollToOldest(page);
    await expect(jump).toBeVisible();

    await openThread(page, oldest.id);
    await expect(jump).toHaveCount(0);
    await leaveThread(page);
    await scrollToOldest(page);
    await expect(jump).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("on a phone, a thread over an older conversation holds the issue's read mark until Back @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Read mark under a thread" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  await createMessage(issue.key, { body: "Newest turn" }, session);
  const head = (await getIssue(issue.key)).last_seq;
  const mark = async () => (await getMyState())[issue.key]?.last_read_seq ?? 0;
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.clock.install();
    await pauseClock(page);
    const marks: string[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "PUT" &&
        new URL(request.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
      ) {
        marks.push(request.postData() ?? "");
      }
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await drawn(turns.getByText("New", { exact: true }), 2);

    await openThread(page, earlier.id);
    await page.clock.runFor(DWELL_MS * 3);
    await page.evaluate(() => fetch("/api/v1/me/state").then(({ status }) => status));
    expect(await mark()).toBe(0);
    expect(marks).toEqual([]);

    await leaveThread(page);
    await expect
      .poll(async () => {
        await page.clock.runFor(DWELL_MS);
        return mark();
      }, PROBE)
      .toBe(head);
  } finally {
    await alice.close();
  }
});

test("on a phone, a comment link to the newest conversation marks the issue read from its thread @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Read mark from the thread" });
  await createMessage(issue.key, { body: "Older turn" }, session);
  const newest = await createComment(issue.key, { body: "Newest comment" });
  const head = (await getIssue(issue.key)).last_seq;
  const mark = async () => (await getMyState())[issue.key]?.last_read_seq ?? 0;
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.clock.install();
    await pauseClock(page);
    const marks: string[] = [];
    page.on("request", (request) => {
      if (
        request.method() === "PUT" &&
        new URL(request.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
      ) {
        marks.push(request.postData() ?? "");
      }
    });
    await page.goto("/projects/CORE/issues");
    const issueLink = page
      .getByRole("table", { name: "Project issues table" })
      .getByRole("link", { name: issue.key, exact: true });
    await drawn(issueLink, 1, LAZY_ROUTE_REVEAL_MS);
    await expect(issueLink).toBeVisible();

    await page.goto(`/issues/${issue.key}/comments/${newest.id}`);
    const thread = threadView(page);
    await drawn(thread.getByText("Newest comment", { exact: true }), 1);
    await expect(thread).toBeVisible();
    await expect(thread.getByText("Newest comment", { exact: true })).toBeVisible();
    expect(await mark()).toBe(0);

    const written = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        new URL(response.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
    );
    await expect
      .poll(async () => {
        await page.clock.runFor(DWELL_MS);
        return marks.length;
      }, PROBE)
      .toBe(1);
    await written;

    await page.goBack();
    await expect(page).toHaveURL(/\/projects\/CORE\/issues$/);
    expect(await mark()).toBe(head);
  } finally {
    await alice.close();
  }
});

test("on a phone, the newest conversation's read mark moves nothing under a press in its thread @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Read mark under a press" });
  const root = await createComment(issue.key, { body: "Thread root" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    const { promise: held, resolve: release } = Promise.withResolvers<void>();
    let sent = false;
    await page.route(`**/api/v1/me/issues/${issue.key}/state`, async (route) => {
      if (route.request().method() !== "PUT") return route.fallback();
      sent = true;
      await held;
      return route.fallback();
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, root.id);
    const reply = thread.getByRole("button", { exact: true, name: "Reply" });
    await expect(reply).toBeVisible();
    await expect.poll(() => sent).toBe(true);

    const before = await reply.boundingBox();
    if (before === null) throw new Error("the thread's Reply has no box");
    await page.mouse.move(before.x + before.width / 2, before.y + before.height / 2);
    await page.mouse.down();
    const written = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        new URL(response.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
    );
    release();
    await written;
    await page.evaluate(
      () =>
        new Promise((done) =>
          requestAnimationFrame(() => requestAnimationFrame(() => requestAnimationFrame(done)))
        )
    );
    const under = await reply.boundingBox();
    await page.mouse.up();

    expect(under, "the thread's Reply moved under the reader's press").toEqual(before);
    await expect(
      thread
        .getByRole("form", { name: "Comment composer" })
        .filter({ has: page.getByRole("textbox", { name: "Comment" }) })
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

async function tapsLostAcrossBand(
  page: Page,
  band: { end: number; settled: number }
): Promise<string[]> {
  return page.evaluate(async ({ end, settled }) => {
    const turns = document.querySelector('[aria-label="Conversation turns"]');
    if (turns === null) throw new Error("expected the Conversation's turns");
    const frame = () =>
      new Promise<void>((resolve) => {
        requestAnimationFrame(() => resolve());
      });
    const pillBox = () =>
      document.querySelector('[data-testid="jump-to-latest"]')?.getBoundingClientRect();
    const belongs = (top: number): boolean | undefined => {
      const card = document.querySelector("[data-turn]")?.getBoundingClientRect();
      if (card === undefined || Math.abs(top - settled) <= 1) return false;
      const composer = document.querySelector<HTMLElement>('[aria-label="Comment composer"]');
      const docked = composer === null ? "" : getComputedStyle(composer).position;
      const screenTop =
        composer !== null && docked === "sticky" ? composer.getBoundingClientRect().bottom : 0;
      const screenBottom =
        composer !== null && docked === "fixed"
          ? composer.getBoundingClientRect().top
          : window.innerHeight;
      if (Math.abs(card.bottom - screenTop) <= 8 || Math.abs(card.top - screenBottom) <= 8) {
        return undefined;
      }
      return !(card.bottom > screenTop && card.top < screenBottom);
    };
    const lost: string[] = [];
    for (let top = 1; top <= end; top += 4) {
      window.scrollTo(0, top);
      await frame();
      const shows = belongs(top);
      if (shows !== (pillBox()?.height ?? 0) > 0) await frame();
      const pill = document.querySelector('[data-testid="jump-to-latest"]');
      if (shows === true && (pill?.getBoundingClientRect().height ?? 0) === 0) {
        lost.push(`scrolled to ${top}: no Jump to latest`);
        continue;
      }
      if (shows === false && (pill?.getBoundingClientRect().height ?? 0) > 0) {
        lost.push(`scrolled to ${top}: Jump to latest over the card it points at`);
        continue;
      }
      const turnsTopNow = turns.getBoundingClientRect().top;
      for (const control of document.querySelectorAll<HTMLElement>(
        '[role="tab"], button, a[href], input'
      )) {
        const box = control.getBoundingClientRect();
        const x = box.left + box.width / 2;
        const y = box.top + box.height / 2;
        const label = control.getAttribute("aria-label");
        const decides = label === "Accept suggestion" || label === "Reject suggestion";
        const inBand = box.bottom > (pill?.getBoundingClientRect().top ?? Number.POSITIVE_INFINITY);
        if (pill?.contains(control) || box.width === 0) continue;
        if (box.bottom > turnsTopNow && (!decides || inBand)) continue;
        if (x < 0 || x >= window.innerWidth || y < 0 || y >= window.innerHeight) continue;
        let clipped = false;
        for (
          let ancestor = control.parentElement;
          ancestor !== null && !clipped;
          ancestor = ancestor.parentElement
        ) {
          const style = getComputedStyle(ancestor);
          if (style.overflowX === "visible" && style.overflowY === "visible") continue;
          const bounds = ancestor.getBoundingClientRect();
          clipped = x < bounds.left || x > bounds.right || y < bounds.top || y > bounds.bottom;
        }
        if (clipped) continue;
        const hit = document.elementFromPoint(x, y);
        const reached = hit !== null && (control.contains(hit) || hit.contains(control));
        const lostToPill = hit !== null && pill?.contains(hit) === true;
        if (reached || (control.getAttribute("role") !== "tab" && !lostToPill)) continue;
        const name = label ?? (control.closest("label") ?? control).textContent?.trim() ?? "";
        lost.push(
          `scrolled to ${top}: ${name} at ${Math.round(x)},${Math.round(y)} reached ${hit?.outerHTML.slice(0, 80)}`
        );
      }
    }
    return lost;
  }, band);
}

async function expectPill(page: Page, pill: Locator, settled: number): Promise<void> {
  const belongs = await page.evaluate((restingY) => {
    const card = document.querySelector("[data-turn]")?.getBoundingClientRect();
    if (card === undefined || Math.abs(window.scrollY - restingY) <= 1) return false;
    const composer = document.querySelector<HTMLElement>('[aria-label="Comment composer"]');
    const docked = composer === null ? "" : getComputedStyle(composer).position;
    const screenTop =
      composer !== null && docked === "sticky" ? composer.getBoundingClientRect().bottom : 0;
    const screenBottom =
      composer !== null && docked === "fixed"
        ? composer.getBoundingClientRect().top
        : window.innerHeight;
    if (Math.abs(card.bottom - screenTop) <= 8 || Math.abs(card.top - screenBottom) <= 8) {
      return undefined;
    }
    return !(card.bottom > screenTop && card.top < screenBottom);
  }, settled);
  if (belongs === undefined) return;
  if (belongs) {
    await expect(pill).toBeVisible();
  } else {
    await expect(pill).toHaveCount(0);
  }
}

// SLOW(>=2s): the band is swept 4 px at a time, a frame per step, and every control above the
test("on a phone, Jump to latest covers none of the issue's tabs, the controls above the turns, or the newest card's Accept and Reject above the foot band @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The quick brown fox",
    title: "Pill over the tabs",
  });
  for (let index = 0; index < 15; index += 1) {
    await createMessage(issue.key, { body: `Older turn ${index}` }, session);
  }
  await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "swift" },
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByText("Older turn 14")).toBeVisible();
    const jump = page.getByTestId("jump-to-latest");
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(page.getByRole("button", { name: "Accept suggestion" })).toBeVisible();
    let settled = Number.NaN;
    await expect
      .poll(async () => {
        const was = settled;
        settled = await page.evaluate(() => window.scrollY);
        return settled === was;
      })
      .toBe(true);
    const end = await turns.evaluate((list) => {
      const first = list.firstElementChild;
      if (first === null) throw new Error("expected a first turn");
      const box = first.getBoundingClientRect();
      return box.bottom + window.scrollY;
    });
    await page.evaluate(() => window.scrollTo(0, 1));
    await expectPill(page, jump, settled);
    const lost = await tapsLostAcrossBand(page, { end, settled });
    await page.evaluate((y) => window.scrollTo(0, y), end);
    await expectPill(page, jump, settled);
    expect(lost).toEqual([]);
  } finally {
    await alice.close();
  }
});

function fieldsHolding(page: Page, text: string): Promise<string[]> {
  return page.evaluate((wanted) => {
    const found: string[] = [];
    for (const node of document.querySelectorAll("textarea, input")) {
      if (
        (node instanceof HTMLTextAreaElement || node instanceof HTMLInputElement) &&
        node.value.includes(wanted)
      ) {
        found.push(node.getAttribute("aria-label") ?? node.id);
      }
    }
    return found;
  }, text);
}

test("on a phone, a thread reply Dispatch refused keeps its typed text through Cancel reply @phone", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone cancel after a refusal" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const typed = "Refused thread reply, typed by hand";
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    await commentTurn(page, earlier.id).getByRole("button", { exact: true, name: "Reply" }).click();
    const form = threadView(page).getByRole("form", { name: "Comment composer" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await form.getByLabel("Comment").fill(typed);
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    refuse();
    await expect(page.getByText(WRITE_REFUSED.error).first()).toBeVisible();
    expect(await fieldsHolding(page, typed)).toHaveLength(1);

    await form.getByRole("button", { name: "Cancel reply" }).click();
    await expect.poll(() => fieldsHolding(page, typed).then((found) => found.length)).toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Opens a conversation at two font sizes.
test("Reply keeps its place beside Copy when the reader changes the font size @phone", async ({
  browser,
}) => {
  await createProject({ key: "FONT", name: "Font sizes" });
  const issue = await createIssue({ project: "FONT", title: "A reply in a thread" });
  const message = await createMessage(issue.key, { body: "The build is green." });
  await createMessage(issue.key, { body: "Thank you.", in_reply_to: message.id });
  for (const { font, width } of [
    { font: 14, width: 390 },
    { font: 32, width: 280 },
  ]) {
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      isMobile: true,
      viewport: { height: 800, width },
    });
    try {
      const page = await context.newPage();
      await setDefaultFont(page, font);
      await page.goto(`/issues/${issue.key}/conversation`);
      const turn = page.locator("li[data-reply]");
      const reply = turn.getByRole("button", { exact: true, name: "Reply" });
      await expect(reply).toBeVisible();
      const copy = await turn.getByRole("button", { name: /^Copy reference/ }).boundingBox();
      const box = await reply.boundingBox();
      if (copy === null || box === null) throw new Error("The reply has no buttons");
      expect.soft(box, `${font} px font`).toMatchObject({ height: 44, width: 44 });
      expect.soft(box.x + box.width, `${font} px font`).toBeLessThanOrEqual(width);
      expect.soft(Math.abs(copy.y - box.y), `${font} px font`).toBeGreaterThanOrEqual(44);
    } finally {
      await context.close();
    }
  }
});

// SLOW(>=2s): Opens the form of an ask in three windows.
test("Remove stands beside an answer option's boxes, and below them where a narrow window and a large font leave no room", async ({
  browser,
}) => {
  await createProject({ key: "FONT", name: "Font sizes" });
  const issue = await createIssue({ project: "FONT", title: "An ask with options" });
  for (const { beside, font, touch, width } of [
    { beside: true, font: 16, touch: true, width: 390 },
    { beside: false, font: 32, touch: true, width: 280 },
    { beside: false, font: 32, touch: false, width: 280 },
  ]) {
    const context = await asUser(browser, "alice", {
      hasTouch: touch,
      isMobile: touch,
      viewport: { height: 800, width },
    });
    try {
      const page = await context.newPage();
      await setDefaultFont(page, font);
      await page.goto(`/issues/${issue.key}/conversation`);
      const form = page.getByRole("form", { name: "Comment composer" });
      await form.getByRole("button", { exact: true, name: "Ask" }).first().click();
      const question = await form.getByLabel("Question").boundingBox();
      const label = await form.getByLabel("Option 1 label").boundingBox();
      const description = await form.getByLabel("Option 1 description").boundingBox();
      const remove = await form.getByRole("button", { name: "Remove option 1" }).boundingBox();
      if (question === null || label === null || description === null || remove === null) {
        throw new Error("The form of the ask is not drawn");
      }
      const place = `${font} px font, ${touch ? "touch" : "mouse"}`;
      const edge = question.x + question.width + 1;
      expect.soft(label.x + label.width, place).toBeLessThan(edge);
      expect.soft(remove.x + remove.width, place).toBeLessThan(edge);
      if (beside) {
        expect.soft(remove.y, place).toBeCloseTo(label.y, 0);
        expect.soft(remove.x, place).toBeGreaterThanOrEqual(label.x + label.width);
      } else {
        expect.soft(remove.y, place).toBeGreaterThanOrEqual(description.y + description.height);
      }
    } finally {
      await context.close();
    }
  }
});

// SLOW(>=2s): a thread of thirteen comments seeded, the Conversation loaded at 390 px, the thread
test("the phone Conversation Thread list makes no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone thread taller than its list" });
  const root = await createComment(issue.key, { body: "Thread root" });
  await Promise.all(
    Array.from({ length: 12 }, (_unused, index) =>
      createComment(issue.key, {
        body: `Reply ${index + 1} to the thread root, long enough to take a line or two of a phone.`,
        reply_to: root.id,
      })
    )
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize(phone);
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openThread(page, root.id);
    const list = thread.locator(":scope > ol");
    await expect(list, "the phone Thread list is not drawn").toBeVisible();
    await expect(
      list.locator(`[data-turn="comment:${root.id}"]`),
      "the phone Thread list does not hold the thread's card"
    ).toHaveCount(1);
    await expect(
      list.getByRole("button").first(),
      "the phone Thread list holds no control"
    ).toBeVisible();
    await expectRunsPast(list, "the phone Thread list at 390 px", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 300 });
    expectNoUnnamedScrollStop({ "phone Conversation Thread at 390": stops });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the Conversation loaded at 568 by 320, a thread's Reply opened and typed in, and
test("a phone reply composer taller than its frame makes no unnamed Tab stop @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone reply taller than its frame" });
  const root = await createComment(issue.key, { body: "Thread root" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 320, width: 568 });
    await page.goto(`/issues/${issue.key}/conversation`);
    await commentTurn(page, root.id).getByRole("button", { exact: true, name: "Reply" }).click();
    const form = threadView(page)
      .getByRole("form", { name: "Comment composer" })
      .filter({ has: page.getByRole("textbox", { name: "Comment" }) });
    await form.getByLabel("Comment").fill("A draft\nover\nfour lines\nof text");
    await expect(
      form.getByRole("button", { exact: true, name: "Send" }),
      "the phone reply composer holds no Send"
    ).toBeVisible();
    const frame = form.locator("xpath=..");
    await expectRunsPast(frame, "the phone reply composer's frame at 568 by 320", { axis: "y" });
    await expect(frame, "the phone reply composer's frame does not scroll its content").toHaveCSS(
      "overflow-y",
      "auto"
    );

    const stops = await walkTabStops(page, { bound: 300 });
    expectNoUnnamedScrollStop({ "phone reply composer at 568 by 320": stops });
  } finally {
    await alice.close();
  }
});
