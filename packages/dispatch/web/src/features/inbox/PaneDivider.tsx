/**
 * The line between the Inbox's list and its reading pane, and how wide the reader has made the
 * list.
 *
 * The list column has a width of its own in pixels, and the reading pane takes all the width the
 * list leaves: a wider window widens the pane, where the item's words are, and leaves no column
 * standing empty. The list starts at `DEFAULT_LIST_WIDTH`; a drag moves its edge,
 * the arrow keys move it a step at a time while the line has the focus, a double-click puts it
 * back, and whatever the reader settles on is kept for their browser (`inbox.list-width`), so a
 * reload opens where they left it. Wherever the line stands, the list keeps `LIST_MIN_WIDTH` and
 * the pane `PANE_MIN_WIDTH`: the Inbox's grid holds both at every window width
 * (`columnTemplate`), and the line moves only between them. The document margin's resizer is the
 * same control for the same job (`features/margin/Margin.tsx`), and this follows it: an `hr` that
 * carries the slider's own attributes, pointer capture while it is dragged, and the reset on a
 * double-click.
 *
 * Those numbers, the preference, the pane the line names and its name are the Inbox's split
 * (`INBOX_SPLIT`). Another host of a list beside a pane hands its own (`PaneSplit`) to the line,
 * to `useListWidth`, to `clampListWidth` and to `columnTemplate`: Threads' list beside its opened
 * record (dispatch://INFRA-6935, content LS-4). A host that hands none draws the Inbox's.
 */

import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { borderDefault, focusVisibleRing } from "../../theme/shell-classes";
import { MARGIN_WIDTH_STEP } from "../margin/margin-width";
import { type UserPreference, useUserPreference } from "../shell/userPreference";

/** How wide the list column is to begin with: a row's first line holds a question written as a
 *  sentence, and the pane keeps more than its minimum at the split width, 1024 px. */
export const DEFAULT_LIST_WIDTH = 440;

/** The narrowest the list and the reading pane may be. */
export const LIST_MIN_WIDTH = 320;
const PANE_MIN_WIDTH = 480;

/** One host's list beside its pane: what the line keeps and holds the list to, and what it names. */
export interface PaneSplit {
  /** The preference the reader's list width is kept under, in their browser. */
  readonly key: UserPreference;
  /** The line's accessible name. */
  readonly label: string;
  /** The narrowest the list may be. */
  readonly listFloor: number;
  /** The id of the pane the line resizes (`aria-controls`). */
  readonly pane: string;
  /** The narrowest the pane beside the list may be. */
  readonly paneFloor: number;
  /** Where the list starts, and where a double-click puts the line back. */
  readonly start: number;
}

/** The Inbox's split, which every host that hands none draws. */
export const INBOX_SPLIT: PaneSplit = {
  key: "inbox.list-width",
  label: "Resize reading pane",
  listFloor: LIST_MIN_WIDTH,
  pane: "inbox-pane",
  paneFloor: PANE_MIN_WIDTH,
  start: DEFAULT_LIST_WIDTH,
};

/** The grid's columns: the list at the width the reader set, the line, and the pane, which takes
 *  all that is left. The list gives way to its minimum before the pane goes under its own, so
 *  both minimums hold at every width the two fit in. */
export function columnTemplate(listWidth: number, split: PaneSplit = INBOX_SPLIT): string {
  return `minmax(${split.listFloor}px, ${listWidth}px) auto minmax(${split.paneFloor}px, 1fr)`;
}

/** `width` as a list width the line may stand at: whole pixels, at least the list's minimum and
 *  at most `widest`; the split's start for a value that is no number. */
export function clampListWidth(
  width: number,
  widest = Number.POSITIVE_INFINITY,
  split: PaneSplit = INBOX_SPLIT
): number {
  if (!Number.isFinite(width)) return split.start;
  const floor = split.listFloor;
  return Math.min(Math.max(Math.round(width), floor), Math.max(floor, widest));
}

/** The list's width the reader set, kept for their browser under the split's preference. */
export function useListWidth(split: PaneSplit = INBOX_SPLIT): [number, (next: number) => void] {
  return useUserPreference<number>(
    split.key,
    (stored) =>
      stored === null
        ? split.start
        : clampListWidth(Number.parseFloat(stored), Number.POSITIVE_INFINITY, split),
    (value) => String(value)
  );
}

export interface PaneDividerProps {
  onWidthChange: (width: number) => void;
  /** What a double-click does: where a host gives it, the host puts its own start back, such as
   *  one that follows the grid's width and so keeps no width of the reader's (Threads' list,
   *  dispatch://INFRA-6935, content LS-4); where none is given, the line stands at the split's
   *  start, kept as the reader's width. */
  onReset?: () => void;
  /** The host's list beside its pane; the Inbox's (`INBOX_SPLIT`) where none is handed. */
  split?: PaneSplit;
  /** The list's width the reader set, as `useListWidth` keeps it. */
  width: number;
}

/** The line, drawn as the middle column of the grid the list and the pane are laid out in: the
 *  grid is the line's own parent, whose width a move is held to. */
export function PaneDivider({
  onReset,
  onWidthChange,
  split = INBOX_SPLIT,
  width,
}: PaneDividerProps): ReactNode {
  const line = useRef<HTMLHRElement>(null);
  const drag = useRef<{ pointerId: number; startWidth: number; startX: number } | undefined>(
    undefined
  );
  // The widest the list may stand while the pane keeps its minimum: the grid's width less the
  // line's own track and the pane's minimum, read again whenever the grid resizes. Undefined
  // while the grid has no width laid out, and the line then holds the list to its minimum alone.
  // The grid is read through the line itself, which is in the page by this layout effect: the
  // grid's own ref is attached only after its children's layout effects, so a grid that mounts
  // with the line, as it does when the window widens past the split width with a row open, is
  // not in its ref yet.
  const [widest, setWidest] = useState<number | undefined>(undefined);
  const { listFloor, paneFloor } = split;
  useLayoutEffect(() => {
    const own = line.current;
    const grid = own?.parentElement;
    if (own === null || grid === null || grid === undefined) return;
    const measure = () => {
      if (grid.clientWidth <= 0) return;
      const style = getComputedStyle(own);
      const track =
        own.offsetWidth +
        Number.parseFloat(style.marginLeft) +
        Number.parseFloat(style.marginRight);
      setWidest(Math.max(listFloor, Math.floor(grid.clientWidth - track - paneFloor)));
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(grid);
    return () => observer.disconnect();
  }, [listFloor, paneFloor]);
  // Where the line stands: the reader's width, or less where the window leaves no room for it.
  const drawn = clampListWidth(width, widest, split);
  const setWidth = (next: number) => onWidthChange(clampListWidth(next, widest, split));
  return (
    <hr
      aria-controls={split.pane}
      aria-label={split.label}
      aria-orientation="vertical"
      aria-valuemax={widest}
      aria-valuemin={listFloor}
      aria-valuenow={drawn}
      aria-valuetext={`List ${drawn} px wide`}
      className={`mx-2 h-full w-0.5 shrink-0 cursor-col-resize border-0 border-l focus-visible:outline-none focus-visible:ring-2 ${borderDefault} ${focusVisibleRing}`}
      data-testid="inbox-pane-divider"
      onDoubleClick={() => (onReset === undefined ? setWidth(split.start) : onReset())}
      onKeyDown={(event) => {
        if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") {
          return;
        }
        event.preventDefault();
        // The list is the left-hand column, so the line moving left narrows it and widens the pane.
        setWidth(drawn + (event.key === "ArrowLeft" ? -MARGIN_WIDTH_STEP : MARGIN_WIDTH_STEP));
      }}
      onPointerCancel={(event) => {
        if (drag.current?.pointerId === event.pointerId) {
          drag.current = undefined;
        }
      }}
      onPointerDown={(event) => {
        if (event.button !== 0) {
          return;
        }
        event.preventDefault();
        event.currentTarget.setPointerCapture(event.pointerId);
        drag.current = { pointerId: event.pointerId, startWidth: drawn, startX: event.clientX };
      }}
      onPointerMove={(event) => {
        const pointer = drag.current;
        if (pointer?.pointerId !== event.pointerId) {
          return;
        }
        setWidth(pointer.startWidth + event.clientX - pointer.startX);
      }}
      onPointerUp={(event) => {
        if (drag.current?.pointerId !== event.pointerId) {
          return;
        }
        drag.current = undefined;
        event.currentTarget.releasePointerCapture(event.pointerId);
      }}
      ref={line}
      tabIndex={0}
    />
  );
}
