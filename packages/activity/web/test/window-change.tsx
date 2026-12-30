import { afterAll, afterEach, setSystemTime } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import {
  environmentManager,
  type QueryClient,
  QueryClientProvider,
  type TimeoutProvider,
  timeoutManager,
} from "@tanstack/react-query";
import type { render as renderPage } from "@testing-library/react";
import { type Selection, selectionFrom } from "../../shared/contract";
import {
  parseReadTag,
  pendingAttribute,
  type ReadTag,
  readHeader,
} from "../../shared/page-markers";
import { offeredWindows } from "../src/offered-windows";
import { activityQueryClient } from "../src/query-client";
import type { SurfaceDescriptor } from "../src/surface";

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
 * `fetch` does. Install it after `registerDom`, which installs its own globals. After the file's
 * tests it puts back Bun's own fetch, which the registration took before the window replaced it.
 */
export function windowPage(
  { render, nativeFetch }: { render: typeof renderPage; nativeFetch: typeof fetch },
  surface: SurfaceDescriptor,
  answer: (url: URL) => Response | Promise<Response>
) {
  const sent: URL[] = [];
  const answered: URL[] = [];
  const signals = new Map<URL, AbortSignal>();
  const tags = new Map<URL, ReadTag | null>();
  let holding: ((url: URL) => boolean) | undefined;
  const held: (() => void)[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://activity.test");
    sent.push(url);
    tags.set(url, parseReadTag(new Headers(init?.headers).get(readHeader)));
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
    globalThis.fetch = nativeFetch;
  });
  afterEach(() => {
    holding = undefined;
    for (const done of held.splice(0)) done();
  });

  return {
    /** The reads the page sent, and those answered, in order. */
    sent,
    answered,
    /** The signal each read of `sent` was sent with. */
    signals,
    /** The tag each read of `sent` was sent with. */
    tags,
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
  return container.querySelector(`[${pendingAttribute}]`)?.getAttribute(pendingAttribute);
}

/** Parses the real control's offered windows through the address parser. */
export function offeredSelections(scope: Selection["scope"]) {
  return offeredWindows.map(({ hours }) => ({
    scope,
    window: selectionFrom(new URLSearchParams({ hours: String(hours) })).window,
  }));
}

/** Runs the frame and following task in which a page can start its reads ahead. */
export async function flushReadAhead() {
  let advanced = false;
  requestAnimationFrame(() =>
    setTimeout(() => {
      advanced = true;
    }, 0)
  );
  await until("the read-ahead frame and task to run", () => advanced);
}

interface LongTimer {
  due: number;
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
    const timer = { due: Date.now() + ms, run, [Symbol.toPrimitive]: () => -1 };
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
 * The fixture advances queued long timers with the wall clock, including cache eviction.
 */
export function browserQueryTimers() {
  const wasServer = environmentManager.isServer();
  environmentManager.setIsServer(() => false);
  keepLongTimers = true;
  if (!providerSet) timeoutManager.setTimeoutProvider(provider);
  providerSet = true;
  afterEach(() => setSystemTime());
  afterAll(() => {
    keepLongTimers = false;
    longTimers.clear();
    environmentManager.setIsServer(() => wasServer);
  });
  return {
    /** Moves the clock and runs the long timers due by the new time. */
    moveClock(ms: number) {
      setSystemTime(new Date(Date.now() + ms));
      for (const timer of [...longTimers]) {
        if (timer.due > Date.now()) continue;
        longTimers.delete(timer);
        timer.run();
      }
    },
  };
}
