import type { ReactNode } from "react";

import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
} from "../../theme/shell-classes";
import { useCreationHoldLine } from "./creation-hold-line";
import { creationHoldWords } from "./creation-hold-words";

/** The shell's line on a document's first list the editor declined while creation is held
 *  (`./creation-hold-line.ts`), in its status corner, which stays in view wherever the person has
 *  scrolled. Always mounted, and empty while there is nothing to say, so a screen reader hears the
 *  line as it appears; empty, it takes no room. */
export function CreationHoldLine(): ReactNode {
  const state = useCreationHoldLine();
  return (
    <p
      className={`rounded-lg border px-3 py-2 text-xs font-medium shadow-lg empty:sr-only ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      data-testid="creation-hold-line"
      role="status"
    >
      {state === undefined ? null : creationHoldWords(state)}
    </p>
  );
}
