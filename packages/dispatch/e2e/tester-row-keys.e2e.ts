/** @stack real Dispatch holds the questions; the late case holds the read of the document that one question stands in. */
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, getIssue, patchIssue } from "./api";
import { readsDocument } from "./document-reads";
import { holdFirstRequest } from "./editor";
import { inboxPane, inboxRow } from "./inbox-pane";
import { INBOX, seedInbox } from "./inbox-reading-pane";
import { asSession, THREAD_SESSION } from "./inbox-threads";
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

for (const where of ["the Threads tab", "the Inbox"] as const)
  // SLOW(>=2s): a page load, and a question opened by one key.
  for (const width of [800, 390])
    test(`own row key at ${width} px in ${where}: y on a listed question opens it with the focus in the open question, and Enter goes to the answer box`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Two questions" });
      await patchIssue(issue.key, { assignee: "alice" });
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
        await page.goto(where === "the Inbox" ? INBOX : `/issues/${issue.key}/threads?threads=1`);
        const id = ids[0] ?? "";
        const row =
          where === "the Inbox"
            ? inboxRow(page, id)
            : page.locator(LIST).locator(`[data-inbox-row="${id}"]`);
        await expect(row, "STEP the row is drawn").toBeVisible({ timeout: 30_000 });
        await page.waitForTimeout(500);
        await row.focus();
        await page.keyboard.press("y");
        const seen = await watch(page, 2500);
        console.log(`ROWKEY ${where}/${width}/y: ${seen.join(" > ")}`);
        await expect(row, "STEP the list gave way to the question").toBeHidden();
        expect.soft(seen.at(-1), "the focus after y").not.toBe("BODY");
        await page.keyboard.press("Enter");
        await page.waitForTimeout(600);
        expect.soft(await at(page), "Enter goes to the answer box").toMatch(/^TEXTAREA /u);
      } finally {
        await context.close();
      }
    });

// SLOW(>=2s): six questions seeded, then a document's read held while a key waits for it.
for (const width of [800, 390])
  test(`own row key at ${width} px in the Inbox: 1 on a question whose document is read late picks its option once it is drawn, with the focus off the page body`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const seed = await seedInbox();
    const documentId = (await getIssue(seed.decisionIssueKey)).primary_artifact_id;
    const context = await asUser(browser, "alice", { viewport: { height: 844, width } });
    try {
      const page = await context.newPage();
      await page.goto(INBOX);
      const row = inboxRow(page, seed.decisionAskId);
      await expect(row, "STEP the row is drawn").toBeVisible({ timeout: 30_000 });
      await page.waitForTimeout(500);
      const read = await holdFirstRequest(page, (url) => readsDocument(url, documentId), {
        method: "GET",
      });
      await row.focus();
      await page.keyboard.press("1");
      const held = await read.held;
      const waiting = await watch(page, 1500);
      await held.continue();
      const option = inboxPane(page)
        .getByTestId(`ask-${seed.decisionAskId}`)
        .getByRole("radio", { exact: true, name: "Ledger first" });
      await expect(option, "1 picks the option once it is drawn").toBeChecked({ timeout: 20_000 });
      const after = await watch(page, 1500);
      console.log(`ROWKEY late/${width}: ${waiting.join(" > ")} || ${after.join(" > ")}`);
      expect.soft(waiting.at(-1), "the focus while the document is out").not.toBe("BODY");
      expect.soft(after.at(-1), "the focus once the option is picked").not.toBe("BODY");
    } finally {
      await context.close();
    }
  });
