/** @stack real each asserts where a send, reply, retry or upload was addressed, and the server's
 *  refusals */
import {
  agentRow,
  getSentMessages,
  issueListOf,
  issueOption,
  issueSearchIn,
  openAgents,
  plannerMention,
  plannerSession,
  seedAgents,
  shownAgentRows,
} from "./agents";
import { createComment, createDirectPost, listComments, patchIssue } from "./api";
import { openFromSidebar } from "./editor";
import {
  answerTo,
  dropFirstAnswer,
  firstWritePerKey,
  type KeyedWrite,
  keyedWrite,
  runClockUntil,
  watchWritesUnder,
} from "./keyed-writes";
import { DIRECT_POST_REFUSED, holdPosts, refusePosts } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const postRefused = `Couldn't send — ${DIRECT_POST_REFUSED.error}`;

async function sendAndCapturePath(page: Page, field: Locator): Promise<string> {
  const sent = page.waitForRequest(
    (request) => request.method() === "POST" && /\/comments$/.test(new URL(request.url()).pathname)
  );
  await field.fill("Status please");
  await field.press("Control+Enter");
  return new URL((await sent).url()).pathname;
}

async function optionIdOf(row: Locator, key: string): Promise<string> {
  const id = await issueOption(row, key).getAttribute("id");
  if (id === null) throw new Error(`the Issue list's option for "${key}" has no id`);
  return id;
}

test.describe("agents page", () => {
  test("the arrows move the active issue and Enter picks it, and Escape after an arrow picks nothing @webkit @firefox", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      const picker = issueSearchIn(row);
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("ArrowDown");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(picker).toBeFocused();

      await page.keyboard.press("Enter");
      await expect(toggle).toContainText("CORE-2");
      await expect(field).toBeFocused();
      await expect(field).toHaveValue(`${plannerMention} `);

      await field.fill("");
      await page.keyboard.press("Escape");
      await expect(row).toBeFocused();
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowUp");
      await page.keyboard.press("Escape");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(toggle).toContainText("CORE-2");
      await expect(row).toBeFocused();
    } finally {
      await context.close();
    }
  });

  for (const [way, tags, leave] of [
    ["Tab", " @webkit @firefox", (page: Page) => page.keyboard.press("Tab")],
    ["Shift+Tab", " @webkit @firefox", (page: Page) => page.keyboard.press("Shift+Tab")],
    ["a click into the message", "", (_page: Page, field: Locator) => field.click()],
  ] as const) {
    test(`an arrow left by ${way} picks nothing, so the toggle and the send name one issue${tags}`, async ({
      browser,
    }) => {
      const issueKey = await seedAgents();
      const context = await asUser(browser, "alice");
      try {
        const page = await context.newPage();
        await openAgents(page);
        const row = shownAgentRows(page).nth(0);
        const toggle = row.getByRole("button", { name: "Choose issue" });
        const picker = issueSearchIn(row);
        const field = row.getByRole("textbox", { name: "Comment" });

        await page.keyboard.press("j");
        await page.keyboard.press("i");
        await expect(picker).toBeFocused();
        await page.keyboard.press("ArrowDown");
        await page.keyboard.press("Enter");
        await expect(toggle).toContainText(issueKey);
        await field.fill("");
        await page.keyboard.press("Escape");
        await expect(row).toBeFocused();

        await page.keyboard.press("i");
        await expect(picker).toBeFocused();
        const picked = await optionIdOf(row, issueKey);
        await expect(picker).toHaveAttribute("aria-activedescendant", picked);
        await page.keyboard.press("ArrowDown");
        await expect(picker).not.toHaveAttribute("aria-activedescendant", picked);
        await leave(page, field);
        await expect(picker).toHaveCount(0);
        await expect(toggle).toHaveAttribute("aria-expanded", "false");
        await expect(toggle).toContainText(issueKey);

        expect(await sendAndCapturePath(page, field)).toBe(`/api/v1/issues/${issueKey}/comments`);
      } finally {
        await context.close();
      }
    });
  }

  test("an arrow from No issue left by Tab picks nothing, and the message goes to the agent directly @webkit @firefox", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await expect(picker).toHaveAttribute(
        "aria-activedescendant",
        await optionIdOf(row, "CORE-1")
      );
      await page.keyboard.press("Tab");
      await expect(picker).toHaveCount(0);
      await expect(toggle).toContainText("No issue");

      expect(await sendAndCapturePath(page, field)).toBe(
        `/api/v1/agents/${plannerSession.session_id}/comments`
      );
    } finally {
      await context.close();
    }
  });

  test("a word typed into the list leaves the issues it matches, and Enter picks the one left @webkit @firefox", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.type("rollout");
      await expect(issueListOf(row).getByRole("option")).toHaveCount(1);
      await expect(issueOption(row, "CORE-2")).toBeVisible();
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(picker).toBeFocused();

      await page.keyboard.press("Enter");
      await expect(toggle).toContainText("CORE-2");
      await expect(field).toBeFocused();
      await expect(field).toHaveValue(`${plannerMention} `);
    } finally {
      await context.close();
    }
  });

  test("a send in flight holds the picker, and the sent text never comes back", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });
      const send = await holdPosts(page, "**/api/v1/agents/*/comments");

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await toggle.click();
      await expect(picker).toBeFocused();
      await field.click();
      await expect(picker).toHaveCount(0);
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");

      await expect(field).toBeDisabled();
      await expect(toggle).toBeDisabled();
      await row.focus();
      await page.keyboard.press("?");
      const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      await expect(
        help.getByRole("listitem").filter({ hasText: "Pick an issue for the message" })
      ).toHaveAttribute("data-enabled", "false");
      await page.keyboard.press("Escape");
      await expect(help).toHaveCount(0);
      send.release();
      await expect(field).toBeEnabled();
      await expect(field).toHaveValue("");
      await expect(toggle).toBeEnabled();

      await toggle.click();
      await issueOption(row, "CORE-1").click();
      await expect(toggle).toContainText("CORE-1");
      await expect(field).toHaveValue(`${plannerMention} `);
      expect(send.posts()).toBe(1);
    } finally {
      await context.close();
    }
  });

  test("a reply sent on an issue leaves the direct composer empty", async ({ browser }) => {
    const issueKey = await seedAgents();
    await createComment(issueKey, {
      body: "Can this ship?",
      delivery: "btw",
      mentions: [{ target: `session:${plannerSession.session_id}` }],
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const cancelReply = row.getByRole("button", { name: "Cancel reply" });

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await row.getByRole("button", { name: "Reply" }).first().click();
      await expect(cancelReply).toBeVisible();
      await field.fill("Once the build is green");
      const sent = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === `/api/v1/issues/${issueKey}/comments`
      );
      await field.press("Control+Enter");
      expect((await sent).ok()).toBe(true);

      await expect(cancelReply).toHaveCount(0);
      await expect(row.getByRole("button", { name: "Choose issue" })).toContainText("No issue");
      await expect(field).toHaveValue("");
      await expect(field).toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("Cancel reply holds while a reply is out, and the sent text never comes back", async ({
    browser,
  }) => {
    const issueKey = await seedAgents();
    await createComment(issueKey, {
      body: "Can this ship?",
      delivery: "btw",
      mentions: [{ target: `session:${plannerSession.session_id}` }],
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const send = await holdPosts(page, "**/api/v1/issues/*/comments");

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await row.getByRole("button", { name: "Reply" }).first().click();
      await field.fill("Once the build is green");
      await field.press("Control+Enter");
      await expect(field).toBeDisabled();
      await expect(row.getByRole("button", { name: "Cancel reply" })).toBeDisabled();
      send.release();

      await expect(row.getByRole("button", { name: "Cancel reply" })).toHaveCount(0);
      await expect(field).toBeEnabled();
      await expect(field).toHaveValue("");
      await expect(row.getByRole("button", { name: "Choose issue" })).toContainText("No issue");
      await expect(field).toBeFocused();
      expect(send.posts()).toBe(1);
    } finally {
      await context.close();
    }
  });

  test("a reply refused and then cancelled retries on the issue, mentioning the agent", async ({
    browser,
  }) => {
    const issueKey = await seedAgents();
    await createDirectPost(plannerSession.session_id, {
      body: "Are you free?",
      delivery: "btw",
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = agentRow(page, plannerSession.session_id);
      const field = row.getByRole("textbox", { name: "Comment" });
      const cancelReply = row.getByRole("button", { name: "Cancel reply" });
      const picker = issueSearchIn(row);
      const refuse = await refusePosts(page, "**/api/v1/agents/*/comments", DIRECT_POST_REFUSED);

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(field).toHaveValue(`${plannerMention} `);
      await row.getByRole("button", { name: "Reply" }).first().click();
      await field.fill("Yes");
      await field.press("Control+Enter");
      await expect(field).toBeDisabled();
      await expect(cancelReply).toBeDisabled();
      refuse();

      await expect(row.getByText(postRefused)).toBeVisible();
      await expect(field).toHaveValue("Yes");
      await cancelReply.click();
      await expect(row.getByRole("button", { name: "Choose issue" })).toContainText(issueKey);
      await expect(field).toHaveValue(`${plannerMention} Yes`);
      const retried = page.waitForRequest(
        (request) =>
          request.method() === "POST" &&
          new URL(request.url()).pathname === `/api/v1/issues/${issueKey}/comments`
      );
      await row.getByRole("button", { name: "Retry" }).click();
      expect((await retried).postDataJSON()).toEqual({
        body: `${plannerMention} Yes`,
        delivery: "aside",
      });
    } finally {
      await context.close();
    }
  });

  test("Reply holds while a send is out, and a refusal's Retry posts exactly what was refused", async ({
    browser,
  }) => {
    const issueKey = await seedAgents();
    await createComment(issueKey, {
      body: "Can this ship?",
      delivery: "btw",
      mentions: [{ target: `session:${plannerSession.session_id}` }],
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const reply = row.getByRole("button", { name: "Reply" }).first();
      const refuse = await refusePosts(page, "**/api/v1/agents/*/comments", DIRECT_POST_REFUSED);
      const sent = page.waitForRequest(
        (request) =>
          request.method() === "POST" &&
          new URL(request.url()).pathname === `/api/v1/agents/${plannerSession.session_id}/comments`
      );

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect(field).toBeDisabled();
      await expect(reply).toBeDisabled();
      refuse();

      await expect(row.getByText(postRefused)).toBeVisible();
      await expect(field).toBeEnabled();
      await expect(field).toHaveValue("Status please");
      await expect(reply).toBeEnabled();
      const retried = page.waitForRequest(
        (request) =>
          request.method() === "POST" &&
          new URL(request.url()).pathname === `/api/v1/agents/${plannerSession.session_id}/comments`
      );
      await row.getByRole("button", { name: "Retry" }).click();
      const first = keyedWrite(await sent);
      const again = keyedWrite(await retried);
      expect(first).toEqual({
        input: { body: "Status please", delivery: "aside" },
        key: expect.any(String),
      });
      expect(again).toEqual({ input: first.input, key: expect.any(String) });
      expect(again.key).not.toBe(first.key);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): resets Dispatch and checks refusal and real delivery in one browser case.
  test("a same-task Reply cannot re-address a direct send", async ({ browser }) => {
    const issueKey = await seedAgents();
    const body = "Status please";
    await createComment(issueKey, {
      body: "Can this ship?",
      delivery: "btw",
      mentions: [{ target: `session:${plannerSession.session_id}` }],
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const directPath = `/api/v1/agents/${plannerSession.session_id}/comments`;
      const agentPosts = "**/api/v1/agents/*/comments";
      const postPath = /\/api\/v1\/(agents\/[^/]+|issues\/[^/]+)\/comments$/;
      const refuse = await refusePosts(page, agentPosts, DIRECT_POST_REFUSED);
      const writes = watchWritesUnder(page, ["/api/v1/agents", "/api/v1/issues"]);
      await openAgents(page);
      const row = agentRow(page, plannerSession.session_id);
      const field = row.getByRole("textbox", { name: "Comment" });
      const send = row.locator('button[type="submit"]');
      const conversation = row.getByRole("list", { name: "Conversation with Planner" });
      const reply = conversation.getByRole("button", { exact: true, name: "Reply" });
      const clickSendThenReply = () =>
        row.evaluate((node) => {
          const sendButton = node.querySelector<HTMLButtonElement>('button[type="submit"]');
          const replyButton = node.querySelector<HTMLButtonElement>('button[aria-label="Reply"]');
          if (sendButton === null) throw new Error("Planner's Send control disappeared");
          if (replyButton === null) throw new Error("Planner's Reply control disappeared");
          sendButton.click();
          replyButton.click();
        });

      await row.press("Enter");
      await field.fill(body);
      await expect(send, "Planner's Send is ready").toBeEnabled();
      await expect(reply, "Planner's conversation has loaded its Reply").toBeEnabled();
      const [sent] = await Promise.all([
        page.waitForRequest(
          (request) =>
            request.method() === "POST" && postPath.test(new URL(request.url()).pathname)
        ),
        clickSendThenReply(),
      ]);

      expect(new URL(sent.url()).pathname).toBe(directPath);
      refuse();
      await expect(row.getByText(postRefused)).toBeVisible();
      await expect(field).toHaveValue(body);
      await expect(row.getByRole("button", { name: "Cancel reply" })).toHaveCount(0);

      await page.unroute(agentPosts);
      await expect(send, "Planner's Send returns after the refusal").toBeEnabled();
      await expect(reply, "Planner's Reply returns after the refusal").toBeEnabled();
      const [accepted] = await Promise.all([
        answerTo(page, "POST", directPath),
        clickSendThenReply(),
      ]);
      expect(accepted.status()).toBe(201);
      await expect(conversation.getByText(body, { exact: true })).toBeVisible();
      await expect(field).toHaveValue("");
      expect(
        writes
          .filter(({ method, path }) => method === "POST" && postPath.test(path))
          .map(({ path }) => path)
      ).toEqual([directPath, directPath]);
      await expect
        .poll(async () =>
          (await getSentMessages())
            .filter((send) => send.message === body)
            .map((send) => send.target_session)
        )
        .toEqual([plannerSession.session_id]);
    } finally {
      await context.close();
    }
  });

  test("a same-task issue pick cannot re-address a direct send", async ({ browser }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const refuse = await refusePosts(page, "**/api/v1/agents/*/comments", DIRECT_POST_REFUSED);
      const sent = page.waitForRequest(
        (request) =>
          request.method() === "POST" &&
          /\/api\/v1\/(agents\/[^/]+|issues\/[^/]+)\/comments$/.test(
            new URL(request.url()).pathname
          )
      );

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await toggle.click();
      await expect(picker).toBeVisible();
      await field.fill("Status please");
      const option = await issueOption(row, "CORE-1").elementHandle();
      await row.evaluate((node, pick) => {
        const send = node.querySelector<HTMLButtonElement>('button[type="submit"]');
        if (send === null || !(pick instanceof HTMLElement))
          throw new Error("expected send and the issue's option");
        send.click();
        pick.click();
      }, option);

      expect(new URL((await sent).url()).pathname).toBe(
        `/api/v1/agents/${plannerSession.session_id}/comments`
      );
      refuse();
      await expect(row.getByText(postRefused)).toBeVisible();
      await expect(field).toHaveValue("Status please");
      await expect(toggle).toContainText("No issue");
    } finally {
      await context.close();
    }
  });

  test("a same-task issue pick cannot move an upload", async ({ browser }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = agentRow(page, plannerSession.session_id);
      const field = row.getByRole("textbox", { name: "Comment" });
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const uploaded = page.waitForRequest(
        (request) =>
          request.method() === "POST" &&
          /\/api\/v1\/issues\/[^/]+\/artifacts$/.test(new URL(request.url()).pathname)
      );

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await toggle.click();
      await issueOption(row, "CORE-1").click();
      await expect(field).toHaveValue(`${plannerMention} `);
      await toggle.click();
      const option = await issueOption(row, "CORE-2").elementHandle();
      await row.evaluate((node, pick) => {
        const textarea = node.querySelector<HTMLTextAreaElement>('textarea[aria-label="Comment"]');
        if (textarea === null || !(pick instanceof HTMLElement))
          throw new Error("expected the composer and the issue's option");
        const data = new DataTransfer();
        data.items.add(new File(["# Notes\n"], "notes.md", { type: "text/markdown" }));
        const paste = new Event("paste", { bubbles: true, cancelable: true });
        Object.defineProperty(paste, "clipboardData", { value: data });
        textarea.dispatchEvent(paste);
        pick.click();
      }, option);

      expect(new URL((await uploaded).url()).pathname).toBe("/api/v1/issues/CORE-1/artifacts");
      await expect(field).toHaveValue(`${plannerMention} dispatch://CORE-1/artifact/notes-md`);
      await expect(toggle).toContainText("CORE-2");
    } finally {
      await context.close();
    }
  });

  test("a same-task Cancel reply keeps the direct reply it sent", async ({ browser }) => {
    await seedAgents();
    await createDirectPost(plannerSession.session_id, {
      body: "Are you free?",
      delivery: "btw",
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const refuse = await refusePosts(page, "**/api/v1/agents/*/comments", DIRECT_POST_REFUSED);
      const sent = page.waitForRequest(
        (request) =>
          request.method() === "POST" &&
          new URL(request.url()).pathname === `/api/v1/agents/${plannerSession.session_id}/comments`
      );

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await row.getByRole("button", { name: "Reply" }).first().click();
      await field.fill("Yes");
      await row.evaluate((node) => {
        const send = node.querySelector<HTMLButtonElement>('button[type="submit"]');
        const cancel = node.querySelector<HTMLButtonElement>('button[aria-label="Cancel reply"]');
        if (send === null || cancel === null)
          throw new Error("expected send and Cancel reply controls");
        send.click();
        cancel.click();
      });

      expect(new URL((await sent).url()).pathname).toBe(
        `/api/v1/agents/${plannerSession.session_id}/comments`
      );
      refuse();
      await expect(row.getByText(postRefused)).toBeVisible();
      await expect(field).toHaveValue("Yes");
      await expect(row.getByRole("button", { name: "Cancel reply" })).toBeVisible();
    } finally {
      await context.close();
    }
  });

  test("Retry asks what Send asks, and Discard takes a refusal's notice with the draft", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const notice = row.getByText(postRefused);
      const retry = row.getByRole("button", { name: "Retry" });
      let posts = 0;
      page.on("request", (request) => {
        if (request.method() === "POST" && new URL(request.url()).pathname.endsWith("/comments")) {
          posts += 1;
        }
      });
      const refuse = await refusePosts(page, "**/api/v1/agents/*/comments", DIRECT_POST_REFUSED);

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      refuse();
      await expect(notice).toBeVisible();
      await expect(retry).toBeVisible();

      await field.fill("");
      await expect(retry).toHaveCount(0);
      await expect(notice).toBeVisible();

      await field.fill("Status please");
      await field.press("Escape");
      await row.getByRole("button", { name: "Discard" }).click();
      await expect(notice).toHaveCount(0);
      await expect(retry).toHaveCount(0);
      await expect(field).toHaveValue("");
      expect(posts).toBe(1);
    } finally {
      await context.close();
    }
  });

  test("a send takes the Discard prompt with it, and a refusal hands back the draft with its notice", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const discard = row.getByRole("button", { name: "Discard" });
      const refuse = await refusePosts(page, "**/api/v1/agents/*/comments", DIRECT_POST_REFUSED);

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Escape");
      await expect(discard).toBeVisible();
      await expect(field).toBeFocused();
      await page.keyboard.press("Control+Enter");
      await expect(field).toBeDisabled();
      await expect(discard).toHaveCount(0);
      refuse();

      await expect(row.getByText(postRefused)).toBeVisible();
      await expect(field).toBeEnabled();
      await expect(field).toHaveValue("Status please");
      await expect(row.getByRole("button", { name: "Retry" })).toBeVisible();
      await expect(discard).toHaveCount(0);
    } finally {
      await context.close();
    }
  });

  test("an issue closed after the pick stays named in the list and the toggle, marked closed, and takes the message", async ({
    browser,
  }) => {
    const issueKey = await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = agentRow(page, plannerSession.session_id);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const list = issueListOf(row);
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(toggle).toContainText(issueKey);

      await patchIssue(issueKey, { status: "done" });
      await toggle.click();
      await expect(picker).toBeVisible();
      await page.evaluate(() => {
        const now = Date.now();
        Date.now = () => now + 31_000;
        window.dispatchEvent(new Event("visibilitychange"));
        window.dispatchEvent(new Event("focus"));
      });
      await expect(list.getByRole("option", { name: /Rollout plan/ })).toHaveCount(1);
      await expect(list.getByRole("option", { name: /Keyboard issue/ })).toHaveCount(0);
      await expect(list.getByRole("option", { selected: true })).toHaveAccessibleName(
        `${issueKey} (closed)`
      );
      await expect(toggle).toContainText(`${issueKey} (closed)`);

      const posted = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          response.url().endsWith(`/api/v1/issues/${issueKey}/comments`)
      );
      expect(await sendAndCapturePath(page, field)).toBe(`/api/v1/issues/${issueKey}/comments`);
      expect((await posted).status()).toBe(201);
      await expect(field).not.toHaveValue(/Status please/);
      expect(
        (await listComments(issueKey)).some((comment) => comment.body.includes("Status please"))
      ).toBe(true);

      await issueOption(row, "CORE-2").click();
      await expect(toggle).toContainText("CORE-2");
      await toggle.click();
      await expect(issueOption(row, issueKey)).toHaveCount(0);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): Three keyboard sends cross two routes, and the first comment waits for its replay.
  test("every message sent on an issue mentions the agent, and a direct one carries none", async ({
    browser,
  }) => {
    const issueKey = await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.clock.install();
      await openAgents(page);
      const row = agentRow(page, plannerSession.session_id);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });
      const comments = `/api/v1/issues/${issueKey}/comments`;
      const direct = `/api/v1/agents/${plannerSession.session_id}/comments`;
      const sends: (KeyedWrite<unknown> & { path: string })[] = [];
      page.on("request", (request) => {
        const path = new URL(request.url()).pathname;
        if (request.method() !== "POST" || !/\/comments$/.test(path)) return;
        sends.push({ ...keyedWrite(request), path });
      });
      const send = async (text: string, path: string) => {
        const answered = answerTo(page, "POST", path);
        await field.click();
        await page.keyboard.press("End");
        await page.keyboard.type(text);
        await page.keyboard.press("Control+Enter");
        const answer = await runClockUntil(page, answered);
        expect(answer.ok()).toBe(true);
        return answer;
      };

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(toggle).toContainText(issueKey);
      await expect(field).toHaveValue(`${plannerMention} `);

      const firstAnswer = dropFirstAnswer(page, `**${comments}`, "POST");
      const first = await send("first", comments);
      expect(first.headers()["idempotency-replayed"]).toBe("?1");
      expect(await firstAnswer).toBe(201);
      await expect(field).toHaveValue(`${plannerMention} `);
      await send("second", comments);
      await expect(field).toHaveValue(`${plannerMention} `);

      await toggle.click();
      await issueOption(row, "").click();
      await expect(field).toHaveValue("");
      await send("third", direct);
      await expect(field).toHaveValue("");

      const firstSends = firstWritePerKey(sends);
      expect(sends.length).toBeGreaterThan(firstSends.length);
      const key = expect.any(String);
      expect(firstSends).toEqual([
        {
          input: { body: `${plannerMention} first`, delivery: "aside" },
          key,
          path: comments,
        },
        {
          input: { body: `${plannerMention} second`, delivery: "aside" },
          key,
          path: comments,
        },
        {
          input: { body: "third", delivery: "aside" },
          key,
          path: direct,
        },
      ]);
    } finally {
      await context.close();
    }
  });

  test("i on a row whose Issue list is open goes into it rather than shutting it", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const held = Promise.withResolvers<void>();
      await page.route("**/api/v1/issues?*", async (route) => {
        await held.promise;
        return route.fallback();
      });
      await openAgents(page);
      const row = agentRow(page, plannerSession.session_id);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(row).toBeFocused();
      await page.keyboard.press("i");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(picker).toBeFocused();

      held.resolve();
      await expect(issueOption(row, "CORE-1")).toBeVisible();
      await expect(picker).toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("a row back after the reader left mid-send holds the send it left, which then lands there @webkit", async ({
    browser,
  }) => {
    const issueKey = await seedAgents();
    await createComment(issueKey, {
      body: "Can this ship?",
      delivery: "btw",
      mentions: [{ target: `session:${plannerSession.session_id}` }],
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = agentRow(page, plannerSession.session_id);
      const field = row.getByRole("textbox", { name: "Comment" });
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const reply = row.getByRole("button", { name: "Reply" }).first();
      const send = await holdPosts(page, "**/api/v1/agents/*/comments");

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect(field).toBeDisabled();
      await expect(toggle).toBeDisabled();
      await expect(reply).toBeDisabled();

      await openFromSidebar(page, "Inbox");
      await expect(row).toHaveCount(0);
      await openFromSidebar(page, "Agents");
      await row.getByRole("button", { exact: true, name: "Planner" }).click();

      await expect(field).toBeDisabled();
      await expect(field).toHaveValue("Status please");
      await expect(toggle).toBeDisabled();
      await expect(reply).toBeDisabled();
      send.release();
      await expect(field).toHaveValue("");
      await expect(field).toBeEnabled();
      await expect(toggle).toBeEnabled();
      await expect(reply).toBeEnabled();
      expect(send.posts()).toBe(1);
    } finally {
      await context.close();
    }
  });
});
