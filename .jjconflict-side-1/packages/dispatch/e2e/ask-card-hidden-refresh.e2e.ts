/** @stack real The event feed's incomplete replay must leave far-away ask threads unread. */
import { writeFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  disconnectLiveSockets,
} from "./api";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): A five-second observation catches reads owed by cards mounted without intersection reports.
test("showing a conversation loaded hidden reads only nearby ask threads after a feed gap", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Hidden conversation" });
  const session = asSession(THREAD_SESSION);
  const askCount = 40;
  for (let index = 0; index < askCount; index += 1) {
    const ask = await createAsk(
      issue.key,
      { question: `Decision ${index}?`, options: [{ label: "Ship" }] },
      session
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
    await createComment(issue.key, { ask_id: ask.id, body: `Reply ${index}` }, session);
  }

  const alice = await asUser(browser, "alice", { viewport: { width: 1280, height: 800 } });
  const page = await alice.newPage();
  try {
    // A page Playwright launches is never hidden, so this models a background tab as Chromium runs
    // one: hidden visibility, and no intersection report until the page is shown.
    await page.addInitScript(() => {
      type HiddenWindow = Window & {
        __show: () => void;
        __hiddenState: () => { hidden: boolean; reports: number; queued: number };
      };
      const record = window as unknown as HiddenWindow;
      const NativeObserver = window.IntersectionObserver;
      const queued = new Map<IntersectionObserver, Set<Element>>();
      let hidden = true;
      let reports = 0;
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        get: () => "hidden",
      });
      Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
      window.IntersectionObserver = class extends NativeObserver {
        constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
          super((entries, observer) => {
            reports += entries.length;
            callback(entries, observer);
          }, options);
        }
        observe(target: Element) {
          if (!hidden) return super.observe(target);
          const targets = queued.get(this) ?? new Set<Element>();
          targets.add(target);
          queued.set(this, targets);
        }
        unobserve(target: Element) {
          queued.get(this)?.delete(target);
          super.unobserve(target);
        }
        disconnect() {
          queued.delete(this);
          super.disconnect();
        }
      };
      record.__hiddenState = () => ({
        hidden: document.hidden,
        reports,
        queued: [...queued.values()].reduce((count, targets) => count + targets.size, 0),
      });
      record.__show = () => {
        Reflect.deleteProperty(document, "visibilityState");
        Reflect.deleteProperty(document, "hidden");
        hidden = false;
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
        for (const [observer, targets] of queued) {
          for (const target of targets) NativeObserver.prototype.observe.call(observer, target);
        }
        queued.clear();
      };
    });

    let forceGap = false;
    let opens = 0;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      opens += 1;
      const rewrite = forceGap && opens > 1;
      const server = route.connectToServer();
      route.onMessage((message) => {
        const frame = JSON.parse(String(message)) as {
          readonly type?: string;
          readonly view?: { readonly kind?: string };
          readonly resume?: { readonly since?: string };
        };
        if (
          rewrite &&
          frame.type === "subscribe" &&
          frame.view?.kind === "events" &&
          frame.resume?.since !== undefined
        ) {
          server.send(JSON.stringify({ ...frame, resume: { since: "999999999999" } }));
          return;
        }
        server.send(message);
      });
    });
    const starts: boolean[] = [];
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== "/ws/live") return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as {
          readonly type?: string;
          readonly replay_complete?: boolean;
        };
        if (frame.type === "events_start") starts.push(frame.replay_complete === true);
      });
    });
    const pending = new Set<object>();
    const reads: string[] = [];
    let collecting = false;
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (request.method() !== "GET" || !path.startsWith("/api/")) return;
      pending.add(request);
      if (collecting && /^\/api\/v1\/asks\/[0-9a-f-]{36}$/.test(path)) reads.push(path);
    });
    page.on("requestfinished", (request) => pending.delete(request));
    page.on("requestfailed", (request) => pending.delete(request));

    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const cards = page.locator('li[data-turn^="ask:"]');
    await expect(cards).toHaveCount(askCount);
    await expect.poll(() => starts).toEqual([true]);
    await expect.poll(() => pending.size).toBe(0);
    const beforeShow = await page.evaluate(() => {
      const record = window as unknown as {
        __hiddenState: () => { hidden: boolean; reports: number; queued: number };
      };
      return record.__hiddenState();
    });
    expect(beforeShow.hidden).toBe(true);
    expect(beforeShow.reports).toBe(0);
    expect(beforeShow.queued).toBeGreaterThanOrEqual(askCount);

    forceGap = true;
    await disconnectLiveSockets();
    await expect
      .poll(
        async () => {
          await page.clock.fastForward(RECONNECT_SPREAD_MS);
          return starts.length;
        },
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toBe(2);
    await expect.poll(() => starts).toEqual([true, false]);
    // The gap's whole-cache refresh is batched; it is queued while the page is still hidden, so
    // the show alone decides which card threads it reads.
    await page.clock.runFor(BATCH_WINDOW_MS + 1);

    collecting = true;
    const shownAt = Date.now();
    await page.evaluate(() => {
      const record = window as unknown as { __show: () => void };
      record.__show();
    });
    // The reads the show starts must not exceed the cards near the screen: the refresh it owes
    // starts at once and the browser reports each card a frame later, so 5 s holds every read of it.
    await sleep(Math.max(0, shownAt + 5_000 - Date.now()));
    collecting = false;
    const geometry = await cards.evaluateAll((elements) =>
      elements.map((element) => {
        const box = element.getBoundingClientRect();
        return {
          id: element.getAttribute("data-turn")?.slice("ask:".length),
          near: box.bottom > -400 && box.top < innerHeight + 400,
          visible: box.bottom > 0 && box.top < innerHeight,
          far: box.top > 2 * innerHeight,
        };
      })
    );
    const near = geometry.filter((card) => card.near);
    const visible = geometry.filter((card) => card.visible);
    const evidence = {
      asks: askCount,
      near: near.length,
      far: geometry.filter((card) => card.far).length,
      askReads: reads.length,
      reads,
      durationMs: Date.now() - shownAt,
    };
    writeFileSync(testInfo.outputPath("hidden-refresh.json"), JSON.stringify(evidence, null, 2));
    console.log(`HIDDEN_REFRESH_COUNTS ${JSON.stringify(evidence)}`);
    expect(geometry).toHaveLength(askCount);
    expect(evidence.far).toBeGreaterThan(askCount / 2);
    expect(near.length).toBeGreaterThan(0);
    expect(near.length).toBeLessThan(askCount);
    expect(
      reads.length,
      "only nearby cards read their threads after the hidden page is shown"
    ).toBeLessThanOrEqual(near.length);
    expect(reads.length).toBeLessThan(askCount);
    expect(
      visible.some((card) => reads.includes(`/api/v1/asks/${card.id}`)),
      "a card in view read its thread"
    ).toBe(true);
  } finally {
    await alice.close();
  }
});
