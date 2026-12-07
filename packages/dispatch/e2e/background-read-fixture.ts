import { randomUUID } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";

import type { Worker as PlaywrightWorker } from "@playwright/test";

import { createComment, createIssue, createProject, patchIssue, rotateLiveSockets } from "./api";
import { isLiveSocketUrl } from "./live-socket-watch";
import { issueReferenceName } from "./reference-surfaces";
import { type BrowserContext, expect, type Page, type Request } from "./test";

/** These are persisted protocol names, not an import from the new app module: the same driver
 *  must run against the pull request's base, where that module and the budget do not exist. */
export const admissionLock = "dispatch-background-admission";
export const admissionDatabase = "dispatch-background-admission";
export const bob = { login: "bob" } as const;

export interface ClientStart {
  readonly at: number;
  readonly path: string;
  readonly purpose: string | undefined;
  readonly browser: string | undefined;
  readonly tab: string | undefined;
  readonly method: string;
}

export interface EventSeen {
  readonly type: string;
  readonly key: string | null;
  readonly payload: Record<string, unknown>;
  readonly at: number;
}

export interface BrowserTraffic {
  readonly starts: ClientStart[];
  readonly events: EventSeen[];
  readonly feedStarts: boolean[];
  quietFor(ms: number): boolean;
}

/** Observe transport, independently of the event stream. The background count here is the
 *  client's admitted physical starts, only a diagnostic; the bound uses the server log. */
export function recordBrowser(page: Page): BrowserTraffic {
  const starts: ClientStart[] = [];
  const events: EventSeen[] = [];
  const feedStarts: boolean[] = [];
  const pending = new Set<Request>();
  let settledAt = Date.now();
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (!url.pathname.startsWith("/api/") && url.pathname !== "/auth/whoami") return;
    pending.add(request);
    const headers = request.headers();
    starts.push({
      at: Date.now(),
      browser: headers["dispatch-web-browser"],
      method: request.method(),
      path: `${url.pathname}${url.search}`,
      purpose: headers["dispatch-web-read"],
      tab: headers["dispatch-web-tab"],
    });
  });
  const settled = (request: Request) => {
    if (pending.delete(request)) settledAt = Date.now();
  };
  page.on("requestfinished", settled);
  page.on("requestfailed", settled);
  page.on("websocket", (socket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload));
      if (frame.type === "events_start") feedStarts.push(frame.replay_complete);
      if (frame.type === "event") {
        events.push({
          at: Date.now(),
          key: frame.event.issue_key,
          payload: frame.event.payload,
          type: frame.event.type,
        });
      }
    });
  });
  return {
    events,
    feedStarts,
    quietFor: (ms) => pending.size === 0 && Date.now() - settledAt >= ms,
    starts,
  };
}

export async function settledBrowser(traffic: BrowserTraffic): Promise<void> {
  await expect.poll(() => traffic.quietFor(650), { timeout: 30_000 }).toBe(true);
}

export interface BudgetScene {
  readonly source: string;
  readonly targets: readonly string[];
  readonly hover: string;
  readonly hoverName: string;
}

/** A real Conversation holds one summary query per cited issue. No query, fetch or event is
 *  inserted into the app from evaluate: all reads are the page's normal reference path. */
export async function seedBudgetScene(count = 24): Promise<BudgetScene> {
  await createProject({ key: "CORE", name: "Core" });
  const targets: string[] = [];
  for (let at = 0; at < count; at += 4) {
    const made = await Promise.all(
      Array.from({ length: Math.min(4, count - at) }, (_, offset) =>
        createIssue({ force: true, project: "CORE", title: `Budget target ${at + offset}` })
      )
    );
    targets.push(...made.map((issue) => issue.key));
  }
  const hover = await createIssue({
    project: "CORE",
    spec: "The hover reads this document on demand.",
    title: "Budget hover target",
  });
  const source = await createIssue({ project: "CORE", title: "Budget source" });
  await createComment(
    source.key,
    { body: `Budget references: ${targets.join(" ")}. See dispatch://${hover.key} for context.` },
    bob
  );
  return { hover: hover.key, hoverName: issueReferenceName(hover), source: source.key, targets };
}

export interface LoadedBudgetPage {
  readonly page: Page;
  readonly traffic: BrowserTraffic;
}

export async function openBudgetPage(
  context: BrowserContext,
  scene: BudgetScene,
  beforeOpen?: (page: Page) => Promise<void>
): Promise<LoadedBudgetPage> {
  const page = await context.newPage();
  const traffic = recordBrowser(page);
  await beforeOpen?.(page);
  await page.goto(`/issues/${scene.source}/conversation`);
  await expect(page.getByRole("list", { name: "Conversation turns" })).toBeVisible();
  await expect.poll(() => traffic.feedStarts.length).toBeGreaterThan(0);
  await expect
    .poll(
      () =>
        scene.targets.filter((key) =>
          traffic.starts.some((start) => start.path === `/api/v1/issues/${key}/summary`)
        ).length,
      { timeout: 30_000, message: "each cited issue owns a loaded summary query" }
    )
    .toBe(scene.targets.length);
  await settledBrowser(traffic);
  return { page, traffic };
}

export interface SustainedEvents {
  readonly writes: readonly string[];
  stop(): Promise<void>;
}

/** Keep writes above the event batch cadence and rotate over enough live queries that every
 *  tab owes more reads than the shared bucket grants. Stopping waits for the last real write. */
export function sustainEvents(scene: BudgetScene): SustainedEvents {
  let stopped = false;
  const writes: string[] = [];
  const writing = (async () => {
    let turn = 0;
    while (!stopped) {
      const key = scene.targets[turn % scene.targets.length];
      await patchIssue(key, { title: `Budget changed ${turn}` }, bob);
      writes.push(key);
      turn += 1;
      // 150 ms separates real events; a fixed cadence is the offered load being measured.
      await delay(150);
    }
  })();
  return {
    stop: async () => {
      stopped = true;
      await writing;
    },
    writes,
  };
}

/** Which phase of a row the transit driver is in, set by the row alone: the driver's own state,
 *  never a page global, an application hook or anything a request carries. `held` and
 *  `releasedAt` are the driver's own count of the requests it holds now and when it last let one
 *  go; `failures` is every error a held request met (`settledTransit`). */
export interface TransitPhase {
  measuring: boolean;
  held: number;
  releasedAt: number;
  readonly failures: Error[];
}

export function transitPhase(): TransitPhase {
  return { failures: [], held: 0, measuring: false, releasedAt: 0 };
}

/** Some requests reach the server late and some responses reach the page late. The parser must
 *  count the server's starts, even when requests complete and log out of start order.
 *
 *  The driver chooses what it holds by its own phase and by the request's method alone: every GET
 *  under /api/ the page sends while the row is measuring, and nothing before. It reads no header
 *  the page sends, so a page that names no read purpose - the pull request's merge base, which
 *  this row also runs against as its negative control - gets the same holds as one that does, and
 *  all three runs drive one workload. In the measured window of these rows no person acts, so
 *  every such GET is the page's own automatic read. */
export function varyTransit(phase: TransitPhase): (page: Page) => Promise<void> {
  return async (page) => {
    let turn = 0;
    await page.route("**/api/**", async (route) => {
      if (!phase.measuring || route.request().method() !== "GET") return route.continue();
      const n = turn++;
      phase.held += 1;
      try {
        // Deliberately varied transit, not a wait for the app to settle.
        await delay([0, 40, 170, 650][n % 4]);
        const response = await route.fetch();
        // A delayed response also exercises refresh debt while the read is in flight.
        await delay([0, 80, 340][n % 3]);
        await route.fulfill({ response });
      } catch (error) {
        // No failure of a held request is benign: the row reads it before any bound, and
        // Playwright still sees it thrown.
        phase.failures.push(error instanceof Error ? error : new Error(String(error)));
        throw error;
      } finally {
        phase.held -= 1;
        phase.releasedAt = Date.now();
      }
    });
  };
}

/** Waits until the transit driver holds no request and has let none go for 650 ms, so every
 *  request it fetched has its answer and its server line, and fails with the first error a held
 *  request met: a lost response or transport failure would otherwise leave a smaller count that
 *  could pass. The driver counts the callbacks it owns rather than Playwright's route bookkeeping. */
export async function settledTransit(phase: TransitPhase): Promise<void> {
  await expect
    .poll(
      () => phase.failures.length > 0 || (phase.held === 0 && Date.now() - phase.releasedAt >= 650),
      { message: "the transit driver still holds a request", timeout: 30_000 }
    )
    .toBe(true);
  const [failure] = phase.failures;
  if (failure !== undefined) throw failure;
}

const admissionObservers = new WeakMap<Page, Promise<PlaywrightWorker>>();

/** One native observer per document; only its setup, not each query, calls `page.evaluate`.
 *  The setup also installs the page's listener that answers the observer's lock queries. */
function createAdmissionObserver(page: Page): Promise<PlaywrightWorker> {
  const marker = `#dispatch-admission-probe-${randomUUID()}`;
  const observer: Promise<PlaywrightWorker> = (async () => {
    const [worker] = await Promise.all([
      page.waitForEvent("worker", (candidate) => candidate.url().endsWith(marker)),
      page.evaluate((marker) => {
        // This is driver-owned lifecycle state, never a replacement for native lock state.
        const key = "dispatchAdmissionProbe";
        const previous = Reflect.get(window, key) as { dispose(): void } | undefined;
        previous?.dispose();
        const url = URL.createObjectURL(
          new Blob(['self.postMessage("ready");'], { type: "text/javascript" })
        );
        try {
          const worker = new Worker(`${url}${marker}`, { name: "dispatch-admission-probe" });
          const entries = (locks: readonly LockInfo[] = []) =>
            locks.map(({ name, mode, clientId }) => ({ name, mode, clientId }));
          // The query starts in the task that delivers the worker's request, so no other page
          // task is half done.
          const answer = async ({ data }: MessageEvent) => {
            if (data === "ready") {
              // The ready message proves loading finished before the Blob URL is revoked.
              URL.revokeObjectURL(url);
              return;
            }
            const { id } = data;
            try {
              const { held, pending } = await navigator.locks.query();
              worker.postMessage({ id, held: entries(held), pending: entries(pending) });
            } catch (error) {
              // A failed query fails the read rather than leaving the worker waiting.
              worker.postMessage({ id, error: String(error) });
            }
          };
          let disposed = false;
          const dispose = () => {
            if (disposed) return;
            disposed = true;
            worker.removeEventListener("message", answer);
            worker.terminate();
            URL.revokeObjectURL(url);
            Reflect.deleteProperty(window, key);
            window.removeEventListener("pagehide", dispose);
          };
          worker.addEventListener("message", answer);
          worker.addEventListener("error", dispose, { once: true });
          window.addEventListener("pagehide", dispose, { once: true });
          Reflect.set(window, key, { dispose });
        } catch (error) {
          URL.revokeObjectURL(url);
          throw error;
        }
      }, marker),
    ]);
    const forget = () => {
      if (admissionObservers.get(page) === observer) admissionObservers.delete(page);
      page.off("close", forget);
    };
    worker.once("close", forget);
    page.once("close", forget);
    return worker;
  })();
  return observer;
}

/** Read only the browser's own lock state: the active claim and the claims queued behind it.
 *  Each query runs through a worker so it takes no DOM snapshot.
 *  The worker asks the page, whose main thread runs the query between its tasks, as a
 *  `page.evaluate` does. A tab ends one claim and requests the next in one task, so such a
 *  query never falls between them. A query on the worker's own thread can fall between them
 *  and count no claim. */
export async function admissionClaims(page: Page): Promise<number> {
  let observer = admissionObservers.get(page);
  let canRetry = observer !== undefined;
  for (;;) {
    if (observer === undefined) {
      observer = createAdmissionObserver(page);
      // Cache the in-flight setup too, so concurrent samples cannot create extra workers.
      admissionObservers.set(page, observer);
    }
    try {
      const worker = await observer;
      // Each request carries its own id, so concurrent samples on one page take their own answers.
      const request = { id: randomUUID(), name: admissionLock };
      // Direct Worker.evaluate is essential: JSHandle.evaluate would enable DOM snapshots again.
      return await worker.evaluate(async ({ id, name }) => {
        const reply = Promise.withResolvers<{ held: LockInfo[]; pending: LockInfo[] }>();
        const take = ({ data }: MessageEvent) => {
          if (data?.id !== id) return;
          self.removeEventListener("message", take);
          if (data.error === undefined) reply.resolve(data);
          else reply.reject(new Error(data.error));
        };
        self.addEventListener("message", take);
        self.postMessage({ id });
        const locks = await reply.promise;
        return [...locks.held, ...locks.pending].filter((lock) => lock.name === name).length;
      }, request);
    } catch (error) {
      if (admissionObservers.get(page) === observer) admissionObservers.delete(page);
      if (!canRetry) throw error;
      // Navigation can end a cached worker before its close event reaches the driver.
      canRetry = false;
      observer = admissionObservers.get(page);
    }
  }
}

/** Hold the shared admission lock, not transport. The page's real events still create the
 *  background reads that wait; foreground transport can prove it bypasses that same wait. */
export async function holdAdmission(page: Page): Promise<() => Promise<void>> {
  await page.evaluate(async (name) => {
    const acquired = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    Reflect.set(window, "releaseBudgetTestLock", release.resolve);
    void navigator.locks.request(name, async () => {
      acquired.resolve();
      await release.promise;
    });
    await acquired.promise;
  }, admissionLock);
  return () =>
    page.evaluate(() => {
      Reflect.get(window, "releaseBudgetTestLock")();
      Reflect.deleteProperty(window, "releaseBudgetTestLock");
    });
}

export async function setPageHidden(page: Page, hidden: boolean): Promise<void> {
  await page.evaluate((hide) => {
    if (hide)
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    else Reflect.deleteProperty(document, "visibilityState");
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  }, hidden);
}

/** Make the server answer an incomplete replay after a lost connection: its real subscription
 *  receives a cursor above its head, as after a log reset. A normal rotation's 4001 promises no
 *  gap, so the armed page sees a restart (1012) instead. Every HTTP read and event is real. */
export async function recoveryControl(page: Page): Promise<() => Promise<void>> {
  let resetCursor = false;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const server = route.connectToServer();
    route.onMessage((message) => {
      const frame = JSON.parse(String(message));
      if (resetCursor && frame.type === "subscribe" && frame.view?.kind === "events") {
        frame.resume = { since: "9223372036854775807" };
        resetCursor = false;
      }
      server.send(JSON.stringify(frame));
    });
    server.onClose((code, reason) =>
      route.close({
        ...(code === undefined ? {} : { code: resetCursor ? 1012 : code }),
        ...(reason === undefined ? {} : { reason }),
      })
    );
  });
  return async () => {
    resetCursor = true;
    await rotateLiveSockets();
  };
}

/** Observe when this page asks the browser for admission, without replacing the browser's
 *  lock, signal or callback. The fairness bound starts here, not at the earlier API write and
 *  event-batch timer; write-to-start is reported separately. */
export async function recordAdmissionRequests(page: Page): Promise<() => Promise<number[]>> {
  await page.addInitScript((name) => {
    const requestedAt: number[] = [];
    Reflect.set(window, "budgetLockRequests", requestedAt);
    const request = navigator.locks.request;
    Object.defineProperty(navigator.locks, "request", {
      configurable: true,
      value: (...args: unknown[]) => {
        if (args[0] === name) requestedAt.push(Date.now());
        return Reflect.apply(request, navigator.locks, args);
      },
    });
  }, admissionLock);
  return () => page.evaluate(() => Reflect.get(window, "budgetLockRequests"));
}
