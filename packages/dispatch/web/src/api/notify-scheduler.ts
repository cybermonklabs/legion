import { defaultScheduler } from "@tanstack/react-query";

/**
 * A scheduler for TanStack Query's notify manager (`notifyManager.setScheduler`) that tells the
 * notifications queued in one task together, in one later task. The first notification queued
 * while no run waits asks `later`, by default TanStack's own zero-delay timer (`defaultScheduler`),
 * for a run; every one queued before that run starts joins it, and the run tells them in the
 * order they were queued. One queued while the run is telling waits for a new run. One that
 * throws is passed to `report`, by default as an uncaught error, as its own timer would have
 * reported it, and the rest of the run are still told.
 *
 * The notify manager's own scheduler sets a timer of its own for each query's notifications, so
 * when one task answers many queries, as the page's read of several records does, each query's
 * observers are told in a task of their own and can force a React commit of their own. Told in
 * one task, their updates can be batched by React instead. The app's entry (`main.tsx`) installs
 * it; the unit tests keep their own scheduler (`__tests__/setup.ts`).
 *
 * `queued()` is how many notifications wait for a run and have not been told, which the test
 * build's activity reading (`api/query-activity.ts`) counts: a notification still queued can
 * start a read once it is told, so a page that holds one has not finished loading.
 */
export interface OneTaskScheduler {
  (notify: () => void): void;
  queued(): number;
}

export function oneTaskNotifications(
  later: (run: () => void) => void = defaultScheduler,
  report: (error: unknown) => void = reportError
): OneTaskScheduler {
  let waiting: (() => void)[] = [];
  const tellWaiting = () => {
    const queued = waiting;
    waiting = [];
    for (const tell of queued) {
      try {
        tell();
      } catch (error) {
        report(error);
      }
    }
  };
  const schedule = (notify: () => void) => {
    waiting.push(notify);
    if (waiting.length === 1) later(tellWaiting);
  };
  return Object.assign(schedule, { queued: () => waiting.length });
}
