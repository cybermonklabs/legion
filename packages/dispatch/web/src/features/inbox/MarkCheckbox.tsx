import { Checkbox } from "@legion/design/ui";
import { type ReactNode, useId } from "react";

import type { MyReplyRow } from "../../api/types";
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
    <Checkbox
      checked={marked}
      id={inputId}
      label={`Select ${name}`}
      labelHidden
      onCheckedChange={(_, { event }) => onMark(id, event instanceof MouseEvent && event.shiftKey)}
      onPointerDown={(event) => {
        if (event.shiftKey) event.currentTarget.focus({ preventScroll: true });
      }}
    />
  );
  if (!pressSquare) return box;
  return (
    <label
      // biome-ignore lint/plugin/literal-style: a press area of 44 px around the box, not a gap; in the first row on a phone it goes down instead of up, since the press areas of the bar end where that row begins
      className="relative -my-3.5 -mr-2 -ml-5 flex shrink-0 py-3.5 pr-2 pl-5 max-md:group-first:-mt-1 max-md:group-first:-mb-6 max-md:group-first:pt-1 max-md:group-first:pb-6"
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
