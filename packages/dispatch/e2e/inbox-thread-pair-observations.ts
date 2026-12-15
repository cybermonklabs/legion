import type { Page } from "@playwright/test";
import type { PairReceipt } from "./acceptance/inbox-thread-parity-compare";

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
  await page.addInitScript(() => {
    const observed: PairBrowserObservation = { inputs: [], events: [], timers: [], fetches: [] };
    Object.defineProperty(window, "__pairObservation", { value: observed });
    const identity: PairIdentity = { inFlight: 0, known: false };
    Object.defineProperty(window, "__pairIdentity", { value: identity });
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
  });
}

export async function readPairObservation(page: Page): Promise<PairBrowserObservation> {
  return page.evaluate(() => {
    const observed: unknown = Reflect.get(window, "__pairObservation");
    if (observed === undefined) throw new Error("the paired page observer is not installed");
    return structuredClone(observed) as PairBrowserObservation;
  });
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
