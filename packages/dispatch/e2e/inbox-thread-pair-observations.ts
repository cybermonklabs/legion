import { setTimeout as pause } from "node:timers/promises";
import type { Page } from "@playwright/test";

/** How long both pages must have had no API read in flight before a pair's content is read. */
const SETTLE_QUIET_MS = 1_200;
/** The least time after the release before a pair's content is read: past the app's one-second
 *  floor between two fetches of one query, so a read held by that floor has run. */
export const SETTLE_AFTER_RELEASE_MS = 3_000;
/** How long after the release a pair's pages may take to settle before it has no usable answer. */
export const SETTLE_BOUND_MS = 15_000;
/** The agent registry poll's reads, which the retention row's pages start every second
 *  (`pollAgentListEvery`), so they never leave `SETTLE_QUIET_MS` free: one in flight keeps a page
 *  from settling, but its end does not restart the quiet time. */
const REGISTRY_POLL_PATHS: readonly string[] = ["/api/v1/agents", "/api/v1/agents/states"];

/** One page's API reads: how many are in flight, and when the last read outside
 *  `REGISTRY_POLL_PATHS` ended. */
export interface PageReads {
  inFlight: number;
  quietSince: number;
}

/** Whether every page has settled at `now`: no API read in flight, none outside
 *  `REGISTRY_POLL_PATHS` for `SETTLE_QUIET_MS`, and `now` no earlier than `notBefore`. */
export function readsSettled(pages: readonly PageReads[], now: number, notBefore: number): boolean {
  return (
    now >= notBefore &&
    pages.every((page) => page.inFlight === 0 && now - page.quietSince >= SETTLE_QUIET_MS)
  );
}

/** A registry poll answer a page applied: when its request started and when it landed (the
 *  fetch promise's callback), on the page's clock. */
export interface RegistryAnswer {
  startedAt: number;
  landedAt: number;
}

/** The last registry poll answer among a page's `fetches` whose request started at or after
 *  `releasedAt` and that landed by `readAt`, or null where none did. */
export function freshRegistryAnswer(
  fetches: PairBrowserObservation["fetches"],
  releasedAt: number,
  readAt: number
): RegistryAnswer | null {
  let found: RegistryAnswer | null = null;
  for (const { path, calledAt, fetchFulfilledAt } of fetches)
    if (
      REGISTRY_POLL_PATHS.includes(path) &&
      calledAt >= releasedAt &&
      fetchFulfilledAt !== null &&
      fetchFulfilledAt <= readAt &&
      (found === null || fetchFulfilledAt > found.landedAt)
    )
      found = { startedAt: calledAt, landedAt: fetchFulfilledAt };
  return found;
}

/** What one paired page itself observed, on its own clock: the reader's row presses, each live
 *  event the page's socket handed to the app, short app timers, and the app's API reads from the
 *  call to the fetch promise's callback (not the browser's responseStart). */
export interface PairBrowserObservation {
  inputs: { at: number; kind: string; row: string | null }[];
  events: { at: number; id: string; type: string }[];
  timers: {
    id: number;
    at: number;
    delay: number;
    event: string | null;
    firedAt: number | null;
  }[];
  fetches: {
    calledAt: number;
    path: string;
    event: string | null;
    timer: number | null;
    fetchFulfilledAt: number | null;
    registryTitles: { session: string; title: string }[];
  }[];
}
export interface PairReceipt {
  at: number;
  kind: "websocket-message" | "fetch-promise";
  ids: string[];
}
export interface PairReceiptReading {
  observation: PairBrowserObservation;
  receipt: PairReceipt | null;
}

/** A paired page's read of who its reader is (`/auth/whoami`): whether its last answer named
 *  them, and how many reads of it are still out. A page draws an ask's turn line from it. */
export interface PairIdentity {
  inFlight: number;
  known: boolean;
}

/** Installs the observer before the page's first navigation. */
export async function observePairPage(page: Page): Promise<void> {
  await page.addInitScript((polls: readonly string[]) => {
    const observed: PairBrowserObservation = { inputs: [], events: [], timers: [], fetches: [] };
    Object.defineProperty(window, "__pairObservation", { value: observed });
    const identity: PairIdentity = { inFlight: 0, known: false };
    Object.defineProperty(window, "__pairIdentity", { value: identity });
    const reads: PageReads = { inFlight: 0, quietSince: Date.now() };
    Object.defineProperty(window, "__pairReads", { value: reads });
    const reading = (answer: Promise<Response>, path: string) => {
      reads.inFlight += 1;
      const done = () => {
        reads.inFlight -= 1;
        if (!polls.includes(path)) reads.quietSince = Date.now();
      };
      void answer.then(done, done);
    };
    let activeEvent: string | null = null;
    let activeTimer: number | null = null;
    for (const kind of ["pointerdown", "keydown", "click"])
      document.addEventListener(
        kind,
        (event) => {
          const target = event.target instanceof Element ? event.target : null;
          observed.inputs.push({
            at: Date.now(),
            kind,
            row: target?.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? null,
          });
        },
        true
      );
    // The test's socket route replaces the constructor, so this wraps whatever constructor the
    // page holds when the app opens its socket.
    const Socket = window.WebSocket;
    window.WebSocket = new Proxy(Socket, {
      construct(target, args, newTarget) {
        const socket = Reflect.construct(target, args, newTarget) as WebSocket;
        if (new URL(socket.url, location.href).pathname === "/ws/live")
          socket.addEventListener("message", (message) => {
            const frame = JSON.parse(String(message.data)) as {
              type: string;
              id?: string;
              event?: { type: string };
            };
            if (frame.type !== "event") return;
            activeEvent = frame.id ?? "";
            observed.events.push({
              at: Date.now(),
              id: frame.id ?? "",
              type: frame.event?.type ?? "",
            });
            queueMicrotask(() => {
              activeEvent = null;
            });
          });
        return socket;
      },
    });
    const schedule = window.setTimeout.bind(window);
    window.setTimeout = ((handler: TimerHandler, delay?: number, ...args: unknown[]) => {
      if (typeof handler !== "function" || (delay ?? 0) > 1_000)
        return schedule(handler, delay, ...args);
      const record: PairBrowserObservation["timers"][number] = {
        id: 0,
        at: Date.now(),
        delay: delay ?? 0,
        event: activeEvent,
        firedAt: null,
      };
      record.id = schedule(
        (...values: unknown[]) => {
          record.firedAt = Date.now();
          activeTimer = record.id;
          try {
            return handler.apply(window, values);
          } finally {
            activeTimer = null;
          }
        },
        delay,
        ...args
      );
      observed.timers.push(record);
      return record.id;
    }) as typeof window.setTimeout;
    window.fetch = new Proxy(window.fetch, {
      apply(target, receiver, args: Parameters<typeof window.fetch>) {
        const [input, init] = args;
        const method = init?.method ?? (input instanceof Request ? input.method : "GET");
        const url = new URL(input instanceof Request ? input.url : String(input), location.href);
        if (url.pathname === "/auth/whoami") {
          identity.inFlight += 1;
          const answer = Reflect.apply(target, receiver, args) as Promise<Response>;
          reading(answer, url.pathname);
          void answer.then(
            (response) => {
              identity.inFlight -= 1;
              identity.known = response.ok;
            },
            () => {
              identity.inFlight -= 1;
              identity.known = false;
            }
          );
          return answer;
        }
        if (method.toUpperCase() !== "GET" || !url.pathname.startsWith("/api/"))
          return Reflect.apply(target, receiver, args);
        const record: PairBrowserObservation["fetches"][number] = {
          calledAt: Date.now(),
          path: url.pathname,
          event: activeEvent,
          timer: activeTimer,
          fetchFulfilledAt: null,
          registryTitles: [],
        };
        observed.fetches.push(record);
        const answer = Reflect.apply(target, receiver, args) as Promise<Response>;
        reading(answer, url.pathname);
        void answer.then(
          (response) => {
            record.fetchFulfilledAt = Date.now();
            if (url.pathname !== "/api/v1/agents" && url.pathname !== "/api/v1/agents/states")
              return;
            void response
              .clone()
              .json()
              .then(
                (body: unknown) => {
                  const rows =
                    body !== null && typeof body === "object" && "items" in body
                      ? body.items
                      : body;
                  if (!Array.isArray(rows)) return;
                  for (const row of rows)
                    if (
                      row !== null &&
                      typeof row === "object" &&
                      typeof row.session_id === "string" &&
                      typeof row.title === "string"
                    )
                      record.registryTitles.push({ session: row.session_id, title: row.title });
                },
                () => undefined
              );
          },
          () => undefined
        );
        return answer;
      },
    });
  }, REGISTRY_POLL_PATHS);
}

export async function readPairObservation(page: Page): Promise<PairBrowserObservation> {
  return page.evaluate(() => {
    const observed: unknown = Reflect.get(window, "__pairObservation");
    if (observed === undefined) throw new Error("the paired page observer is not installed");
    return structuredClone(observed) as PairBrowserObservation;
  });
}

/** The time at which both `pages` had settled (`readsSettled`) at or after `notBefore` and no
 *  later than `deadline`, or null where they had not; a wait that starts past `deadline` is
 *  null however quiet the pages are. */
export async function waitForSettledReads(
  pages: readonly Pick<Page, "evaluate">[],
  notBefore: number,
  deadline: number
): Promise<number | null> {
  for (;;) {
    const now = Date.now();
    if (now > deadline) return null;
    // Each poll reads both pages' counters afresh; one answer decides only this turn of the loop.
    const reads = await Promise.all(
      pages.map((page) =>
        page.evaluate(() => {
          const counted = Reflect.get(window, "__pairReads") as PageReads | undefined;
          if (counted === undefined) throw new Error("the paired page observer is not installed");
          return { ...counted };
        })
      )
    );
    if (readsSettled(reads, now, notBefore)) return now;
    // Polls a tenth of a second apart, well under the quiet time the rule asks for.
    await pause(100);
  }
}

/** Runs `read`, whose one page evaluate returns content with the page's reads then in flight,
 *  again while any read is in flight and the time is no later than `deadline`; the last value,
 *  with whether no read was in flight when it was read. */
export async function readQuietly<T>(
  read: () => Promise<{ value: T; inFlight: number }>,
  deadline: number
): Promise<{ value: T; quiet: boolean }> {
  for (;;) {
    // Each read is fresh content with its own count; one answer decides only this turn.
    const { value, inFlight } = await read();
    if (inFlight === 0) return { value, quiet: true };
    if (Date.now() > deadline) return { value, quiet: false };
    // Reads again a tenth of a second later, while the page's read is still answering.
    await pause(100);
  }
}

export async function readEventReceipt(
  page: Page,
  ids: readonly string[],
  releasedAt: number
): Promise<PairReceiptReading> {
  const observation = await readPairObservation(page);
  return { observation, receipt: eventReceipt(observation, ids, releasedAt) };
}

export async function readRegistryReceipt(
  page: Page,
  session: string,
  title: string,
  releasedAt: number
): Promise<PairReceiptReading> {
  const observation = await readPairObservation(page);
  return { observation, receipt: registryReceipt(observation, session, title, releasedAt) };
}
/** When the page's socket handed the app the last of `ids`, every one after the release. */
export function eventReceipt(
  observed: PairBrowserObservation,
  ids: readonly string[],
  releasedAt: number
): PairReceipt | null {
  if (ids.length === 0) return null;
  let at = Number.NEGATIVE_INFINITY;
  for (const id of ids) {
    const received = observed.events.find((event) => event.id === id);
    if (received === undefined || received.at < releasedAt) return null;
    at = Math.max(at, received.at);
  }
  return { at, kind: "websocket-message", ids: [...ids] };
}

/** When the page's app first had a registry answer naming `title` for `session`, after the
 *  release: the fetch promise's callback, the page's own receipt of that answer. */
export function registryReceipt(
  observed: PairBrowserObservation,
  session: string,
  title: string,
  releasedAt: number
): PairReceipt | null {
  let receipt: PairReceipt | null = null;
  for (const entry of observed.fetches)
    if (
      entry.fetchFulfilledAt !== null &&
      entry.fetchFulfilledAt >= releasedAt &&
      (receipt === null || entry.fetchFulfilledAt < receipt.at) &&
      entry.registryTitles.some((row) => row.session === session && row.title === title)
    )
      receipt = {
        at: entry.fetchFulfilledAt,
        kind: "fetch-promise",
        ids: [`${entry.path}:${entry.calledAt}`],
      };
  return receipt;
}
