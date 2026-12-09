import { type ReactNode, useId } from "react";

import type { InboxRow, MyReplyRow } from "../../api/types";
import { checkboxAccent } from "../../theme/classes";
import { PlainText } from "../refs/plain-text";
import { textSourceOf } from "../refs/text-references";
import type { AskOrdinal } from "./ask-name";
import { type AnsweredAsk, type InboxListRow, rowId } from "./list-row";
import { ThreadLine } from "./ThreadTitle";
import { useControlName } from "./useControlName";

/** The row's own checkbox, the pointer's way to the mark `x` makes. Every row takes one: with
 *  rows marked the bulk bar offers **Snooze** for the asks among them and **Dismiss** for the
 *  threads. A shift-click takes the range from the anchor to this row (`onMark`'s `range`).
 *  An opened item draws none (`PhoneReadingView`, `ReadingPane`): `x` marks it there.
 *  On a short row (`pressSquare`), which opens on a press anywhere else, the box is the design
 *  language's 16 px mark in a label as tall as the row's line one (`self-stretch`), a design
 *  control whose `::after` takes a press anywhere in a 44 px square that starts at the row's
 *  own top edge and takes no room in the row (`ds-control`, `styles.css`), at every pointer:
 *  no padding and no margin of its own, so the mark stands on the row's grid (the design's
 *  Part 5, 21.2 rules 2 and 3). The label names the box (`htmlFor`), so a press on the square
 *  outside the box marks the row too. */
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
  onMark: (id: string, range: boolean) => void;
  pressSquare?: boolean;
}): ReactNode {
  const inputId = useId();
  const box = (
    <input
      aria-label={`Select ${name}`}
      checked={marked}
      className={`size-4 shrink-0 ${checkboxAccent}`}
      id={inputId}
      // React fires a checkbox's change from the browser's click on it, so the event under it is
      // that click, with its shift key: the pointer's, and the space bar's where the engine
      // passes it (Chromium does, Firefox does not).
      onChange={(event) =>
        onMark(id, event.nativeEvent instanceof MouseEvent && event.nativeEvent.shiftKey)
      }
      // On macOS, Safari and Firefox do not focus a checkbox the pointer clicks (MDN, "Clicking a
      // <button>", the focus table), so the shift-press puts the focus on it here: the range's
      // keys, the bar's return and the hold read the row that holds the focus. The press keeps
      // its default action: the three engines the browser suite runs select no text from it.
      onPointerDown={(event) => {
        if (event.shiftKey) event.currentTarget.focus({ preventScroll: true });
      }}
      type="checkbox"
    />
  );
  if (!pressSquare) return box;
  return (
    <label className="ds-control flex shrink-0 items-center self-stretch" htmlFor={inputId}>
      {box}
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
  onMark: (id: string, range: boolean) => void;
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
  onMark: (id: string, range: boolean) => void;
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

/** An answered ask's own checkbox in Done (`AnsweredAsk`), named after the question it marks: the
 *  question's one plain-text line, projected by the reader that draws the row's own line. */
export function AnsweredMarkCheckbox({
  answered,
  marked,
  onMark,
}: {
  answered: AnsweredAsk;
  marked: boolean;
  onMark: (id: string, range: boolean) => void;
}): ReactNode {
  const [newest] = answered.entries;
  return (
    <PlainText
      markdown={newest.question}
      source={textSourceOf("ask", answered.id, newest.owner.issue?.key)}
      surface="answers-subject"
      tree={newest.question_tree}
    >
      {(line) => (
        <MarkCheckbox
          id={answered.id}
          marked={marked}
          name={line ?? ""}
          onMark={onMark}
          pressSquare
        />
      )}
    </PlainText>
  );
}
