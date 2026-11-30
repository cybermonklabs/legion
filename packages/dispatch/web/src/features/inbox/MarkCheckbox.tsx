import type { ReactNode } from "react";

import type { InboxRow, MyReplyRow } from "../../api/types";
import { checkboxAccent } from "../../theme/classes";
import type { AskOrdinal } from "./ask-name";
import { type InboxListRow, rowId } from "./list-row";
import { ThreadLine } from "./ThreadTitle";
import { useControlName } from "./useControlName";

/** The row's own checkbox, the pointer's way to the mark `x` makes. Every row takes one: with
 *  rows marked the bulk bar offers **Snooze** for the asks among them and **Dismiss** for the
 *  threads. An opened item draws none (`PhoneReadingView`, `ReadingPane`): `x` marks it there. On
 *  a short row (`pressSquare`), which opens on a press anywhere else, the bare box takes a press
 *  anywhere in a 44 px square around it: its label's padding reaches past the box only into the
 *  row's empty space - 20 px to the left of the row, the 8 px gap before the row's next part,
 *  and 14 px above and below, where line two's inset and the gap between rows are - and negative
 *  margins of the same size give the padding back, so the label takes the box's 16 px in the
 *  row. It covers no other element and moves nothing, and at 44 px tall it already meets the
 *  floor `styles.css` sets for a checkbox's label below 1280 px. It is positioned, so its
 *  padding is hit above line two, and the box inside it above that. */
export function MarkCheckbox({
  id,
  marked,
  name,
  onMark,
  pressSquare = false,
}: {
  id: string;
  marked: boolean;
  name: string;
  onMark: (id: string) => void;
  pressSquare?: boolean;
}): ReactNode {
  const box = {
    "aria-label": `Select ${name}`,
    checked: marked,
    className: `size-4 shrink-0 ${checkboxAccent}`,
    onChange: () => onMark(id),
    type: "checkbox",
  } as const;
  if (!pressSquare) return <input {...box} />;
  return (
    <label className="relative -my-3.5 -mr-2 -ml-5 flex shrink-0 py-3.5 pr-2 pl-5">
      <input {...box} />
    </label>
  );
}

/** A short row's own checkbox for an open question, named after the question it marks as the
 *  row's controls are (`useControlName`), whose reader it mounts beside the box. It takes a
 *  press anywhere in its square (`pressSquare`), as a short row's box does. */
export function AskMarkCheckbox({
  ask,
  marked,
  onMark,
  ordinal,
}: {
  ask: InboxRow;
  marked: boolean;
  onMark: (id: string) => void;
  ordinal: AskOrdinal | undefined;
}): ReactNode {
  const { name, reads } = useControlName(ask, ordinal);
  return (
    <>
      {reads}
      <MarkCheckbox id={ask.id} marked={marked} name={name} onMark={onMark} pressSquare />
    </>
  );
}

/** A thread row's own checkbox, named after the thread it marks. The name is an `aria-label`,
 *  which can hold no markup: it is the row's one plain-text line (`ThreadLine`) - the
 *  projection of the subject by the same reader the row's own line is drawn by, with the record
 *  that line names (`ThreadTitle`), never a second stripper, or a deleted root's deleted line.
 *  `pressSquare` is `MarkCheckbox`'s. */
export function ThreadMarkCheckbox({
  marked,
  onMark,
  pressSquare,
  row,
  thread,
}: {
  marked: boolean;
  onMark: (id: string) => void;
  pressSquare?: boolean;
  row: InboxListRow;
  thread: MyReplyRow;
}): ReactNode {
  return (
    <ThreadLine thread={thread}>
      {(line) => (
        <MarkCheckbox
          id={rowId(row)}
          marked={marked}
          name={line ?? ""}
          onMark={onMark}
          pressSquare={pressSquare}
        />
      )}
    </ThreadLine>
  );
}
