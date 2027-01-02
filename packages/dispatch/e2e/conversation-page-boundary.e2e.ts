/** @stack real a live refresh moves the reader's open thread from the first page of comments to
 *  the second, while the reader types in its reply, and moves questions between the pages of
 *  the real server's own order */
import { type Result, routeUrl } from "../web/src/api/paths";
import { answerAsk, createAsk, createComment, createIssue, createProject } from "./api";
import { readAs } from "./issue-page-threads";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { watchTraffic } from "./traffic";
import { asUser } from "./users";

// SLOW(>=2s): fills more than one page, then delivers a live event during a held first-page read.
test("a root created during the first comments read remains reachable after automatic paging", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "RACE", name: "Live comment paging" });
  const issue = await createIssue({ project: "RACE", title: "A root arrives while comments load" });
  await tenAtATime(101, (index) => createComment(issue.key, { body: `Standing root ${index}` }));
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
    await expect(page.locator('ol[aria-label="Conversation turns"] > li')).toHaveCount(102);
    await expect(page.getByText("Loading older comments…", { exact: true })).toHaveCount(0);
  } finally {
    release.resolve();
    await context.close();
  }
});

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
    await expect(field).toHaveValue("Do not move this reply while I type and keep typing");
  } finally {
    release.resolve();
    await context.close();
  }
});

// SLOW(>=2s): writes two pages of questions, then waits for two live events.
test("a question that gets a reply or an answer moves to where the server's list has it, and the tab reads that question alone", async ({
  browser,
}) => {
  await createProject({ key: "ORDER", name: "Order of the questions" });
  const issue = await createIssue({ project: "ORDER", title: "Questions move as they change" });
  await tenAtATime(25, (index) => createAsk(issue.key, { question: `Question ${index}?` }));
  const listPath = `/api/v2/issues/${issue.key}/ask-threads`;
  const serverOrder = async () => {
    const { items } = await readAs<Result<"/api/v2/issues/{key}/ask-threads", "get">>(
      routeUrl("/api/v2/issues/{key}/ask-threads", { key: issue.key }, { limit: 100 })
    );
    return (items ?? []).map(({ id }) => `ask:${id}`);
  };
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  try {
    const page = await context.newPage();
    const traffic = watchTraffic(page);
    const reads = () =>
      traffic.gets
        .map((path) => new URL(path, page.url()).pathname)
        .filter((path) => /\/ask(s|-threads)\b/.test(path));
    const drawn = () =>
      page
        .getByRole("list", { name: "Conversation turns" })
        .locator('[data-turn^="ask:"]')
        .evaluateAll((turns) => turns.map((turn) => turn.getAttribute("data-turn")));
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect.poll(drawn).toEqual(await serverOrder());
    const opened = await serverOrder();
    expect(opened).toHaveLength(25);

    for (const [turn, change] of [
      [
        opened[22],
        (id: string) =>
          createComment(issue.key, { ask_id: id, body: "One more fact." }, { login: "bob" }),
      ],
      [
        opened[12],
        (id: string) =>
          answerAsk(id, { expected_edited_at: null, selected: [], text: "Yes." }, { login: "bob" }),
      ],
    ] as const) {
      const id = String(turn).slice("ask:".length);
      traffic.reset();
      await change(id);
      const order = await serverOrder();
      expect(order[0]).toBe(turn);
      await expect.poll(drawn).toEqual(order);
      expect(reads().filter((path) => path === listPath)).toEqual([]);
      expect(reads()).toContain(`/api/v2/asks/${id}`);
    }
  } finally {
    await context.close();
  }
});
