import { type ReactNode, useId } from "react";

import type { MyReplyRow } from "../../api/types";
import { checkboxAccent } from "../../theme/classes";
import { type InboxListRow, rowId } from "./list-row";
import { ThreadLine } from "./ThreadTitle";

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
      data-inbox-mark=""
      id={inputId}
      onChange={(event) =>
        onMark(id, event.nativeEvent instanceof MouseEvent && event.nativeEvent.shiftKey)
      }
      onPointerDown={(event) => {
        if (event.shiftKey) event.currentTarget.focus({ preventScroll: true });
      }}
      type="checkbox"
    />
  );
  if (!pressSquare) return box;
  return (
    <label
      className="relative -my-3.5 -mr-2 -ml-5 flex shrink-0 py-3.5 pr-2 pl-5"
      htmlFor={inputId}
    >
      {box}
    </label>
  );
}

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
