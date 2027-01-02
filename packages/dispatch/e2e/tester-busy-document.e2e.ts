/** @stack real the server's limit on its open documents, which its test hook fills, refuses the document of an Inbox question; Retry is pressed while it is busy and once there is room. */
import { createIssue, createProject, getInbox, holdRoomLimit, listOpenRooms, quiesceDocuments } from "./api";
import { inboxPane, selectRow } from "./inbox-pane";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    const pane = own.closest("[data-testid='inbox-pane'], [data-testid='inbox-reading-view']") !== null;
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}"${pane ? " in the open item" : ""}`;
  });

async function fillRoomLimit(): Promise<void> {
  await expect
    .poll(async () => {
      await quiesceDocuments();
      await holdRoomLimit(true);
      return (await listOpenRooms()).rooms;
    }, { message: "STEP the server closes each document that nothing uses", timeout: 30_000 })
    .toEqual([]);
}

test.afterEach(async () => {
  await holdRoomLimit(false);
});

for (const width of [1440, 800])
  for (const way of ["key", "mouse"] as const)
    for (const then of ["still busy", "room again"] as const)
      // SLOW(>=2s): the server refuses the document, and Retry opens it again.
      test(`own busy document at ${width} px: Retry by ${way} of a question's document, ${then}, never leaves the focus on the page's body`, async ({ browser }) => {
        test.setTimeout(120_000);
        await createProject({ key: "BUSY", name: "Busy server" });
        const question = "Which part moves first?";
        await createIssue({
          project: "BUSY",
          spec: `# Order\n\nThe words before the question.\n\n:::ask{#first-part urgency="med" multiple="false" state="open"}\n${question}\n\n- The ledger\n- The mirror\n:::\n`,
          title: "A question in a decision block",
        });
        let askId = "";
        await expect
          .poll(async () => {
            askId = (await getInbox()).find((row) => row.block_id === "first-part")?.id ?? "";
            return askId;
          })
          .not.toBe("");
        const alice = await asUser(browser, "alice", { viewport: { height: 900, width } });
        try {
          await fillRoomLimit();
          const page = await alice.newPage();
          await page.goto("/?assignee=everyone");
          await selectRow(page, askId);
          const pane = width >= 1024 ? inboxPane(page) : page.getByTestId("inbox-reading-view");
          const alert = pane.getByRole("alert").filter({ hasText: "Could not open" });
          await expect(alert, "STEP the busy document says so").toBeVisible({ timeout: 45_000 });
          const retry = alert.getByRole("button", { name: /^Retry/u });
          await expect(retry).toBeVisible();
          await page.waitForTimeout(800);
          if (then === "room again") await holdRoomLimit(false);
          const seen: string[] = [];
          const watch = async (ms: number) => {
            const until = Date.now() + ms;
            while (Date.now() < until) {
              const now = `${await at(page)} alert ${await alert.count()}`;
              if (seen.at(-1) !== now) seen.push(now);
              await page.waitForTimeout(25);
            }
          };
          if (way === "mouse") await retry.click();
          else {
            await retry.focus();
            await page.keyboard.press("Enter");
          }
          await watch(8000);
          const text = await pane.getByText("The words before the question.").count();
          console.log(`BUSY-DOCUMENT ${width}/${way}/${then}: ${seen.join(" > ")} | document ${text} | ${(await pane.innerText()).replaceAll("\n", " | ").slice(0, 200)}`);
          expect(seen.filter((each) => each.startsWith("BODY")), "the focus is never on the page's body").toEqual([]);
          if (then === "room again") {
            expect(text, "STEP the document is drawn").toBeGreaterThan(0);
            await expect(alert).toHaveCount(0);
          }
        } finally {
          await alice.close();
        }
      });
