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

interface Card {
  readonly id: string;
  readonly top: number;
  readonly bottom: number;
  readonly near: boolean;
  readonly far: boolean;
  readonly inView: boolean;
}

type HiddenWindow = Window & {
  __show: () => Card[];
  __stop: () => { cards: Card[]; seenNear: string[] };
  __hiddenState: () => { hidden: boolean; reports: number; queued: number };
};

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
    await page.addInitScript(() => {
      const record = window as unknown as HiddenWindow;
      const NativeObserver = window.IntersectionObserver;
      const queued = new Map<IntersectionObserver, Set<Element>>();
      let hidden = true;
      let reports = 0;
      const nearCards = new Set<Element>();
      const noteNear = (entries: IntersectionObserverEntry[]) => {
        for (const entry of entries) if (entry.isIntersecting) nearCards.add(entry.target);
      };
      const nearWatch = new NativeObserver(noteNear, { rootMargin: "400px 0px" });
      const cardElements = () => [...document.querySelectorAll('li[data-turn^="ask:"]')];
      const watchCards = () => {
        for (const element of cardElements()) nearWatch.observe(element);
      };
      const cardsAdded = new MutationObserver(watchCards);
      const cardId = (element: Element) =>
        element.getAttribute("data-turn")?.slice("ask:".length) ?? "";
      const measure = (): Card[] =>
        cardElements().map((element) => {
          const box = element.getBoundingClientRect();
          const near = box.bottom > -400 && box.top < innerHeight + 400;
          if (near) nearCards.add(element);
          return {
            id: cardId(element),
            top: Math.round(box.top),
            bottom: Math.round(box.bottom),
            near,
            far: box.top > 2 * innerHeight,
            inView: box.bottom > 0 && box.top < innerHeight,
          };
        });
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
        const shown = measure();
        watchCards();
        cardsAdded.observe(document, { childList: true, subtree: true });
        Reflect.deleteProperty(document, "visibilityState");
        Reflect.deleteProperty(document, "hidden");
        hidden = false;
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
        for (const [observer, targets] of queued) {
          for (const target of targets) NativeObserver.prototype.observe.call(observer, target);
        }
        queued.clear();
        return shown;
      };
      record.__stop = () => {
        cardsAdded.disconnect();
        noteNear(nearWatch.takeRecords());
        nearWatch.disconnect();
        return { cards: measure(), seenNear: [...nearCards].map(cardId) };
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
    const reads = { load: [] as string[], gap: [] as string[], shown: [] as string[] };
    let phase: keyof typeof reads | undefined = "load";
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (request.method() !== "GET" || !path.startsWith("/api/")) return;
      pending.add(request);
      const askId = /^\/api\/v1\/asks\/([0-9a-f-]{36})$/.exec(path)?.[1];
      if (askId !== undefined && phase !== undefined) reads[phase].push(askId);
    });
    page.on("requestfinished", (request) => pending.delete(request));
    page.on("requestfailed", (request) => pending.delete(request));

    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.locator('li[data-turn^="ask:"]')).toHaveCount(askCount);
    await expect.poll(() => starts).toEqual([true]);
    await expect.poll(() => pending.size).toBe(0);
    const beforeShow = await page.evaluate(() =>
      (window as unknown as HiddenWindow).__hiddenState()
    );
    expect(beforeShow.hidden).toBe(true);
    expect(beforeShow.reports).toBe(0);
    expect(beforeShow.queued).toBeGreaterThanOrEqual(askCount);

    const probe = (label: string) =>
      page.evaluate((label) => {
        const lis = [...document.querySelectorAll<HTMLElement>('li[data-turn^="ask:"]')];
        const text = (e: Element) => (e.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 100);
        const box = (e: Element) => {
          const r = e.getBoundingClientRect();
          return [Math.round(r.top), Math.round(r.height)];
        };
        const scrollers: unknown[] = [];
        const above: unknown[] = [];
        for (let e: Element | null = lis[0] ?? null; e && e !== document.body; e = e.parentElement) {
          const style = getComputedStyle(e);
          if (/(auto|scroll)/.test(style.overflowY))
            scrollers.push([e.tagName, String(e.className).slice(0, 60), ...box(e), e.scrollTop, e.scrollHeight]);
          for (let s = e.previousElementSibling; s; s = s.previousElementSibling) {
            const [top, height] = box(s);
            if (height > 0) above.push([e.tagName, s.tagName, String(s.className).slice(0, 50), top, height, text(s).slice(0, 80)]);
          }
        }
        return {
          label,
          count: lis.length,
          scrollY,
          docHeight: document.documentElement.scrollHeight,
          scrollers,
          above,
          tops: lis.slice(0, 4).map((li) => box(li)),
          card0: lis[0] === undefined ? null : text(lis[0]),
        };
      }, label);
    console.log(`NC_PROBE ${JSON.stringify(await probe("loaded"))}`);
    phase = "gap";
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
    await page.clock.runFor(BATCH_WINDOW_MS + 1);
    await expect.poll(() => pending.size).toBe(0);

    console.log(`NC_PROBE ${JSON.stringify(await probe("beforeShow"))}`);
    phase = "shown";
    const shownAt = Date.now();
    const shown = await page.evaluate(() => (window as unknown as HiddenWindow).__show());
    await sleep(Math.max(0, shownAt + 5_000 - Date.now()));
    phase = undefined;
    const stopped = await page.evaluate(() => (window as unknown as HiddenWindow).__stop());
    console.log(`NC_PROBE ${JSON.stringify(await probe("stop"))}`);
    const seenNear = new Set(stopped.seenNear);
    const neverNear = stopped.cards.filter((card) => !seenNear.has(card.id));
    const evidence = {
      asks: askCount,
      nearAtShow: shown.filter((card) => card.near).length,
      near: stopped.cards.filter((card) => card.near).length,
      seenNear: seenNear.size,
      far: stopped.cards.filter((card) => card.far).length,
      askReads: reads.shown.length,
      readsNotNear: reads.shown.filter((id) => !seenNear.has(id)),
      reads,
      shown: shown.map((card) => [card.id, card.top, card.bottom]),
      stopped: stopped.cards.map((card) => [card.id, card.top, card.bottom]),
      durationMs: Date.now() - shownAt,
    };
    writeFileSync(testInfo.outputPath("hidden-refresh.json"), JSON.stringify(evidence, null, 2));
    console.log(`HIDDEN_REFRESH_CARDS ${JSON.stringify(evidence)}`);
    expect(
      [...reads.load, ...reads.gap],
      "no card reads its thread while the page is hidden"
    ).toEqual([]);
    expect(stopped.cards).toHaveLength(askCount);
    expect(neverNear.length).toBeGreaterThan(askCount / 2);
    expect(
      evidence.readsNotNear,
      "only cards within 400 px of the window read their threads; no far card reads"
    ).toEqual([]);
    expect(new Set(reads.shown).size, "no card reads its thread twice").toBe(reads.shown.length);
    expect(
      stopped.cards.some((card) => card.inView && reads.shown.includes(card.id)),
      "a card in view read its thread"
    ).toBe(true);
  } finally {
    await alice.close();
  }
});
