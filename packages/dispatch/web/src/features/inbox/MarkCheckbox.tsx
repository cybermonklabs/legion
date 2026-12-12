import { Checkbox } from "@legion/design";
import { type ReactNode, useRef } from "react";
import type { MyReplyRow } from "../../api/types";
import { type InboxListRow, rowId } from "./list-row";
import { ThreadLine } from "./ThreadTitle";

/** The row's mark control. Shift-click selects from the range anchor to this row.
 * A short row extends the box's hit area into its empty space without moving its neighbours. */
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
  const shiftPressed = useRef(false);
  return (
    <Checkbox
      aria-label={`Select ${name}`}
      checked={marked}
      data-inbox-mark=""
      label={<span className="sr-only">{`Select ${name}`}</span>}
      className={
        pressSquare ? "relative before:absolute before:-inset-x-3 before:-inset-y-4" : undefined
      }
      onClick={(event) => {
        event.stopPropagation();
        shiftPressed.current = event.shiftKey;
      }}
      onCheckedChange={(_checked, details) => {
        const range =
          shiftPressed.current || (details.event instanceof MouseEvent && details.event.shiftKey);
        shiftPressed.current = false;
        onMark(id, range);
      }}
      // Safari and Firefox do not always focus pointer-pressed controls. A range press must
      // leave focus on this row for its keys and the selection bar's focus return.
      onPointerDown={(event) => {
        shiftPressed.current = event.shiftKey;
        if (event.shiftKey) event.currentTarget.focus({ preventScroll: true });
      }}
    />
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
