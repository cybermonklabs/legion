/** @stack real opens addressed comment records and checks stored Resolve and Reopen writes */
import {
  createComment,
  createIssue,
  createProject,
  getComment,
  replyToCommentBlock,
  resolveComment,
} from "./api";
import { recordEntry } from "./issue-page-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): signs in, opens the separate quoted record, then reloads its saved state.
test("a quoted reply has no Resolve or Reopen control on its own record @phone", async (
  { browser },
  run
) => {
  await createProject({ key: "THQUOTE", name: "Quoted reply" });
  const issue = await createIssue({ project: "THQUOTE", title: "A quoted reply" });
  const root = await createComment(issue.key, { body: "We can keep the first screen short." });
  const reply = await replyToCommentBlock(issue.key, root.id, "b1", {
    body: "Short enough for a phone?",
    occurrence: 0,
    quote: "first screen",
  });
  const context = await asUser(browser, "alice", {
    viewport: run.project.name === "iphone" ? { width: 390, height: 844 } : { width: 1440, height: 900 },
  });
  try {
    const page = await context.newPage();
    const path = `/issues/${issue.key}/threads/${reply.id}`;
    const entry = recordEntry(page, reply.id);
    const actions = entry.getByRole("button", { name: /^(Resolve|Reopen)$/i });
    expect((await getComment(reply.id)).comment.reply_to).toBe(root.id);
    await page.goto(path);
    await expect(entry).toContainText("Short enough for a phone?");
    await expect(actions, "Threads offers a write on the quoted reply").toHaveCount(0);

    await resolveComment(reply.id);
    expect((await getComment(reply.id)).comment.resolved).toBe(true);
    await page.reload();
    await expect(entry).toContainText("Short enough for a phone?");
    await expect(actions, "Threads offers Reopen on the resolved quoted reply").toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): signs in, gates both writes, and checks the stored root after each answer.
test("a genuine Threads root resolves and reopens with the same focused button @phone", async (
  { browser },
  run
) => {
  await createProject({ key: "THACT", name: "Threads comment actions" });
  const issue = await createIssue({ project: "THACT", title: "Resolve a Threads root" });
  const root = await createComment(issue.key, { body: "A comment at the root." });
  const context = await asUser(browser, "alice", {
    viewport: run.project.name === "iphone" ? { width: 390, height: 844 } : { width: 1440, height: 900 },
  });
  try {
    const page = await context.newPage();
    const path = `/issues/${issue.key}/threads/${root.id}`;
    await page.goto(path);
    const card = recordEntry(page, root.id);
    await expect(card).toContainText("A comment at the root.");
    for (const { kind, idle, busy, next } of [
      { kind: "resolve", idle: "Resolve", busy: /^Resolving/i, next: "Reopen" },
      { kind: "reopen", idle: "Reopen", busy: /^Reopening/i, next: "Resolve" },
    ]) {
      const release = Promise.withResolvers<void>();
      const url = `**/api/v1/comments/${root.id}/${kind}`;
      let sent = 0;
      await page.route(url, async (route) => {
        sent += 1;
        await release.promise;
        await route.fallback();
      });
      try {
        const control = card.getByRole("button", { name: idle, exact: true });
        const held = card.getByRole("button", { name: busy });
        await control.focus();
        await page.keyboard.press("Enter");
        await expect(held, `${idle} says it is busy while its write runs`).toBeFocused();
        await expect(held).toHaveAttribute("aria-disabled", "true");
        await page.keyboard.press("Enter");
        await expect.poll(() => sent).toBe(1);
        release.resolve();
        await expect(card.getByRole("button", { name: next, exact: true })).toBeFocused();
        await expect.poll(async () => (await getComment(root.id)).comment.resolved).toBe(
          kind === "resolve"
        );
        expect(sent).toBe(1);
        await expect(page).toHaveURL(path);
      } finally {
        release.resolve();
        await page.unroute(url);
      }
    }
  } finally {
    await context.close();
  }
});
