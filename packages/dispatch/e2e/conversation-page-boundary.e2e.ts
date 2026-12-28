/** @stack real a live refresh moves the reader's open thread from the loaded pages of comment
 *  threads to the next page, while the reader types in its reply */
import type { CommentThreadPage } from "@legion/contracts";

import { createComment, createIssue, createProject } from "./api";
import {
  drawEveryPage,
  openRow,
  recordBox,
  showNextControl,
  threadRow,
  threadRows,
  threadsList,
  threadsPath,
} from "./issue-page-threads";
import { tenAtATime } from "./scale-seed";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

function allCommentsRead(url: URL, key: string): boolean {
  return (
    url.pathname === `/api/v1/issues/${key}/comments` &&
    url.searchParams.get("order") === "activity" &&
    url.searchParams.get("person") === "in" &&
    !url.searchParams.has("author")
  );
}

async function revealEvery(page: Page, total: number): Promise<number[]> {
  const waits: number[] = [];
  await expect(threadRows(page).first(), "the list draws no row").toBeVisible();
  while ((await showNextControl(page).count()) > 0) {
    const before = await threadRows(page).count();
    const pressed = Date.now();
    await showNextControl(page).click();
    await expect(
      threadRows(page),
      `Show the next 20 did not draw the next rows under the first ${before}`
    ).toHaveCount(Math.min(before + 20, total));
    waits.push(Date.now() - pressed);
  }
  return waits;
}

function drawnIds(page: Page): Promise<string[]> {
  return threadsList(page).evaluate((list) =>
    Array.from(
      list.querySelectorAll("[data-thread-row]"),
      (row) => row.getAttribute("data-thread-row") ?? ""
    )
  );
}

// SLOW(>=2s): fills more than one page, then delivers a live event during a held first-page read.
test("a root created during the first comments read remains reachable after automatic paging", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "RACE", name: "Live comment paging" });
  const issue = await createIssue({ project: "RACE", title: "A root arrives while comments load" });
  const standing = await tenAtATime(101, (index) =>
    createComment(issue.key, { body: `Standing root ${index}` })
  );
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
      (url) => allCommentsRead(url, issue.key) && !url.searchParams.has("before"),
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
    await page.goto(threadsPath(issue.key));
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
    await expect(threadRow(page, added.id)).toHaveCount(1, { timeout: 10_000 });
    const waits = await revealEvery(page, standing.length + 1);
    console.log(
      `LIVE-PAGING each press of Show the next 20 drew its rows in ${waits.join(", ")} ms`
    );
    test.info().annotations.push({
      description: `${waits.join(", ")} ms`,
      type: "each press of Show the next 20, its older pages read with no further press",
    });
    const drawn = await drawnIds(page);
    expect(drawn, "a thread is drawn twice").toHaveLength(new Set(drawn).size);
    expect(new Set(drawn), "the list misses a root or draws one the issue does not hold").toEqual(
      new Set([added.id, ...standing.map((root) => root.id)])
    );
    await expect(threadRows(page)).toHaveCount(102);
    await expect(showNextControl(page)).toHaveCount(0);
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
  const newer = await tenAtATime(99, (index) =>
    createComment(issue.key, { body: `Newer thread ${index}` })
  );
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  const nextPageAsked = Promise.withResolvers<CommentThreadPage>();
  const release = Promise.withResolvers<void>();
  let refreshing = false;
  let askedAt = 0;
  try {
    const page = await context.newPage();
    await page.route(
      (url) => allCommentsRead(url, issue.key) && url.searchParams.has("before"),
      async (route) => {
        if (!refreshing) return route.continue();
        const asked = Date.now();
        const response = await route.fetch();
        const answer = (await response.json()) as CommentThreadPage;
        if (askedAt === 0 && answer.threads?.some((row) => row.comment.id === oldest.id)) {
          askedAt = asked;
          nextPageAsked.resolve(answer);
          await release.promise;
        }
        await route.fulfill({ response });
      }
    );
    await page.goto(threadsPath(issue.key));
    await drawEveryPage(page, "the list of a hundred threads");
    const cards = threadRows(page);
    await expect(cards).toHaveCount(100);
    await openRow(page, issue.key, oldest.id);
    const field = recordBox(page, "foot").getByRole("textbox", { exact: true, name: "Reply" });
    await field.fill("Do not move this reply while I type");
    await expect(field).toBeFocused();
    const typedInto = await field.elementHandle();
    expect(typedInto, "the reply's field the reader typed into").not.toBeNull();
    const oldestRow = await threadRow(page, oldest.id).elementHandle();
    if (oldestRow === null) throw new Error("expected the oldest thread's row in the list");

    refreshing = true;
    const rooted = Date.now();
    const added = await createComment(
      issue.key,
      { body: "A new root arrives from another person." },
      { login: "bob" }
    );
    await expect
      .poll(() => askedAt > 0, {
        message:
          "Threads read no page past its loaded ones after a new root pushed the oldest drawn thread onto the next page",
        timeout: 15_000,
      })
      .toBe(true);
    const next = await nextPageAsked.promise;
    expect(next.threads?.map((row) => row.comment.id)).toEqual([oldest.id]);
    expect(next.before).toBeNull();
    expect(
      await typedInto?.evaluate((node) => node.isConnected),
      "the reply's field the reader typed into stays on the page while the next page is out"
    ).toBe(true);
    expect(
      await oldestRow.evaluate((node) => node.isConnected),
      "the oldest thread's row stays in the list while the next page is out"
    ).toBe(true);
    await expect(field).toBeFocused();
    await page.keyboard.type(" and keep typing");
    await expect(field).toHaveValue("Do not move this reply while I type and keep typing");

    const released = Date.now();
    release.resolve();
    await expect(cards).toHaveCount(101);
    const refilled = Date.now() - released;
    test.info().annotations.push({
      description: `the next page asked ${askedAt - rooted} ms after the new root was written; its rows drawn ${refilled} ms after its answer was let through`,
      type: "the live refill of the next page",
    });
    console.log(
      `PAGE-BOUNDARY next page asked ${askedAt - rooted} ms after the new root; drawn ${refilled} ms after release`
    );
    expect(await typedInto?.evaluate((node) => node.isConnected)).toBe(true);
    expect(
      await oldestRow.evaluate((node) => node.isConnected),
      "the oldest thread's row is not the one the list drew before the new root"
    ).toBe(true);
    await expect(threadRow(page, oldest.id)).toHaveCount(1);
    const drawn = await drawnIds(page);
    expect(drawn, "a thread is drawn twice").toHaveLength(new Set(drawn).size);
    expect(new Set(drawn), "the list misses a thread or draws one the issue does not hold").toEqual(
      new Set([added.id, oldest.id, ...newer.map((root) => root.id)])
    );
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("Do not move this reply while I type and keep typing");
  } finally {
    release.resolve();
    await context.close();
  }
});
