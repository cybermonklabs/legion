import { useVirtualizer, useWindowVirtualizer, type Virtualizer } from "@tanstack/react-virtual";
import {
  type CSSProperties,
  createContext,
  Fragment,
  type ReactNode,
  type Ref,
  type RefObject,
} from "react";

import { ViewportAnchor, type ViewportAnchorProps } from "../../features/shell/ViewportAnchor";
import {
  disclosureButtonText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { ChevronIcon } from "../DisclosureToggle";
import { dsGhostControlStart } from "../design-controls";

/** The attribute that marks an element as a container of its own for a component's focus
 *  hand-off (`useFocusPlace`) where the caller's row attribute names no row: a group's heading
 *  line (`ListGroupRow`'s `table` form), and each notice the project List draws above its table
 *  (`IssuesTable`). A control a commit takes out of one that stays hands the focus on inside it.
 *  A heading line that goes hands the focus to the heading line now at its place
 *  (`DataTable`'s `headingAtPlace`); a notice that goes walks the focus back over the main content
 *  from where it stood (`walkBackInRegion`). Only those hand-offs read it: the row keys and
 *  `ViewportAnchor` walk the caller's row attribute, and the selection selects leaf rows alone, so
 *  none of them takes a heading line for a row. */
export const HAND_OFF_CONTAINER_ATTRIBUTE = "data-hand-off-container";

/** The marker as props for such a container's element to spread where it is drawn:
 *  `<tr {...HAND_OFF_CONTAINER}>`. */
export const HAND_OFF_CONTAINER = { [HAND_OFF_CONTAINER_ATTRIBUTE]: "" } as const;

/** The lines a window draws past each of its edges: the project List's table and the Inbox's
 *  Dismissed view. */
export const WINDOW_OVERSCAN = 12;

/** The window over a frame's lines (`useFrameWindow`): TanStack's virtualizer, which says which
 *  lines the box shows, and a few past each of its edges, where each one starts, and how tall all
 *  of them are, measuring each line it has drawn. */
export type FrameWindow = Virtualizer<HTMLDivElement, Element>;

/**
 * The window over `count` lines that scroll in the box `scroller` holds, one of the app's
 * virtualizers, all of which are this module's (`useFrameWindow`, `useBoxWindow`,
 * `usePageWindow`). A line counts at `estimateSize(index)` until it has been drawn and measured,
 * keeps its place by `getItemKey(index)` across commits, and is drawn while it stands in the box
 * or among the `overscan` lines past either of its edges. Before the box has measured itself the
 * window takes it to be 1000 px wide and 600 px tall, so the first draw holds the lines such a
 * box shows.
 */
export function useFrameWindow({
  count,
  estimateSize,
  getItemKey,
  overscan,
  scroller,
}: {
  readonly count: number;
  readonly estimateSize: (index: number) => number;
  readonly getItemKey: (index: number) => string;
  readonly overscan: number;
  readonly scroller: RefObject<HTMLDivElement | null>;
}): FrameWindow {
  return useVirtualizer({
    count,
    getScrollElement: () => scroller.current,
    estimateSize,
    getItemKey,
    initialRect: { width: 1000, height: 600 },
    overscan,
  });
}

/** What a list window draws its rows with: rows `gap` px apart, each counted at
 *  `estimateSize(index)` until it is measured and kept by `getItemKey(index)`, drawn while it
 *  stands in the scroller or among the `overscan` rows past either of its edges, with the list
 *  `scrollMargin` px down the scroller. */
interface RowWindowOptions {
  readonly count: number;
  readonly estimateSize: (index: number) => number;
  readonly gap: number;
  readonly getItemKey: (index: number) => number | string;
  readonly overscan: number;
  readonly scrollMargin: number;
}

/** A list window over rows that scroll in a box of their own (`useBoxWindow`) or in the page
 *  (`usePageWindow`). */
export type RowWindow = Virtualizer<HTMLElement, Element> | Virtualizer<Window, Element>;

/** The window over rows that scroll in the box `scroller` holds (`RowWindowOptions`). */
export function useBoxWindow({
  scroller,
  ...options
}: RowWindowOptions & {
  readonly scroller: RefObject<HTMLElement | null>;
}): Virtualizer<HTMLElement, Element> {
  return useVirtualizer({ ...options, getScrollElement: () => scroller.current });
}

/** The window over rows that scroll in the page (`RowWindowOptions`). */
export function usePageWindow(options: RowWindowOptions): Virtualizer<Window, Element> {
  return useWindowVirtualizer(options);
}

/** A row a list window draws (`useBoxWindow`, `usePageWindow`): its place among all the loaded
 *  rows, which its own element announces, and the ref the window measures it by. */
export interface WindowSlot {
  readonly count: number;
  readonly index: number;
  readonly measure: (node: Element | null) => void;
}

/** The slot of the row drawn under it, for the row's own element (`InboxRowShell`). */
export const WindowSlotContext = createContext<WindowSlot | undefined>(undefined);

/** The frame's box, with the caller's own attributes on it: the element the lines scroll in, or,
 *  where they scroll in a box the anchor names (`scroller`) or in the window, the element that
 *  holds them there. A `section`, which its `aria-label` makes a region, or a `div`. */
type FrameBox = {
  readonly "aria-label"?: string;
  readonly className?: string;
  /** The shared control the box is, where it is one (`CONTROL`). */
  readonly "data-control"?: string;
  readonly "data-testid": string;
  /** The caller's own marks on the box, which its tests and its hand-offs find it by. */
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly style?: CSSProperties;
  readonly tabIndex?: number;
} & (
  | { readonly element: "div"; readonly ref: Ref<HTMLDivElement> }
  | { readonly element: "section"; readonly ref: Ref<HTMLElement> }
);

/** Every line of a frame that draws them all, as the caller gives them. */
interface AllLines {
  readonly lines: ReactNode;
  readonly spacer?: undefined;
  readonly window?: undefined;
}

/** The lines of a frame that draws the ones its window holds (`window`). */
interface WindowedLines {
  /** Draws the line at `index` with `data-index={index}` and `ref={measure}`, the ref the window
   *  measures the line's height by. */
  readonly lines: (index: number, measure: (element: Element | null) => void) => ReactNode;
  /** The element that stands for the lines above the window, or below it, at their height:
   *  `<tr aria-hidden>` in a table's `<tbody>`. */
  readonly spacer: (height: number) => ReactNode;
  readonly window: FrameWindow;
}

/** A frame with lines: the anchor that keeps the reader's line where it stood, and the body
 *  that holds the lines. */
type FrameLines = {
  /** The anchor that keeps the reader's line where it stood across a commit (`ViewportAnchor`),
   *  with the caller's attribute of a line (`item`) and of its group, and the box it reads where
   *  the lines scroll in one (`scroller`). Its element holds the body. */
  readonly anchor: Pick<
    ViewportAnchorProps,
    "arriving" | "className" | "enabled" | "group" | "item" | "leaving" | "rootRef" | "scroller"
  >;
  /** The body the anchor holds, drawn around the lines the frame draws: a table's `<table>`, with
   *  its `<thead>` and the `<tbody>` the lines go in, or a list's `<ul>`, with whatever the caller
   *  draws after it there. */
  readonly body: (lines: ReactNode) => ReactNode;
  /** The anchor itself, for a host that reads the line it holds (`interacted`). */
  readonly ref?: Ref<ViewportAnchor>;
} & (AllLines | WindowedLines);

/** A frame with no line to draw and no anchor: its box holds what the caller gives alone, as the
 *  Inbox's box holds its words for an empty list. The caller draws it where it draws the frame
 *  with lines, so the box stays one element, with its focus and its scroll, as the last line goes
 *  and the first comes. */
interface NoLines {
  readonly anchor?: undefined;
  readonly body?: undefined;
  readonly lines?: undefined;
  readonly ref?: undefined;
  readonly spacer?: undefined;
  readonly window?: undefined;
}

type ListFrameProps = {
  readonly box: FrameBox;
  /** What the box holds after the anchor: a table's words for no row listed. In a frame with no
   *  line, all the box holds. */
  readonly children?: ReactNode;
} & (FrameLines | NoLines);

/** The lines a window holds, between the spacers for the lines it does not draw above and below
 *  it. Each line is keyed by the window's key for it (`useFrameWindow`'s `getItemKey`). */
function inWindow({ lines, spacer, window: lineWindow }: WindowedLines): ReactNode {
  const drawn = lineWindow.getVirtualItems();
  // The space the lines above and below the drawn window would take.
  const first = drawn[0];
  const last = drawn.at(-1);
  return (
    <>
      {first ? spacer(first.start) : null}
      {drawn.map((line) => (
        <Fragment key={line.key}>{lines(line.index, lineWindow.measureElement)}</Fragment>
      ))}
      {last ? spacer(lineWindow.getTotalSize() - last.end) : null}
    </>
  );
}

/**
 * The frame a list draws its lines in: its box, the anchor that keeps the reader's line where it
 * stood across a commit (`ViewportAnchor`), and the caller's body with the lines in it. A frame
 * given a window (`useFrameWindow`) draws the lines the window holds, with the caller's spacer
 * before and after them; one given none draws every line it is given. The project List's table and
 * every other `DataTable` draw in it with a window. The Inbox gives it every revealed or held row
 * outside its Dismissed view; that view draws its rows through `DismissedWindow` inside the body.
 * A frame given no anchor has no line, and its box holds what the caller gives alone (`NoLines`).
 */
export function ListFrame(props: ListFrameProps): ReactNode {
  const { box, children } = props;
  const inside = (
    <>
      {props.anchor === undefined ? null : (
        <ViewportAnchor {...props.anchor} ref={props.ref}>
          {props.body(props.window === undefined ? props.lines : inWindow(props))}
        </ViewportAnchor>
      )}
      {children}
    </>
  );
  const attributes = {
    "aria-label": box["aria-label"],
    className: box.className,
    ...box.marks,
    "data-control": box["data-control"],
    "data-list-part": "list-frame",
    "data-testid": box["data-testid"],
    style: box.style,
    tabIndex: box.tabIndex,
  };
  return box.element === "section" ? (
    <section {...attributes} ref={box.ref}>
      {inside}
    </section>
  ) : (
    <div {...attributes} ref={box.ref}>
      {inside}
    </div>
  );
}

/** What both forms of a group's heading draw: the toggle that opens and closes the group. */
interface GroupToggle {
  readonly expanded: boolean;
  /** The toggle's accessible name, which says what opens and closes and what is under it: in the
   *  `list` form also the words the toggle shows. */
  readonly label: string;
  readonly onToggle: () => void;
}

/** The heading of a table's group: a line among the table's rows. */
interface TableGroupRow extends GroupToggle {
  readonly form: "table";
  /** How many of the table's columns the heading's line spans. */
  readonly columns: number;
  /** What the toggle shows beside its chevron: a node, not a string, so a heading can carry a
   *  count, a state's own colour or a word the caller draws for its column's values. */
  readonly heading: ReactNode;
  readonly index: number;
  readonly measure: (element: Element | null) => void;
  /** What is drawn beside the heading: the group's own actions, a strip of its rows by state, a
   *  link to what the group stands for. */
  readonly slot?: ReactNode;
  /** How wide the strip that stays at the box's left edge is drawn, so a heading is readable
   *  wherever the reader has scrolled sideways to. */
  readonly width: number;
}

/** The heading of a list's band: an item of the list it divides. */
interface ListGroupHeading extends GroupToggle {
  readonly form: "list";
}

/**
 * One group's heading, in the form of the frame's body it stands in.
 *
 * The `table` form is the line that spans the table's columns, with the toggle that opens and
 * closes the group, the caller's heading beside the chevron and the caller's slot beside that.
 * It stays at the box's left edge while the columns scroll under it. The line carries
 * `HAND_OFF_CONTAINER`, so the table's hand-off counts it as a row, and no caller's row attribute,
 * and `data-index`, which its element keeps once it has left the table: a focus it took away with
 * it goes to the heading line now at that place (`DataTable`'s `headingAtPlace`).
 *
 * The `list` form is a band's divider, an item of the list's one `<ul>` among the band's rows
 * (the Inbox's `groupItems`): one line 36 px tall on the muted surface, as the `table` form's
 * line is, holding the toggle that folds the band shut and opens it again - the band's name and
 * count, then the fold chevron. The toggle is the design language's ghost control, 28 px under a
 * mouse and 36 px under a finger, whose 44 px press square reaches past the line rather than
 * making it taller (`ds-control` in `styles.css`). The caller keys it, as it keys the rows beside
 * it.
 */
export function ListGroupRow(props: TableGroupRow | ListGroupHeading): ReactNode {
  if (props.form === "list") {
    const { expanded, label, onToggle } = props;
    return (
      // A plain list item: `role="presentation"` here took the item out of the list while
      // leaving it a child of the `<ul>`, which is a list element with a child that is no list
      // item (axe's `list`, serious). The band divider is an item of the list it divides.
      <li className={`flex h-9 items-center rounded-md px-2 ${surfaceMutedBg}`}>
        {/* A band divider, not a heading that competes with the rows under it. */}
        <h2 className={`flex min-w-0 ${textMutedOnSurfaceMuted}`}>
          <button
            aria-expanded={expanded}
            className={`${dsGhostControlStart} min-w-0`}
            onClick={onToggle}
            type="button"
          >
            <span className="truncate">{label}</span>
            <span className={disclosureButtonText}>
              <ChevronIcon expanded={expanded} />
            </span>
          </button>
        </h2>
      </li>
    );
  }
  return <TableGroupLine {...props} />;
}

/** `ListGroupRow`'s `table` form: the heading's line among the table's rows. */
function TableGroupLine({
  columns,
  expanded,
  heading,
  index,
  label,
  measure,
  onToggle,
  slot,
  width,
}: TableGroupRow): ReactNode {
  return (
    <tr {...HAND_OFF_CONTAINER} className={surfaceMutedBg} data-index={index} ref={measure}>
      <td className="px-2 py-2" colSpan={columns}>
        <div
          className="sticky left-0 flex flex-wrap items-center gap-x-4 gap-y-1"
          style={{ width }}
        >
          <button
            aria-expanded={expanded}
            aria-label={label}
            className={`flex min-w-0 items-center gap-2 text-left font-semibold ${textPrimaryOnCanvas}`}
            onClick={onToggle}
            type="button"
          >
            <span className={`w-4 ${textMutedOnSurfaceMuted}`}>{expanded ? "▾" : "▸"}</span>
            {heading}
          </button>
          {slot}
        </div>
      </td>
    </tr>
  );
}
