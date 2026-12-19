import type { ReactNode } from "react";

import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
} from "../../theme/shell-classes";
import { useDeclinedEdit } from "./declined-edit";
import type { EditDeclined } from "./editor";

/** The name a sentence gives a typed block, by its node type. */
const BLOCK_WORDS: Record<string, string> = {
  check: "check",
  plan_task: "plan task",
  reading: "reading",
  requirement: "requirement",
};

/** Why the editor declined `edit`, naming the block's type. */
export function declinedEditWords({ kind, node }: EditDeclined): string {
  const block = BLOCK_WORDS[node] ?? node.replaceAll("_", " ");
  return kind === "deletion"
    ? `This ${block} has a list or other content that this version of Dispatch can show but not create. A deletion here could not be undone. To delete it, use the API or replace the document's Markdown.`
    : `This section holds a ${block} with a list or other content that this version of Dispatch can show but not create, so this version cannot move the section. To move it, use the API or replace the document's Markdown.`;
}

/** The shell's word on an edit the document editor declined (`./declined-edit.ts`), in its status
 *  corner, which stays in view wherever the person has scrolled. Always mounted, and empty while
 *  there is nothing to say, so a screen reader hears the reason as it appears; empty, it takes no
 *  room. */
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
