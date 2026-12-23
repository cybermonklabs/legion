/** @stack real a live refresh moves the reader's open thread from the first page of comments to
 *  the second, while the reader types in its reply */
import { createComment, createIssue, createProject } from "./api";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): fills more than one page, then delivers a live event during a held first-page read.
test("a root created during the first comments read remains reachable after paging", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "RACE", name: "Live comment paging" });
  const issue = await createIssue({ project: "RACE", title: "A root arrives while comments load" });
  await tenAtATime(25, (index) => createComment(issue.key, { body: `Standing root ${index}` }));
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  const captured = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const liveFrames: string[] = [];
  let first = true;
  let askedAt = 0;
  try {
    const page = await context.newPage();
    page.on("websocket", (socket) =>
      socket.on("framereceived", (event) => liveFrames.push(String(event.payload)))
    );
    await page.route(
      (url) =>
        url.pathname === `/api/v1/issues/${issue.key}/comments` &&
        url.searchParams.get("order") === "activity" &&
        !url.searchParams.has("before"),
      async (route) => {
        if (!first) return route.continue();
        first = false;
        askedAt = Date.now();
        const answer = await route.fetch();
        captured.resolve();
        await release.promise;
        await route.fulfill({ response: answer });
      }
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    await captured.promise;
    const added = await createComment(
      issue.key,
      { body: "The new root must not disappear behind the cursor." },
      { login: "bob" }
    );
    await expect
      .poll(() => liveFrames.some((frame) => frame.includes(added.id)), { timeout: 10_000 })
      .toBe(true);
    const elapsed = Date.now() - askedAt;
    console.log(`LIVE-PAGING event reached the browser ${elapsed} ms after page one started`);
    expect(
      elapsed,
      "the new root arrives inside the refresh scheduler's one-second interval"
    ).toBeLessThan(1_000);
    release.resolve();
    const addedCard = page.locator(`[data-turn="comment:${added.id}"]`);
    await expect(addedCard).toHaveCount(1, { timeout: 10_000 });
    await page.getByRole("button", { name: "Load older conversations" }).click();
    await expect(page.locator('ol[aria-label="Conversation turns"] > li')).toHaveCount(26);
    await expect(page.getByText("Loading older comments…", { exact: true })).toHaveCount(0);
  } finally {
    release.resolve();
    await context.close();
  }
});

// SLOW(>=2s): fills one comment page, then waits for a live refresh after a new root lands.
test("an open thread keeps its reply's field and focus while a new root pushes it onto the next page of comments", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "BOUND", name: "Comment page boundary" });
  const issue = await createIssue({ project: "BOUND", title: "A reply at the page boundary" });
  const oldest = await createComment(issue.key, {
    body: "The oldest thread stays under the reader's hand.",
  });
  await tenAtATime(24, (index) => createComment(issue.key, { body: `Newer thread ${index}` }));
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  const nextPageAsked = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    await page.route(
      (url) =>
        url.pathname === `/api/v1/issues/${issue.key}/comments` &&
        url.searchParams.get("order") === "activity" &&
        url.searchParams.has("before"),
      async (route) => {
        nextPageAsked.resolve();
        await release.promise;
        await route.continue();
      }
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    const cards = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");
    await expect(cards).toHaveCount(25);
    const card = page.locator(`[data-turn="comment:${oldest.id}"]`);
    await card.getByRole("button", { name: "Expand thread" }).click();
    const field = card.getByRole("textbox", { name: "Reply" });
    await field.fill("Do not move this reply while I type");
    await expect(field).toBeFocused();
    const typedInto = await field.elementHandle();
    expect(typedInto, "the reply's field the reader typed into").not.toBeNull();

    await createComment(
      issue.key,
      { body: "A new root arrives from another person." },
      { login: "bob" }
    );
    const older = page.getByRole("button", { name: "Load older conversations" });
    await expect(older).toBeEnabled();
    await older.evaluate((button: HTMLButtonElement) => button.click());
    await nextPageAsked.promise;
    expect(
      await typedInto?.evaluate((node) => node.isConnected),
      "the reply's field the reader typed into stays on the page while the next page is out"
    ).toBe(true);
    await expect(field).toBeFocused();
    await page.keyboard.type(" and keep typing");
    await expect(field).toHaveValue("Do not move this reply while I type and keep typing");

    release.resolve();
    await expect(cards).toHaveCount(26);
    expect(await typedInto?.evaluate((node) => node.isConnected)).toBe(true);
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("Do not move this reply while I type and keep typing");
  } finally {
    release.resolve();
    await context.close();
  }
});
