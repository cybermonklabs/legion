/**
 * The three marks every Inbox row wears, drawn the same way in the short row beside the reading
 * pane and in the card below its width: what kind of row it is, how its issue is prioritised,
 * and how urgent the question is. Each one is `shrink-0` and never wraps, so none of them can
 * grow over the title or over the issue key beside it - the row's own text is what shortens.
 */

import { createContext, type ReactNode, useContext } from "react";

import type { AskUrgency } from "../../api/types";
import { badgeHigh, badgeLow, badgeMed, priorityBadge } from "../../theme/classes";
import { badgeBlocking } from "../../theme/shell-classes";
import { inheritedPriorityWords, type PriorityView } from "../issue/issue-priority";
import type { InboxGroupBy } from "../refs/routes";
import { URGENCY_LABELS } from "./ask-urgency";
import { TYPE_LABELS } from "./grouping";
import type { InboxRowType } from "./list-row";

/** What the list a row stands in is grouped by, for the marks that the band above the row
 *  already says (`RowPriorityTag`; the design's Part 2, 10.1 row 2). The Inbox's list hands its
 *  own grouping; a host that draws rows outside a grouped list leaves it at `none`, where every
 *  mark is the row's own to wear. */
export const InboxGroupedByContext = createContext<InboxGroupBy>("none");

/** One character per kind, in place of the word the row used to spend a badge on. */
const TYPE_GLYPHS: Record<InboxRowType, string> = {
  agent: "✦",
  approval: "✓",
  decision: "◆",
  question: "?",
  reply: "↩",
};

/** The badge tone of each urgency, on the canvas rather than on a decision block's tint, where
 *  `askBlockPill` lifts the same hues one step. */
const URGENCY_BADGES: Record<AskUrgency, { bg: string; text: string }> = {
  blocking: badgeBlocking,
  high: badgeHigh,
  low: badgeLow,
  med: badgeMed,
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

/** The kind of a thread's card in the reading column, drawn as the ask card's head draws its
 *  own (`AskFrameHead`'s `KindLabel`): the row's glyph in its square and the row's word,
 *  "↩ Reply" or "✦ Agent message" (the design's Part 2, 10.3 row 1). The word is drawn, not
 *  only labelled: a thread card carries no other word for what it is, which is the fault
 *  PreviewSmoke read in the column (c-fixes row 19). */
export function ThreadKindLabel({ type }: { type: InboxRowType }): ReactNode {
  return (
    <span
      className="inline-flex h-7 shrink-0 items-center gap-2 text-sm font-semibold max-md:h-9"
      data-inbox-kind={type}
    >
      <span
        aria-hidden="true"
        className={`grid size-5 shrink-0 place-items-center rounded text-xs leading-none ${badgeMed.bg} ${badgeMed.text}`}
      >
        {TYPE_GLYPHS[type]}
      </span>
      {TYPE_LABELS[type]}
    </span>
  );
}

/** The owning issue's priority, as the coloured tag the board and the issue header use; a row
 *  whose issue has none, and every row with no issue at all, wears nothing. The tag draws the
 *  level the issue works at. A row has no room for the link the board and the issue page draw
 *  beside an inherited one, so the tag says where it comes from in its name and its tooltip
 *  instead: "P0, from ACME-1" (`inheritedPriorityWords`).
 *
 *  A list grouped by priority says it in the band over the rows, so no row of it repeats the
 *  tag (`InboxGroupedByContext`; the design's Part 2, 10.1 row 2; step 9's review, fix 16). */
export function RowPriorityTag({ priority }: { priority: PriorityView }): ReactNode {
  const { from, level } = priority;
  const groupedBy = useContext(InboxGroupedByContext);
  if (level === null || groupedBy === "priority") return null;
  const tone = priorityBadge[level];
  const words = from === null ? undefined : inheritedPriorityWords(level, from);
  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-sm px-1 py-0.5 text-xs font-semibold whitespace-nowrap ${tone.bg} ${tone.text}`}
      data-inbox-priority={`P${level}`}
      {...(words === undefined ? {} : { "aria-label": words, role: "img", title: words })}
    >
      P{level}
    </span>
  );
}

/** The ask's urgency, in its own colour and in its own word. A thread has no urgency, so its
 *  row wears no mark at all. */
export function RowUrgencyMark({ urgency }: { urgency: AskUrgency | null }): ReactNode {
  if (urgency === null) return null;
  const tone = URGENCY_BADGES[urgency];
  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-full px-2 py-0.5 text-xs font-medium whitespace-nowrap ${tone.bg} ${tone.text}`}
      data-inbox-urgency={urgency}
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}
