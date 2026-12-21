import { type FocusEvent, type ReactNode, useContext } from "react";

import { closestMatching } from "../../features/shell/roving";
import { listFocusRing, surfaceMutedBg } from "../../theme/shell-classes";
import { WindowSlotContext } from "./ListFrame";

/** Everything inside a short row that answers a click itself: its links, its checkbox, and
 *  whatever control a row gains later. A click on one of those is that control's - the link
 *  opens the ask inside its issue or document, the checkbox marks the row - so the row's own
 *  selection stands down for it, the rule the margin's cards hold to
 *  (`features/margin/ThreadCard.tsx`). Everywhere else in the row, its title and its time
 *  included, the click is the row's and selects it. */
const ROW_CONTROL_SELECTOR = "a, button, input, label, select, textarea";


/** The `<li>` both layouts sit in: where the row is, what the reader's hand does to it, and the
 *  marks the selected row carries. Only the short row is selectable, so only it is ever drawn
 *  as the selected one. */
export function InboxRowShell({
  children,
  group: groupKey,
  id,
  name,
  onRelease,
  onSelect,
  section,
  selected,
}: {
  children: ReactNode;
  group: string;
  /** The row's id (`rowId`): what the Inbox finds the row by, and what a click selects. */
  id: string;
  name?: string | undefined;
  onRelease: (() => void) | undefined;
  /** Selects this row, which is what the reading column shows; the short row alone has one. */
  onSelect: ((id: string, event?: Event) => void) | undefined;
  /** The turn band the row is drawn in. */
  section: string;
  /** Whether this is the row the reading column is showing. */
  selected: boolean;
}): ReactNode {
  const slot = useContext(WindowSlotContext);
  const releaseOnFocusOut =
    onRelease === undefined
      ? undefined
      : (event: FocusEvent<HTMLLIElement>) => {
          if (!event.currentTarget.contains(event.relatedTarget)) onRelease();
        };
  return (
    /* The keyboard selects a row through the Inbox's own registry (`j`, `k` and the arrows),
       which needs no handler on the row itself; the click is the pointer's way to that same
       selection.
       biome-ignore lint/a11y/useKeyWithClickEvents: explained just above. */
    <li
      aria-current={selected ? "true" : undefined}
      aria-label={name}
      aria-posinset={slot === undefined ? undefined : slot.index + 1}
      aria-setsize={slot?.count}
      className={`group rounded-xl ${listFocusRing} ${selected ? surfaceMutedBg : ""}`}
      data-dd-action-name={onSelect === undefined ? undefined : "Inbox open"}
      data-inbox-group={groupKey}
      data-inbox-row={id}
      data-inbox-section={section}
      data-inbox-selected={selected ? "true" : undefined}
      data-index={slot?.index}
      data-list-part="inbox-row-frame"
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

