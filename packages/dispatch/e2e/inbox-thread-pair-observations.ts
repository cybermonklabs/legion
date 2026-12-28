import { setTimeout as pause } from "node:timers/promises";
import type { Page } from "@playwright/test";

const SETTLE_QUIET_MS = 1_200;
export const SETTLE_AFTER_RELEASE_MS = 3_000;
export const SETTLE_BOUND_MS = 15_000;
const REGISTRY_POLL_PATHS: readonly string[] = ["/api/v1/agents", "/api/v1/agents/states"];

export interface PageReads {
  inFlight: number;
  quietSince: number;
}

export function readsSettled(pages: readonly PageReads[], now: number, notBefore: number): boolean {
  return (
    now >= notBefore &&
    pages.every((page) => page.inFlight === 0 && now - page.quietSince >= SETTLE_QUIET_MS)
  );
}

export interface RegistryAnswer {
  startedAt: number;
  landedAt: number;
}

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

export interface PairIdentity {
  inFlight: number;
  known: boolean;
}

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

export async function waitForSettledReads(
  pages: readonly Pick<Page, "evaluate">[],
  notBefore: number,
  deadline: number
): Promise<number | null> {
  for (;;) {
    const now = Date.now();
    if (now > deadline) return null;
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
    await pause(100);
  }
}

export async function readQuietly<T>(
  read: () => Promise<{ value: T; inFlight: number }>,
  deadline: number
): Promise<{ value: T; quiet: boolean }> {
  for (;;) {
    const { value, inFlight } = await read();
    if (inFlight === 0) return { value, quiet: true };
    if (Date.now() > deadline) return { value, quiet: false };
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
