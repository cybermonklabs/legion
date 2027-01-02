/** @stack real Dispatch holds the threads; the case gives the first read of another section's list no answer, or a refusal, while a thread opened under All is read. */

import { setLiveSessions } from "./agents";
import { createIssue, createProject } from "./api";
import {
  replyRowId,
  seedAskThread,
  seedCommentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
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

for (const [section, label, kinds] of [
  ["mine", "Mine", ["comment", "message", "ask"]],
  ["agents", "Agents", ["comment", "message"]],
] as const)
  for (const kind of kinds as readonly Kind[])
    for (const status of [503, 403])
      for (const place of ["section", "thread"] as const) {
        if (place === "thread" && kind !== "comment") continue;
        // SLOW(>=2s): a page load, and three tries of a read.
        test(`own section first read 2: a ${kind} open under All, then ${label}, whose first read gets ${status === 503 ? "no answer" : "a refusal"}, the focus in the ${place}: the thread ${status === 503 ? "stays open" : "goes"}`, async ({
          browser,
        }) => {
          test.setTimeout(90_000);
          await setLiveSessions([THREAD_SESSION]);
          await createProject({ key: "CORE", name: "Core" });
          const { key } = await createIssue({ project: "CORE", title: "Three threads" });
          const ids = {
            ask: await seedAskThread(key, WORDS.ask, "The reply under the question"),
            comment: await seedCommentThread(key, WORDS.comment, "The reply under the comment"),
            message: await seedMessageThread(key, WORDS.message, "The reply under the message"),
          };
          const context = await asUser(browser, "alice", {
            viewport: { height: 900, width: 1440 },
          });
          try {
            const page = await context.newPage();
            let failing = false;
            const failed: string[] = [];
            await page.route(
              (url) =>
                new RegExp(`/api/v1/issues/${key}/(comments|messages|asks)$`, "u").test(
                  url.pathname
                ) &&
                (section === "mine"
                  ? url.searchParams.has("author")
                  : url.searchParams.get("person") === "none"),
              async (route) => {
                if (!failing) return route.fallback();
                failed.push(new URL(route.request().url()).pathname.split("/").at(-1) ?? "");
                await route.fulfill({
                  body: JSON.stringify({ code: "TEST", error: "the case's own answer" }),
                  contentType: "application/json",
                  status,
                });
              }
            );
            await page.goto(`/issues/${key}/threads?threads=1`);
            const row = page.locator(
              `${LIST} [data-inbox-row="${kind === "ask" ? ids.ask : replyRowId(ids[kind])}"]`
            );
            await expect(row, "STEP the row is drawn").toBeVisible({ timeout: 30_000 });
            await row.focus();
            await page.keyboard.press("Enter");
            const pane = page.locator(`${PANEL} [data-testid='inbox-pane']`);
            const words = pane.getByText(WORDS[kind]).first();
            const reply = pane.getByText(
              `The reply under the ${kind === "ask" ? "question" : kind}`
            );
            await expect(words, "STEP the thread is open").toBeVisible({ timeout: 15_000 });
            await expect(reply.first(), "STEP its reply is drawn").toBeVisible({ timeout: 15_000 });
            await page.waitForTimeout(600);
            failing = true;
            const button = page
              .getByRole("group", { name: "Threads section" })
              .getByRole("button", { exact: true, name: label });
            await button.focus();
            await page.keyboard.press("Enter");
            await expect(button, "STEP the section is chosen").toHaveAttribute(
              "aria-pressed",
              "true"
            );
            const pressed = await at(page);
            if (place === "thread") {
              const inside = pane.getByRole("button").first();
              await expect(inside, "STEP the thread has a button").toBeVisible();
              await inside.focus();
            }
            const trail: string[] = [`press: ${pressed}`];
            const started = Date.now();
            let gone = "";
            while (Date.now() - started < 8_000) {
              const open = (await words.isVisible()) && (await reply.first().isVisible());
              const now = `${open ? "open" : "gone"}, ${await at(page)}`;
              if (!open && gone === "") gone = `${Date.now() - started} ms`;
              if (!trail.at(-1)?.endsWith(now)) trail.push(`${Date.now() - started} ms: ${now}`);
              await page.waitForTimeout(60);
            }
            const spoken = (await page.locator(PANEL).innerText())
              .replace(/\s+/gu, " ")
              .slice(0, 420);
            console.log(
              `SAID SECTION ${section}/${kind}/${status}/${place}: asked ${failed.join(",")} | ${trail.join(" > ")} | address ${new URL(page.url()).pathname}${new URL(page.url()).search} | panel "${spoken}"`
            );
            expect(failed.length, "STEP the section's list was asked for").toBeGreaterThan(1);
            const open = (await words.isVisible()) && (await reply.first().isVisible());
            if (status === 503) {
              expect.soft(gone, "the thread went at no answer, after").toBe("");
              expect.soft(open, "the thread is open").toBe(true);
            } else expect.soft(open, "the thread is open after the refusal").toBe(false);
            expect.soft(await at(page), "the focus at the end").not.toBe("BODY");
            failing = false;
            if (status === 503) {
              const retry = page
                .locator(PANEL)
                .getByRole("button", { name: /^Retry/u })
                .first();
              await expect(retry, "the error keeps its Retry").toBeVisible();
              await retry.focus();
              await page.keyboard.press("Enter");
              await page.waitForTimeout(2_500);
              console.log(
                `SAID SECTION ${section}/${kind}/${status}/${place} after Retry: ${(await words.isVisible()) ? "open" : "gone"}, ${await at(page)}`
              );
              await expect.soft(words, "the thread is open after Retry").toBeVisible();
              expect.soft(await at(page), "the focus after Retry").not.toBe("BODY");
            }
          } finally {
            await context.close();
          }
        });
      }
