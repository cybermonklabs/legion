import type { ReactNode } from "react";

import type { MyReplyRow } from "../../api/types";
import { checkboxAccent } from "../../theme/classes";
import { type InboxListRow, rowId } from "./list-row";
import { ThreadLine } from "./ThreadTitle";

/** The expanded card's checkbox, the pointer's way to the mark `x` makes. A shift-click
 *  takes the range from the anchor to this row (`onMark`'s `range`). */
export function MarkCheckbox({
  id,
  marked,
  name,
  onMark,
}: {
  id: string;
  marked: boolean;
  name: string;
  onMark: (id: string, range: boolean) => void;
}): ReactNode {
  return (
    <input
      aria-label={`Select ${name}`}
      checked={marked}
      className={`size-4 shrink-0 ${checkboxAccent}`}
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
}

/** A thread row's own checkbox, named after the thread it marks. The name is an `aria-label`,
 *  which can hold no markup: it is the row's one plain-text line (`ThreadLine`) - the
 *  projection of the subject by the same reader the row's own line is drawn by, with the record
 *  that line names (`ThreadTitle`), never a second stripper, or a deleted root's deleted line. */
export function ThreadMarkCheckbox({
  marked,
  onMark,
  row,
  thread,
}: {
  marked: boolean;
  onMark: (id: string, range: boolean) => void;
  row: InboxListRow;
  thread: MyReplyRow;
}): ReactNode {
  return (
    <ThreadLine thread={thread}>
      {(line) => (
        <MarkCheckbox id={rowId(row)} marked={marked} name={line ?? ""} onMark={onMark} />
      )}
    </ThreadLine>
  );
}
