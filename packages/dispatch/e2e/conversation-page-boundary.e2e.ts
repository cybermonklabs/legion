/** @stack real a live refresh moves the reader's open thread from the first page of comments to
 *  the second, while the reader types in its reply */
import { createComment, createIssue, createProject } from "./api";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { asUser } from "./users";

/*
 * The Conversation reads an issue's comment threads a page of 100 at a time, the newest activity
 * first (dispatch://INFRA-7630). On an issue of exactly 100 threads the first page holds them all.
 * A root that another person writes then moves the oldest thread to a second page: the refresh of
 * the first page answers the 100 newest, and the oldest is read again only with the next page.
 * The reader who has that oldest thread open, typing a reply, keeps the reply's field, its focus
 * and its words while the next page is out: the thread is not taken off the page under them.
 */

// SLOW(>=2s): writes 100 comment threads, then waits for a live refresh after a new root lands.
test("an open thread keeps its reply's field and focus while a new root pushes it onto the next page of comments", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "BOUND", name: "Comment page boundary" });
  const issue = await createIssue({ project: "BOUND", title: "A reply at the page boundary" });
  const oldest = await createComment(issue.key, {
    body: "The oldest thread stays under the reader's hand.",
  });
  await tenAtATime(99, (index) => createComment(issue.key, { body: `Newer thread ${index}` }));
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  const nextPageAsked = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    // Every read of a next page waits until the row lets it go, so the row reads the page while
    // the second page is out.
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
    await expect(cards).toHaveCount(100);
    const card = page.locator(`[data-turn="comment:${oldest.id}"]`);
    await card.getByRole("button", { name: "Expand thread" }).click();
    const field = card.getByRole("textbox", { name: "Reply" });
    await field.fill("Do not move this reply while I type");
    await expect(field).toBeFocused();
    // The field is focused and holds the typed words, so this handle is the node the reader uses.
    const typedInto = await field.elementHandle();
    expect(typedInto, "the reply's field the reader typed into").not.toBeNull();

    await createComment(
      issue.key,
      { body: "A new root arrives from another person." },
      { login: "bob" }
    );
    await nextPageAsked.promise;
    expect(
      await typedInto?.evaluate((node) => node.isConnected),
      "the reply's field the reader typed into stays on the page while the next page is out"
    ).toBe(true);
    await expect(field).toBeFocused();
    await page.keyboard.type(" and keep typing");
    await expect(field).toHaveValue("Do not move this reply while I type and keep typing");

    release.resolve();
    await expect(cards).toHaveCount(101);
    expect(await typedInto?.evaluate((node) => node.isConnected)).toBe(true);
    await expect(field).toBeFocused();
  } finally {
    release.resolve();
    await context.close();
  }
});
