/** The layout rows' waits for a page to settle: until no read of its current document has been
 *  in flight for a while (`waitForQuietRequests`, and `drainLayoutRequests` before a recording
 *  row leaves a document), until no box it draws moves (`boxesStill`), and both before an
 *  equal-B comparison reads a body (`settleForComparison`). The ordinary route reading
 *  (`e2e/layout-check.ts`) and the equal-frame reading (`e2e/layout-equal-frame.ts`) both wait
 *  with them. */
import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import type { RouteAnsweredRequests } from "./review-routes";
import { stubRecording } from "./stub/selection";

/** Polls until two animation frames pass in which no element `selector` matches moves, changes
 *  size, appears or disappears; with `withVisibility`, nor changes its `visibility`. */
export async function boxesStill(
  page: Page,
  selector: string,
  message: string,
  withVisibility: boolean
): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(
          ({ selector, withVisibility }) => {
            const boxes = () =>
              [...document.querySelectorAll(selector)]
                .map((element) => {
                  const { height, width, x, y } = element.getBoundingClientRect();
                  const box = `${x},${y},${width},${height}`;
                  return withVisibility ? `${box},${getComputedStyle(element).visibility}` : box;
                })
                .join(";");
            const before = boxes();
            const still = Promise.withResolvers<boolean>();
            requestAnimationFrame(() =>
              requestAnimationFrame(() => still.resolve(boxes() === before))
            );
            return still.promise;
          },
          { selector, withVisibility }
        ),
      { intervals: [50], message, timeout: expectTimeout }
    )
    .toBe(true);
}

/** A document's reads must stay quiet this long to allow requests chained on earlier answers
 *  (a pull request's check runs, then its workflow runs, `GitHubLink.tsx`) to start. */
const READS_QUIET_MS = 250;

/** Returns when no reads from the current document have been in flight for `READS_QUIET_MS`,
 *  or at `timeout`. The CDP tracker counts a read until loadingFinished or loadingFailed,
 *  not just until its headers arrive, and leaves out replaced documents' reads. */
export async function waitForQuietRequests(
  inFlight: RouteAnsweredRequests["inFlight"],
  timeout = expectTimeout
): Promise<void> {
  const deadline = performance.now() + timeout;
  let quietSince: number | undefined;
  for (;;) {
    const now = performance.now();
    if ((await inFlight()).length > 0) {
      quietSince = undefined;
    } else {
      quietSince ??= now;
      if (now - quietSince >= READS_QUIET_MS) return;
    }
    const remaining = deadline - performance.now();
    if (remaining <= 0) return;
    // Pace the checks, without sleeping past the deadline.
    await sleep(Math.min(50, remaining));
  }
}

/** Before a recording row leaves a document, gives its reads time to finish their bodies for
 *  the HAR recorder. Replay does not write a recording and skips this wait. */
export async function drainLayoutRequests(
  inFlight: RouteAnsweredRequests["inFlight"]
): Promise<void> {
  if (stubRecording()) await waitForQuietRequests(inFlight);
}

/** Lets reads finish before waiting for boxes inside `[data-issue-page]` to stop moving,
 *  appearing or disappearing over two frames. The read wait gives up at its bound. The box wait
 *  fails the reading at its bound. Equal-B comparisons read two documents; late header reads,
 *  pull-request checks and label reflow must finish before either body's snapshot is taken.
 *  Settling the page is separate from comparing its body subtree. */
export async function settleForComparison(
  page: Page,
  inFlight: RouteAnsweredRequests["inFlight"]
): Promise<void> {
  await waitForQuietRequests(inFlight);
  await boxesStill(page, "[data-issue-page] *", "the issue page stopped moving", true);
}
