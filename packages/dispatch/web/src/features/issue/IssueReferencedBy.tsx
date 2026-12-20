import { type ReactNode, useId, useRef, useState } from "react";

import type { IssueDetails } from "../../api/types";
import { dsGhostControlStart } from "../../components/design-controls";
import { textSecondaryHoverToPrimary } from "../../theme/classes";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { useRetryHandOff } from "../issue-page/details-error";
import { useListPages } from "../issue-page/details-leaves";
import { referencedByControlName } from "../issue-page/details-names";
import { ReferencedBy } from "../refs/ReferencedBy";
import { buildDispatchReference } from "../refs/routes";

/**
 * What references the issue, at the foot of today's page, under its body (the design's Part 2,
 * 11.3: "'Referenced by (N)' at the foot of the page"; 11.4 takes it out of the header and of
 * Details, and 11.2 leaves the sidebar's About with Opened by and Updated alone).
 *
 * The control names the issue's own count (`referenced_by_count`), as Details named it, before
 * any read: this reads nothing itself until it is pressed. The list it opens is every reference
 * that count holds, the issue's own asks, comments and messages among them, since today's page
 * has no outline that holds them instead. A count of zero is a fact and not an affordance, as it
 * is on a card: opening it would only say that nothing references the issue. The list's rows are
 * drawn 20 at a time, as one list whatever source they cite from (`pages`).
 *
 * A read of the list that failed says so with its Retry, which the reader can press again and
 * again, as it did in the panel this list came from (root R22, decision 209): the line stands
 * while the read stands failed, so a refresh that fails over the list it holds draws none; Retry
 * is never disabled, since Chromium would drop a keyboard reader's focus to the page's body, and
 * while the read it sent is out it takes no press and joins that read; and as the line goes with
 * the answer to the reader's own press, the focus goes on in the row: to the first reference the
 * answer drew, else to this control (`useRetryHandOff`). At a count of 0 the row draws no
 * control, so an answer with nothing to list leaves the focus on the page's body, as it does on
 * every page where nothing answers a loss.
 */
export function IssueReferencedBy({
  issue,
}: {
  issue: Pick<IssueDetails, "key" | "referenced_by_count">;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const box = useRef<HTMLDivElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const reference = buildDispatchReference({ key: issue.key, kind: "issue" });
  const pages = useListPages();
  // As the line goes with the answer to the reader's own press, the focus goes on in the row: to
  // the first reference the answer drew, else to this control; at a count of 0 the row draws no
  // control, so it stays on the page's body.
  const retry = useRetryHandOff(
    () => box.current?.querySelector<HTMLElement>("a[href]") ?? control.current
  );
  return (
    // The closed foot can draw before the Spec during a page-choice swap. Keep it out of native
    // scroll anchoring; the opened reference list keeps the browser's default.
    <div
      className={`mt-6 min-w-0 space-y-2 ${open ? "" : "[overflow-anchor:none]"}`}
      data-issue-references=""
      ref={box}
    >
      {issue.referenced_by_count === 0 ? (
        <span className={`inline-flex h-7 items-center text-sm ${textMutedOnSurface}`}>
          {referencedByControlName(0)}
        </span>
      ) : (
        <button
          aria-controls={panelId}
          aria-expanded={open}
          // A ghost control that starts the page's last line: its words stand on the column's
          // own edge, where its padding set them 8 px inside it (the design's Part 5, 21.2
          // rule 1; step 9's review, fix 18; the triage's item 42).
          className={`${dsGhostControlStart} ${textSecondaryHoverToPrimary}`}
          onClick={() => setOpen((shown) => !shown)}
          ref={control}
          type="button"
        >
          {referencedByControlName(issue.referenced_by_count ?? undefined)}
        </button>
      )}
      {open ? (
        <ReferencedBy pages={pages} reference={reference} toggle={{ id: panelId }} {...retry} />
      ) : null}
    </div>
  );
}
