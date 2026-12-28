/** @stack real The project membership and live rank come from the signed-in Inbox response. */
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createPriority,
  createProject,
  endPriority,
  patchIssue,
  patchPriority,
  snoozeAsk,
} from "./api";
import { openDisplayMenu } from "./filters";
import { hidePhoneOptions, showPhoneOptions } from "./inbox-filter";
import { inboxList } from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { setExpanded } from "./settled";
import { expect, type Page, test } from "./test";
import { expectLoadSettled, watchTraffic } from "./traffic";

async function choose(page: Page, field: string, name: string) {
  await showPhoneOptions(page);
  const view = await openDisplayMenu(page);
  await setExpanded(field, view.getByRole("button", { exact: true, name: field }), "open");
  const choice = view.getByRole("radio", { exact: true, name });
  await expect(choice).toBeVisible();
  await choice.click();
  await page.keyboard.press("Escape");
  await expect(view).toHaveCount(0);
  await hidePhoneOptions(page);
}

test("Priority rank follows live project priorities for asks and threads, with triage first @phone", async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const retired = await createPriority({ title: "Old objective", owner: "alice" });
  const first = await createPriority({ id: "later", title: "Restore service", owner: "alice" });
  expect(first.id).toBe("later");
  const second = await createPriority({ title: "Audit storage", owner: "alice" });
  const triage = await createIssue({ project: "CORE", title: "Choose a destination", priority: 3 });
  const unranked = await createAsk(triage.key, { question: "Who takes this?" }, asSession());
  const parent = await createIssue({ project: "CORE", title: "Restore" });
  await patchIssue(parent.key, { advances: [first.id] });
  const inherited = await createIssue({
    project: "CORE",
    title: "Mirror",
    parent: parent.key,
    priority: 2,
  });
  const thread = replyRowId(await seedCommentThread(inherited.key, "Check replica", "Checked."));
  const multiple = await createIssue({ project: "CORE", title: "Repair queue", priority: 1 });
  await patchIssue(multiple.key, { advances: [second.id] });
  await patchIssue(multiple.key, { advances: [second.id, first.id] });
  const both = await createAsk(multiple.key, { question: "Which server?" }, asSession());
  const audit = await createIssue({ project: "CORE", title: "Volumes", priority: 0 });
  await patchIssue(audit.key, { advances: [retired.id] });
  await patchIssue(audit.key, { advances: [retired.id, second.id] });
  const later = await createAsk(audit.key, { question: "When do we start?" }, asSession());
  const deferred = await createAsk(parent.key, { question: "Recheck tomorrow?" }, asSession());
  await snoozeAsk(deferred.id, new Date(Date.now() + 86_400_000).toISOString());
  await endPriority(retired.id);
  await holdReadMarks(page);
  const traffic = watchTraffic(page);
  await page.goto("/");
  const list = inboxList(page);
  await expect(list.locator("[data-inbox-row]")).toHaveCount(4);
  await expectLoadSettled(traffic);
  expect(traffic.gets.filter((path) => path.startsWith("/api/v2/me/inbox"))).toEqual(["/api/v2/me/inbox"]);
  await choose(page, "Sort by", "Priority rank");
  await expect.poll(() => drawnIds(list)).toEqual([unranked.id, both.id, thread, later.id]);
  await choose(page, "Group by", "Priority");
  await expect(list.getByRole("button", { name: "Restore service (2)" })).toBeVisible();
  await expect(list.getByRole("button", { name: "Audit storage (1)" })).toBeVisible();
  await expect.poll(() => drawnIds(list)).toEqual([unranked.id, both.id, thread, later.id]);
  const snoozed = list.getByRole("button", { name: "Snoozed (1)" });
  await expect(snoozed).toHaveAttribute("aria-expanded", "false");
  await snoozed.click();
  await expect.poll(() => drawnIds(list)).toEqual([unranked.id, both.id, thread, later.id, deferred.id]);
  await snoozed.click();
  await expect.poll(() => drawnIds(list)).toEqual([unranked.id, both.id, thread, later.id]);
  await test.info().attach("priority-order", {
    body: await page.screenshot(),
    contentType: "image/png",
  });
  const band = list.getByRole("button", { name: "Restore service (2)" });
  await band.click();
  await expect.poll(() => drawnIds(list)).toEqual([unranked.id, later.id]);
  await band.click();
  await expect.poll(() => drawnIds(list)).toEqual([unranked.id, both.id, thread, later.id]);
  await patchPriority(second.id, { rank: { before: first.id } });
  await page.reload();
  await expect.poll(() => drawnIds(list)).toEqual([unranked.id, later.id, both.id, thread]);
  await expect(list.getByRole("button", { name: "Audit storage (2)" })).toBeVisible();
  await expect(list.getByRole("button", { name: "Restore service (1)" })).toBeVisible();
});
