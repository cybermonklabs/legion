/** @stack real Dispatch holds the questions; another person answers the one that is open while words are typed in its answer. */
import { setLiveSessions } from "./agents";
import { answerAsk, createAsk, createIssue, createProject, patchIssue } from "./api";
import { inboxRow } from "./inbox-pane";
import { INBOX } from "./inbox-reading-pane";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const row = own.closest("[data-inbox-row]") !== null;
    const pane =
      own.closest("[data-testid='inbox-pane'], [data-testid='inbox-reading-view']") !== null;
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 46)}"${pane ? " in the open item" : row ? " in the list" : ""}`;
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

for (const width of [1000, 390])
  for (const count of [3, 1])
    // SLOW(>=2s): a page load, a live answer from another person, and the way back to the list.
    for (const way of ["Back by key", "Back by mouse", "Escape"] as const)
      test(`own taken while typed at ${width} px, ${count} in the Inbox: another person answers the open question, then ${way}: the focus is in the list and not on the page's body`, async ({
        browser,
      }) => {
        test.setTimeout(90_000);
        await setLiveSessions([THREAD_SESSION]);
        await createProject({ key: "CORE", name: "Core" });
        const issue = await createIssue({ project: "CORE", title: "Questions of an agent" });
        await patchIssue(issue.key, { assignee: "alice" });
        const ids: string[] = [];
        for (let n = 1; n <= count; n += 1)
          ids.push(
            (
              await createAsk(
                issue.key,
                { options: [{ label: "Ship" }, { label: "Hold" }], question: `Ship mirror ${n}?` },
                asSession()
              )
            ).id
          );
        const id = ids[Math.floor(count / 2)] ?? "";
        const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
        try {
          const page = await context.newPage();
          await page.goto(INBOX);
          const row = inboxRow(page, id);
          await expect(row, "STEP the row is drawn").toBeVisible({ timeout: 30_000 });
          await page.waitForTimeout(500);
          await row.focus();
          await page.keyboard.press("1");
          const back = page.locator("[data-inbox-back]:visible").first();
          await expect(back, "STEP the question is open").toBeVisible();
          const box = page.locator(`[data-ask-answer-form="${id}"] [data-ask-answer]:visible`);
          await expect(box, "STEP its answer box is drawn").toBeVisible();
          await box.click();
          await page.keyboard.type("It is ready when ");
          const before = await at(page);
          await answerAsk(id, { expected_edited_at: null, selected: ["Hold"] }, { login: "bob" });
          const taking = await watch(page, 4000);
          const shown = await back.isVisible();
          if (way === "Back by key") {
            await back.focus();
            await page.keyboard.press("Enter");
          } else if (way === "Back by mouse") await back.click();
          else await page.keyboard.press("Escape");
          let after = await watch(page, 1800);
          let presses = 1;
          while (way === "Escape" && (await back.isVisible()) && presses < 3) {
            presses += 1;
            await page.keyboard.press("Escape");
            after = [...after, `Escape ${presses}:`, ...(await watch(page, 1800))];
          }
          console.log(
            `TAKEN ${width}/${count}/${way}: typed in ${before} | taken: ${taking.join(" > ")} | Back still there ${shown} | then: ${after.join(" > ")} | open item left ${await back.isVisible()} | row left ${await row.count()}`
          );
          expect(await back.isVisible(), "STEP the list is back").toBe(false);
          expect.soft(after.at(-1), "the focus once the list is back").not.toBe("BODY");
        } finally {
          await context.close();
        }
      });
