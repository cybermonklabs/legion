import { afterAll } from "bun:test";
import {
  environmentManager,
  type QueryClient,
  QueryClientProvider,
  type TimeoutProvider,
  timeoutManager,
} from "@tanstack/react-query";
import type { render as renderPage } from "@testing-library/react";
import type { Selection } from "../../shared/contract";
import { activityQueryClient } from "../src/query-client";
import type { SurfaceDescriptor } from "../src/surface";

/**
 * The `waitFor` options of a wait for a read: under load a read through a fixture can take
 * seconds, longer than `waitFor`'s default second.
 */
export const readWait = { timeout: 5_000 };
/** The time a test with reads may take under load: room for several `readWait` waits. */
export const readTestMs = 20_000;

/** A page drawn by `windowPage`, and the app's query client it reads through. */
export interface WindowView {
  container: HTMLElement;
  client: QueryClient;
  /** Draws the same page for another selection, as the shell does when the address changes. */
  change: (next: Selection) => void;
  /** Takes the page away, as the shell does when the reader goes to another page. */
  unmount: () => void;
}

/**
 * A page for the window-change tests: the page's own component in the app's own query client, and
 * a stubbed `fetch` that lists the reads the page sends and answers each with `answer`. A read that
 * the `hold` test matches waits until `release`, or until its signal aborts, which rejects it as
 * `fetch` does. Install it after `registerDom`, which installs its own globals.
 */
export function windowPage(
  render: typeof renderPage,
  surface: SurfaceDescriptor,
  answer: (url: URL) => Response | Promise<Response>
) {
  const sent: URL[] = [];
  const answered: URL[] = [];
  const signals = new Map<URL, AbortSignal>();
  let holding: ((url: URL) => boolean) | undefined;
  const held: (() => void)[] = [];
  const realFetch = globalThis.fetch;
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://activity.test");
    sent.push(url);
    const signal = init?.signal ?? undefined;
    if (signal) signals.set(url, signal);
    if (holding?.(url)) {
      const { promise, resolve, reject } = Promise.withResolvers<void>();
      held.push(resolve);
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      await promise;
    }
    signal?.throwIfAborted();
    const response = await answer(url);
    answered.push(url);
    return response;
  }) as typeof fetch;
  afterAll(() => {
    globalThis.fetch = realFetch;
  });

  return {
    /** The reads the page sent, and those answered, in order. */
    sent,
    answered,
    /** The signal each read of `sent` was sent with. */
    signals,
    /** Holds the answer of each read that `test` matches until `release`. */
    hold(test: (url: URL) => boolean) {
      holding = test;
    },
    release() {
      holding = undefined;
      for (const done of held.splice(0)) done();
    },
    /** Draws the page for `selection` in a new query client. */
    open(selection: Selection): WindowView {
      const client = activityQueryClient();
      const tree = (current: Selection) => (
        <QueryClientProvider client={client}>
          <surface.Component
            selection={current}
            queryParameters={new URLSearchParams()}
            setQueryParameters={() => undefined}
            setSelection={() => undefined}
            onWindowRead={() => undefined}
            ask={() => undefined}
          />
        </QueryClientProvider>
      );
      const view = render(tree(selection));
      return {
        container: view.container,
        client,
        change: (next: Selection) => view.rerender(tree(next)),
        unmount: view.unmount,
      };
    },
  };
}

/** The reads among `urls` for `path` whose `name` parameter is `value`. */
export function readsOf(urls: readonly URL[], path: string, name: string, value: string) {
  return urls.filter((url) => url.pathname === path && url.searchParams.get(name) === value);
}

/**
 * The window the page's pending status reads (its `data-window-pending`), or undefined when the
 * page shows none. A test compares this text, never the element: a failing `expect` on a happy-dom
 * element writes out the whole document in its message, hundreds of megabytes over many seconds,
 * which stalls a `waitFor` far past its timeout.
 */
export function pendingWindow(container: HTMLElement) {
  return container.querySelector("[data-window-pending]")?.getAttribute("data-window-pending");
}

/**
 * Waits `ms`: long enough for a read the page should not send to show up. Only a wait for
 * something that must not happen uses it; a wait for something that must happen waits for it.
 */
export function pause(ms: number) {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

/** A TanStack Query timer of a minute or more, kept until `passFiveMinutes`. */
interface LongTimer {
  run: () => void;
  [Symbol.toPrimitive]: () => number;
}
// Bun shares this module between the test files of one process. TanStack Query warns when its
// timer provider changes after use, so the provider below is set once per process; it keeps long
// timers only while a file asks (`browserQueryTimers`) and passes every other timer to the platform.
const longTimers = new Set<LongTimer>();
let keepLongTimers = false;
let providerSet = false;
const provider: TimeoutProvider = {
  setTimeout: (run, ms) => {
    if (!keepLongTimers || ms < 60_000) return setTimeout(run, ms);
    const timer = { run, [Symbol.toPrimitive]: () => -1 };
    longTimers.add(timer);
    return timer;
  },
  clearTimeout: (timer) => {
    if (!longTimers.delete(timer as LongTimer)) clearTimeout(timer as number | undefined);
  },
  setInterval: (run, ms) => setInterval(run, ms),
  clearInterval: (interval) => clearInterval(interval as number | undefined),
};

/**
 * TanStack Query as in a browser, where it removes an answer that no page observes 5 minutes after
 * its last observer goes (`gcTime`); under Bun it takes itself for a server and keeps every answer.
 * Its timers of a minute or more wait until `passFiveMinutes`, which runs them as if that time had
 * passed; shorter ones, such as `staleTime`'s 30 s, run as they are set. Call it before the page
 * makes its query client; the file's `afterAll` undoes it.
 */
export function browserQueryTimers() {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  keepLongTimers = true;
  if (!providerSet) timeoutManager.setTimeoutProvider(provider);
  providerSet = true;
  afterAll(() => {
    keepLongTimers = false;
    longTimers.clear();
    environmentManager.setIsServer(() => wasServer);
  });
  return {
    /** Runs the long timers set so far, as five minutes later. */
    passFiveMinutes() {
      for (const timer of [...longTimers]) {
        longTimers.delete(timer);
        timer.run();
      }
    },
  };
}
