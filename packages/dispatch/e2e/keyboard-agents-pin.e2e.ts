/** @stack real sends, uploads and read marks in flight across the pin */
import {
  agentRow,
  type FakeSession,
  issueOption,
  openAgents,
  pickAgentFilter,
  plannerSession,
  reviewerSession,
  seedAgents,
  setLiveSessions,
  shownAgentRows,
} from "./agents";
import { createAgentMessage, createMessage, replyToMessageDelivery } from "./api";
import { holdPosts, MESSAGE_REFUSED, pasteFile, refusePosts } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const DWELL_MS = 1_000;

const silentMention = "[@Silent](dispatch://agent/silent-session)";

async function seedWithFold(others: readonly FakeSession[] = []): Promise<void> {
  await seedAgents();
  const folded = (id: string, title: string): FakeSession => ({
    capabilities: ["aside", "btw"],
    dir: `/srv/${id}`,
    machine_id: "box-1",
    roles: ["tester"],
    session_id: `${id}-session`,
    title,
  });
  await setLiveSessions([
    plannerSession,
    reviewerSession,
    folded("quiet", "Quiet"),
    folded("silent", "Silent"),
    ...others,
  ]);
}

async function roveToSilent(page: Page): Promise<Locator> {
  const row = agentRow(page, "silent-session");
  await expect(row).toBeVisible();
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  let focused = "";
  for (const _ of [1, 2, 3, 4]) {
    const before = focused;
    await page.keyboard.press("j");
    await expect
      .poll(async () => {
        focused = await page.evaluate(
          () => document.activeElement?.getAttribute("data-agent-row") ?? ""
        );
        return focused;
      })
      .not.toBe(before);
    if (focused === "silent-session") break;
  }
  await expect(row).toBeFocused();
  return row;
}

async function pinFromRow(row: Locator, title: string): Promise<void> {
  await row.locator("[data-agent-dir]").click();
  await expect(row).toBeFocused();
  await row.page().keyboard.press("Shift+P");
  await expect(row.getByRole("button", { exact: true, name: `Unpin ${title}` })).toBeVisible();
}

test.beforeEach(async () => {
  if (!process.env.PLAYWRIGHT_BASE_URL) {
    await setLiveSessions([]);
  }
});

test.describe("agents page pins", () => {
  test("Shift+P keeps focus on the row it moves to the top of its group", async ({ browser }) => {
    await seedWithFold();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const rows = shownAgentRows(page);
      const silentRow = await roveToSilent(page);

      await page.keyboard.press("Shift+P");
      await expect(silentRow.getByRole("button", { name: "Unpin Silent" })).toBeVisible();
      await expect(rows.nth(2)).toHaveAttribute("data-agent-row", "silent-session");
      await expect(silentRow).toBeFocused();
      await page.keyboard.press("j");
      await expect(rows.nth(3)).toBeFocused();
      await page.keyboard.press("k");
      await expect(silentRow).toBeFocused();

      await page.keyboard.press("Shift+P");
      await expect(silentRow.getByRole("button", { name: "Pin Silent" })).toBeVisible();
      await expect(rows.nth(3)).toHaveAttribute("data-agent-row", "silent-session");
      await expect(silentRow).toBeFocused();

      await page.getByTestId("agents-group-toggle-idle").click();
      await expect(silentRow).toHaveCount(1);
      await expect(silentRow).toBeHidden();
      await expect(page.getByTestId("agents-group-toggle-idle")).toHaveAccessibleName("Idle (2)");
    } finally {
      await context.close();
    }
  });

  test("j and k go on from a group's heading", async ({ browser }) => {
    await seedWithFold([
      {
        capabilities: ["aside", "btw"],
        dir: "/srv/stale",
        last_seen: Date.now() - 45 * 60_000,
        machine_id: "box-1",
        roles: ["tester"],
        session_id: "stale-session",
        title: "Stale",
      },
    ]);
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const idle = page.getByTestId("agents-group-toggle-idle");
      const quiet = page.getByTestId("agents-group-toggle-quiet");

      await quiet.focus();
      await page.keyboard.press("j");
      await expect(agentRow(page, "stale-session")).toBeFocused();
      await idle.focus();
      await page.keyboard.press("k");
      await expect(agentRow(page, reviewerSession.session_id)).toBeFocused();
      await idle.focus();
      await page.keyboard.press("j");
      await expect(agentRow(page, "quiet-session")).toBeFocused();

      await idle.click();
      await expect(idle).toHaveAttribute("aria-expanded", "false");
      await expect(shownAgentRows(page)).toHaveCount(3);
      await quiet.focus();
      await page.keyboard.press("k");
      await expect(agentRow(page, reviewerSession.session_id)).toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("Shift+P carries the row's open state, its draft and its issue across the move", async ({
    browser,
  }) => {
    await seedWithFold();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const rows = shownAgentRows(page);
      const silentRow = await roveToSilent(page);
      const opener = silentRow.getByRole("button", { exact: true, name: "Silent" });
      const toggle = silentRow.getByRole("button", { name: "Choose issue" });
      const field = silentRow.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await toggle.click();
      await issueOption(silentRow, "CORE-1").click();
      await field.click();
      await page.keyboard.press("End");
      await page.keyboard.type("can you take this");
      await expect(field).toHaveValue(`${silentMention} can you take this`);

      await pinFromRow(silentRow, "Silent");
      await expect(rows.nth(2)).toHaveAttribute("data-agent-row", "silent-session");
      await expect(silentRow).toBeFocused();
      await expect(opener).toHaveAttribute("aria-expanded", "true");
      await expect(toggle).toContainText("CORE-1");
      await expect(field).toHaveValue(`${silentMention} can you take this`);

      const posted = page.waitForRequest(
        (request) =>
          request.method() === "POST" && new URL(request.url()).pathname.endsWith("/comments")
      );
      await field.click();
      await page.keyboard.press("Control+Enter");
      const request = await posted;
      expect(new URL(request.url()).pathname).toBe("/api/v1/issues/CORE-1/comments");
      expect(request.postDataJSON()).toMatchObject({
        body: `${silentMention} can you take this`,
      });
    } finally {
      await context.close();
    }
  });

  test("Shift+P keeps a reply in progress, and the reply still answers its message", async ({
    browser,
  }) => {
    await seedWithFold();
    const asked = await createAgentMessage("silent-session", {
      body: "Are you free?",
      delivery: "btw",
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const rows = shownAgentRows(page);
      const silentRow = await roveToSilent(page);
      const field = silentRow.getByRole("textbox", { name: "Comment" });
      const cancelReply = silentRow.getByRole("button", { name: "Cancel reply" });

      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await silentRow.getByRole("button", { name: "Reply" }).first().click();
      await expect(cancelReply).toBeVisible();
      await field.fill("Yes, go ahead");
      await pinFromRow(silentRow, "Silent");

      await expect(rows.nth(2)).toHaveAttribute("data-agent-row", "silent-session");
      await expect(silentRow).toBeFocused();
      await expect(cancelReply).toBeVisible();
      await expect(field).toHaveValue("Yes, go ahead");

      const posted = page.waitForRequest(
        (request) =>
          request.method() === "POST" && new URL(request.url()).pathname.endsWith("/messages")
      );
      await field.click();
      await page.keyboard.press("Control+Enter");
      const request = await posted;
      expect(new URL(request.url()).pathname).toBe("/api/v1/agents/silent-session/messages");
      expect(request.postDataJSON()).toMatchObject({
        body: "Yes, go ahead",
        in_reply_to: asked.id,
      });
    } finally {
      await context.close();
    }
  });

  test("a reply on an issue keeps exactly its text across a pin and a collapse", async ({
    browser,
  }) => {
    await seedWithFold();
    const root = await createMessage("CORE-1", {
      body: "Can this ship?",
      delivery: "btw",
      target: "session:silent-session",
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const silentRow = await roveToSilent(page);
      const opener = silentRow.getByRole("button", { exact: true, name: "Silent" });
      const field = silentRow.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await silentRow.getByRole("button", { name: "Reply" }).first().click();
      await expect(silentRow.getByRole("button", { name: "Cancel reply" })).toBeVisible();
      await field.fill("Yes, go ahead");
      await pinFromRow(silentRow, "Silent");
      await expect(silentRow).toBeFocused();
      await expect(field).toHaveValue("Yes, go ahead");
      await opener.click();
      await expect(opener).toHaveAttribute("aria-expanded", "false");
      await opener.click();
      await expect(field).toHaveValue("Yes, go ahead");

      const posted = page.waitForRequest(
        (request) =>
          request.method() === "POST" && new URL(request.url()).pathname.endsWith("/messages")
      );
      await field.click();
      await page.keyboard.press("Control+Enter");
      const request = await posted;
      expect(new URL(request.url()).pathname).toBe("/api/v1/issues/CORE-1/messages");
      expect(request.postDataJSON()).toMatchObject({
        body: "Yes, go ahead",
        in_reply_to: root.id,
      });
    } finally {
      await context.close();
    }
  });

  test("a pin mid-send keeps the send's own composer, which empties when it lands", async ({
    browser,
  }) => {
    await seedWithFold();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const rows = shownAgentRows(page);
      const send = await holdPosts(page, "**/api/v1/agents/*/messages");
      const silentRow = await roveToSilent(page);
      const field = silentRow.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect(field).toBeDisabled();
      await pinFromRow(silentRow, "Silent");

      await expect(rows.nth(2)).toHaveAttribute("data-agent-row", "silent-session");
      await expect(silentRow).toBeFocused();
      await expect(silentRow.getByRole("button", { exact: true, name: "Silent" })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(field).toBeDisabled();
      await expect(field).toHaveValue("Status please");
      send.release();
      await expect(field).toBeEnabled();
      await expect(field).toHaveValue("");
      expect(send.posts()).toBe(1);
    } finally {
      await context.close();
    }
  });

  test("an upload in flight across a pin holds Send, and its reference reaches the draft", async ({
    browser,
  }) => {
    await seedWithFold();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const upload = await holdPosts(page, "**/api/v1/issues/*/artifacts");
      const silentRow = await roveToSilent(page);
      const field = silentRow.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("Enter");
      await silentRow.getByRole("button", { name: "Choose issue" }).click();
      await issueOption(silentRow, "CORE-1").click();
      await expect(field).toHaveValue(`${silentMention} `);
      await pasteFile(field, "notes.md", "# Notes\n");
      const uploading = silentRow.getByRole("button", { name: "Uploading file…" });
      await expect(uploading).toBeDisabled();

      await pinFromRow(silentRow, "Silent");
      await expect(shownAgentRows(page).nth(2)).toHaveAttribute("data-agent-row", "silent-session");
      await expect(uploading).toBeDisabled();
      upload.release();
      await expect(field).toHaveValue(
        /^\[@Silent\]\(dispatch:\/\/agent\/silent-session\)\s+dispatch:\/\/\S*notes/
      );
      await expect(silentRow.getByRole("button", { name: "Send" })).toBeEnabled();
      expect(upload.posts()).toBe(1);
    } finally {
      await context.close();
    }
  });

  test("Shift+P keeps the exchanges the row opened unread on screen", async ({ browser }) => {
    await seedAgents();
    const stale: FakeSession = {
      capabilities: ["aside", "btw", "steer"],
      dir: "/srv/stale",
      last_seen: Date.now() - 45 * 60_000,
      machine_id: "box-1",
      roles: ["tester"],
      session_id: "stale-session",
      title: "Stale",
    };
    await setLiveSessions([plannerSession, reviewerSession, stale]);
    for (const turn of ["First", "Second"]) {
      const asked = await createAgentMessage(stale.session_id, {
        body: `${turn} question`,
        delivery: "btw",
      });
      await replyToMessageDelivery(
        asked.id,
        { attempt: 1, body: `${turn} answer` },
        { id: stale.session_id, kind: "session" }
      );
    }
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const staleRow = agentRow(page, "stale-session");
      const conversation = staleRow.getByRole("list", { name: "Conversation with Stale" });
      const field = staleRow.getByRole("textbox", { name: "Comment" });

      await staleRow.getByRole("button", { exact: true, name: "Stale" }).click();
      await expect(conversation).toContainText("Second answer");
      await expect(conversation).toContainText("First answer");

      const sent = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/agents/${stale.session_id}/messages`
      );
      await field.fill("Third question");
      await field.press("Control+Enter");
      expect((await sent).ok()).toBe(true);
      await expect(conversation).toContainText("Third question");
      await expect(conversation).toContainText("First answer");

      await pinFromRow(staleRow, "Stale");
      await expect(staleRow.getByRole("button", { name: "Unpin Stale" })).toBeVisible();
      await expect(conversation).toContainText("Third question");
      await expect(conversation).toContainText("Second answer");
      await expect(conversation).toContainText("First answer");
      await expect(staleRow.getByRole("button", { name: /^Show \d+ older$/ })).toHaveCount(0);
    } finally {
      await context.close();
    }
  });

  test("a row hidden in a closed group marks nothing read, and reopening the group shows the reply", async ({
    browser,
  }) => {
    await seedAgents();
    const stale: FakeSession = {
      capabilities: ["aside", "btw", "steer"],
      dir: "/srv/stale",
      last_seen: Date.now() - 45 * 60_000,
      machine_id: "box-1",
      roles: ["tester"],
      session_id: "stale-session",
      title: "Stale",
    };
    await setLiveSessions([plannerSession, reviewerSession, stale]);
    const actor = { id: stale.session_id, kind: "session" as const };
    const first = await createAgentMessage(stale.session_id, {
      body: "First question",
      delivery: "btw",
    });
    await replyToMessageDelivery(first.id, { attempt: 1, body: "First answer" }, actor);
    const second = await createAgentMessage(stale.session_id, {
      body: "Second question",
      delivery: "btw",
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const readMarks: string[] = [];
      page.on("request", (request) => {
        const path = new URL(request.url()).pathname;
        if (request.method() === "PUT" && path === `/api/v1/me/agents/${stale.session_id}/state`) {
          readMarks.push(request.postData() ?? "");
        }
      });
      await page.clock.install();
      await openAgents(page);
      const staleRow = agentRow(page, stale.session_id);
      const conversation = staleRow.getByRole("list", { name: "Conversation with Stale" });
      const unread = async () =>
        (await (await page.request.get("/api/v1/me/agents/state")).json())[stale.session_id]
          ?.unread_replies ?? 0;

      await staleRow.getByRole("button", { exact: true, name: "Stale" }).click();
      await expect(conversation).toContainText("First answer");
      await expect.poll(() => readMarks.length).toBeGreaterThan(0);
      await expect.poll(unread).toBe(0);
      const marked = readMarks.length;

      for (const group of ["needs-you", "active", "idle", "quiet"]) {
        await page.getByTestId(`agents-group-toggle-${group}`).click();
      }
      await expect(staleRow).toBeHidden();
      await expect(staleRow).toHaveCount(1);
      const refetched = page.waitForResponse(
        (response) =>
          response.request().method() === "GET" &&
          new URL(response.url()).pathname === `/api/v1/agents/${stale.session_id}/messages`
      );
      await replyToMessageDelivery(second.id, { attempt: 1, body: "Second answer" }, actor);
      await refetched;
      await expect.poll(unread).toBe(1);
      await page.clock.runFor(DWELL_MS * 2);
      await page.evaluate(() => fetch("/api/v1/me/agents/state").then(({ status }) => status));
      expect(readMarks).toHaveLength(marked);
      expect(await unread()).toBe(1);

      for (const group of ["needs-you", "active", "idle", "quiet"]) {
        await page.getByTestId(`agents-group-toggle-${group}`).click();
      }
      await expect(conversation).toContainText("Second answer");
      await expect.poll(() => readMarks.length).toBeGreaterThan(marked);
      await expect.poll(unread).toBe(0);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): the reply has to reach a page that is already loaded, twice - hidden by the
  test("an open row a filter hides marks nothing read there", async ({ browser }) => {
    await seedAgents();
    const stale: FakeSession = {
      capabilities: ["aside", "btw", "steer"],
      dir: "/srv/stale",
      last_seen: Date.now() - 45 * 60_000,
      machine_id: "box-1",
      roles: ["tester"],
      session_id: "stale-session",
      title: "Stale",
    };
    await setLiveSessions([plannerSession, reviewerSession, stale]);
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.clock.install();
      await openAgents(page);
      const staleRow = agentRow(page, stale.session_id);
      const unread = async () =>
        (await (await page.request.get("/api/v1/me/agents/state")).json())[stale.session_id]
          ?.unread_replies ?? 0;

      await staleRow.getByRole("button", { exact: true, name: "Stale" }).click();
      await expect(staleRow.getByRole("textbox", { name: "Comment" })).toBeVisible();
      await pickAgentFilter(page, "role", "planner");
      await expect(staleRow).toHaveCount(1);
      await expect(staleRow).toBeHidden();

      const marks: string[] = [];
      page.on("request", (request) => {
        if (request.method() === "PUT" && request.url().endsWith("/stale-session/state")) {
          marks.push(request.postData() ?? "");
        }
      });
      const asked = await createAgentMessage(stale.session_id, {
        body: "Are you there?",
        delivery: "btw",
      });
      await replyToMessageDelivery(
        asked.id,
        { attempt: 1, body: "Yes, here" },
        { id: stale.session_id, kind: "session" }
      );
      await expect(staleRow.getByText("Yes, here")).toBeAttached();
      await page.clock.runFor(DWELL_MS * 2);
      await page.evaluate(() => fetch("/api/v1/me/agents/state").then(({ status }) => status));
      expect(marks).toEqual([]);
      expect(await unread()).toBe(1);

      await pickAgentFilter(page, "role", "planner");
      await expect(staleRow.getByText("Yes, here")).toBeVisible();
      await expect.poll(unread).toBe(0);
    } finally {
      await context.close();
    }
  });

  test("a row a filter hides mid-send keeps its send, and the refusal comes back with it", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = agentRow(page, plannerSession.session_id);
      const field = row.getByRole("textbox", { name: "Comment" });
      const notice = row.getByText("Couldn't send — Dispatch refused the message");
      const refuse = await refusePosts(page, "**/api/v1/agents/*/messages", MESSAGE_REFUSED);

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect(field).toBeDisabled();

      await pickAgentFilter(page, "role", "reviewer");
      await expect(row).toHaveCount(1);
      await expect(row).toBeHidden();
      refuse();
      await expect(notice).toBeAttached();
      await pickAgentFilter(page, "role", "reviewer");

      await expect(row).toBeVisible();
      await expect(row.getByRole("button", { exact: true, name: "Planner" })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(notice).toBeVisible();
      await expect(field).toBeEnabled();
      await expect(field).toHaveValue("Status please");
      await expect(row.getByRole("button", { name: "Choose issue" })).toBeEnabled();
    } finally {
      await context.close();
    }
  });
});
