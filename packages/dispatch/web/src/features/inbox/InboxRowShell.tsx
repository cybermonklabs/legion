import { type FocusEvent, type ReactNode, useContext } from "react";
import { focusVisibleRing, surfaceMutedBg } from "../../theme/shell-classes";
import { closestMatching } from "../shell/roving";
import { WindowSlotContext } from "./dismissed-window";
import { type InboxListRow, rowId } from "./list-row";
import type { InboxSection } from "./sections";

const ROW_CONTROL_SELECTOR = "a, button, input, label, select, textarea";

/** Registers a compact row or expanded card with the Inbox list and its virtual window. */
export function InboxRowShell({
  children,
  group,
  onRelease,
  onSelect,
  row,
  section,
  selected,
}: {
  children: ReactNode;
  group: string;
  onRelease: (() => void) | undefined;
  onSelect: ((id: string, event?: Event) => void) | undefined;
  row: InboxListRow;
  section: InboxSection;
  selected: boolean;
}): ReactNode {
  const id = rowId(row);
  const slot = useContext(WindowSlotContext);
  const releaseOnFocusOut =
    onRelease === undefined
      ? undefined
      : (event: FocusEvent<HTMLLIElement>) => {
          if (!event.currentTarget.contains(event.relatedTarget)) onRelease();
        };
  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: The Inbox registry handles keyboard navigation; row controls own their clicks.
    <li
      aria-current={selected ? "true" : undefined}
      aria-posinset={slot === undefined ? undefined : slot.index + 1}
      aria-setsize={slot?.count}
      className={`group rounded-xl outline-none focus-visible:ring-2 ${focusVisibleRing} ${
        selected ? surfaceMutedBg : ""
      }`}
      data-dd-action-name={onSelect === undefined ? undefined : "Inbox open"}
      data-inbox-group={group}
      data-inbox-row={id}
      data-inbox-section={section}
      data-inbox-selected={selected ? "true" : undefined}
      data-index={slot?.index}
      onBlur={releaseOnFocusOut}
      onClick={
        onSelect === undefined
          ? undefined
          : (event) => {
              if (
                event.target instanceof Element &&
                closestMatching(event.target, ROW_CONTROL_SELECTOR) !== null
              ) {
                return;
              }
              onSelect(id, event.nativeEvent);
            }
      }
      onPointerLeave={onRelease}
      ref={slot?.measure}
      tabIndex={-1}
    >
      {children}
    </li>
  );
}
