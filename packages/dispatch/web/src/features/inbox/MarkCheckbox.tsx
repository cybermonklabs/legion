import type { MyReplyRow } from "@legion/contracts";
import { Checkbox } from "@legion/design/ui";
import { type PointerEvent, type ReactNode, useId } from "react";
import { type InboxListRow, rowId } from "./list-row";
import { ThreadLine } from "./ThreadTitle";

type MarkPress = (id: string, range: boolean) => void;

export function markBox(id: string, marked: boolean, name: string, onMark: MarkPress) {
  return {
    checked: marked,
    label: `Select ${name}`,
    onCheckedChange: (_: boolean, { event }: { readonly event: Event }) =>
      onMark(id, event instanceof MouseEvent && event.shiftKey),
    onPointerDown: (event: PointerEvent<HTMLElement>) => {
      if (event.shiftKey) event.currentTarget.focus({ preventScroll: true });
    },
  };
}

export const MARK_MARK = { "data-inbox-mark": "" } as const;

export function MarkCheckbox({
  id,
  marked,
  name,
  onMark,
  pressLabel = false,
}: {
  id: string;
  marked: boolean;
  name: string;
  onMark: MarkPress;
  pressLabel?: boolean;
}): ReactNode {
  const inputId = useId();
  const box = (
    <Checkbox
      {...markBox(id, marked, name, onMark)}
      {...MARK_MARK}
      id={inputId}
      labelHidden
    />
  );
  if (!pressLabel) return box;
  return (
    <label
      // biome-ignore lint/plugin/literal-style: a press area of 44 px around the box, not a gap; in a row that is the first item of its list, with no group's heading over it, it goes down instead of up, since the press areas of a bar over the list end where that row begins
      className="relative -mt-3 -mr-3 -mb-4 -ml-4 flex shrink-0 pt-3 pr-3 pb-4 pl-4 row-tight:-mr-2 row-tight:pr-2 group-first:-mt-1 group-first:-mr-2 group-first:-mb-6 group-first:-ml-5 group-first:pt-1 group-first:pr-2 group-first:pb-6 group-first:pl-5"
      htmlFor={inputId}
    >
      {box}
    </label>
  );
}

export function ThreadMarkCheckbox({
  marked,
  onMark,
  pressLabel,
  row,
  thread,
}: {
  marked: boolean;
  onMark: MarkPress;
  pressLabel?: boolean;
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
          pressLabel={pressLabel}
        />
      )}
    </ThreadLine>
  );
}
