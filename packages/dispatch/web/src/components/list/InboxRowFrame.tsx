import type { TimeValue } from "@legion/design/forms";
import { type FocusEvent, type ReactNode, useContext } from "react";

import type { AskUrgency } from "../../api/types";
import type { PriorityView } from "../../features/issue/issue-priority";
import { closestMatching } from "../../features/shell/roving";
import { listFocusRing, surfaceMutedBg, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { CompactAge, Timestamp, timeTitle, useRelativeTimeTick } from "./age";
import { WindowSlotContext } from "./ListFrame";
import { PriorityTag } from "./priority";
import { compactAgeWords, relativeTimeLabel } from "./relative-time";
import { UrgencyBadge } from "./urgency";

/** Everything inside a short row that answers a click itself: its links, its checkbox, and
 *  whatever control a row gains later. A click on one of those is that control's - the link
 *  opens the ask inside its issue or document, the checkbox marks the row - so the row's own
 *  selection stands down for it, the rule the margin's cards hold to
 *  (`features/margin/ThreadCard.tsx`). Everywhere else in the row, its title and its time
 *  included, the click is the row's and selects it. */
const ROW_CONTROL_SELECTOR = "a, button, input, label, select, textarea";

/** The age's classes in either form: the row head's flex item, in the muted words. */
const AGE_CLASS = `shrink-0 text-xs ${textMutedOnSurfaceMuted}`;

/** The compact form for a memoized ask row, measured on the list's shared clock. Other rows
 * use `Timestamp` and do not need a precomputed label. */
export function compactInboxRowAge(at: string | undefined, clock: number): string | undefined {
  return at === undefined ? undefined : compactAgeWords(at, clock);
}

export function useInboxRowTime(
  at: string,
  form: "compact" | "relative",
  words?: string
): TimeValue {
  useRelativeTimeTick(words === undefined);
  const date = new Date(at);
  const dataAttributes = {
    "data-inbox-row-age": "",
    "data-list-part": "age",
    "data-list-form": form,
    elementtiming: "inbox-content",
  };
  return {
    dateTime: at,
    full: timeTitle(date),
    relative: words ?? relativeTimeLabel(date, Date.now(), "short") ?? at,
    dataAttributes,
  };
}

/** The `<li>` both layouts sit in: where the row is, what the reader's hand does to it, and the
 *  marks the selected row carries. Only the short row is selectable, so only it is ever drawn
 *  as the selected one. */
export function InboxRowShell({
  children,
  group: groupKey,
  id,
  onRelease,
  onSelect,
  section,
  selected,
}: {
  children: ReactNode;
  group: string;
  /** The row's id (`rowId`): what the Inbox finds the row by, and what a click selects. */
  id: string;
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

/**
 * The frame both short rows draw in: R6's "title line, then a line of marks", in three named
 * groups in this order:
 *
 * - Line one, **Title**: the mark checkbox, the kind's icon, what the row is about, and the time
 *   it was last written in. It is one group that never wraps: at any width the title is the one
 *   element that shortens, ending in an ellipsis with its whole text as the title.
 * - Line two, **Marks**: the approval mark, priority tag and an ask's urgency. The owner and
 *   any actions wrap together when the issue key and controls no longer fit next to the marks.
 *   The title can shorten; the key, marks and controls do not.
 *
 * On a phone (`text` given) a third group follows, **Text**: what the row's writer wrote, on
 * at most two lines that end in an ellipsis. With who wrote (on line one for a question, in the
 * text for a thread) and what it is about (the owner), the row says what it holds unopened. There
 * line one keeps its words' height (`[data-inbox-row-head]` in styles.css): the row is its
 * title link's target, so the first row's words start right under the page's one bar.
 *
 * `children` is drawn under those lines.
 */
export function ShortRowFrame({
  age,
  ageWords,
  approval,
  at,
  check,
  children,
  group: groupKey,
  id,
  kind,
  onRelease,
  onSelect,
  owner,
  priority,
  section,
  selected,
  text,
  title,
  urgency,
}: {
  /** Which age form reads the row's last-activity instant: `compact` for an ask row,
   *  `relative` for a thread row. */
  age: "compact" | "relative";
  /** The compact age the Inbox calculates using its shared clock reading for the list. */
  ageWords?: string;
  /** The row's approval mark, the first of line two's Marks; null for a row with none. */
  approval: ReactNode;
  /** The row's last-activity instant (`rowLastActivityAt`), which its age reads. */
  at: string;
  /** The mark checkbox, or the space a row that takes no mark leaves where it would be. */
  check: ReactNode;
  children?: ReactNode;
  group: string;
  /** The row's id (`rowId`). */
  id: string;
  /** The kind's icon, after the mark checkbox on line one. */
  kind: ReactNode;
  onRelease: (() => void) | undefined;
  /** The reader's pick of this row: beside the reading column it selects the row, and below
   *  that width it opens the row's reading view in place of the list. */
  onSelect: (id: string, event?: Event) => void;
  /** The row's owner and any controls that wrap with it. */
  owner: ReactNode;
  /** The row's priority (`rowPriority`), after the approval mark. */
  priority: PriorityView;
  /** The turn band the row is drawn in. */
  section: string;
  /** Whether this is the row the reading column is showing. */
  selected: boolean;
  /** On a phone, what the row's writer wrote, under line two; undefined at every other width. */
  text?: ReactNode;
  /** What line one names: the row's subject, or on a phone who wrote it. */
  title: ReactNode;
  /** An ask's urgency (`rowUrgency`), after the priority; null for a thread row. */
  urgency: AskUrgency | null;
}): ReactNode {
  return (
    <InboxRowShell
      group={groupKey}
      id={id}
      onRelease={onRelease}
      onSelect={onSelect}
      section={section}
      selected={selected}
    >
      <div className={`flex flex-col py-1.5 ${text === undefined ? "gap-0.5" : "gap-1"}`}>
        <div className="flex items-center gap-2" data-inbox-row-head="">
          {check}
          {kind}
          {title}
          {age === "compact" ? (
            <CompactAge
              at={at}
              className={AGE_CLASS}
              elementTiming="inbox-content"
              words={ageWords}
            />
          ) : (
            <Timestamp at={at} className={AGE_CLASS} elementTiming="inbox-content" />
          )}
        </div>
        <div
          className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 pl-6"
          data-inbox-row-context=""
        >
          {approval}
          <PriorityTag priority={priority} />
          <UrgencyBadge urgency={urgency} />
          <div className="flex min-w-0 grow items-baseline gap-2">{owner}</div>
        </div>
        {text === undefined ? null : (
          <div className="min-w-0 pl-6 text-sm" data-inbox-row-text="">
            {text}
          </div>
        )}
        {children}
      </div>
    </InboxRowShell>
  );
}
