/** @stack real Dispatch holds the threads of another person; the case gives the first read of the list of Agents, and the read of the open thread itself, no answer. */

import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
} from "./api";
import { asSession, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const PANEL = "#issue-threads-panel";
const LIST = `${PANEL} [data-issue-threads-list]`;
const WORDS = {
  ask: "Does the log keep the photos?",
  comment: "The comment that is read",
  message: "The message that is read",
} as const;
type Kind = keyof typeof WORDS;

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const pane = own.closest("[data-testid='inbox-pane']") !== null;
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 50)}"${pane ? " in the open thread" : ""}`;
  });

// SLOW(>=2s): a page load, and three tries of two reads.
for (const kind of ["comment", "message", "ask"] as readonly Kind[])
  for (const before of ["had an answer before", "never had an answer"] as const)
    test(`own section own read 2: a ${kind} open under All, then Agents, whose first read gets no answer, and the thread's own read gets none either and ${before}: what stays`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "CORE", name: "Core" });
      const { key } = await createIssue({ project: "CORE", title: "Three threads" });
      const bob = { login: "bob" } as const;
      const comment = await createComment(key, { body: WORDS.comment }, bob);
      await createComment(
        key,
        { body: "The reply under the comment", reply_to: comment.id },
        asSession()
      );
      const message = await createMessage(key, { body: WORDS.message }, bob);
      await createMessage(
        key,
        { body: "The reply under the message", in_reply_to: message.id },
        asSession()
      );
      const ask = await createAsk(
        key,
        { options: [{ label: "Ship" }, { label: "Hold" }], question: WORDS.ask },
        asSession()
      );
      await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] }, bob);
      await createComment(
        key,
        { ask_id: ask.id, body: "The reply under the question" },
        asSession()
      );
      const id = { ask: ask.id, comment: comment.id, message: message.id }[kind];
      const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
      try {
        const page = await context.newPage();
        let failing = false;
        const own: string[] = [];
        const lists: string[] = [];
        await page.route(
          (url) => url.pathname.startsWith("/api/"),
          async (route) => {
            const url = new URL(route.request().url());
            const isOwn = route.request().method() === "GET" && url.pathname.includes(id);
            const isList =
              new RegExp(`/api/v1/issues/${key}/(comments|messages)$`, "u").test(url.pathname) &&
              url.searchParams.get("person") === "none";
            if (!isOwn && !isList) return route.fallback();
            const words = `${url.pathname.replace(id, "ID").replace("/api/v1/", "")} ${failing ? 503 : "goes"}`;
            (isOwn ? own : lists).push(words);
            if (!failing) return route.fallback();
            await route.fulfill({
              body: JSON.stringify({ code: "TEST", error: "the case's own answer" }),
              contentType: "application/json",
              status: 503,
            });
          }
        );
        await page.goto(`/issues/${key}/threads?threads=1`);
        const row = page.locator(
          `${LIST} [data-inbox-row="${kind === "ask" ? id : replyRowId(id)}"]`
        );
        await expect(row, "STEP the row is drawn").toBeVisible({ timeout: 30_000 });
        await row.focus();
        await page.keyboard.press("Enter");
        const pane = page.locator(`${PANEL} [data-testid='inbox-pane']`);
        const words = pane.getByText(WORDS[kind]).first();
        const reply = pane
          .getByText(`The reply under the ${kind === "ask" ? "question" : kind}`)
          .first();
        await expect(words, "STEP the thread is open").toBeVisible({ timeout: 15_000 });
        await expect(reply, "STEP its reply is drawn").toBeVisible({ timeout: 15_000 });
        await page.waitForTimeout(600);
        const sections = page.getByRole("group", { name: "Threads section" });
        const go = async (label: string) => {
          const button = sections.getByRole("button", { exact: true, name: label });
          await button.focus();
          await page.keyboard.press("Enter");
          await expect(button, `STEP ${label} is chosen`).toHaveAttribute("aria-pressed", "true");
        };
        if (before === "had an answer before") {
          await go("Mine");
          await page.waitForTimeout(2500);
          await expect(reply, "STEP the thread is open under Mine").toBeVisible();
        }
        const ownBefore = own.slice();
        own.length = 0;
        failing = true;
        await go("Agents");
        const trail: string[] = [];
        const started = Date.now();
        while (Date.now() - started < 9_000) {
          const open = `${(await words.isVisible()) ? "root" : "no root"}, ${(await reply.isVisible()) ? "reply" : "no reply"}`;
          const now = `${open}, ${await at(page)}`;
          if (!trail.at(-1)?.endsWith(now)) trail.push(`${Date.now() - started} ms: ${now}`);
          await page.waitForTimeout(60);
        }
        const said = (await page.locator(PANEL).innerText()).replace(/\s+/gu, " ").slice(0, 420);
        console.log(
          `SAID OWNREAD ${kind}/${before}: own reads before ${JSON.stringify(ownBefore)} | then ${JSON.stringify([...new Set(own)])} x${own.length} | lists ${JSON.stringify([...new Set(lists)])} | ${trail.join(" > ")} | panel "${said}"`
        );
        const end = [await words.isVisible(), await reply.isVisible()];
        failing = false;
        const retry = page
          .locator(PANEL)
          .getByRole("button", { name: /^Retry/u })
          .first();
        if ((await retry.count()) > 0) {
          await retry.focus();
          await page.keyboard.press("Enter");
          await page.waitForTimeout(3_000);
        }
        console.log(
          `SAID OWNREAD ${kind}/${before} after Retry: ${(await words.isVisible()) ? "root" : "no root"}, ${(await reply.isVisible()) ? "reply" : "no reply"}, ${await at(page)}`
        );
        if (before === "had an answer before")
          expect(end, "the thread stays with its root and its reply").toEqual([true, true]);
      } finally {
        await context.close();
      }
    });
