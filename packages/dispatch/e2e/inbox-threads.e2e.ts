/** @stack real the drawer's own bar is read after a navigation cancels the first agents read, which
 *  a recording answers with the cancelled entry */
import { openAgents, setLiveSessions } from "./agents";
import { createIssue, createProject } from "./api";
import { openFilterPanel } from "./filters";
import { inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { replyRowId, seedCommentThread, seedThirteen, THREAD_SESSION } from "./inbox-threads";
import { pressOnceTheShellListens } from "./keyboard";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

test("the drawer's own bar filters the drawer alone, and the Inbox page keeps its list", async ({
  browser,
}) => {
  await seedThirteen();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/?type=comment,message");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);

    await openAgents(page);
    await page.keyboard.press("i");
    const drawer = page.getByTestId("inbox-drawer");
    await expect(drawer).toBeVisible();
    const drawerRows = drawer.locator("[data-inbox-row]");
    await expect(drawerRows).toHaveCount(13);

    await openFilterPanel(page, drawer);
    await page.getByRole("button", { name: "Filter by type" }).click();
    const options = page.getByRole("listbox", { name: "Type options" });
    await options.getByRole("option", { name: /^Agent message, / }).click();
    await expect(drawerRows).toHaveCount(4);
    await expect(page).toHaveURL(/\/agents$/);

    await page.keyboard.press("Escape");
    await drawer.getByRole("button", { name: "Close" }).click();
    await expect(drawer).toHaveCount(0);
    await page.goto("/?type=comment,message");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    await expect(
      page.getByRole("button", { name: "Remove Type: Agent message filter" })
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

const LONG_REPLY = [
  "Here is the whole rollout note, in full.",
  "",
  ...Array.from({ length: 10 }, (_, index) => `- Step ${index + 1} of the mirror replay.`),
  "",
  "```sh",
  ...Array.from({ length: 6 }, (_, index) => `dispatch replay --window ${index + 1}h`),
  "```",
  "",
  "| Window | Attempts |",
  "| --- | --- |",
  ...Array.from({ length: 6 }, (_, index) => `| ${index + 1}h | ${index + 2} |`),
  "",
  ...Array.from({ length: 7 }, (_, index) => `Closing note ${index + 1} on the replay budget.`),
  "",
  "The last line of the reply, which has to be reachable.",
].join("\n");

const LAST_LINE = "The last line of the reply, which has to be reachable.";

async function clampedParts(turn: Locator): Promise<string[]> {
  return turn.evaluate((node) => {
    const faults: string[] = [];
    for (const element of [node, ...node.querySelectorAll("*")]) {
      if (!(element instanceof HTMLElement)) continue;
      if (/\bline-clamp-/.test(element.className)) faults.push(`clamped: ${element.tagName}`);
      const clips = getComputedStyle(element).overflowY !== "visible";
      if (clips && element.scrollHeight > element.clientHeight + 1) {
        faults.push(
          `cut: ${element.tagName}.${element.className} ${element.scrollHeight} > ${element.clientHeight}`
        );
      }
    }
    return faults;
  });
}

// SLOW(>=2s): it seeds an issue and a thread with a forty-line reply, signs in, loads the Inbox and
test("a long reply shows whole in the reading pane and on a card @phone", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Replay budget" });
  const thread = await seedCommentThread(issue.key, "How far does the replay go?", LONG_REPLY);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(inboxRow(page, replyRowId(thread))).toBeVisible();
    await selectRow(page, replyRowId(thread));
    await expectWholeReply(inboxPane(page).locator("[data-inbox-thread-body]"));

    await openAgents(page);
    await pressOnceTheShellListens(page, "i");
    const drawer = page.getByRole("dialog", { name: "Inbox" });
    await expect(drawer).toBeVisible();
    await expectWholeReply(
      drawer.locator(`[data-inbox-row="${replyRowId(thread)}"] [data-inbox-thread-body]`)
    );
  } finally {
    await alice.close();
  }
});

async function expectWholeReply(body: Locator): Promise<void> {
  await expect(body).toBeVisible();
  const turn = body.locator("[data-inbox-thread-turn]").last();
  await expect(turn.locator("li")).toHaveCount(10);
  await expect(turn.locator("pre")).toHaveCount(1);
  await expect(turn.locator("table")).toHaveCount(1);
  await expect(turn.locator("table td")).toHaveCount(12);
  const last = turn.getByText(LAST_LINE);
  await last.scrollIntoViewIfNeeded();
  await expect(last).toBeInViewport();
  expect(await clampedParts(turn)).toEqual([]);
}
