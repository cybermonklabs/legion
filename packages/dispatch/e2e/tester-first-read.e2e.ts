/** @stack real The server holds the threads; the case lets the first read of the opened one get no answer, then holds and answers the read that Retry starts. */
import { setLiveSessions } from "./agents";
import { createIssue, createProject } from "./api";
import { afterPress, expectFocus } from "./held-press";
import { inboxPane, selectRow } from "./inbox-pane";
import { agentRowId, replyRowId, seedAgentThread, seedAskThread, seedCommentThread, seedMessageThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, type Route, test } from "./test";
import { asUser } from "./users";

const WORDS = "How far back does the replay go?";
const REPLY = "One hour, then it stops.";

for (const kind of ["comment", "message", "question", "agent"] as const) {
  // SLOW(>=2s): the first read fails in all its tries, and its Retry is held.
  test(`own first read, a ${kind}: Retry pressed by key stays, held and with the focus, while the thread is read again, and the focus is on a control once it has come`, async ({ browser }) => {
    test.setTimeout(120_000);
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Replay budget" });
    const id =
      kind === "comment"
        ? await seedCommentThread(issue.key, WORDS, REPLY)
        : kind === "message"
          ? await seedMessageThread(issue.key, WORDS, REPLY)
          : kind === "question"
            ? await seedAskThread(issue.key, WORDS, REPLY)
            : await seedAgentThread({ body: WORDS, replies: [REPLY] });
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1280 } });
    try {
      const page: Page = await context.newPage();
      const state = { failed: 0, mode: "fail" as "fail" | "hold" | "pass" };
      const waiting: Route[] = [];
      await page.route(
        ({ pathname }) => pathname.startsWith("/api/") && (kind === "agent" ? pathname.includes(THREAD_SESSION.session_id) : pathname.includes(id)),
        async (route) => {
          if (route.request().method() !== "GET" || state.mode === "pass") return route.fallback();
          if (state.mode === "hold") {
            waiting.push(route);
            return undefined;
          }
          state.failed += 1;
          console.log("FAILED READ", new URL(route.request().url()).pathname);
          return route.abort("connectionrefused");
        }
      );
      await page.goto("/");
      await selectRow(page, kind === "agent" ? agentRowId(id) : replyRowId(id));
      const alert = inboxPane(page).getByRole("alert").filter({ hasText: /Could not (load|open)/u }).first();
      await expect(alert, "STEP the error stands").toBeVisible({ timeout: 30_000 });
      console.log("ERROR", (await alert.innerText()).replaceAll("\n", " "));
      const retry = await alert.getByRole("button", { name: "Retry" }).elementHandle();
      if (retry === null) throw new Error("no Retry");
      state.mode = "hold";
      await retry.focus();
      await page.keyboard.press("Enter");
      await expect.poll(() => waiting.length, { message: "STEP Retry reads" }).toBeGreaterThanOrEqual(1);
      const reads = waiting.length;
      await afterPress(page);
      await page.waitForTimeout(400);
      const now = await retry.evaluate((node) => ({
        aria: node.getAttribute("aria-disabled"),
        connected: node.isConnected,
        native: node.matches(":disabled"),
        words: node.textContent,
      }));
      console.log("RETRY WHILE THE READ IS OUT", JSON.stringify(now));
      expect(now.connected, "STEP Retry stays on the page").toBe(true);
      expect(now.native, "STEP Retry is not disabled natively").toBe(false);
      expect(now.aria, "STEP Retry is held").toBe("true");
      await expectFocus(retry, { message: "STEP Retry keeps the focus", timeout: 1000 });
      await page.keyboard.press("Enter");
      await page.waitForTimeout(400);
      expect(waiting.length, "STEP a second Enter reads nothing more").toBe(reads);
      state.mode = "pass";
      for (const route of waiting) await route.continue();
      await expect(inboxPane(page).getByText(REPLY).first(), "STEP the thread has come").toBeVisible({ timeout: 15_000 });
      await expect(alert).toHaveCount(0);
      await afterPress(page);
      await page.waitForTimeout(400);
      const at = await page.evaluate(() => `${document.activeElement?.tagName} ${document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.textContent?.slice(0, 60)}`);
      console.log("FOCUS ONCE IT HAS COME", at);
      expect(at, "STEP the focus is not on the page's body").not.toMatch(/^BODY/u);
    } finally {
      await context.close();
    }
  });
}
