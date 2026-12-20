import type { ReactNode } from "react";

import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
} from "../../theme/shell-classes";
import { useDeclinedEdit } from "./declined-edit";
import { declinedEditWords } from "./declined-edit-words";

/** The shell's word on an edit the document editor declined, or on edits a document's
 *  connection did not send (`./declined-edit.ts`), in its status corner, which stays in view
 *  wherever the person has scrolled. Always mounted, and empty while there is nothing to say, so a
 *  screen reader hears the reason as it appears; empty, it takes no room. */
export function DeclinedEditNotice(): ReactNode {
  const edit = useDeclinedEdit();
  return (
    <p
      className={`rounded-lg border px-3 py-2 text-xs font-medium shadow-lg empty:sr-only ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      data-testid="declined-edit"
      role="status"
    >
      {edit === undefined ? null : declinedEditWords(edit)}
    </p>
  );
}
