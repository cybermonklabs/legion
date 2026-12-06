import { createContext, type ReactNode, useCallback, useContext, useState } from "react";

import { pageFailedText, pageSmallControl } from "../../../theme/classes";
import { pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";

/** The Retry of a failed read's line, the one control the line draws. */
export const FAILED_READ_RETRY = "[data-failed-read] button";

/**
 * What a failed read's line calls as it leaves the page with the focus in it: the box the stage
 * draws its slot in (`StageBox`, `stage.tsx`) - a view's, in `ViewStage`, and the outline's -
 * puts the focus back in that view or that outline. Once the line is off the page the browser
 * has moved the focus to the page's body, where nothing says where it was, so the line says it
 * while it still holds it. Outside a stage there is none, and the focus goes with the line.
 */
export const FailedLineLeaves = createContext<(() => void) | undefined>(undefined);

export interface FailedReadLineProps {
  /** Which failure the line says, which keys its alert: a read's `errorUpdateCount`, as the
   *  outline gives it for a read its rows come from (`outline-reads.ts`); for the names,
   *  `NamesFailure.failure`; or for an address's item whose read failed, the failures of that
   *  read since the address was followed (`address-target.ts`'s landing `failure`, through
   *  `slots/body.tsx`'s `ItemReadFailed`). The last two are no read's own count. Where it is not
   *  given, the line counts the failures it sees itself: each run it saw end while it stayed
   *  drawn failed again. */
  failure?: number;
  /** What the view says of the read that failed, in the page's words. */
  message: string;
  /** Asks that read alone again. */
  onRetry: () => void;
  /** Whether the read runs again (TanStack Query's `isFetching`). */
  retrying: boolean;
  /** Where false, the message carries no live role, so a screen reader does not say it. */
  speaks?: boolean;
}

/**
 * A read that failed before it first answered, as every view drawn in the stage and the outline
 * are to say it: one line in the page's words and its failed colour, with a Retry that asks that
 * read alone again. A view, and the outline, draw one per failed read, in the order they give
 * their reads, over their tree and never in it: an alert inside a tree would break the tree's
 * own structure of rows.
 *
 * Retry is never disabled, since Chromium moves the focus of a control it disables to the page's
 * body: while the read runs again it reads busy (`aria-busy`, and a quieter look), and a press
 * then asks nothing again, since the run under way already asks it and a second request would
 * only cancel that one and start it over. A view may keep the line drawn while its read runs
 * again, as the outline does, so each failure draws the alert afresh (`failure`), and a screen
 * reader says it again even in the same words; it keys the alert alone, so Retry stays the same
 * button, with its focus.
 *
 * When the line leaves the page with the focus in it, its read answered or out again, it tells
 * the box the stage draws the view or the outline in (`StageBox`), which hands the focus on only
 * where the reader's own press of this Retry took the line away: to the next failed read's
 * Retry, the tree's tab-stop row where rows came, or the tree itself while a read is out, unless
 * something else took the focus in that render. A line a read nobody asked for takes away leaves
 * the focus on the page's body (R4, decision 645).
 */
export function FailedReadLine({
  failure,
  message,
  onRetry,
  retrying,
  speaks = true,
}: FailedReadLineProps): ReactNode {
  const leaves = useContext(FailedLineLeaves);
  // The failures the line has seen while drawn, for a view that names none: a run it saw end left
  // the line drawn, so the read failed again.
  const [seen, setSeen] = useState({ failures: 0, retrying });
  let next = seen;
  if (seen.retrying !== retrying) {
    next = { failures: seen.retrying ? seen.failures + 1 : seen.failures, retrying };
    setSeen(next);
  }
  // One function for every render, so React runs its cleanup only when the line leaves the page.
  // React runs that cleanup before it takes the line off the page, while the focus is still in it.
  const line = useCallback(
    (element: HTMLDivElement | null) =>
      element === null
        ? undefined
        : () => {
            if (element.contains(document.activeElement)) leaves?.();
          },
    [leaves]
  );
  return (
    <div className="flex flex-wrap items-center gap-3 text-sm" data-failed-read="" ref={line}>
      <p
        className={pageFailedText}
        key={failure ?? next.failures}
        role={speaks ? "alert" : undefined}
      >
        {message}
      </p>
      <button
        aria-busy={retrying || undefined}
        className={`${pageSmallControl} aria-busy:opacity-50`}
        onClick={() => {
          if (!retrying) onRetry();
        }}
        type="button"
        {...pageChrome}
      >
        {CONTROL_LABELS.retry}
      </button>
    </div>
  );
}

/**
 * Each failed read's line of a view (`lines`), in the order given: a `FailedReadLine`, each in an
 * element of its own that names its read, by `nameAttribute` set to the line's `key`, so one read's
 * line is found by that name. The Plan view and the Verification view draw their lines by it.
 */
export function NamedFailedReadLines({
  className,
  lines,
  nameAttribute,
}: {
  /** The classes of the element each line stands in, which has none where this is undefined. */
  readonly className?: string;
  /** Each line: the key that names its read, and what its `FailedReadLine` says and asks. */
  readonly lines: readonly {
    readonly failure: number;
    readonly key: string;
    readonly message: string;
    readonly retry: () => void;
    readonly retrying: boolean;
  }[];
  /** The attribute of the element each line stands in that names its read. */
  readonly nameAttribute: `data-${string}`;
}): ReactNode {
  return lines.map((line) => (
    <div className={className} {...{ [nameAttribute]: line.key }} key={line.key}>
      <FailedReadLine
        failure={line.failure}
        message={line.message}
        onRetry={line.retry}
        retrying={line.retrying}
      />
    </div>
  ));
}
