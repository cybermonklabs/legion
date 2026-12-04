import type { ReactNode } from "react";

import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
} from "../../theme/shell-classes";
import {
  DRAFT_NOT_KEPT_REFUSED,
  draftNotKeptTooLong,
  draftsNotKeptStoreFull,
} from "../shell/shell-words";
import {
  DRAFT_KEPT_UNITS,
  type NotKeptReason,
  STORE_KEPT_UNITS,
  useDraftsNotKept,
} from "./draft-store";

/** What the shell says for each reason the tab keeps a draft for no reload (`draft-store.ts`). */
const NOT_KEPT_WORDS: Record<NotKeptReason, string> = {
  refused: DRAFT_NOT_KEPT_REFUSED,
  "store full": draftsNotKeptStoreFull(STORE_KEPT_UNITS),
  "too long": draftNotKeptTooLong(DRAFT_KEPT_UNITS),
};

/** The shell's word on drafts the tab does not keep for a reload, in its status corner: every
 *  other draft outlives a reload of the page, so one that does not is never lost with no word.
 *  Nothing while the tab keeps every draft. */
export function DraftsNotKept(): ReactNode {
  const reasons = useDraftsNotKept();
  if (reasons.length === 0) return null;
  return (
    <div
      className={`space-y-1 rounded-lg border px-3 py-2 text-xs font-medium shadow-lg ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      data-sr="sr-shell-drafts-not-kept"
      data-testid="drafts-not-kept"
      role="status"
    >
      {reasons.map((reason) => (
        <p key={reason}>{NOT_KEPT_WORDS[reason]}</p>
      ))}
    </div>
  );
}
