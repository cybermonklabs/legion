/** @stack real a priority write must arrive live */
import { createIssue, createProject, listMyReplies, patchIssue } from "./api";
import { holdReadMarks, replyRowId, seedBulkReplyThreads, unreadThreadRows } from "./inbox-threads";
import { drawnIds, openField } from "./inbox-view";
import { expect, test } from "./test";
import { asUser } from "./users";

test("a hundred and twenty threads sort by priority, count up, and follow their issue's priority live", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const urgent = await createIssue({ project: "CORE", title: "Ledger rollout" });
  await patchIssue(urgent.key, { priority: 0 });
  const later = await createIssue({ project: "CORE", title: "Mirror retries" });
  await patchIssue(later.key, { priority: 2 });
  await seedBulkReplyThreads({ count: 119, issueKey: later.key, prefix: "Mirror" });
  await seedBulkReplyThreads({
    count: 1,
    issueKey: urgent.key,
    olderThan: 600,
    prefix: "Ledger",
  });
  expect(await unreadThreadRows()).toBe(120);
  const listed = await listMyReplies({ state: "unread" });
  const oldest = [...(listed.rows ?? [])].sort((left, right) =>
    left.reply.created_at < right.reply.created_at ? -1 : 1
  )[0];
  expect(oldest?.subject).toBe("Ledger root 1");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdReadMarks(page);
    await page.goto("/?group=none&sort=priority");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows.first()).toBeVisible();
    expect((await drawnIds(page))[0]).toBe(replyRowId(oldest?.thread_id ?? ""));

    const options = await openField(page, "priority");
    await expect(options.getByRole("option", { name: /^P0,/ })).toHaveAttribute(
      "aria-label",
      "P0, 1 rows"
    );
    await expect(options.getByRole("option", { name: /^P2,/ })).toHaveAttribute(
      "aria-label",
      "P2, 119 rows"
    );
    await page.keyboard.press("Escape");

    await page.goto("/?sort=priority");
    const row = page.locator(`[data-inbox-row="${replyRowId(oldest?.thread_id ?? "")}"]`);
    await expect(row).toHaveAttribute("data-inbox-group", "P0");
    await expect(page.getByRole("button", { name: "P0 (1)" })).toBeVisible();
    await patchIssue(urgent.key, { priority: 3 });
    await expect(row).toHaveAttribute("data-inbox-group", "P3");
    await expect(page.getByRole("button", { name: "P3 (1)" })).toBeVisible();
  } finally {
    await alice.close();
  }
});
