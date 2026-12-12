import { type FocusEvent, type ReactNode, useContext } from "react";

import { focusVisibleRing, surfaceMutedBg } from "../../theme/shell-classes";
import type { InboxGroupBy } from "../refs/routes";
import { closestMatching } from "../shell/roving";
import type { AskOrdinal } from "./ask-name";
import { WindowSlotContext } from "./dismissed-window";
import { type InboxListRow, rowId } from "./list-row";
import { InboxGroupedByContext } from "./RowMarks";
import type { InboxSection } from "./sections";

/** Everything inside a short row that answers a click itself: its links, its checkbox, and
 *  whatever control a row gains later. A click on one of those is that control's - the link
 *  opens the ask inside its issue or document, the checkbox marks the row - so the row's own
 *  selection stands down for it, the rule the margin's cards hold to (`margin/ThreadCard.tsx`).
 *
 *  The body of the card a row draws when the reader opens it in place (the drawer's rows,
 *  `inDrawerCard`) answers for itself too: a press in the question's words, in the thread or
 *  in the form puts a caret where the reader pressed and lets them select text, and a press
 *  that closed the row would take the words out from under their hand. The card's own head is
 *  no part of that: a press on its byline closes the row, as a press on the row's age or its
 *  key does (row 58 of `e2e/header-ask-card.e2e.ts`; `e2e/inbox-drawer.ts`'s `openDrawerRow`
 *  presses the age).
 *
 *  Everywhere else in the row, its title and its time included, the click is the row's and
 *  selects it. */
const ROW_CONTROL_SELECTOR =
  "a, button, input, label, select, textarea, form, [data-ask-body], [data-inbox-thread-body], [data-ask-byline]";

/** The one of those that is the row's own toggle rather than something that answers for
 *  itself: the card's byline, its head, which stands inside the body. The press takes the
 *  nearest match of the list above, so a link or a control inside the byline is still that
 *  control's and a press on the byline's own words is the row's. */
const ROW_TOGGLE_SELECTOR = "[data-ask-byline]";

/** What every row layout is given: the row, where it sits, and the reader's marks on it. */
export interface InboxRowProps {
  /** The band this row is drawn under, for the fold and the held-row rule. */
  group: string;
  /** What the heading over the row's band says of every row under it, for the marks the row then
   *  leaves to that heading (`InboxGroupedByContext`): the list's grouping where its band draws
   *  a heading that names the band's value of it, and `none` where nothing over the row says it -
   *  under **Later**, whose heading names no value of any grouping, under the first band on a
   *  phone and at the middle widths, which draws no heading, and in a list with no bands. */
  groupedBy?: InboxGroupBy;
  /** Whether the reader has marked this row for a bulk action. */
  marked: boolean;
  /** Marks or unmarks this row, by its own `rowId`; `x` and the row's own checkbox are the two
   *  ways in. A shift-click on that checkbox takes the range from the anchor to this row
   *  (`useInboxSelection`'s `markRange`). */
  onMark: (id: string, range: boolean) => void;
  /** Set on the held row - one the server dropped or moved to another band that stays where
   *  the reader last saw it while they are still on it; called when their focus or pointer
   *  leaves it. */
  onRelease?: () => void;
  /** This ask's place among its owner's rows, when the owner has more than one listed. */
  ordinal: AskOrdinal | undefined;
  row: InboxListRow;
  section: InboxSection;
}

/** What a short row adds to every row layout's props: on the Inbox page the row is selectable,
 *  and the one the reading column shows is drawn as selected. */
export interface ShortRowProps {
  /** The reader's pick of this row: beside the reading column it selects the row, and below
   *  the split width it opens the row's reading view in place of the list. */
  onSelect: (id: string, event?: Event) => void;
  /** Whether this is the row the reading column is showing. */
  selected: boolean;
}

/** The `<li>` every row layout sits in: where the row is, what the reader's hand does to it, the
 *  marks the selected row carries, and what the heading over its band says of it (`groupedBy`),
 *  which its marks read. The row hands that to its marks inside its own element, at every width
 *  and in every band, so a row that moves to another band, or whose band's heading a width takes
 *  away, keeps its element and all it holds. Only a short row is selectable, so only it is ever
 *  drawn as the selected one. */
export function InboxRowShell({
  children,
  group: groupKey,
  groupedBy = "none",
  onRelease,
  onSelect,
  row,
  section,
  selected,
}: {
  children: ReactNode;
  group: string;
  /** What the heading over the row's band says of it (`InboxRowProps`). */
  groupedBy?: InboxGroupBy;
  onRelease: (() => void) | undefined;
  /** Selects this row, which is what the reading column shows; a short row alone has one. */
  onSelect: ((id: string, event?: Event) => void) | undefined;
  row: InboxListRow;
  section: InboxSection;
  /** Whether this is the row the reading column is showing. */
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
    /* The keyboard selects a row through the Inbox's own registry (`j`, `k` and the arrows),
       which needs no handler on the row itself; the click is the pointer's way to that same
       selection.
       biome-ignore lint/a11y/useKeyWithClickEvents: explained just above. */
    <li
      aria-current={selected ? "true" : undefined}
      aria-posinset={slot === undefined ? undefined : slot.index + 1}
      aria-setsize={slot?.count}
      className={`group rounded-xl outline-none focus-visible:ring-2 ${focusVisibleRing} ${
        selected ? surfaceMutedBg : ""
      }`}
      data-dd-action-name={onSelect === undefined ? undefined : "Inbox open"}
      data-index={slot?.index}
      data-inbox-group={groupKey}
      data-inbox-row={id}
      data-inbox-section={section}
      data-inbox-selected={selected ? "true" : undefined}
      onBlur={releaseOnFocusOut}
      onClick={
        onSelect === undefined
          ? undefined
          : (event) => {
              const answered =
                event.target instanceof Element
                  ? closestMatching(event.target, ROW_CONTROL_SELECTOR)
                  : null;
              if (answered !== null && !answered.matches(ROW_TOGGLE_SELECTOR)) {
                return;
              }
              onSelect(id, event.nativeEvent);
            }
      }
      onPointerLeave={onRelease}
      ref={slot?.measure}
      tabIndex={-1}
    >
      <InboxGroupedByContext.Provider value={groupedBy}>{children}</InboxGroupedByContext.Provider>
    </li>
  );
}
