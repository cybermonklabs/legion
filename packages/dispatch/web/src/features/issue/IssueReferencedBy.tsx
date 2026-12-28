import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useId, useRef, useState } from "react";

import type { IssueDetails } from "../../api/types";
import { ReferenceDisclosure } from "../issue-page/ChoiceSwapRange";
import { useRetryHandOff } from "../issue-page/details-error";
import { useListPages } from "../issue-page/details-list-pages";
import { referencedByControlName } from "../issue-page/details-names";
import { listedEdges, ReferencedBy } from "../refs/ReferencedBy";
import { referencesQuery } from "../refs/reference-target";
import { buildDispatchReference } from "../refs/routes";
import { issueControlStart } from "./issue-control-look";

/**
 * What references the issue, at the foot of the page, which both issue pages draw under their
 * body (the design's Part 2, 11.3: "'Referenced by (N)' at the foot of the page"; 11.4 takes it
 * out of the header and of Details, and 11.2 leaves the sidebar's About with Opened by and
 * Updated alone).
 *
 * The issue read need not provide a count. The disabled observer reads the cached list
 * without fetching it, so only the disclosure opens a read. Count the same rows the
 * reader can see, excluding the issue's own conversation, before paging by 20.
 *
 * A read of the list that failed says so with its Retry, which the reader can press again and
 * again, as it did in the panel this list came from (root R22, decision 209): the line stands
 * while the read stands failed, so a refresh that fails over the list it holds draws none; Retry
 * is never disabled, since Chromium would drop a keyboard reader's focus to the page's body, and
 * while the read it sent is out it takes no press and joins that read; and as the line goes with
 * the answer to the reader's own press, the focus goes on in the row: to the first reference the
 * answer drew, else to this control (`useRetryHandOff`).
 */
export function IssueReferencedBy({
  issue,
  room = "mt-6",
}: {
  issue: Pick<IssueDetails, "key" | "referenced_by_count">;
  /** The room above it, which the page gives: 24 px under the body (today's page), and 12 px
   *  under an outline whose last row already carries 12 px below it, so the room a reader sees
   *  is the same 24 px, a step of the spacing scale (the design's Part 3, 15.1; step 9's
   *  review, fix 22). */
  room?: string;
}): ReactNode {
  const disclosure = useContext(ReferenceDisclosure);
  const [localOpen, setLocalOpen] = useState(false);
  const open = disclosure?.open ?? localOpen;
  const panelId = useId();
  const box = useRef<HTMLDivElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const reference = buildDispatchReference({ key: issue.key, kind: "issue" });
  const read = useQuery({ ...referencesQuery(reference), enabled: false });
  const listed = listedEdges(read.data?.edges, reference, true)?.length;
  const pages = useListPages();
  // As the line goes with the answer to the reader's own press, the focus goes on in the row: to
  // the first reference the answer drew, else to this control; at a count of 0 the row draws no
  // control, so it stays on the page's body.
  const retry = useRetryHandOff(
    () => box.current?.querySelector<HTMLElement>("a[href]") ?? control.current
  );
  return (
    // A plain box: the list the control opens is the region named "Referenced by"
    // (`ReferencedBy`), so nothing above it takes that name twice.
    <div className={`min-w-0 space-y-2 ${room}`} data-issue-references="" data-testid="issue-footer-references" ref={box}>
      <button
        aria-controls={panelId}
        aria-expanded={open}
        // A ghost control that starts the page's last line: its words stand on the column's
        // own edge, where its padding set them 8 px inside it (the design's Part 5, 21.2
        // rule 1; step 9's review, fix 18; the triage's item 42).
        className={issueControlStart}
        onClick={disclosure?.toggle ?? (() => setLocalOpen((shown) => !shown))}
        ref={control}
        type="button"
      >
        {referencedByControlName(listed)}
      </button>
      {open ? (
        <ReferencedBy
          page
          pages={pages}
          reference={reference}
          toggle={{ id: panelId }}
          {...retry}
        />
      ) : null}
    </div>
  );
}
