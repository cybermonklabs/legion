import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { pressDone } from "./inbox-filter";
import { inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId, seedAgentThread, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { type Page, test } from "./test";
import { asUser } from "./users";

async function shoot(page: Page, name: string) {
  await page.mouse.move(700, 895);
  await page.waitForTimeout(1200);
  const text = (await page.screenshot({ clip: { height: 470, width: 1120, x: 320, y: 0 } })).toString("base64");
  for (let at = 0; at < text.length; at += 900) console.log(`PIC ${name} ${text.slice(at, at + 900)}`);
}

test("mute in the Inbox and in Done", async ({ browser }) => {
  const SUBJECT = "Which hours does the nightly report cover?";
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asked = await createIssue({ project: "CORE", title: "Lease handover" });
  await patchIssue(asked.key, { priority: 2 });
  await createAsk(asked.key, { question: "Ship the lease handover?" }, asSession());
  const issue = await createIssue({ project: "CORE", title: "Nightly report" });
  await patchIssue(issue.key, { priority: 2 });
  const reply = await seedCommentThread(issue.key, SUBJECT, "The last 24 hours. I post the new numbers here every 20 minutes.");
  await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] });
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/?assignee=everyone");
  await selectRow(page, replyRowId(reply));
  const mute = inboxPane(page).getByRole("button", { name: `Mute: ${SUBJECT}` });
  await mute.waitFor();
  await shoot(page, "inbox");
  await mute.click();
  await page.locator(`[data-inbox-row="${replyRowId(reply)}"]`).waitFor({ state: "detached" });
  await pressDone(page, "done");
  await selectRow(page, replyRowId(reply));
  await shoot(page, "done");
  await alice.close();
});
