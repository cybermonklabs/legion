import { CREDENTIAL_POLL_INTERVAL_MS } from "../web/src/features/credentials/pending";
import { AGENT_REGISTRY_POLL_MS } from "../web/src/features/refs/agent-registry";
import type { Page } from "./test";

/** The page's two polls: the Inbox's credential list (`credentialPendingQuery`,
 *  `web/src/features/credentials/pending.ts`) and the agent registry (`AgentRegistryPoller`,
 *  `web/src/features/refs/agent-registry.ts`). Each is a TanStack query whose `refetchInterval` is
 *  a `setInterval` of 15 s (`QueryObserver`'s `#updateRefetchInterval`), which TanStack starts
 *  again only when that query's own observer subscribes, changes its options or sees its own query
 *  update. An issue's status write refreshes neither query - `eventRefreshTargets` names no
 *  credential key, and the one `agents` key it names is `["agents", "issue-picker"]`, exactly - so
 *  it neither starts nor resets either timer. A window that spans a tick holds that tick's read,
 *  which no write sent: two runs of the status writes row counted one against the move to done,
 *  the credential list once and the registry once. */
export const TIMED_POLLS: readonly string[] = ["/api/v1/credential-requests", "/api/v1/agents"];

/** The intervals of `TIMED_POLLS`, which two constants hold apart (`pending.ts` says why). */
export const POLL_INTERVALS_MS: readonly number[] = [
  CREDENTIAL_POLL_INTERVAL_MS,
  AGENT_REGISTRY_POLL_MS,
];

/** The header `tagTimedPolls` puts on a read that a page starts on a poll's own timer. */
export const TIMED_POLL_HEADER = "x-dispatch-e2e-timed-poll";

/** Where `tagTimedPolls` counts, on the page's `window`, the poll intervals it has wrapped, and
 *  keeps the function that puts the page's own methods back. */
export const TIMED_POLL_COUNT = "dispatchE2eTimedPollIntervals";

/**
 * Tags each read `page` starts on a poll's own timer, so a counted window can leave those reads
 * out and still count the same paths whenever anything else sends them.
 *
 * A poll's read no longer reaches `fetch` inside its timer's callback: it is a background read, so
 * `DispatchApiClient` waits for the browser's shared budget before each attempt
 * (`web/src/api/background-admission.ts`), and the attempt is handed to transport only after the
 * callback has returned. What the read does make inside the callback is its own deadline: the
 * interval calls `Query.fetch`, which runs the query function at once (`createRetryer`'s
 * `start`), and the query function reaches `DispatchApiClient.exchange` through `read` and `json`
 * with no `await` before `exchange` builds the request's deadline `AbortController`. That
 * controller's signal - alone, or inside the `AbortSignal.any` that joins it with a caller's - is
 * the signal the request is later sent with, after the admission wait.
 *
 * So the script marks every signal made while the callback of an interval of `POLL_INTERVALS_MS`
 * runs (an `AbortController` built then, and an `AbortSignal.any` built then or over a marked
 * signal), and `fetch` puts `TIMED_POLL_HEADER` on a request whose signal is marked, or that starts
 * inside such a callback, as one did before the admission. A read a write or an event sets off is
 * built elsewhere - in the event feed's batch timeout, a render or an effect - with a signal of
 * its own, and carries no tag. The page's own `AbortController`, `AbortSignal.any`, `setInterval`
 * and `fetch` stay what answers: the wrappers only mark and tag, and `TIMED_POLL_COUNT`'s
 * `restore` puts the originals back. The script is added after `page.clock.install()`, whose own
 * script runs first, so it wraps the clock's `setInterval`; `TIMED_POLL_COUNT` says whether it
 * did.
 */
export async function tagTimedPolls(page: Page): Promise<() => Promise<void>> {
  await page.addInitScript(
    ({ count, delays, header }) => {
      let running = 0;
      const timed = new WeakSet<AbortSignal>();
      const setIntervalOf = window.setInterval;
      const fetchOf = window.fetch;
      const AbortControllerOf = window.AbortController;
      const anyOf = AbortSignal.any;
      class TimedAbortController extends AbortControllerOf {
        constructor() {
          super();
          if (running > 0) timed.add(this.signal);
        }
      }
      const wrapped = {
        started: 0,
        restore: () => {
          window.setInterval = setIntervalOf;
          window.fetch = fetchOf;
          window.AbortController = AbortControllerOf;
          AbortSignal.any = anyOf;
        },
      };
      Object.assign(window, { [count]: wrapped });
      window.AbortController = TimedAbortController;
      AbortSignal.any = (signals: Iterable<AbortSignal>) => {
        const joined = [...signals];
        const signal = anyOf.call(AbortSignal, joined);
        if (running > 0 || joined.some((one) => timed.has(one))) timed.add(signal);
        return signal;
      };
      window.setInterval = ((handler: TimerHandler, timeout?: number, ...rest: unknown[]) => {
        if (typeof handler !== "function" || !delays.includes(Number(timeout))) {
          return setIntervalOf(handler, timeout, ...rest);
        }
        const callback = handler;
        wrapped.started += 1;
        const tick = (...args: unknown[]) => {
          running += 1;
          try {
            callback(...args);
          } finally {
            running -= 1;
          }
        };
        return setIntervalOf(tick, timeout, ...rest);
      }) as typeof window.setInterval;
      window.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
        const signal = init?.signal ?? (input instanceof Request ? input.signal : undefined);
        if (running === 0 && (signal == null || !timed.has(signal))) return fetchOf(input, init);
        const headers = new Headers(
          init?.headers ?? (input instanceof Request ? input.headers : undefined)
        );
        headers.set(header, "1");
        return fetchOf(input, { ...init, headers });
      }) as typeof window.fetch;
    },
    { count: TIMED_POLL_COUNT, delays: POLL_INTERVALS_MS, header: TIMED_POLL_HEADER }
  );
  return () => page.evaluate((count) => Reflect.get(window, count).restore(), TIMED_POLL_COUNT);
}
