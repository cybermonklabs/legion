import { type ReactNode, type RefObject, useCallback, useLayoutEffect, useRef } from "react";

import { focusLost } from "../../components/focus-place";
import { pageFailedText, pageHeaderControl, pageQuietText } from "../../theme/classes";
import { pageChrome } from "../issue-page/page-structure";
import {
  CONTROL_LABELS,
  loadingSentence,
  STATE_LINES,
  VIEW_LOADING_LINES,
} from "../issue-page/page-words";
import type { CountWait, DashboardRead } from "./count-waits";

/** What the line of a read that failed says of it, as every other failed read's line of the
 *  page names it. */
const FAILED_LINES: Readonly<Record<DashboardRead, string>> = {
  asks: STATE_LINES.asks_unreadable,
  changes: STATE_LINES.decision_changes_unreadable,
  coverage: STATE_LINES.coverage_unreadable,
  decisions: STATE_LINES.issue_decisions_unreadable,
  issue: STATE_LINES.issue_unreadable,
  replies: STATE_LINES.unread_threads_unreadable,
  results: STATE_LINES.results_unreadable,
  viewer: STATE_LINES.viewer_unreadable,
};

/**
 * Where the focus goes when a failed line leaves the page with the focus on its Retry, its read
 * answered: to `target`, the count's own control, once it is drawn, as the new page's failed line
 * hands its focus on (`FailedLineLeaves`, `issue-page/slots/failed-read-line.tsx`). Once the line
 * is off the page the browser has put the focus on the body, where nothing says where it was, so
 * the line notes it while it still holds it, and the count's next commit that draws `target`
 * focuses it, unless the reader has put the focus elsewhere by then: a tile draws its button only
 * once its count is drawn, which can be commits after its failed line left. Returns the ref the
 * count puts on each failed line (`CountWaitLine`'s `lineRef`), one function for every render,
 * so React runs its cleanup only when the line leaves the page, and runs it before it takes the
 * line off, while the focus is still in it.
 */
export function useFailedLineHandOff(
  target: RefObject<HTMLElement | null>
): (line: HTMLElement | null) => (() => void) | undefined {
  const owed = useRef(false);
  useLayoutEffect(() => {
    const control = target.current;
    if (!owed.current || control === null) return;
    owed.current = false;
    if (focusLost()) control.focus();
  });
  return useCallback(
    (line: HTMLElement | null) =>
      line === null
        ? undefined
        : () => {
            if (line.contains(document.activeElement)) owed.current = true;
          },
    []
  );
}

/**
 * What a count's place draws while the count waits: while reads it is made from are out, one line
 * in the page's quiet text that names each of them in the count's order, "Loading the questions
 * and who you are…", a status the screen reader says; where a read failed, the line of each read
 * that failed, in the page's words and its failed colour, with a Retry that reads that one read
 * again. Nothing for a count that is drawn.
 *
 * It draws the new page's two lines in their exact form, `ViewLoadingLine`
 * (`issue-page/view-loading-line.tsx`) and `FailedReadLine` (`issue-page/slots/failed-read-line.tsx`),
 * without importing either: today's page loads Dashboard as a chunk of its own, which gains no
 * module of the new page beyond its word list. The loading line's words are the word list's one
 * sentence (`loadingSentence`). Retry is never disabled, as on that line. While its read runs
 * again the failed line stays, its Retry reads busy (`aria-busy`) and a press asks nothing again;
 * a read that fails again keeps the line, and its alert says the failure again; the line leaves
 * once the read answers (`readStanding`). Each failed line takes `lineRef`
 * (`useFailedLineHandOff`), which hands the focus on when the line leaves with it.
 */
export function CountWaitLine({
  lineRef,
  wait,
}: {
  lineRef: (line: HTMLElement | null) => (() => void) | undefined;
  wait: CountWait;
}): ReactNode {
  switch (wait.kind) {
    case "drawn":
      return null;
    case "loading":
      return (
        <p
          className={`py-1 text-sm leading-5 ${pageQuietText}`}
          data-view-loading=""
          role="status"
          {...pageChrome}
        >
          {loadingSentence(wait.reads.map((read) => VIEW_LOADING_LINES.dashboard[read]))}
        </p>
      );
    case "failed":
      return wait.reads.map(({ read, standing }) => (
        <div
          className="flex flex-wrap items-center gap-3 text-sm"
          data-failed-read=""
          key={read}
          ref={lineRef}
        >
          <p className={pageFailedText} key={standing.failure} role="alert">
            {FAILED_LINES[read]}
          </p>
          <button
            aria-busy={standing.retrying || undefined}
            className={`${pageHeaderControl} aria-busy:opacity-50`}
            onClick={() => {
              if (!standing.retrying) standing.retry();
            }}
            type="button"
            {...pageChrome}
          >
            {CONTROL_LABELS.retry}
          </button>
        </div>
      ));
  }
}
