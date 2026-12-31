/** @stack real idempotency keys, 409 KEY_IN_FLIGHT, reload resumption, sign-out races */
import { rm, writeFile } from "node:fs/promises";
import { type AddressInfo, createServer, type Socket } from "node:net";

import { type DispatchEvent, IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts";

import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import { expiredRetryNote, SEND_KIND_WORDS } from "../web/src/features/writes/write-words";
import {
  baseUrl,
  createAsk,
  createIssue,
  createMessage,
  createProject,
  devSignInPath,
  editArtifact,
  getArtifact,
  getAsk,
  getIssue,
  getIssueEvents,
  getMyState,
  latestVersion,
  patchIssue,
  requestApproval,
  slowWrites,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { listTrigger, pickFromList } from "./filters";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { askControls, inboxPane, selectRow } from "./inbox-pane";
import {
  cutFirstAnswerBody,
  dropFirstAnswer,
  keptAges,
  keptWrites,
  outage,
  pendingWrites,
  recordUploadAttempts,
  replayed,
  runClockUntil,
  watchAnswers,
  watchRoutedAnswers,
  watchWrites,
} from "./keyed-writes";
import { refuseIssuePatches, stopTrying } from "./pick-writes";
import { httpsTarget, plainHttpSkipReason } from "./plain-http-origin";
import { sql } from "./psql";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { expect, type Locator, type Page, test } from "./test";
import { asPlainHttpUser, asUser } from "./users";

test("a routed answer whose fetch fails reaches the server once and is listed as failed", async ({
  browser,
}) => {
  let posts = 0;
  const server = createServer((socket: Socket) => {
    socket.once("data", (chunk) => {
      if (chunk.toString("latin1").startsWith("POST /write ")) {
        posts += 1;
        socket.destroy();
        return;
      }
      socket.end(
        "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nConnection: close\r\nContent-Length: 13\r\n\r\n<p>a page</p>"
      );
    });
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await page.goto(`http://127.0.0.1:${(server.address() as AddressInfo).port}/`);
    const answers = await watchRoutedAnswers(page, "POST", "/write");
    const sent = await page.evaluate(() =>
      fetch("/write", { body: "x", method: "POST" }).then(
        () => "answered",
        () => "failed"
      )
    );
    expect(posts, "the server met the request once").toBe(1);
    expect(sent, "the page is told its request failed").toBe("failed");
    expect(answers).toEqual([expect.objectContaining({ code: "FETCH_FAILED", status: 0 })]);
  } finally {
    await context.close();
    server.close();
  }
});

const agent = {
  actor: { kind: "session" as const, id: "e2e-keyed-writes" },
  as: "agent" as const,
};

async function uploadedPercent(page: Page): Promise<number> {
  const shown = /Uploading… (\d+)%/u.exec((await pendingWrites(page).textContent()) ?? "");
  return shown === null ? 0 : Number(shown[1]);
}

async function eventsOf(issue: string, type: DispatchEvent["type"]): Promise<DispatchEvent[]> {
  return (await getIssueEvents(issue)).filter((event) => event.type === type);
}

async function statusEvents(issue: string, status: string): Promise<DispatchEvent[]> {
  return (await getIssueEvents(issue, {}, agent)).filter(
    (event) => event.type === "issue.updated" && event.payload.status === status
  );
}

function headerStatus(page: Page): Locator {
  return listTrigger(page.getByTestId("issue-header"), "Status");
}

async function queueBehindAHeldStatus(page: Page, issue: string, label: string): Promise<void> {
  await page.route(`**/api/v1/issues/${issue}`, (route) => {
    const request = route.request();
    if (request.method() === "PATCH" && request.postData()?.includes('"status"')) return;
    return route.fallback();
  });
  await page.bringToFront();
  await pickFromList(headerStatus(page), "Backlog");
  await expect(pendingWrites(page).getByRole("status")).toHaveText("Saving 1 change…");
  const editLabels = page.getByRole("button", { name: "Edit labels" });
  await editLabels.click();
  const labelSearch = page.getByRole("combobox", { name: "Search or create label" });
  await labelSearch.fill(label);
  await expect(page.getByRole("option", { name: `Create "${label}"` })).toBeVisible();
  await labelSearch.press("Enter");
  await editLabels.click();
  await expect(pendingWrites(page)).toContainText(`Labels of ${issue} — Waiting to send`);
}

test("a comment whose answer is lost lands once, under one key @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A comment once" });
  const path = `/api/v1/issues/${issue.key}/comments`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", path);
    const first = dropFirstAnswer(page, `**${path}`, "POST");
    const landed = replayed(page, "POST", path);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" }).last();
    await composer.getByLabel("Comment").fill("Said once");
    await composer.getByRole("button", { exact: true, name: "Send" }).click();

    expect(await first).toBe(201);
    const answer = await runClockUntil(page, landed);
    expect(answer.status()).toBe(201);
    expect(posts).toHaveLength(2);
    expect(posts[0]).toEqual({
      input: expect.objectContaining({ body: "Said once" }),
      key: expect.any(String),
    });
    expect(posts[1]).toEqual(posts[0]);
    await expect(composer.getByLabel("Comment")).toHaveValue("");
    await expect(page.getByText(/^Couldn't send/)).toHaveCount(0);
    await expect(page.locator(`[data-turn="comment:${(await answer.json()).id}"]`)).toHaveCount(1);
    expect(await eventsOf(issue.key, "comment.created")).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a Conversation page load and two real round trips to Dispatch - the attempt whose
test("a comment whose answer the browser cannot read is written once @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A comment the browser cannot read" });
  const path = `/api/v1/issues/${issue.key}/comments`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", path);
    const made = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === path
    );
    const landed = replayed(page, "POST", path);
    await cutFirstAnswerBody(page, "POST", path);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" }).last();
    await composer.getByLabel("Comment").fill("Read once");
    await composer.getByRole("button", { exact: true, name: "Send" }).click();

    expect((await made).status()).toBe(201);
    await runClockUntil(page, expect.poll(() => posts.length, { timeout: 15_000 }).toBe(2));
    const answer = await runClockUntil(page, landed);
    expect(answer.status()).toBe(201);
    expect(posts[0]).toEqual({
      input: expect.objectContaining({ body: "Read once" }),
      key: expect.any(String),
    });
    expect(posts[1]).toEqual(posts[0]);
    await expect(composer.getByLabel("Comment")).toHaveValue("");
    await expect(page.getByText(/^Couldn't send/)).toHaveCount(0);
    await expect(composer.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);
    await expect(page.locator(`[data-turn="comment:${(await answer.json()).id}"]`)).toHaveCount(1);
    expect(await eventsOf(issue.key, "comment.created")).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a Conversation page load with its header and composer, and the attempts two
test("a write whose key has expired stops and offers a new write @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A key that runs out" });
  const before = (await getIssue(issue.key)).status;
  const path = `/api/v1/issues/${issue.key}`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const attempts: string[] = [];
    page.on("request", (request) => {
      const { pathname } = new URL(request.url());
      const write = request.method() === "PATCH" || request.method() === "POST";
      if (write && pathname.startsWith(path)) attempts.push(pathname);
    });
    await outage(page, `**${path}`, "PATCH");
    await outage(page, `**${path}/comments`, "POST");
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    await pickFromList(headerStatus(page), "Todo");
    const composer = page.getByRole("form", { name: "Comment composer" }).last();
    await composer.getByLabel("Comment").fill("Older than its key");
    await composer.getByRole("button", { exact: true, name: "Send" }).click();
    const indicator = pendingWrites(page);
    await expect(indicator.getByRole("status")).toHaveText("Saving 1 change…");
    await expect.poll(() => attempts.length).toBeGreaterThanOrEqual(2);

    await page.clock.fastForward(IDEMPOTENCY_KEY_TTL_MS + 1_000);
    const spent = attempts.length;
    const expiredStatus = `Not confirmed: ${issue.key} set to todo — it may have been saved. ${expiredRetryNote("saved")}`;
    await runClockUntil(page, expect(indicator).toContainText(expiredStatus));

    await expect(indicator.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    await expect(indicator.getByRole("button", { exact: true, name: "Discard" })).toBeVisible();
    await expect(composer).toContainText(expiredRetryNote(SEND_KIND_WORDS.comment.made));
    await expect(composer.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    await expect(composer.getByRole("button", { name: "Discard draft" })).toBeVisible();
    const readClock = await page.evaluateHandle(() => {
      type Timer = { type: string; func: string | ((...args: unknown[]) => unknown) };
      type Clock = {
        _embedder: { performanceNow(): number };
        _timers: Map<number, Timer>;
        runFor(ticks: number): Promise<void>;
        _takeFirstTimer(tick: number): Timer | null;
        _callFirstTimer(tick: number): Promise<{ timerFound: boolean }>;
      };
      const clock = (Reflect.get(window, "__pwClock") as { controller?: Clock } | undefined)
        ?.controller;
      if (
        clock === undefined ||
        typeof clock._takeFirstTimer !== "function" ||
        typeof clock._callFirstTimer !== "function" ||
        typeof clock._embedder?.performanceNow !== "function"
      ) {
        throw new Error("the pinned Playwright clock exposes no timer diagnostics");
      }
      const pendingAnimationFrames = [...clock._timers.values()]
        .filter(({ type }) => type === "AnimationFrame")
        .map(({ func }) => String(func).slice(0, 240));
      const { runFor, _takeFirstTimer: takeFirst, _callFirstTimer: callFirst } = clock;
      const counts = new Map<
        string,
        { count: number; dispatchMilliseconds: number; milliseconds: number }
      >();
      let measuring = false;
      let capture: ((timer: Timer | null) => void) | undefined;
      let examined = 0;
      clock.runFor = async (ticks) => {
        measuring = ticks === 60_000;
        if (measuring) examined = 0;
        try {
          await runFor.call(clock, ticks);
        } finally {
          measuring = false;
        }
      };
      clock._takeFirstTimer = (tick) => {
        const timer = takeFirst.call(clock, tick);
        capture?.(timer);
        return timer;
      };
      clock._callFirstTimer = async (tick) => {
        if (!measuring) return callFirst.call(clock, tick);
        examined += 1;
        const previous = capture;
        const observed: { timer?: Timer | null } = {};
        const begin = clock._embedder.performanceNow();
        capture = (timer) => {
          observed.timer = timer;
        };
        let completion: Promise<{ timerFound: boolean }>;
        try {
          // Playwright takes the timer synchronously, then yields a native task after calling it.
          completion = callFirst.call(clock, tick);
        } finally {
          capture = previous;
        }
        const dispatchMilliseconds = clock._embedder.performanceNow() - begin;
        const result = await completion;
        const { timer } = observed;
        if (timer === undefined || result.timerFound !== (timer !== null)) {
          throw new Error("the Playwright clock ran an unobserved timer");
        }
        if (timer !== null) {
          const elapsed = clock._embedder.performanceNow() - begin;
          const name = typeof timer.func === "function" ? timer.func.name : "(string)";
          const key = `${timer.type}/${name || "(anonymous)"}`;
          const prior = counts.get(key) ?? { count: 0, dispatchMilliseconds: 0, milliseconds: 0 };
          prior.count += 1;
          prior.dispatchMilliseconds += dispatchMilliseconds;
          prior.milliseconds += elapsed;
          counts.set(key, prior);
        }
        return result;
      };
      return () => {
        clock.runFor = runFor;
        clock._takeFirstTimer = takeFirst;
        clock._callFirstTimer = callFirst;
        if (examined === 0) throw new Error("the changed clock did not examine timers");
        return { callbacks: [...counts], pendingAnimationFrames };
      };
    });
    await indicator.getByText(expiredStatus, { exact: true }).click();
    await expect(indicator.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    await expect(composer.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    expect(attempts).toHaveLength(spent);
    const clockStarted = performance.now();
    await page.clock.runFor(60_000);
    const clockMs = performance.now() - clockStarted;
    const callbackProfile = await readClock.evaluate((take) => take());
    await readClock.dispose();
    test.info().annotations.push({
      type: "post-expiry clock callbacks",
      description: JSON.stringify({ clockMs, ...callbackProfile }),
    });
    expect(attempts).toHaveLength(spent);
    expect((await getIssue(issue.key)).status).toBe(before);
    expect(await statusEvents(issue.key, "todo")).toEqual([]);
    expect(await eventsOf(issue.key, "comment.created")).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a status change whose answer is lost survives a reload, lands once, and the pending-writes indicator shows and clears @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A status once" });
  const path = `/api/v1/issues/${issue.key}`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const patches = watchWrites(page, "PATCH", path);
    const prompts: string[] = [];
    page.on("dialog", (dialog) => {
      prompts.push(dialog.type());
      void dialog.accept();
    });
    const reloaded = Promise.withResolvers<void>();
    const reached = dropFirstAnswer(page, `**${path}`, "PATCH", reloaded.promise);
    const resumed = replayed(page, "PATCH", path);
    await page.goto(`/issues/${issue.key}`);
    await pickFromList(headerStatus(page), "Todo");
    expect(await reached).toBe(200);
    const indicator = pendingWrites(page);
    await expect(indicator.getByRole("status")).toHaveText("Saving 1 change…");

    await page.reload();
    reloaded.resolve();
    expect((await resumed).status()).toBe(200);
    expect(prompts).toEqual(["beforeunload"]);
    expect(patches).toHaveLength(2);
    expect(patches[0]).toEqual({ input: { status: "todo" }, key: expect.any(String) });
    expect(patches[1]).toEqual(patches[0]);
    await expect(indicator).toHaveCount(0);
    await expect(headerStatus(page)).toHaveAccessibleName("Status Todo");
    expect(await getIssue(issue.key)).toMatchObject({ status: "todo" });
    expect(await statusEvents(issue.key, "todo")).toHaveLength(1);
    await expect.poll(() => keptWrites(page)).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the store waits a second between attempts (`Retry-After: 1`) on the page's clock,
test("a late write that lands by itself while its Stop trying holds the focus leaves the focus on the body and scrolls nothing", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A late status that lands by itself" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const busy = await refuseIssuePatches(page, issue.key);
    const stop = stopTrying(page, `${issue.key} set to Todo`);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}`);
    const status = headerStatus(page);
    await pickFromList(status, "Todo");
    await expect
      .poll(() => busy.refused.length, "the store tried the status change")
      .toBeGreaterThan(0);
    await page.clock.fastForward(SEND_DEADLINE_MS + 1);
    await expect(
      stop,
      "the shell offers Stop trying once the write is past its deadline"
    ).toBeVisible();
    await status.focus();
    await stop.focus();
    await expect(stop).toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    busy.admit();
    await expect(pendingWrites(page)).toHaveCount(0);
    expect(await getIssue(issue.key)).toMatchObject({ status: "todo" });
    await expectStillOnBody(page, offsets, before, "the write landed");
  } finally {
    await alice.close();
  }
});

test("an ask answer whose answer is lost lands once, under one key @webkit", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "An answer once" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    agent
  );
  const path = `/api/v1/asks/${ask.id}/answer`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", path);
    const first = dropFirstAnswer(page, `**${path}`, "POST");
    const landed = replayed(page, "POST", path);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${ask.id}`);
    await card.getByRole("radio", { name: "Ship" }).check();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();

    expect(await first).toBe(200);
    expect((await runClockUntil(page, landed)).status()).toBe(200);
    expect(posts).toHaveLength(2);
    expect(posts[0]).toEqual({
      input: expect.objectContaining({ selected: ["Ship"] }),
      key: expect.any(String),
    });
    expect(posts[1]).toEqual(posts[0]);
    await expect(card).toContainText(/Answered by alice/);
    expect(await getAsk(ask.id)).toMatchObject({ ask: { state: "answered" } });
    expect(await eventsOf(issue.key, "ask.answered")).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two page loads - the Conversation the answer is pressed on and the Settings page the
test("an answer whose request reached Dispatch before a reload says it may have been saved, not that it was not sent, and its Retry under the first key lands it once", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "An answer through a reload" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    agent
  );
  const path = `/api/v1/asks/${ask.id}/answer`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const wire: { fate: "blocked" | "reached" | "retried"; key: string | undefined }[] = [];
    let retrying = false;
    const reached = Promise.withResolvers<number>();
    await page.route(`**${path}`, async (route) => {
      const request = route.request();
      if (request.method() !== "POST") return route.fallback();
      const key = request.headers()["idempotency-key"];
      if (retrying) {
        wire.push({ fate: "retried", key });
        return route.fallback();
      }
      if (wire.length > 0) {
        wire.push({ fate: "blocked", key });
        return route.abort("internetdisconnected");
      }
      wire.push({ fate: "reached", key });
      reached.resolve((await route.fetch()).status());
      return route.abort("failed");
    });
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${ask.id}`);
    await card.getByRole("radio", { name: "Ship" }).check();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    expect(await reached.promise).toBe(200);

    await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
    await expect
      .poll(() => wire.filter(({ fate }) => fate === "blocked").length)
      .toBeGreaterThanOrEqual(1);
    await page.getByRole("link", { exact: true, name: "Settings" }).click();
    const settings = page.getByRole("heading", { level: 1, name: "Settings" });
    await expect(settings).toBeVisible();
    const indicator = pendingWrites(page);
    await expect(indicator.getByRole("status")).toHaveText(
      "Dispatch has not confirmed 1 change — still trying"
    );
    await expect(indicator).toContainText("Answer to “Ship it?”");
    const kept = await keptAges(page);
    expect(kept).toEqual([{ age: expect.any(Number), status: "late" }]);
    expect(kept[0]?.age).toBeGreaterThan(KEPT_SEND_RESUME_MS);

    await page.reload();
    await expect(settings).toBeVisible();
    await expect(indicator).toContainText(
      "Not confirmed: Answer to “Ship it?” — it may have been saved."
    );
    await expect(page.locator("body")).not.toContainText(/Not sent|Not saved/);

    const beforeRetry = wire.length;
    const landed = replayed(page, "POST", path);
    retrying = true;
    await indicator.getByRole("button", { exact: true, name: "Retry" }).click();
    expect((await landed).status()).toBe(200);
    await expect(indicator).toHaveCount(0);
    await expect.poll(() => keptWrites(page)).toBe(0);

    const key = wire[0]?.key;
    expect(key).toEqual(expect.any(String));
    const blocked = wire.slice(1, beforeRetry);
    expect(blocked.length).toBeGreaterThanOrEqual(1);
    expect(wire).toEqual([
      { fate: "reached", key },
      ...blocked.map(() => ({ fate: "blocked", key })),
      { fate: "retried", key },
    ]);
    expect(await getAsk(ask.id)).toMatchObject({ ask: { state: "answered" } });
    expect(await eventsOf(issue.key, "ask.answered")).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

for (const way of ["its Retry", "a reload"] as const) {
  // SLOW(>=2s): an issue page load with its document, a second one in the reload's row, and between
  // them a real edit of the document, which Dispatch must have saved before the review goes again.
  test(`an Approve that never reached Dispatch, sent again by ${way} once a newer version was saved, approves nothing and says so until a later review is recorded`, async ({
    browser,
  }) => {
    await createProject({ key: "KW", name: "Keyed writes" });
    const issue = await createIssue({ project: "KW", spec: "The plan.\n", title: "A new version" });
    const spec = issue.primary_artifact_id;
    await requestApproval(spec, {}, agent);
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      page.on("dialog", (dialog) => void dialog.accept());
      const network = await outage(page, `**/api/v1/artifacts/${spec}/**reviews`, "POST");
      await page.clock.install();
      await page.goto(`/issues/${issue.key}`);
      const title = page.getByTestId("issue-header");
      const approve = title.getByRole("button", { exact: true, name: "Approve" });
      await approve.click();
      await expect(pendingWrites(page)).toBeVisible();
      if (way === "its Retry") {
        await page.clock.fastForward(SEND_DEADLINE_MS);
        await stopTrying(page, "Approval on spec.md").click();
        await expect(title).toContainText("Dispatch has not confirmed your review");
      }

      await editArtifact(spec, { ops: [{ find: "plan", op: "replace", with: "second plan" }] });
      await expect.poll(() => latestVersion(spec)).toBe(2);
      const refused = page.waitForResponse(
        (response) => response.request().method() === "POST" && response.url().endsWith("/reviews")
      );
      if (way === "its Retry") {
        network.end();
        await title.getByRole("button", { exact: true, name: "Retry" }).click();
      } else {
        await page.reload();
        network.end();
      }
      const answer = await refused;
      const reread = page.waitForResponse(
        (response) =>
          response.request().method() === "GET" &&
          new URL(response.url()).pathname === `/api/v1/issues/${issue.key}`
      );
      expect(answer.url()).toContain(`/artifacts/${spec}/versions/1/reviews`);
      expect(answer.status()).toBe(409);
      await expect(title.getByRole("alert")).toHaveText(
        "Nothing was recorded, because a newer version of spec.md was saved. Read it, then review again."
      );
      await expect(pendingWrites(page)).toContainText(
        "Not saved because a newer version of the document was saved: Approval on spec.md"
      );
      expect((await getArtifact(spec)).approval).toMatchObject({
        latest_version: 2,
        state: "awaiting",
      });

      await (await reread).finished();
      await approve.click();
      await expect
        .poll(async () => (await getArtifact(spec)).approval)
        .toMatchObject({ state: "approved", version: 2 });
      await expect(pendingWrites(page)).toHaveCount(0);
      await expect(title.getByRole("alert")).toHaveCount(0);
    } finally {
      await alice.close();
    }
  });
}

const REVIEW_REASON = "Name the rollback step.";

for (const { label, press, recorded, refusal, stopped } of [
  {
    label: "Approval of spec.md",
    press: "Approve",
    recorded: "approved",
    refusal: "Nothing was approved: a document of this request changed after it was drawn here.",
    stopped: "Dispatch has not confirmed your approval",
  },
  {
    label: "Answer to",
    press: "Send request for changes",
    recorded: "changes_requested",
    refusal: "Your answer was not saved, because the question changed.",
    stopped: "Dispatch has not confirmed your answer",
  },
] as const) {
  for (const way of ["its Retry", "a reload"] as const) {
    // SLOW(>=2s): an Inbox load with its card, a second one in the reload's row, and between them
    // a real edit of the document, which Dispatch must have saved before the answer goes again.
    test(`${press} on the Inbox card that never reached Dispatch, sent again by ${way} once a newer version was saved, records nothing for the old version`, async ({
      browser,
    }) => {
      await createProject({ key: "KW", name: "Keyed writes" });
      const issue = await createIssue({
        project: "KW",
        spec: "The plan.\n",
        title: "A new version",
      });
      const spec = issue.primary_artifact_id;
      const { ask } = withOpenedAsk(await requestApproval(spec, {}, agent));
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        page.on("dialog", (dialog) => void dialog.accept());
        await page.setViewportSize({ height: 900, width: 1440 });
        const path = `/api/v1/asks/${ask.id}/answer`;
        const network = await outage(page, `**${path}`, "POST");
        await page.clock.install();
        await page.goto("/");
        const card = await askControls(page, ask.id);
        await expect(card.getByRole("combobox", { name: "Version 1" })).toBeVisible();
        if (press !== "Approve") {
          await card.getByRole("button", { exact: true, name: "Request changes" }).click();
          await card
            .getByRole("textbox", { exact: true, name: "Reason (required)" })
            .fill(REVIEW_REASON);
        }
        await card.getByRole("button", { exact: true, name: press }).click();
        await expect(pendingWrites(page)).toBeVisible();
        if (way === "its Retry") {
          await page.clock.fastForward(SEND_DEADLINE_MS);
          await stopTrying(page, label).click();
          await expect(card).toContainText(stopped);
        }

        await editArtifact(spec, { ops: [{ find: "plan", op: "replace", with: "second plan" }] });
        await expect
          .poll(async () =>
            (await getAsk(ask.id)).ask.approval?.documents?.map(({ version }) => version)
          )
          .toEqual([2]);
        const refused = page.waitForResponse(
          (response) =>
            response.request().method() === "POST" && new URL(response.url()).pathname === path
        );
        if (way === "its Retry") {
          network.end();
          await card.getByRole("button", { exact: true, name: "Retry" }).click();
        } else {
          await page.reload();
          network.end();
        }
        const answer = await refused;
        expect(answer.status()).toBe(409);
        expect(await answer.json()).toMatchObject({ code: "ASK_EDITED" });
        if (way === "its Retry") await expect(card).toContainText(refusal);
        else await expect(pendingWrites(page)).toContainText(`Not saved: ${label}`);
        await expect(card.getByRole("combobox", { name: "Version 2" })).toBeVisible();
        expect((await getArtifact(spec)).approval).toMatchObject({
          latest_version: 2,
          state: "awaiting",
        });
        expect((await getAsk(ask.id)).ask.state).toBe("open");

        await card.getByRole("button", { exact: true, name: press }).click();
        await expect
          .poll(async () => (await getArtifact(spec)).approval)
          .toMatchObject({ state: recorded, version: 2 });
      } finally {
        await alice.close();
      }
    });
  }
}

async function twoAsks(
  kind: "answer" | "approval"
): Promise<{ ids: [string, string]; press: (page: Page) => Promise<void> }> {
  await createProject({ default_assignee: "alice", key: "KW", name: "Keyed writes" });
  if (kind === "answer") {
    const issue = await createIssue({ project: "KW", title: "Two answers through a reload" });
    const asked = async (question: string) =>
      (
        await createAsk(
          issue.key,
          { options: [{ label: "Ship" }, { label: "Hold" }], question },
          agent
        )
      ).id;
    const ids: [string, string] = [await asked("Ship the first?"), await asked("Ship the second?")];
    return {
      ids,
      press: async (page) => {
        await page.goto(`/issues/${issue.key}/conversation`);
        for (const id of ids) {
          const card = page.getByRole("region", { name: "Conversation" }).getByTestId(`ask-${id}`);
          await card.getByRole("radio", { name: "Ship" }).check();
          await card.getByRole("button", { exact: true, name: "Answer" }).click();
        }
      },
    };
  }
  const asked = async (title: string) => {
    const spec = `# ${title}\n\nThe ledger moves to the mirror clock.\n`;
    const issue = await createIssue({ assignee: "alice", force: true, project: "KW", spec, title });
    const requested = await requestApproval(
      issue.primary_artifact_id,
      { summary: "Ready." },
      agent
    );
    return withOpenedAsk(requested).ask.id;
  };
  const ids: [string, string] = [await asked("Ledger"), await asked("Mirror")];
  return {
    ids,
    press: async (page) => {
      await page.setViewportSize({ height: 900, width: 1280 });
      await page.goto("/");
      for (const id of ids) {
        await selectRow(page, id);
        const approve = inboxPane(page)
          .locator(`[data-ask-card="${id}"]`)
          .getByRole("button", { exact: true, name: "Approve" });
        await expect(approve).not.toHaveAttribute("aria-disabled", "true");
        await approve.click();
      }
    },
  };
}

function keptAsks(page: Page, ids: readonly string[]): Promise<string[]> {
  return page.evaluate(
    (asked) =>
      asked.filter((id) =>
        Object.entries(window.sessionStorage).some(
          ([name, kept]) => name.startsWith("dispatch.write:") && kept.includes(id)
        )
      ),
    ids
  );
}

for (const kind of ["answer", "approval"] as const) {
  for (const control of ["Retry", "Discard"] as const) {
    // SLOW(>=2s): two writes kept through a reload, and a wait past the second press
    // If this test fails because it is brittle, delete it.
    test(`Enter twice on the ${control} of one of two ${kind}s cut by a reload reaches no other ${kind}`, async ({
      browser,
    }) => {
      const { ids, press } = await twoAsks(kind);
      const [chosen, untouched] = ids;
      const states = async () => ({
        [chosen]: (await getAsk(chosen)).ask.state,
        [untouched]: (await getAsk(untouched)).ask.state,
      });
      const chosenAlone = {
        [chosen]: control === "Retry" ? "answered" : "open",
        [untouched]: "open",
      };
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        page.on("dialog", (dialog) => void dialog.accept());
        let blocked = true;
        await page.route("**/api/v1/asks/*/answer", async (route) => {
          if (blocked && route.request().method() === "POST") {
            return route.abort("internetdisconnected");
          }
          return route.fallback();
        });
        await page.clock.install();
        await press(page);
        await expect.poll(() => keptWrites(page)).toBe(2);
        await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
        await page.getByRole("link", { exact: true, name: "Settings" }).click();
        const settings = page.getByRole("heading", { level: 1, name: "Settings" });
        await expect(settings).toBeVisible();
        await page.reload();
        await expect(settings).toBeVisible();

        const rows = pendingWrites(page).locator("[data-pending-write]");
        await expect(rows).toHaveCount(2);
        await expect(rows.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(2);
        expect(await keptAsks(page, ids)).toEqual(ids);
        const first = await rows.first().getAttribute("data-pending-write");
        blocked = false;
        await rows.first().getByRole("button", { exact: true, name: control }).focus();
        await page.keyboard.press("Enter");
        await page.waitForTimeout(150);
        await page.keyboard.press("Enter");
        await expect.poll(states).toMatchObject({ [chosen]: chosenAlone[chosen] });
        await page.waitForTimeout(1_500);
        expect(await states(), `the second Enter reached the other ${kind}`).toEqual(chosenAlone);
        expect(await keptAsks(page, ids), `the untouched ${kind} still waits`).toEqual([untouched]);
        await expect(rows).toHaveCount(1);
        await expect(rows).not.toHaveAttribute("data-pending-write", first ?? "");
        await expect(rows.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
      } finally {
        await alice.close();
      }
    });
  }
}

// SLOW(>=2s): The first attempt waits inside Dispatch on a Postgres row lock, which is real time
test("a repeat while the first is still running is answered 409 KEY_IN_FLIGHT, and the page asks again until it lands once", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "In flight" });
  const path = `/api/v1/issues/${issue.key}/comments`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", path);
    const answers = await watchRoutedAnswers(page, "POST", path);
    await page.goto(`/issues/${issue.key}/conversation`);

    const composer = page.getByRole("form", { name: "Comment composer" }).last();
    await composer.getByLabel("Comment").fill("Through a busy key");
    const holding = sql(
      "begin",
      `select 1 from issues where key = '${issue.key}' for update`,
      "select pg_sleep(3)",
      "commit"
    );
    await expect
      .poll(() =>
        sql(
          "select count(*) from pg_stat_activity where state = 'active' and query like 'select pg_sleep(3)%'"
        )
      )
      .toBe("1");
    let first = true;
    const firstAnswer = Promise.withResolvers<number>();
    await page.route(`**${path}`, async (route) => {
      if (route.request().method() !== "POST" || !first) return route.fallback();
      first = false;
      void route.fetch().then((response) => firstAnswer.resolve(response.status()));
      return route.abort("failed");
    });
    const landed = replayed(page, "POST", path);
    await composer.getByRole("button", { exact: true, name: "Send" }).click();

    await holding;
    expect(await firstAnswer.promise).toBe(201);
    expect((await landed).status()).toBe(201);
    await expect
      .poll(() => answers)
      .toContainEqual({
        code: "KEY_IN_FLIGHT",
        key: posts[0]?.key,
        replayed: undefined,
        retryAfter: "1",
        status: 409,
      });
    const key = posts[0]?.key;
    expect(key).toEqual(expect.any(String));
    expect(posts.every((post) => post.key === key)).toBe(true);
    await expect(composer.getByLabel("Comment")).toHaveValue("");
    expect(await eventsOf(issue.key, "comment.created")).toHaveLength(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Dispatch's own delay is real time on the server (`writes/_test/slow`); only the
test("a comment Dispatch takes 20 s to make lands once from the page, every repeat waiting on the first @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A slow comment" });
  const path = `/api/v1/issues/${issue.key}/comments`;
  const alice = await asUser(browser, "alice");
  try {
    await slowWrites("POST", path, 4_000);
    const page = await alice.newPage();
    const posts = watchWrites(page, "POST", path);
    const answers = watchAnswers(page, "POST", path);
    const landed = replayed(page, "POST", path);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" }).last();
    await composer.getByLabel("Comment").fill("Slow on the server");
    const pressed = Date.now();
    await composer.getByRole("button", { exact: true, name: "Send" }).click();

    await expect.poll(() => posts.length).toBe(1);
    await page.clock.fastForward(15_500);
    const answer = await landed;
    expect(answer.status()).toBe(201);
    expect(Date.now() - pressed).toBeGreaterThanOrEqual(3_500);
    await expect
      .poll(() => answers)
      .toContainEqual({
        code: "KEY_IN_FLIGHT",
        key: posts[0]?.key,
        replayed: undefined,
        retryAfter: "1",
        status: 409,
      });
    expect(answers.every(({ code, status }) => status === 201 || code === "KEY_IN_FLIGHT")).toBe(
      true
    );
    expect(posts.length).toBeGreaterThanOrEqual(2);
    const key = posts[0]?.key;
    expect(key).toEqual(expect.any(String));
    expect(posts.every((post) => post.key === key)).toBe(true);
    await expect(composer.getByLabel("Comment")).toHaveValue("");
    await expect(page.getByText(/^Couldn't send/)).toHaveCount(0);
    await expect(page.locator(`[data-turn="comment:${(await answer.json()).id}"]`)).toHaveCount(1);
    expect(await eventsOf(issue.key, "comment.created")).toHaveLength(1);
  } finally {
    await slowWrites("POST", path, 0);
    await alice.close();
  }
});

// SLOW(>=2s): The upload must really keep moving while the page's clock crosses
test("an upload throttled to take 30 s is one attempt and lands once", async ({
  browser,
  browserName,
}) => {
  test.skip(browserName !== "chromium", "only Chromium's DevTools protocol paces a page's upload");
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A slow upload" });
  const path = `/api/v1/issues/${issue.key}/artifacts`;
  const bytes = 1024 * 1024;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const keys: (string | undefined)[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && new URL(request.url()).pathname === path) {
        keys.push(request.headers()["idempotency-key"]);
      }
    });
    const answers = watchAnswers(page, "POST", path);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Artifacts" }).click();
    await page.getByLabel("Upload artifact").setInputFiles({
      buffer: Buffer.alloc(bytes, 7),
      mimeType: "application/octet-stream",
      name: "slow-link.bin",
    });
    const throttle = await alice.newCDPSession(page);
    await throttle.send("Network.emulateNetworkConditions", {
      downloadThroughput: -1,
      latency: 0,
      offline: false,
      uploadThroughput: Math.floor(bytes / 4),
    });
    const created = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === path &&
        response.status() === 201
    );
    const pressed = Date.now();
    const pageStarted = await page.evaluate(() => Date.now());
    await page.getByRole("button", { exact: true, name: "Upload" }).click();
    await expect(pendingWrites(page)).toContainText("Uploading…");
    for (const gone of [25, 60]) {
      await expect.poll(() => uploadedPercent(page)).toBeGreaterThanOrEqual(gone);
      await page.clock.fastForward(14_000);
    }
    await created;
    expect(Date.now() - pressed).toBeGreaterThanOrEqual(3_500);
    expect((await page.evaluate(() => Date.now())) - pageStarted).toBeGreaterThanOrEqual(28_000);
    await throttle.send("Network.emulateNetworkConditions", {
      downloadThroughput: -1,
      latency: 0,
      offline: false,
      uploadThroughput: -1,
    });

    expect(keys).toEqual([expect.any(String)]);
    await expect.poll(() => answers).toEqual([expect.objectContaining({ status: 201 })]);
    await expect(page.getByTestId("artifact-slow-link-bin")).toContainText("1 version");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): The 20 MB body is the point - a smaller one fits in the socket buffers and
test("a 20 MB upload repeated while its first request runs is answered 409 KEY_IN_FLIGHT, never a failed connection, and lands once @webkit @firefox", async ({
  browser,
  browserName,
}) => {
  test.setTimeout(60_000);
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A repeated upload" });
  const path = `/api/v1/issues/${issue.key}/artifacts`;
  const bytes = 20 * 1024 * 1024;
  const upload = test.info().outputPath("in-flight.bin");
  const alice = await asUser(browser, "alice");
  try {
    await slowWrites("POST", path, 5_000);
    const page = await alice.newPage();
    const attempts = await recordUploadAttempts(page, path);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Artifacts" }).click();
    await writeFile(upload, Buffer.alloc(bytes, 7));
    await page.getByLabel("Upload artifact").setInputFiles(upload);
    if (browserName === "chromium") {
      const throttle = await alice.newCDPSession(page);
      await throttle.send("Network.emulateNetworkConditions", {
        downloadThroughput: -1,
        latency: 0,
        offline: false,
        uploadThroughput: Math.floor(bytes / 2),
      });
    }
    await page.getByRole("button", { exact: true, name: "Upload" }).click();
    await expect(pendingWrites(page)).toContainText("Uploading… 100%");
    await page.clock.fastForward(15_500);
    await expect
      .poll(
        async () => {
          const sofar = await attempts();
          if (sofar.at(-1)?.ended !== undefined) await page.clock.runFor(1_200);
          return sofar.at(-1);
        },
        { intervals: [100, 100, 200, 500], timeout: 40_000 }
      )
      .toMatchObject({ ended: "load", status: 201 });

    const [first, ...repeats] = await attempts();
    expect(["abort", "error"]).toContain(first?.ended);
    expect(first?.status).toBeUndefined();
    expect(repeats.map(({ ended }) => ended)).toEqual(repeats.map(() => "load"));
    const waits = repeats.slice(0, -1);
    expect(waits.length).toBeGreaterThanOrEqual(1);
    for (const wait of waits) {
      expect(wait).toMatchObject({ code: "KEY_IN_FLIGHT", status: 409 });
    }
    const key = first?.key;
    expect(key).toEqual(expect.any(String));
    expect(repeats.every((repeat) => repeat.key === key)).toBe(true);
    await expect(page.getByTestId("artifact-in-flight-bin")).toContainText("1 version");
    expect(
      await sql(
        `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = '${issue.key}' and a.name = 'in-flight.bin'`
      )
    ).toBe("1");
  } finally {
    await slowWrites("POST", path, 0);
    await alice.close();
    await rm(upload, { force: true });
  }
});

// SLOW(>=2s): the kept file is only observable across real reloads, so the row pays three loads
test("a retried upload survives a reload with its file @webkit @firefox", async ({ browser }) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A retried upload" });
  const path = `/api/v1/issues/${issue.key}/artifacts`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    await page.addInitScript(() => {
      let held = 0;
      Object.defineProperty(window, "keptFilesOpensHeld", { get: () => held });
      const open = IDBFactory.prototype.open;
      IDBFactory.prototype.open = function delayed(name: string, version?: number) {
        const request = open.call(this, name, version);
        if (name !== "dispatch-kept-files") return request;
        let onsuccess: IDBRequest["onsuccess"] = null;
        Object.defineProperty(request, "onsuccess", {
          configurable: true,
          get: () => onsuccess,
          set: (handler: IDBRequest["onsuccess"]) => {
            onsuccess = handler;
          },
        });
        request.addEventListener("success", (event) => {
          setTimeout(() => {
            if (onsuccess === null) return;
            held += 1;
            onsuccess.call(request, event);
          }, 1_000);
        });
        return request;
      };
    });
    const opensHeld = async (): Promise<number> =>
      await page.evaluate(() => Number(Reflect.get(window, "keptFilesOpensHeld") ?? -1));
    const keys: (string | undefined)[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && new URL(request.url()).pathname === path) {
        keys.push(request.headers()["idempotency-key"]);
      }
    });
    let answers: "hold" | "refuse" | "through" = "hold";
    await page.route(`**${path}`, async (route) => {
      if (route.request().method() !== "POST" || answers === "through") return route.fallback();
      if (answers === "hold") return;
      await route.fulfill({
        headers: { "Idempotency-Key": keys.at(-1) ?? "" },
        json: { code: "ARTIFACT_INPUT", error: "invalid multipart body: unexpected EOF" },
        status: 400,
      });
    });
    const openArtifacts = async () => {
      await page.getByRole("tab", { name: "Artifacts" }).click();
    };
    await page.goto(`/issues/${issue.key}`);
    await openArtifacts();
    await page.getByLabel("Upload artifact").setInputFiles({
      buffer: Buffer.from("kept through a retry\n"),
      mimeType: "application/octet-stream",
      name: "once.bin",
    });
    await page.getByRole("button", { exact: true, name: "Upload" }).click();
    const indicator = pendingWrites(page);
    await expect(indicator.getByRole("status")).toHaveText("Saving 1 change…");
    await expect.poll(() => keys.length, { intervals: [50] }).toBe(1);

    answers = "refuse";
    await page.reload();
    await expect(indicator).toContainText("Not saved: Upload of once.bin");
    await expect.poll(() => keys.length).toBe(2);
    const refused = keys[1];
    expect(refused).toEqual(expect.any(String));

    answers = "hold";
    await indicator.getByRole("button", { exact: true, name: "Retry" }).click();
    await expect.poll(() => keys.length, { intervals: [50] }).toBe(3);
    expect(keys[2]).toEqual(expect.any(String));
    expect(keys[2]).not.toBe(refused);

    answers = "through";
    await page.reload();
    await openArtifacts();
    await expect(page.getByTestId("artifact-once-bin")).toContainText("1 version", {
      timeout: 10_000,
    });
    await expect(indicator).toHaveCount(0);
    await expect.poll(() => keptWrites(page)).toBe(0);
    expect(keys.length).toBeGreaterThanOrEqual(4);
    expect(keys.slice(3).every((key) => key === keys[2])).toBe(true);
    expect(
      await sql(
        `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = '${issue.key}' and a.name = 'once.bin'`
      )
    ).toBe("1");
    expect(await opensHeld()).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Two tabs are the property - the discard has to reach the tab that did not sign out
test("a sign-out confirmed with a write queued behind a held one sends nothing after the confirm, in either tab", async ({
  browser,
}, testInfo) => {
  test.skip(
    testInfo.project.name.startsWith("chromium-plain-http") && httpsTarget,
    plainHttpSkipReason
  );
  await createProject({ key: "KW", name: "Keyed writes" });
  const issues = [
    await createIssue({ project: "KW", title: "Tab one's change" }),
    await createIssue({ project: "KW", title: "Tab two's change" }),
  ];
  const before = await Promise.all(issues.map((issue) => getIssue(issue.key)));
  const alice = testInfo.project.name.startsWith("chromium-plain-http")
    ? await asPlainHttpUser(browser, "alice")
    : await asUser(browser, "alice");
  try {
    let confirmedAt: number | undefined;
    const writes: { at: number; body: string }[] = [];
    const tabs: Page[] = [];
    for (const issue of issues) {
      const page = await alice.newPage();
      const path = `/api/v1/issues/${issue.key}`;
      page.on("dialog", (dialog) => {
        if (dialog.type() === "confirm") confirmedAt ??= Date.now();
        void dialog.accept();
      });
      page.on("request", (request) => {
        if (request.method() === "PATCH" && new URL(request.url()).pathname === path) {
          writes.push({ at: Date.now(), body: request.postData() ?? "" });
        }
      });
      await page.clock.install();
      await page.goto(`/issues/${issue.key}`);
      await expect(page.getByRole("button", { name: "Edit labels" })).toBeVisible();
      tabs.push(page);
    }
    for (const [index, page] of tabs.entries()) {
      await queueBehindAHeldStatus(page, issues[index]?.key ?? "", `discarded-${index + 1}`);
    }
    expect(writes.filter(({ body }) => body.includes('"labels"'))).toEqual([]);

    const [signingOut] = tabs;
    if (signingOut === undefined) throw new Error("no tab was opened");
    await signingOut.bringToFront();
    await signingOut.getByRole("button", { name: "Sign out" }).click();
    await expect(signingOut.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    expect(confirmedAt).toEqual(expect.any(Number));
    for (const page of tabs) {
      await expect(pendingWrites(page)).toHaveCount(0);
      await expect.poll(() => keptWrites(page)).toBe(0);
    }
    for (const page of tabs) await page.clock.runFor(30_000);

    expect(writes.filter(({ at }) => at >= (confirmedAt ?? 0))).toEqual([]);
    const after = await Promise.all(issues.map((issue) => getIssue(issue.key, agent)));
    expect(after.map(({ labels, status }) => ({ labels, status }))).toEqual(
      before.map(({ labels, status }) => ({ labels, status }))
    );
  } finally {
    await alice.close();
  }
});

for (const landed of [false, true]) {
  test(`a sign-out ${landed ? "that landed" : "that never reached Dispatch"}, its tab closed before the answer, ${landed ? "discards" : "lets go on"} the write another tab held for it`, async ({
    browser,
  }, testInfo) => {
    test.skip(
      testInfo.project.name.startsWith("chromium-plain-http") && httpsTarget,
      plainHttpSkipReason
    );
    await createProject({ key: "KW", name: "Keyed writes" });
    const issue = await createIssue({ project: "KW", title: "Held for a sign-out" });
    const before = await getIssue(issue.key);
    const path = `/api/v1/issues/${issue.key}`;
    const alice = testInfo.project.name.startsWith("chromium-plain-http")
      ? await asPlainHttpUser(browser, "alice")
      : await asUser(browser, "alice");
    const held: Socket[] = [];
    const silent = createServer((socket) => held.push(socket));
    await new Promise<void>((resolve) => silent.listen(0, "127.0.0.1", resolve));
    const { port } = silent.address() as AddressInfo;
    try {
      const holding = await alice.newPage();
      const writes: number[] = [];
      holding.on("request", (request) => {
        if (request.method() === "PATCH" && new URL(request.url()).pathname === path) {
          writes.push(Date.now());
        }
      });
      const network = await outage(holding, `**${path}`, "PATCH");
      await holding.clock.install();
      await holding.goto(`/issues/${issue.key}`);
      const signingOut = await alice.newPage();
      signingOut.on("dialog", (dialog) => void dialog.accept());
      const sent = Promise.withResolvers<void>();
      await signingOut.route("**/auth/logout", async (route) => {
        sent.resolve();
        await route.continue({ url: `http://127.0.0.1:${port}/auth/logout` });
      });
      await signingOut.goto("/");

      await holding.bringToFront();
      await pickFromList(headerStatus(holding), "Backlog");
      await expect(pendingWrites(holding).getByRole("status")).toHaveText("Saving 1 change…");
      await signingOut.bringToFront();
      await signingOut.getByRole("button", { name: "Sign out" }).click();
      await sent.promise;
      await expect(pendingWrites(holding)).toContainText("Waiting for a sign-out in another tab");
      if (landed) {
        const ended = await fetch(new URL("/auth/logout", baseUrl), {
          headers: await userHeaders("alice"),
          method: "POST",
        });
        expect(ended.status).toBe(200);
      }
      network.end();
      const closed = Date.now();
      await signingOut.close();

      if (landed) {
        await runClockUntil(
          holding,
          expect(pendingWrites(holding)).toHaveCount(0, { timeout: 30_000 }),
          1_000
        );
        await expect.poll(() => keptWrites(holding)).toBe(0);
        await holding.clock.runFor(30_000);
        expect(writes.filter((at) => at >= closed)).toEqual([]);
        expect((await getIssue(issue.key, agent)).status).toBe(before.status);
        expect(await statusEvents(issue.key, "backlog")).toEqual([]);
      } else {
        await runClockUntil(
          holding,
          expect
            .poll(async () => (await getIssue(issue.key, agent)).status, { timeout: 30_000 })
            .toBe("backlog"),
          2_000
        );
        await expect(pendingWrites(holding)).toHaveCount(0);
        await expect.poll(() => keptWrites(holding)).toBe(0);
        expect(await statusEvents(issue.key, "backlog")).toHaveLength(1);
      }
    } finally {
      await alice.close();
      for (const socket of held) socket.destroy();
      silent.close();
    }
  });
}

// SLOW(>=2s): Two real tabs are the property - alice's issue page, with a write queued behind a
test("alice's write queued behind her held one sends nothing once bob signs in from another tab", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "Alice's line" });
  const before = await getIssue(issue.key);
  const path = `/api/v1/issues/${issue.key}`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const writes: { at: number; body: string }[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH" && new URL(request.url()).pathname === path) {
        writes.push({ at: Date.now(), body: request.postData() ?? "" });
      }
    });
    await page.clock.install();
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("button", { name: "Edit labels" })).toBeVisible();
    await queueBehindAHeldStatus(page, issue.key, "alice-only");

    const other = await alice.newPage();
    const bobSignedIn = Date.now();
    await other.goto(devSignInPath("bob"));
    await expect
      .poll(() =>
        other.evaluate(async () => {
          const whoami: unknown = await (await fetch("/auth/whoami")).json();
          return typeof whoami === "object" && whoami !== null && "login" in whoami
            ? whoami.login
            : null;
        })
      )
      .toBe("bob");
    await expect(pendingWrites(page)).toHaveCount(0);
    await expect.poll(() => keptWrites(page)).toBe(0);
    await page.clock.runFor(30_000);

    expect(writes.filter(({ at }) => at >= bobSignedIn)).toEqual([]);
    const after = await getIssue(issue.key, agent);
    expect({ labels: after.labels, status: after.status }).toEqual({
      labels: before.labels,
      status: before.status,
    });
  } finally {
    await alice.close();
  }
});

test("a pin on a turn pressed during an outage survives a reload and lands once the network is back", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A pin through a reload" });
  await createMessage(issue.key, { body: "Pinned through the outage" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const network = await outage(page, "**/api/v1/me/issues/*/state", "PUT");
    await page.goto(`/issues/${issue.key}/conversation`);
    await page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li")
      .filter({ has: page.getByText("Pinned through the outage", { exact: true }) })
      .getByRole("button", { name: "Pin" })
      .click();
    await expect(pendingWrites(page)).toBeVisible();
    await expect.poll(() => keptWrites(page)).toBe(1);
    expect((await getMyState())[issue.key]?.dismissed ?? []).toEqual([]);

    await page.reload();
    network.end();
    await expect
      .poll(async () => (await getMyState())[issue.key]?.dismissed ?? [], { timeout: 30_000 })
      .toHaveLength(1);
    await expect(pendingWrites(page)).toHaveCount(0);
    await expect.poll(() => keptWrites(page)).toBe(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the kept write is only observable across a real reload, so the row pays two issue
test("the issue header's pin pressed during an outage survives a reload and lands once the network is back @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "A header pin through a reload" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    page.on("dialog", (dialog) => void dialog.accept());
    const puts = watchWrites(page, "PUT", `/api/v1/me/issues/${issue.key}/state`);
    const network = await outage(page, "**/api/v1/me/issues/*/state", "PUT");
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("button", { name: "Pin issue" }).click();
    await expect(pendingWrites(page)).toBeVisible();
    await expect.poll(() => keptWrites(page)).toBe(1);
    expect((await getMyState())[issue.key]?.pinned ?? false).toBe(false);

    await page.reload();
    network.end();
    await expect
      .poll(async () => (await getMyState())[issue.key]?.pinned ?? false, { timeout: 30_000 })
      .toBe(true);
    await expect(page.getByRole("button", { name: "Unpin issue" })).toBeVisible();
    await expect(pendingWrites(page)).toHaveCount(0);
    await expect.poll(() => keptWrites(page)).toBe(0);
    expect(puts.length).toBeGreaterThanOrEqual(2);
    for (const put of puts) expect(put.input).toEqual({ pinned: true });
  } finally {
    await alice.close();
  }
});

test("a write pending for alice is dropped when bob signs in from another tab, and nothing runs as bob", async ({
  browser,
}) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const issue = await createIssue({ project: "KW", title: "Alice's change" });
  const before = (await getIssue(issue.key)).status;
  const path = `/api/v1/issues/${issue.key}`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const answers = await watchRoutedAnswers(page, "PATCH", path);
    const logins: (string | undefined)[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH" && new URL(request.url()).pathname === path) {
        logins.push(request.headers()["dispatch-login"]);
      }
    });
    const network = await outage(page, `**${path}`, "PATCH");
    await page.goto(`/issues/${issue.key}`);
    await pickFromList(headerStatus(page), "Todo");
    await expect(pendingWrites(page).getByRole("status")).toHaveText("Saving 1 change…");
    await expect.poll(() => keptWrites(page)).toBe(1);

    const other = await alice.newPage();
    await other.goto(devSignInPath("bob"));
    await expect
      .poll(() =>
        other.evaluate(async () => {
          const whoami: unknown = await (await fetch("/auth/whoami")).json();
          return typeof whoami === "object" && whoami !== null && "login" in whoami
            ? whoami.login
            : null;
        })
      )
      .toBe("bob");
    network.end();

    await expect(pendingWrites(page)).toHaveCount(0, { timeout: 45_000 });
    await expect.poll(() => keptWrites(page)).toBe(0);
    expect(logins.every((login) => login === "alice")).toBe(true);
    for (const answer of answers) {
      expect(answer).toMatchObject({ code: "LOGIN_CHANGED", status: 409 });
    }
    expect((await getIssue(issue.key)).status).toBe(before);
    expect(await statusEvents(issue.key, "todo")).toEqual([]);
  } finally {
    await alice.close();
  }
});
// SLOW(>=2s): refusing eight bulk writes so Pending changes overflows its list and walking every
test("the pending changes list makes no unnamed Tab stop @firefox", async ({ browser }) => {
  await createProject({ key: "KW", name: "Keyed writes" });
  const epic = await createIssue({ project: "KW", title: "Pending list epic" });
  await patchIssue(epic.key, { labels: ["epic"] });
  const children = await Promise.all(
    Array.from({ length: 8 }, (_unused, index) =>
      createIssue({ parent: epic.key, project: "KW", title: `Refused write ${index + 1}` })
    )
  );
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.setViewportSize({ height: 800, width: 1280 });
    await page.route("**/api/v1/issues/KW-*", async (route) => {
      if (route.request().method() === "PATCH") {
        await route.fulfill({ json: { error: "Move refused" }, status: 403 });
      } else {
        await route.fallback();
      }
    });
    await page.goto("/projects/KW/issues");
    for (const child of children) {
      await page.getByRole("checkbox", { exact: true, name: `Select ${child.key}` }).check();
    }
    await page
      .getByRole("toolbar")
      .getByRole("button", { name: "Take out of epic" })
      .click({ timeout: 5_000 });
    const indicator = pendingWrites(page);
    await expect(indicator.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(
      children.length
    );

    await page.goto("/");
    await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
    const listBox = indicator.locator(".overflow-y-auto");
    await expect(listBox, "the pending changes list box is not drawn").toBeVisible();
    await expect(
      listBox.getByRole("button", { exact: true, name: "Retry" }).first(),
      "the pending changes list holds no Retry control"
    ).toBeVisible();
    await expect(
      listBox.getByRole("button", { exact: true, name: "Discard" }).first(),
      "the pending changes list holds no Discard control"
    ).toBeVisible();
    await expectRunsPast(listBox, "the pending changes list", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 300 });
    expectNoUnnamedScrollStop({ "pending changes list at 1280": stops });
  } finally {
    await alice.close();
  }
});
