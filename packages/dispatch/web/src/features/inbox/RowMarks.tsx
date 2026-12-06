/** The kind icon at the left edge of an Inbox row. Priority and urgency are the shared forms
 *  in `components/list/priority.tsx` and `components/list/urgency.tsx`. */

import type { ReactNode } from "react";

import { badgeMed } from "../../theme/classes";
import { TYPE_LABELS } from "./grouping";
import type { InboxRowType } from "./list-row";

/** One character per kind, in place of the word the row used to spend a badge on. */
const TYPE_GLYPHS: Record<InboxRowType, string> = {
  agent: "✦",
  approval: "✓",
  decision: "◆",
  question: "?",
  reply: "↩",
};

/** What the row is, at the left edge of its first line. The glyph is decoration; the name is
 *  the image's own label, so a reader who cannot see it is told the kind just the same. */
export function RowKindIcon({ type }: { type: InboxRowType }): ReactNode {
  return (
    <span
      aria-label={TYPE_LABELS[type]}
      className={`grid size-5 shrink-0 place-items-center rounded text-xs leading-none ${badgeMed.bg} ${badgeMed.text}`}
      data-inbox-kind={type}
      role="img"
    >
      <span aria-hidden="true">{TYPE_GLYPHS[type]}</span>
    </span>
  );
}
