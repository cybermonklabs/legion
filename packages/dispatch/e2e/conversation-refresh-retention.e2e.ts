/** @stack real original Threads controls survive incomplete and non-atomic comment refreshes */
import type { CommentThreadPage } from "@legion/contracts";

import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import {
  answerAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createProject,
} from "./api";
import {
  choiceButton,
  drawEveryPage,
  openedRecord,
  openRow,
  pickChoice,
  recordBox,
  recordEntry,
  showNextControl,
  threadRow,
  threadRows,
  threadsList,
  threadsPath,
  threadsView,
} from "./issue-page-threads";
import { pressOnceTheShellListens } from "./keyboard";
import { tenAtATime } from "./scale-seed";
import { expect, type Page, type Request, test } from "./test";
import { watchTraffic } from "./traffic";
import { asUser } from "./users";

const THREADS_PAGE = 20;

const HELD_READ_MS = 15_000;

async function heldRead<T>(held: Promise<T>, what: string): Promise<T> {
  const late = Promise.withResolvers<never>();
  const timer = setTimeout(
    () => late.reject(new Error(`Threads asked for no ${what} within ${HELD_READ_MS / 1000} s`)),
    HELD_READ_MS
  );
  try {
    return await Promise.race([held, late.promise]);
  } finally {
    clearTimeout(timer);
  }
}

function commentPageRead(url: URL, issueKey: string): boolean {
  return (
    url.pathname === `/api/v1/issues/${issueKey}/comments` &&
    url.searchParams.get("order") === "activity" &&
    url.searchParams.get("person") === "in" &&
    !url.searchParams.has("author") &&
    !url.searchParams.has("artifact")
  );
}

// SLOW(>=2s): writes five pages of roots, then holds the page a new root pushes the last onto.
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
  const roots = 100;
  await tenAtATime(roots, (index) => createComment(issue.key, { body: `Newer root ${index}` }));
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  const nextCaptured = Promise.withResolvers<CommentThreadPage>();
  const releaseNext = Promise.withResolvers<void>();
  let refreshing = false;
  try {
    const page = await context.newPage();
    const traffic = watchTraffic(page);
    await page.route(
      (url) => commentPageRead(url, issue.key) && url.searchParams.has("before"),
      async (route) => {
        if (!refreshing) return route.continue();
        const response = await route.fetch();
        const answer = (await response.json()) as CommentThreadPage;
        if (answer.before === null) {
          nextCaptured.resolve(answer);
          await releaseNext.promise;
        }
        await route.fulfill({ response });
      }
    );
    await page.goto(threadsPath(issue.key));
    await drawEveryPage(page, "the list of a hundred roots and an ask");
    const cards = threadRows(page);
    await expect(cards).toHaveCount(roots + 1);
    await expect(showNextControl(page)).toHaveCount(0);
    expect(
      traffic.gets.filter((path) => commentPageRead(new URL(path, page.url()), issue.key)),
      "the list reads each page of comment threads once"
    ).toHaveLength(Math.ceil(roots / THREADS_PAGE));

    const handoffs = threadsView(page).locator("details", {
      has: page.locator("summary", { hasText: /^Handoffs$/ }),
    });
    await handoffs.locator("summary").click();
    const handoffLink = handoffs.getByRole("link", { name: "implement handoff, version 1" });
    await handoffLink.click();
    const summary = threadsView(page)
      .locator(`[data-thread-handoff="${handoff.id}"]`)
      .locator('[data-handoff-field="summary"]');
    await expect(summary).toContainText("The reader expanded this handoff.");

    await openRow(page, issue.key, ask.id);
    const askCard = recordEntry(page, ask.id);
    const askRow = threadRow(page, ask.id);
    await askCard.getByRole("button", { name: "Change answer" }).click();
    const hold = askCard.getByRole("radio", { name: "Hold", exact: true });
    await hold.check();
    const originalAsk = await askCard.elementHandle();
    const originalChoice = await hold.elementHandle();
    const originalRow = await askRow.elementHandle();
    const originalHandoffs = await handoffs.elementHandle();
    const originalLink = await handoffLink.elementHandle();
    if (!originalAsk || !originalChoice || !originalRow || !originalHandoffs || !originalLink) {
      throw new Error("expected the original ask controls, its row and the opened handoff list");
    }
    await hold.focus();
    await expect(hold).toBeFocused();

    refreshing = true;
    await createComment(issue.key, { body: "Root 101 makes another page." }, { login: "bob" });
    const next = await heldRead(
      nextCaptured.promise,
      "page past the five it had read after a new root pushed the last row onto it"
    );
    expect(next.before).toBeNull();
    expect(next.threads).toHaveLength(1);
    expect(await originalAsk.evaluate((node) => node.isConnected)).toBe(true);
    expect(
      await originalRow.evaluate((node) => node.isConnected),
      "the ask's row stays drawn while the page it was pushed onto is out"
    ).toBe(true);
    expect(await originalLink.evaluate((node) => node.isConnected)).toBe(true);
    expect(
      await originalHandoffs.evaluate((node) => ({
        connected: node.isConnected,
        open: (node as HTMLDetailsElement).open,
      }))
    ).toEqual({ connected: true, open: true });
    expect(
      await originalChoice.evaluate((node) => ({
        checked: (node as HTMLInputElement).checked,
        connected: node.isConnected,
        focused: document.activeElement === node,
      }))
    ).toEqual({ checked: true, connected: true, focused: true });
    await expect(askCard.getByRole("button", { name: "Save answer" })).toBeVisible();

    releaseNext.resolve();
    await expect(cards).toHaveCount(roots + 2);
    expect(await originalChoice.evaluate((node) => node.isConnected)).toBe(true);
    expect(await originalRow.evaluate((node) => node.isConnected)).toBe(true);
    expect(await originalLink.evaluate((node) => node.isConnected)).toBe(true);
    expect(
      await originalHandoffs.evaluate((node) => ({
        connected: node.isConnected,
        open: (node as HTMLDetailsElement).open,
      }))
    ).toEqual({ connected: true, open: true });
    await expect(hold).toBeChecked();
    await expect(hold).toBeFocused();
    await pickChoice(page, "waiting");
    await expect(
      threadsList(page).getByText("No thread waits on you.", { exact: true })
    ).toBeVisible();
    await expect(askRow).toHaveCount(0);
  } finally {
    releaseNext.resolve();
    await context.close();
  }
});

// SLOW(>=2s): writes five pages of roots, opens a handoff, then holds the page a new root pushes the last onto.
test("an opened handoff keeps its summary's original element while a refreshed comments page is incomplete and after it answers", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "HAND", name: "An opened handoff" });
  const issue = await createIssue({ project: "HAND", title: "The handoff stays open" });
  const handoff = await createHandoff(
    issue.key,
    "implement",
    { summary: "The reader expanded this handoff." },
    { id: "retention-handoff", kind: "session" }
  );
  const roots = 100;
  await tenAtATime(roots, (index) => createComment(issue.key, { body: `Newer root ${index}` }));
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1_440 } });
  const nextCaptured = Promise.withResolvers<CommentThreadPage>();
  const releaseNext = Promise.withResolvers<void>();
  let refreshing = false;
  try {
    const page = await context.newPage();
    await page.route(
      (url) => commentPageRead(url, issue.key) && url.searchParams.has("before"),
      async (route) => {
        if (!refreshing) return route.continue();
        const response = await route.fetch();
        const answer = (await response.json()) as CommentThreadPage;
        if (answer.before === null) {
          nextCaptured.resolve(answer);
          await releaseNext.promise;
        }
        await route.fulfill({ response });
      }
    );
    await page.goto(threadsPath(issue.key));
    await drawEveryPage(page, "the list of a hundred roots");
    const cards = threadRows(page);
    await expect(cards).toHaveCount(roots);
    const handoffs = threadsView(page).locator("details", {
      has: page.locator("summary", { hasText: /^Handoffs$/ }),
    });
    await handoffs.locator("summary").click();
    await handoffs.getByRole("link", { name: "implement handoff, version 1" }).click();
    const summary = threadsView(page)
      .locator(`[data-thread-handoff="${handoff.id}"]`)
      .locator('[data-handoff-field="summary"]');
    await expect(summary).toContainText("The reader expanded this handoff.");
    const originalSummary = await summary.elementHandle();
    if (originalSummary === null) throw new Error("expected the opened handoff's summary");
    const drawnSummary = () =>
      originalSummary.evaluate((node) => ({
        connected: node.isConnected,
        text: node.textContent?.includes("The reader expanded this handoff.") === true,
      }));

    refreshing = true;
    await createComment(issue.key, { body: "Root 101 makes another page." }, { login: "bob" });
    const next = await heldRead(
      nextCaptured.promise,
      "page past the five it had read after a new root pushed the last row onto it"
    );
    expect(next.before).toBeNull();
    expect(next.threads).toHaveLength(1);
    expect(
      await drawnSummary(),
      "the handoff's summary left while the page the last row was pushed onto is out"
    ).toEqual({ connected: true, text: true });

    releaseNext.resolve();
    await expect(cards).toHaveCount(roots + 1);
    expect(
      await drawnSummary(),
      "the handoff's summary was drawn again after the page answered"
    ).toEqual({ connected: true, text: true });
    await expect(summary).toBeVisible();
  } finally {
    releaseNext.resolve();
    await context.close();
  }
});

// SLOW(>=2s): reads six pages, moves a held root above an already-read cursor, then gates recovery.
test("a thread omitted by a complete non-atomic refetch keeps its original Reply through the owed refetch", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "MOVE", name: "Concurrent thread activity" });
  const issue = await createIssue({ project: "MOVE", title: "A reply moves across a read cursor" });
  const oldest = await createComment(issue.key, {
    body: "Keep this thread while its activity moves.",
  });
  const standing = 100;
  await tenAtATime(standing, (index) =>
    createComment(issue.key, { body: `Standing root ${index}` })
  );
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
  let laterRead = true;
  let finalRefetch = true;
  let interceptedPage: Page | undefined;
  try {
    const page = await context.newPage();
    interceptedPage = page;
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
        if (laterRead) {
          laterRead = false;
          laterAsked.resolve();
          await releaseLaterRead.promise;
        }
        const response = await route.fetch();
        const answer = (await response.json()) as CommentThreadPage;
        if (finalRefetch && answer.before === null) {
          finalRefetch = false;
          finalCaptured.resolve(answer);
          await releaseFinal.promise;
        }
        await route.fulfill({ response });
      }
    );
    await page.goto(threadsPath(issue.key));
    await drawEveryPage(page, "the list of a hundred and one threads");
    const cards = threadRows(page);
    await expect(cards).toHaveCount(standing + 1);
    await expect(showNextControl(page)).toHaveCount(0);
    expect(
      traffic.gets.filter((path) => commentPageRead(new URL(path, page.url()), issue.key)),
      "the list reads each page of comment threads once"
    ).toHaveLength(Math.ceil((standing + 1) / THREADS_PAGE));
    await openRow(page, issue.key, oldest.id);
    const field = recordBox(page, "foot").getByRole("textbox", { exact: true, name: "Reply" });
    await field.fill("Keep these words");
    await expect(field).toBeFocused();
    const original = await field.elementHandle();
    if (original === null) throw new Error("expected the original Reply field");
    const originalRow = await threadRow(page, oldest.id).elementHandle();
    if (originalRow === null) throw new Error("expected the original row of the thread");

    refreshing = true;
    const trigger = await createComment(
      issue.key,
      { body: "Start a first-page-based refetch." },
      { login: "bob" }
    );
    const first = await heldRead(firstCaptured.promise, "first page after the new root");
    expect(first.before).not.toBeNull();
    expect(first.threads).toHaveLength(THREADS_PAGE);
    expect(first.threads?.some((row) => row.comment.id === oldest.id)).toBe(false);
    expect(first.threads?.some((row) => row.comment.id === trigger.id)).toBe(true);
    await heldRead(laterAsked.promise, "second page of the refetch");
    const reply = await createComment(
      issue.key,
      { body: "New activity above the cursor already read.", reply_to: oldest.id },
      { login: "bob" }
    );
    await expect.poll(() => frames.some((frame) => frame.includes(reply.id))).toBe(true);
    await page.evaluate(
      (wait) => new Promise<void>((resolve) => setTimeout(resolve, wait)),
      BATCH_WINDOW_MS + 1
    );
    releaseLaterRead.resolve();
    const final = await heldRead(finalCaptured.promise, "last page of the refetch");
    expect(final.before).toBeNull();
    expect(final.remaining).toBe(0);
    expect(final.threads).toHaveLength(1);
    expect(final.threads?.some((row) => row.comment.id === oldest.id)).toBe(false);
    expect(await original.evaluate((node) => node.isConnected)).toBe(true);
    expect(await originalRow.evaluate((node) => node.isConnected)).toBe(true);

    releaseFinal.resolve();
    const owed = await heldRead(owedCaptured.promise, "owed first page after the reply");
    expect(owed.threads?.some((row) => row.comment.id === oldest.id)).toBe(true);
    await expect(threadRow(page, trigger.id)).toHaveCount(1);
    expect(
      await originalRow.evaluate((node) => node.isConnected),
      "the omitted thread's row left the list while the owed read was out"
    ).toBe(true);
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
    await expect(recordEntry(page, reply.id).getByText(reply.body, { exact: true })).toBeVisible();
    await expect(openedRecord(page)).toHaveAttribute("data-thread-record", oldest.id);
    expect(await original.evaluate((node) => node.isConnected)).toBe(true);
    expect(await originalRow.evaluate((node) => node.isConnected)).toBe(true);
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("Keep these words and keep typing");
    await expect(cards).toHaveCount(standing + 2);
  } finally {
    releaseLaterRead.resolve();
    releaseFinal.resolve();
    releaseOwed.resolve();
    try {
      await interceptedPage?.unrouteAll({ behavior: "wait" });
    } finally {
      await context.close();
    }
  }
});

function handoffHistory(page: Page) {
  return threadsView(page).locator("details", {
    has: page.locator("summary", { hasText: /^Handoffs$/ }),
  });
}

test("a failed refresh of fully revealed Handoffs keeps every link and offers Retry", async ({
  browser,
}) => {
  await createProject({ key: "HRF", name: "Refreshing handoff history" });
  const issue = await createIssue({ project: "HRF", title: "Recover handoff history" });
  const author = { id: "handoff-refresh-author", kind: "session" } as const;
  const versions = THREADS_PAGE + 1;
  await tenAtATime(versions, (index) =>
    createHandoff(issue.key, "implement", { summary: `Handoff ${index}` }, author)
  );
  const context = await asUser(browser, "alice", { viewport: { width: 390, height: 844 } });
  try {
    const page = await context.newPage();
    const routePath = `/api/v1/issues/${issue.key}/handoffs`;
    const historyRead = (url: URL) =>
      url.pathname === routePath && url.searchParams.get("order") === "activity";
    let failContinuation = false;
    await page.route(historyRead, async (route) => {
      if (!failContinuation || !new URL(route.request().url()).searchParams.has("before")) {
        return route.continue();
      }
      await route.fulfill({
        status: 503,
        json: { code: "UNAVAILABLE", error: "History unavailable" },
      });
    });

    const path = threadsPath(issue.key);
    await page.goto(path);
    const history = handoffHistory(page);
    await history.locator("summary").click();
    const links = history.getByRole("link");
    const next = history.getByRole("button", { name: /^(Show|Loading) the next 20/ });
    const addresses = () =>
      links.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("href")));
    await expect(links).toHaveCount(THREADS_PAGE);
    await next.click();
    await expect(links).toHaveCount(versions);
    await expect(next).toHaveCount(0);
    const revealed = await addresses();
    const oldest = await links.last().elementHandle();
    if (oldest === null) throw new Error("the last handoff link is missing");

    failContinuation = true;
    const refused = page.waitForResponse(
      (response) => historyRead(new URL(response.url())) && response.status() === 503
    );
    const added = await createHandoff(
      issue.key,
      "implement",
      { summary: "Recovered on Retry" },
      author
    );
    expect((await refused).status()).toBe(503);
    const error = history.getByRole("alert").filter({ hasText: "Could not refresh handoffs." });
    await expect(error).toBeVisible();
    const retry = error.getByRole("button", { name: "Retry", exact: true });
    await expect(retry).toHaveCount(1);
    expect(await addresses()).toEqual(revealed);
    expect(await oldest.evaluate((node) => node.isConnected)).toBe(true);
    await expect(next).toHaveCount(0);

    failContinuation = false;
    const restarted = page.waitForResponse(
      (response) =>
        historyRead(new URL(response.url())) &&
        !new URL(response.url()).searchParams.has("before") &&
        response.status() === 200
    );
    await retry.click();
    const firstPage = (await (await restarted).json()) as { handoffs: { id: string }[] };
    expect(firstPage.handoffs[0]?.id).toBe(added.id);
    await expect(links).toHaveCount(versions + 1);
    expect(await addresses()).toEqual([`${path}?handoff=${added.id}`, ...revealed]);
    expect(await oldest.evaluate((node) => node.isConnected)).toBe(true);
    await expect(error).toHaveCount(0);
    await expect(next).toHaveCount(0);

    await links.first().click();
    await expect(page).toHaveURL(`${path}?handoff=${added.id}`);
    await expect(threadsView(page).locator(`[data-thread-handoff="${added.id}"] h2`)).toBeFocused();
  } finally {
    await context.close();
  }
});

for (const total of [58, 70] as const) {
  test(`a new handoff during phone review keeps all revealed versions and Back restores the opener (${total}+1)`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const project = total === 58 ? "HIST" : "HNEW";
    await createProject({ key: project, name: "Handoff history" });
    const issue = await createIssue({ project, title: "Live handoff history" });
    const author = { id: "history-writer", kind: "session" } as const;
    const written = await tenAtATime(total, (index) =>
      createHandoff(issue.key, "implement", { summary: `Version from write ${index}` }, author)
    );
    const context = await asUser(browser, "alice", { viewport: { width: 390, height: 844 } });
    try {
      const page = await context.newPage();
      const path = threadsPath(issue.key);
      await page.goto(path);
      await pickChoice(page, "mine");
      const history = handoffHistory(page);
      await history.locator("summary").click();
      const links = history.locator("a");
      const next = history.getByRole("button", { name: /^(Show|Loading) the next 20/ });
      await expect(links).toHaveCount(20);
      await next.click();
      await expect(links).toHaveCount(40);
      await expect(next).toHaveText(`Show the next 20 · ${total - 40} left`);
      const revealed = await links.evaluateAll((nodes) =>
        nodes.map((node) => node.getAttribute("href"))
      );
      const href = revealed.at(-1);
      if (href == null) throw new Error("the fortieth handoff has no address");
      const opener = history.locator(`a[href="${href}"]`);
      await opener.evaluate((link) =>
        link.scrollIntoView({ block: "center", behavior: "instant" })
      );
      const originalTop = await opener.evaluate((link) => link.getBoundingClientRect().top);
      expect(await page.evaluate(() => window.scrollY)).toBeGreaterThan(0);
      const original = await opener.elementHandle();
      if (original === null) throw new Error("the fortieth handoff is absent");
      await opener.click();
      await expect(page).toHaveURL(href);
      await expect(threadsView(page).locator("[data-thread-handoff] h2")).toBeFocused();
      await expect(opener).toBeHidden();

      const nextRead = page.waitForResponse((response) => {
        const url = new URL(response.url());
        return (
          url.pathname === `/api/v1/issues/${issue.key}/handoffs` && url.searchParams.has("before")
        );
      });
      const added = await createHandoff(
        issue.key,
        "implement",
        { summary: "Arrives in review" },
        author
      );
      const refreshed = await nextRead;
      expect(refreshed.status()).toBe(200);
      const pageTwo = (await refreshed.json()) as { handoffs: { id: string }[]; remaining: number };
      expect(pageTwo.handoffs).toHaveLength(20);
      expect(pageTwo.remaining).toBe(total + 1 - 40);
      expect(pageTwo.handoffs.map(({ id }) => `${path}?handoff=${id}`)).not.toContain(href);
      await expect(links).toHaveCount(41);
      expect(
        new Set(await links.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("href"))))
      ).toEqual(new Set([...revealed, `${path}?handoff=${added.id}`]));

      await threadsView(page).getByRole("button", { name: "Back to the list" }).click();
      await expect(page).toHaveURL(path);
      await expect(opener).toBeFocused();
      expect(await original.evaluate((link) => link.isConnected)).toBe(true);
      await expect
        .poll(async () =>
          Math.abs(
            (await opener.evaluate((link) => link.getBoundingClientRect().top)) - originalTop
          )
        )
        .toBeLessThanOrEqual(2);
      expect(await page.evaluate(() => window.scrollY)).toBeGreaterThan(0);
      await expect(next).toHaveText(`Show the next 20 · ${total - 40} left`);
      await opener.press("Enter");
      await expect(page).toHaveURL(href);
      await expect(threadsView(page).locator("[data-thread-handoff] h2")).toBeFocused();
      await page.goBack();
      await expect(page).toHaveURL(path);
      await expect(choiceButton(page, "mine")).toHaveAttribute("aria-pressed", "true");
      await expect(opener).toBeFocused();
      await page.goForward();
      await expect(page).toHaveURL(href);
      await expect(opener).toBeHidden();
      await expect(threadsView(page).locator("[data-thread-handoff] h2")).toBeFocused();
      await page.goBack();
      await expect(page).toHaveURL(path);
      await expect(choiceButton(page, "mine")).toHaveAttribute("aria-pressed", "true");
      await expect(opener).toBeFocused();
      expect(await original.evaluate((link) => link.isConnected)).toBe(true);
      await expect
        .poll(async () =>
          Math.abs(
            (await opener.evaluate((link) => link.getBoundingClientRect().top)) - originalTop
          )
        )
        .toBeLessThanOrEqual(2);
      await opener.press("Enter");
      await expect(page).toHaveURL(href);
      await threadsView(page).getByRole("button", { name: "Back to the list" }).click();
      await expect(page).toHaveURL(path);
      await expect(choiceButton(page, "mine")).toHaveAttribute("aria-pressed", "true");
      await expect(opener).toBeFocused();

      const asked: URL[] = [];
      const notePage = (request: Request) => {
        const url = new URL(request.url());
        if (request.method() === "GET" && url.pathname === `/api/v1/issues/${issue.key}/handoffs`)
          asked.push(url);
      };
      page.on("request", notePage);
      await next.click();
      await expect(links).toHaveCount(Math.min(total + 1, 61));
      const afterPress = await links.evaluateAll((nodes) =>
        nodes.map((node) => node.getAttribute("href"))
      );
      expect(new Set(afterPress).size).toBe(afterPress.length);
      expect(afterPress.slice(0, 41)).toEqual([`${path}?handoff=${added.id}`, ...revealed]);
      expect(asked.length).toBeGreaterThan(0);
      for (const request of asked) {
        expect(request.searchParams.get("order")).toBe("activity");
        expect(request.searchParams.get("limit")).toBe("20");
        expect(request.searchParams.has("before")).toBe(true);
      }
      page.off("request", notePage);
      if (total === 70) {
        await expect(next).toHaveText("Show the next 20 · 10 left");
        await next.click();
        await expect(links).toHaveCount(71);
      }
      expect(
        new Set(await links.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("href"))))
      ).toEqual(new Set([...written, added].map(({ id }) => `${path}?handoff=${id}`)));
      await expect(next).toHaveCount(0);
    } finally {
      await context.close();
    }
  });
}

for (const crossesIssue of [false, true]) {
  test(
    crossesIssue
      ? "a late handoff response cannot replace the selection in another issue"
      : "a late handoff response cannot replace or focus the newer selection",
    async ({ browser }) => {
      const project = crossesIssue ? "FAR" : "WAIT";
      await createProject({ key: project, name: "Handoff selection" });
      const issue = await createIssue({ project, title: "First handoff issue" });
      const destination = crossesIssue
        ? await createIssue({ project, title: "Other handoff issue" })
        : issue;
      const author = { id: "selection-writer", kind: "session" } as const;
      const first = await createHandoff(
        issue.key,
        "implement",
        { summary: "First response" },
        author
      );
      const second = await createHandoff(
        destination.key,
        "implement",
        { summary: "Second response" },
        author
      );
      const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
      const held = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      try {
        const page = await context.newPage();
        const firstRead = `/api/v1/handoffs/${first.id}`;
        await page.route(
          (url) => url.pathname === firstRead,
          async (route) => {
            const read = await route.fetch();
            held.resolve();
            await release.promise;
            await route.fulfill({ response: read });
          }
        );
        const path = threadsPath(issue.key);
        await page.goto(path);
        const history = handoffHistory(page);
        await history.locator("summary").click();
        await history.getByRole("link", { name: "implement handoff, version 1" }).click();
        await heldRead(held.promise, "version one's detail");
        await expect(page).toHaveURL(`${path}?handoff=${first.id}`);
        await expect(
          threadsView(page).getByText("Loading handoffs…", { exact: true })
        ).toBeVisible();

        if (crossesIssue) {
          await pressOnceTheShellListens(page, "/");
          const search = page.getByRole("dialog", { name: "Search" });
          await search.getByRole("combobox", { name: "Search" }).fill(destination.key);
          await search.locator(`[id="search-option-issue-${destination.key}"]`).click();
          await expect(page).toHaveURL(`/issues/${destination.key}`);
          await page.getByRole("tab", { name: /^Threads(?: |$)/ }).click();
          await handoffHistory(page).locator("summary").click();
        }
        await handoffHistory(page)
          .getByRole("link", { name: `implement handoff, version ${crossesIssue ? 1 : 2}` })
          .click();
        const record = threadsView(page).locator(`[data-thread-handoff="${second.id}"]`);
        const heading = record.getByRole("heading");
        await expect(heading).toBeFocused();
        const summary = record
          .locator('[data-handoff-field="summary"]')
          .getByText("Second response", { exact: true });
        await expect(summary).toBeVisible();
        await heading.evaluate((node) => {
          document.addEventListener("focusin", (event) => {
            if (event.target !== node) node.dataset.focusLeftAfterOpen = "true";
          });
        });
        const late = page.waitForResponse(
          (response) => new URL(response.url()).pathname === firstRead
        );
        release.resolve();
        const answered = await late;
        expect(await answered.finished()).toBeNull();
        expect(await answered.json()).toMatchObject({ id: first.id });
        await page.evaluate(() => {
          const { promise, resolve } = Promise.withResolvers<void>();
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
          return promise;
        });
        await expect(page).toHaveURL(`${threadsPath(destination.key)}?handoff=${second.id}`);
        await expect(heading).toBeFocused();
        await expect(heading).not.toHaveAttribute("data-focus-left-after-open", "true");
        await expect(summary).toBeVisible();
        await expect(threadsView(page).locator(`[data-thread-handoff="${first.id}"]`)).toHaveCount(
          0
        );
      } finally {
        release.resolve();
        await context.close();
      }
    }
  );
}
