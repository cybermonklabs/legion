import { performance } from "node:perf_hooks";

import type { CDPSession, Page } from "@playwright/test";

import { type TaskTimeRead, withinBound } from "./bounds";
import { failureLine } from "./orchestration";

/** A dedicated Performance session, or the failure that left its reads unavailable. */
export type TaskTimeSession =
  | { readonly state: "enabled"; readonly cdp: CDPSession }
  | { readonly state: "rejected"; readonly detail: string };

/** Opens one Performance session before the tab navigates. A failed open or enable leaves no
 *  numeric reading, rather than stopping the measure or substituting zero. */
export async function openTaskTime(page: Page): Promise<TaskTimeSession> {
  let cdp: CDPSession | undefined;
  try {
    cdp = await page.context().newCDPSession(page);
    await cdp.send("Performance.enable");
    return { cdp, state: "enabled" };
  } catch (error) {
    await cdp?.detach().catch(() => undefined);
    return { detail: failureLine(error), state: "rejected" };
  }
}

/** Reads cumulative main-thread task time within `ms` of Node wall time. Chromium reports
 *  seconds: convert once here. The answer's timestamp is never a page-clock reading. */
export async function readTaskTime(
  session: TaskTimeSession | undefined,
  ms: number
): Promise<TaskTimeRead> {
  if (session === undefined) return { state: "missing" };
  if (session.state === "rejected") return session;
  try {
    const answer = await withinBound(
      session.cdp.send("Performance.getMetrics").then(({ metrics }): TaskTimeRead => {
        const answeredAtMs = performance.now();
        const duration = metrics.find((metric) => metric.name === "TaskDuration")?.value;
        return typeof duration === "number" && Number.isFinite(duration)
          ? { answeredAtMs, ms: duration * 1000, state: "read" }
          : { state: "no-task-duration" };
      }),
      ms
    );
    return answer.settled ? answer.value : { state: "unanswered" };
  } catch (error) {
    return { detail: failureLine(error), state: "rejected" };
  }
}
