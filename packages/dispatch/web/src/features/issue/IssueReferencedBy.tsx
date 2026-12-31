import { type ReactNode, useContext, useId, useRef, useState } from "react";

import type { IssueDetails } from "../../api/types";
import { IssueReferencedBy as PagedReferences } from "../refs/IssueReferencedBy";
import { useReferencedByMargin } from "../refs/referenced-by-pages";
import { buildDispatchReference } from "../refs/routes";
import { useRetryHandOff } from "./details-error";
import { referencedByControlName } from "./details-names";
import { issueControlStart } from "./issue-control-look";
import { useListPages } from "./list-pages";
import { ReferenceDisclosure } from "./reference-disclosure";

/** The page footer uses the Details reference rules and reads rows when the reader opens it. */
export function IssueReferencedBy({
  issue,
  room = "mt-6",
}: {
  issue: Pick<IssueDetails, "key" | "referenced_by_count">;
  /** Tabs needs 24 px above the footer. Outline's last row already supplies 12 px. */
  room?: string;
}): ReactNode {
  const disclosure = useContext(ReferenceDisclosure);
  const [localOpen, setLocalOpen] = useState(false);
  const open = disclosure?.open ?? localOpen;
  const panelId = useId();
  const box = useRef<HTMLDivElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const reference = buildDispatchReference({ key: issue.key, kind: "issue" });
  const listed = useReferencedByMargin(reference, "details");
  const pages = useListPages();
  const retry = useRetryHandOff(
    () => box.current?.querySelector<HTMLElement>("a[href]") ?? control.current
  );
  return (
    <div className={`min-w-0 space-y-2 ${room}`} data-issue-references="" ref={box}>
      <button
        aria-controls={panelId}
        aria-expanded={open}
        className={issueControlStart}
        onClick={disclosure?.toggle ?? (() => setLocalOpen((shown) => !shown))}
        ref={control}
        type="button"
      >
        {referencedByControlName(listed)}
      </button>
      {open ? (
        <PagedReferences page pages={pages} reference={reference} toggle={{ id: panelId }} {...retry} />
      ) : null}
    </div>
  );
}
