import type { ReactNode } from "react";

import { pageFailedText, pageHeaderControl, pageQuietText } from "../../theme/classes";
import { pageChrome } from "../issue-page/page-structure";
import { CONTROL_LABELS, STATE_LINES, VIEW_LOADING_LINES } from "../issue-page/page-words";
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

/** `names` as one phrase, in the order given: "a", "a and b", "a, b and c", joined as
 *  `view-loading-line.tsx`'s `listed` joins them. */
function listed(names: readonly string[]): string {
  let phrase = names[0] ?? "";
  for (let at = 1; at < names.length; at += 1) {
    phrase += at === names.length - 1 ? ` ${VIEW_LOADING_LINES.and} ` : ", ";
    phrase += names[at];
  }
  return phrase;
}

/**
 * What a count's place draws while the count waits (dispatch://INFRA-6626 R2): while reads it is
 * made from are out, one line in the page's quiet text that names each of them in the count's
 * order, "Loading the questions and who you are…", a status the screen reader says; where a read
 * failed, the line of each read that failed, in the page's words and its failed colour, with a
 * Retry that reads that one read again. Nothing for a count that is drawn.
 *
 * It draws the new page's two lines in their exact form and words, `ViewLoadingLine`
 * (`issue-page/view-loading-line.tsx`) and `FailedReadLine` (`issue-page/slots/failed-read-line.tsx`),
 * without importing either: today's page loads Dashboard as a chunk of its own, which gains no
 * module of the new page beyond its word list (R4). Retry is never disabled, as on that line:
 * while the read runs again it reads busy, and a press then asks nothing again.
 */
export function CountWaitLine({ wait }: { wait: CountWait }): ReactNode {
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
          {`${VIEW_LOADING_LINES.loading} ${listed(wait.reads.map((read) => VIEW_LOADING_LINES.dashboard[read]))}…`}
        </p>
      );
    case "failed":
      return wait.reads.map(({ read, standing }) => (
        <div className="flex flex-wrap items-center gap-3 text-sm" data-failed-read="" key={read}>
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
