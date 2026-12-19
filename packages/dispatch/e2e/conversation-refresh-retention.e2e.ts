/** @stack real original Conversation controls survive incomplete and non-atomic comment refreshes */
import type { CommentThreadPage } from "@legion/contracts/dispatch-api";

import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createProject,
} from "./api";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { watchTraffic } from "./traffic";
import { asUser } from "./users";

/** The Conversation's activity pages, not the margin's flat read on the same path. */
function commentPageRead(url: URL, issueKey: string): boolean {
  return (
    url.pathname === `/api/v1/issues/${issueKey}/comments` &&
    url.searchParams.get("order") === "activity"
  );
}

// SLOW(>=2s): writes exactly one page of roots, then holds the new next-page response.
test("older ask and handoff controls keep their original elements and local state while a refreshed comments page is incomplete", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "KEEP", name: "Previously revealed cards" });
  const issue = await createIssue({ project: "KEEP", title: "Older cards stay revealed" });
  const actor = { id: "retention-handoff", kind: "session" } as const;
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which release?" },
    { actor, as: "agent" }
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
  const handoff = await createHandoff(
    issue.key,
    "implement",
    { summary: "The reader expanded this handoff." },
    actor
  );
  await tenAtATime(100, (index) => createComment(issue.key, { body: `Newer root ${index}` }));
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  const nextCaptured = Promise.withResolvers<CommentThreadPage>();
  const releaseNext = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    const traffic = watchTraffic(page);
    await page.route(
      (url) => commentPageRead(url, issue.key) && url.searchParams.has("before"),
      async (route) => {
        const response = await route.fetch();
        nextCaptured.resolve((await response.json()) as CommentThreadPage);
        await releaseNext.promise;
        await route.fulfill({ response });
      }
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    const cards = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");
    await expect(cards).toHaveCount(102);
    await expect(page.getByText("Loading older comments…", { exact: true })).toHaveCount(0);
    expect(
      traffic.gets.filter((path) => commentPageRead(new URL(path, page.url()), issue.key))
    ).toHaveLength(1);

    const askCard = page.locator(`[data-turn="ask:${ask.id}"]`);
    await askCard.getByRole("button", { name: "Change answer" }).click();
    const hold = askCard.getByRole("radio", { name: "Hold", exact: true });
    await hold.check();
    const handoffCard = page.locator(`[data-turn="handoff:${handoff.id}"]`);
    await handoffCard.getByRole("button", { name: "Show fields" }).click();
    const summary = handoffCard.locator('[data-handoff-field="summary"]');
    await expect(summary).toContainText("The reader expanded this handoff.");
    // This snapshot records the settled ask's original node, whose continued connection is tested.
    const originalAsk = await askCard.elementHandle();
    // The checked option is settled; this snapshot preserves that original control for identity assertions.
    const originalChoice = await hold.elementHandle();
    // The expanded handoff is settled; this snapshot must track its original card.
    const originalHandoff = await handoffCard.elementHandle();
    // The visible summary is settled; its original node must survive the held response.
    const originalSummary = await summary.elementHandle();
    if (!originalAsk || !originalChoice || !originalHandoff || !originalSummary) {
      throw new Error("expected the original ask controls and expanded handoff");
    }
    await hold.focus();
    await expect(hold).toBeFocused();

    await createComment(issue.key, { body: "Root 101 makes another page." }, { login: "bob" });
    const next = await nextCaptured.promise;
    expect(next.before).toBeNull();
    expect(next.threads).toHaveLength(1);
    expect(await originalAsk.evaluate((node) => node.isConnected)).toBe(true);
    expect(await originalHandoff.evaluate((node) => node.isConnected)).toBe(true);
    expect(await originalSummary.evaluate((node) => node.isConnected)).toBe(true);
    expect(
      await originalChoice.evaluate((node) => ({
        checked: (node as HTMLInputElement).checked,
        connected: node.isConnected,
        focused: document.activeElement === node,
      }))
    ).toEqual({ checked: true, connected: true, focused: true });
    await expect(askCard.getByRole("button", { name: "Save answer" })).toBeVisible();
    await expect(handoffCard.getByRole("button", { name: "Hide fields" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    releaseNext.resolve();
    await expect(cards).toHaveCount(103);
    expect(await originalChoice.evaluate((node) => node.isConnected)).toBe(true);
    expect(await originalSummary.evaluate((node) => node.isConnected)).toBe(true);
    await expect(hold).toBeChecked();
    await expect(hold).toBeFocused();
    await page.getByRole("button", { name: "Open", exact: true }).click();
    await expect(askCard).toHaveCount(0);
    await expect(handoffCard).toHaveCount(0);
  } finally {
    releaseNext.resolve();
    await context.close();
  }
});

// SLOW(>=2s): reads two pages, moves a held root above an already-read cursor, then gates recovery.
test("a thread omitted by a complete non-atomic refetch keeps its original Reply through the owed refetch", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "MOVE", name: "Concurrent thread activity" });
  const issue = await createIssue({ project: "MOVE", title: "A reply moves across a read cursor" });
  const oldest = await createComment(issue.key, {
    body: "Keep this thread while its activity moves.",
  });
  await tenAtATime(100, (index) => createComment(issue.key, { body: `Standing root ${index}` }));
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  const laterAsked = Promise.withResolvers<void>();
  const releaseLaterRead = Promise.withResolvers<void>();
  const finalCaptured = Promise.withResolvers<CommentThreadPage>();
  const releaseFinal = Promise.withResolvers<void>();
  const owedCaptured = Promise.withResolvers<CommentThreadPage>();
  const releaseOwed = Promise.withResolvers<void>();
  const firstCaptured = Promise.withResolvers<CommentThreadPage>();
  const frames: string[] = [];
  let refreshing = false;
  let firstRefetch = true;
  let finalRefetch = true;
  try {
    const page = await context.newPage();
    const traffic = watchTraffic(page);
    page.on("websocket", (socket) =>
      socket.on("framereceived", (event) => frames.push(String(event.payload)))
    );
    await page.route(
      (url) => commentPageRead(url, issue.key),
      async (route) => {
        if (!refreshing) return route.continue();
        const url = new URL(route.request().url());
        if (!url.searchParams.has("before")) {
          const response = await route.fetch();
          const answer = (await response.json()) as CommentThreadPage;
          if (firstRefetch) {
            firstRefetch = false;
            firstCaptured.resolve(answer);
          } else {
            owedCaptured.resolve(answer);
            await releaseOwed.promise;
          }
          return route.fulfill({ response });
        }
        if (!finalRefetch) return route.continue();
        finalRefetch = false;
        laterAsked.resolve();
        // The SQL read must happen after the reply, not merely its delivery to the browser.
        await releaseLaterRead.promise;
        const response = await route.fetch();
        finalCaptured.resolve((await response.json()) as CommentThreadPage);
        await releaseFinal.promise;
        await route.fulfill({ response });
      }
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    const cards = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");
    await expect(cards).toHaveCount(101);
    await expect(page.getByText("Loading older comments…", { exact: true })).toHaveCount(0);
    expect(
      traffic.gets.filter((path) => commentPageRead(new URL(path, page.url()), issue.key))
    ).toHaveLength(2);
    const card = page.locator(`[data-turn="comment:${oldest.id}"]`);
    await card.getByRole("button", { name: "Expand thread" }).click();
    const field = card.getByRole("textbox", { name: "Reply", exact: true });
    await field.fill("Keep these words");
    await expect(field).toBeFocused();
    // The focused field already holds the draft; this snapshot must preserve its original node.
    const original = await field.elementHandle();
    if (original === null) throw new Error("expected the original Reply field");

    refreshing = true;
    const trigger = await createComment(
      issue.key,
      { body: "Start a first-page-based refetch." },
      { login: "bob" }
    );
    const first = await firstCaptured.promise;
    expect(first.before).not.toBeNull();
    expect(first.threads).toHaveLength(100);
    expect(first.threads?.some((row) => row.comment.id === oldest.id)).toBe(false);
    expect(first.threads?.some((row) => row.comment.id === trigger.id)).toBe(true);
    await laterAsked.promise;
    const reply = await createComment(
      issue.key,
      { body: "New activity above the cursor already read.", reply_to: oldest.id },
      { login: "bob" }
    );
    await expect.poll(() => frames.some((frame) => frame.includes(reply.id))).toBe(true);
    releaseLaterRead.resolve();
    const final = await finalCaptured.promise;
    expect(final.before).toBeNull();
    expect(final.remaining).toBe(0);
    expect(final.threads).toHaveLength(1);
    expect(final.threads?.some((row) => row.comment.id === oldest.id)).toBe(false);
    expect(await original.evaluate((node) => node.isConnected)).toBe(true);

    releaseFinal.resolve();
    const owed = await owedCaptured.promise;
    expect(owed.threads?.some((row) => row.comment.id === oldest.id)).toBe(true);
    // The trigger's card proves the complete walk was committed; the correcting first page is
    // still held, so it cannot hide an intervening unmount of the original field.
    await expect(page.locator(`[data-turn="comment:${trigger.id}"]`)).toHaveCount(1);
    expect(
      await original.evaluate((node) => ({
        connected: node.isConnected,
        focused: document.activeElement === node,
        value: (node as HTMLTextAreaElement).value,
      }))
    ).toEqual({ connected: true, focused: true, value: "Keep these words" });
    await page.keyboard.type(" and keep typing");
    await expect(field).toHaveValue("Keep these words and keep typing");

    releaseOwed.resolve();
    await expect(card.getByText(reply.body, { exact: true })).toBeVisible();
    expect(await original.evaluate((node) => node.isConnected)).toBe(true);
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("Keep these words and keep typing");
    await expect(cards).toHaveCount(102);
  } finally {
    releaseLaterRead.resolve();
    releaseFinal.resolve();
    releaseOwed.resolve();
    await context.close();
  }
});
