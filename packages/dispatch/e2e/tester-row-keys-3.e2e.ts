/** @stack real Dispatch holds two questions and a thread; each case opens one of them from a single list by one key. */
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { inboxRow } from "./inbox-pane";
import { INBOX } from "./inbox-reading-pane";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const LIST = "#issue-threads-panel [data-issue-threads-list]";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const pane =
      own.closest("[data-testid='inbox-pane'], [data-testid='inbox-reading-view']") !== null;
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}"${pane ? " in the open item" : ""}`;
  });

async function watch(page: Page, ms: number): Promise<string[]> {
  const seen: string[] = [];
  const until = Date.now() + ms;
  while (Date.now() < until) {
    const now = await at(page);
    if (seen.at(-1) !== now) seen.push(now);
    await page.waitForTimeout(50);
  }
  return seen;
}

const DOES = {
  "1": "picks the first option, and Enter goes to the answer box",
  h: "goes to Snooze, and Enter opens its times",
  r: "goes to the reply box of the thread",
  y: "copies the question's reference, and Enter goes to the answer box",
} as const;

for (const where of ["every thread", "what waits on you", "the Inbox"] as const)
  // SLOW(>=2s): a page load, and an item opened by one key.
  for (const width of [800, 390])
    for (const key of ["h", "1", "y", "r"] as const)
      test(`own row keys 3 at ${width} px in ${where}: ${key} on a listed row ${DOES[key]}`, async ({
        browser,
      }) => {
        test.setTimeout(90_000);
        await setLiveSessions([THREAD_SESSION]);
        await createProject({ key: "CORE", name: "Core" });
        const issue = await createIssue({ project: "CORE", title: "Two questions" });
        await patchIssue(issue.key, { assignee: "alice" });
        const thread = await seedCommentThread(issue.key, "Is the canary ready?", "It is ready.");
        const ids: string[] = [];
        for (const question of ["First: ship the ledger?", "Then: ship the mirror?"])
          ids.push(
            (
              await createAsk(
                issue.key,
                { options: [{ label: "Ship" }, { label: "Hold" }], question },
                asSession()
              )
            ).id
          );
        const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
        try {
          await context.grantPermissions(["clipboard-read", "clipboard-write"]);
          const page = await context.newPage();
          await page.goto(
            where === "the Inbox"
              ? INBOX
              : `/issues/${issue.key}/threads?threads=1${where === "every thread" ? "" : "&section=waiting&state=open"}`
          );
          const id = key === "r" ? replyRowId(thread) : (ids[0] ?? "");
          const row =
            where === "the Inbox"
              ? inboxRow(page, id)
              : page.locator(LIST).locator(`[data-inbox-row="${id}"]`);
          await expect(row, "STEP the row is drawn").toBeVisible({ timeout: 30_000 });
          await page.waitForTimeout(500);
          await row.focus();
          await page.keyboard.press(key);
          const seen = await watch(page, 2500);
          const view = page.locator(
            "[data-testid='inbox-reading-view'], [data-testid='inbox-pane']"
          );
          const ship = view.getByRole("radio", { exact: true, name: "Ship" }).first();
          const picked = key === "1" && (await ship.count()) > 0 ? await ship.isChecked() : null;
          const copied =
            key === "y" ? await page.evaluate(() => navigator.clipboard.readText()) : "";
          await page.keyboard.press(key === "r" ? "x" : "Enter");
          await page.waitForTimeout(700);
          const then = await at(page);
          const typed = await page.evaluate(() =>
            document.activeElement instanceof HTMLTextAreaElement
              ? document.activeElement.value
              : null
          );
          console.log(
            `ROWKEY2 ${where}/${width}/${key}: ${seen.join(" > ")} | picked ${picked} | copied ${copied.replace(id, "<its id>")} | ${key === "r" ? "x" : "Enter"}: ${then} holds ${JSON.stringify(typed)}`
          );
          await expect(row, "STEP the list gave way to the item").toBeHidden();
          expect.soft(seen.at(-1), `the focus after ${key}`).not.toBe("BODY");
          if (key === "h") {
            expect.soft(seen.at(-1), "h goes to Snooze").toMatch(/^BUTTON "Snooze/u);
            expect.soft(then, "Enter opens its times").toBe('INPUT "Search snooze times"');
          } else if (key === "r") {
            expect
              .soft(seen.at(-1), "r goes to a text box")
              .toMatch(/^TEXTAREA .*in the open item$/u);
            expect.soft(typed, "the next letter is typed there").toBe("x");
          } else {
            if (key === "1") expect.soft(picked, "1 picks the first option").toBe(true);
            else expect.soft(copied, "y copies the question's reference").toContain(id);
            expect
              .soft(then, "Enter goes to the answer box")
              .toMatch(/^TEXTAREA .*in the open item$/u);
            if (key === "1")
              expect.soft(then, "the box takes an answer").not.toContain("Ask a question back");
          }
        } finally {
          await context.close();
        }
      });
