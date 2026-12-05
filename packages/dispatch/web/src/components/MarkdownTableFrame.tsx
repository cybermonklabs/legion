import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-dom";
import {
  type PointerEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { textMutedOnCanvas } from "../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../theme/shell-classes";
import { Chip } from "./Chip";
import { ColumnFilter } from "./ColumnFilter";
import { COLUMN_WIDTH_STEP, ColumnsMenu, type ColumnsMenuEntry } from "./ColumnsMenu";
import { ControlRow } from "./ControlRow";
import { controlPadding } from "./control-names";
import type { RowNoun } from "./DataTable";
import { columnFilterChips, filterChips } from "./filter-chips";
import { ARM_ON_PRESS, focusLost, useFocusPlace } from "./focus-place";
import type { ParsedMarkdownTable } from "./markdown-table-cells";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";
import { nextSort, useMarkdownTableModel } from "./markdown-table-model";
import {
  clearedView,
  type MarkdownTableViewState,
  readTableView,
  tableViewActive,
  updateTableView,
  useMarkdownTableView,
} from "./markdown-table-state";
import { TableResizeEdge, TableSortButton } from "./TableHeaderControls";
import { TABLE_SCROLL_LABEL } from "./table-scroll-label";

/**
 * The frame of a Markdown table: the controls React draws, with `createPortal`, into
 * the elements a place hands it (`MarkdownTableFrameHost`) - the line above the table, a sort
 * control and an edge to drag in each header, and once **Search and filter** is open, the shared
 * control row and a filter in each header. Its view is kept in the page's store
 * (`markdown-table-state.ts`), and its model is built only while a view is on or the row is open
 * (`MarkdownTableModelParts`).
 */

/** What the rows of a Markdown table are called, in its header filters. */
const ROW_NOUN: RowNoun = {
  group: { many: "groups", one: "group" },
  line: { many: "rows", one: "row" },
  many: "rows",
  one: "row",
};

const NONE_UNLOADED: readonly string[] = [];
const NO_COUNTS: ReadonlyMap<string, number> = new Map();

/** **Search and filter** and **Close**: the look of a panel's trigger (`PanelTrigger`), at the
 *  compact size of the line above a table. */
const BAR_BUTTON = `rounded-lg border text-sm font-semibold whitespace-nowrap outline-none focus-visible:ring-2 ${controlPadding.compact} ${focusVisibleRing} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`;

const BAR_COUNT = `text-xs whitespace-nowrap ${textMutedOnCanvas}`;

/** `30 rows`, `1 row`. */
function rowsText(count: number): string {
  return `${count} ${count === 1 ? "row" : "rows"}`;
}

/** A change of the table's view in the store. */
type ViewUpdate = (change: (view: MarkdownTableViewState) => MarkdownTableViewState) => void;

/** Where the focus goes after the press that took the control holding it away: the search box
 *  once **Search and filter** opened the row, **Search and filter** once **Close** shut it or
 *  the sort chip went. */
type FocusAfter = "search" | "trigger" | null;

/** Each column's start width, the width it takes with no width set, and its floor. */
interface Measured {
  readonly host: MarkdownTableFrameHost;
  readonly revision: number;
  readonly starts: readonly number[];
  readonly floors: readonly number[];
}

/** The narrowest a column may be made: 3em of its cell's font size, plus the cell's
 *  horizontal padding and borders. */
function floorOf(cell: HTMLElement): number {
  const style = getComputedStyle(cell);
  const pixels = (value: string) => Number.parseFloat(value) || 0;
  return (
    3 * (pixels(style.fontSize) || 16) +
    pixels(style.paddingLeft) +
    pixels(style.paddingRight) +
    pixels(style.borderLeftWidth) +
    pixels(style.borderRightWidth)
  );
}

/**
 * Each column's start width and its floor. The start widths are the ones the view keeps
 * (`MarkdownTableViewState.starts`) while any width is set, so a frame drawn again - a repaint, an
 * editor built again - reads none of them from headers that may hold more by then, as the open
 * row's filters; only a column the view keeps none for, which a peer added, is measured. The
 * measure reads each header's width as the table lays its columns out with no width set, in one
 * layout pass: a table at fixed widths is put back to its own layout for the read, and to its
 * fixed widths after it, before anything is drawn. The floors are read from the cells each time.
 */
function measureColumns(
  host: MarkdownTableFrameHost,
  stored: MarkdownTableViewState["starts"]
): Measured {
  const { colgroup, columns, table } = host;
  let measured: readonly number[] = [];
  if (stored === undefined || columns.some((column) => !stored.has(column.key))) {
    const resized = table.hasAttribute(TABLE_FRAME_MARKS.resized);
    const width = table.style.width;
    const cols = [...colgroup.childNodes];
    if (resized) {
      table.removeAttribute(TABLE_FRAME_MARKS.resized);
      table.style.removeProperty("width");
      colgroup.replaceChildren();
    }
    measured = host.headers.map(({ cell }) => cell.getBoundingClientRect().width);
    if (resized) {
      table.setAttribute(TABLE_FRAME_MARKS.resized, "true");
      table.style.width = width;
      colgroup.replaceChildren(...cols);
    }
  }
  return {
    floors: host.headers.map(({ cell }) => floorOf(cell)),
    host,
    revision: host.revision,
    starts: columns.map((column, index) => stored?.get(column.key) ?? measured[index] ?? 0),
  };
}

/** Writes one `<col>` per column with its width - into the `<col>`s the colgroup holds while
 *  there is one per column, so a drag moves no element - and the table's width as their sum, at
 *  fixed layout; with `null`, the table's own layout again, with no `<col>`, no attribute and no
 *  style left on it. */
function layOutWidths(host: MarkdownTableFrameHost, widths: readonly number[] | null): void {
  const { colgroup, table } = host;
  if (widths === null) {
    colgroup.replaceChildren();
    table.removeAttribute(TABLE_FRAME_MARKS.resized);
    table.style.removeProperty("width");
    if (table.getAttribute("style") === "") table.removeAttribute("style");
    return;
  }
  const cols = colgroup.children;
  if (cols.length === widths.length) {
    widths.forEach((width, index) => {
      (cols[index] as HTMLTableColElement).style.width = `${width}px`;
    });
  } else {
    colgroup.replaceChildren(
      ...widths.map((width) => {
        const col = table.ownerDocument.createElement("col");
        col.style.width = `${width}px`;
        return col;
      })
    );
  }
  table.setAttribute(TABLE_FRAME_MARKS.resized, "true");
  table.style.width = `${widths.reduce((sum, width) => sum + width, 0)}px`;
}

/** What the widths of a frame's columns give its controls: the Columns menu's entries, and the
 *  pointer handlers of each header's edge. */
interface ColumnWidths {
  readonly entries: readonly ColumnsMenuEntry[];
  readonly resizing: number | null;
  readonly edge: (index: number) => {
    readonly onDoubleClick: () => void;
    readonly onPointerCancel: (event: PointerEvent<HTMLSpanElement>) => void;
    readonly onPointerDown: (event: PointerEvent<HTMLSpanElement>) => void;
    readonly onPointerMove: (event: PointerEvent<HTMLSpanElement>) => void;
    readonly onPointerUp: (event: PointerEvent<HTMLSpanElement>) => void;
  };
}

/**
 * The widths of a frame's columns. At rest the table lays its columns out itself, with
 * no `<col>` and no inline style. The first width set reads every header's width in one layout
 * pass and keeps them in the view as the columns' start widths (`starts`), and from then on the
 * table takes one `<col>` per column, `TABLE_FRAME_MARKS.resized` and its width as their sum;
 * when the last column is back at its start width, all three go, and the start widths with them.
 * A drag of the header's edge and the Columns menu's Narrower, Wider and Default width set the
 * same state; Default width puts a column back at its kept start width. A column is never made
 * narrower than its floor (`floorOf`), or than its start width where that is narrower still.
 */
function useColumnWidths(
  host: MarkdownTableFrameHost,
  widths: MarkdownTableViewState["widths"],
  update: ViewUpdate
): ColumnWidths {
  const measured = useRef<Measured | null>(null);
  const [, remeasured] = useReducer((count: number) => count + 1, 0);
  const drag = useRef<{
    readonly index: number;
    readonly pointerId: number;
    readonly startWidth: number;
    readonly startX: number;
  } | null>(null);
  const [resizing, setResizing] = useState<number | null>(null);

  const measure = useCallback((): Measured => {
    const known = measured.current;
    if (known !== null && known.host === host && known.revision === host.revision) return known;
    const fresh = measureColumns(host, readTableView(host.stateKey).starts);
    measured.current = fresh;
    remeasured();
    return fresh;
  }, [host]);

  useLayoutEffect(() => {
    if (widths.size === 0) {
      measured.current = null;
      layOutWidths(host, null);
      return;
    }
    const { starts } = measure();
    layOutWidths(
      host,
      host.columns.map((column, index) => widths.get(column.key) ?? starts[index] ?? 0)
    );
  }, [host, host.columns, measure, widths]);

  /** The width of column `index` now, and the narrowest it may be made. */
  const bounds = (index: number, known: Measured): { current: number; floor: number } => {
    const key = host.columns[index]?.key;
    const start = known.starts[index] ?? 0;
    return {
      current:
        (key === undefined ? undefined : readTableView(host.stateKey).widths.get(key)) ?? start,
      floor: Math.min(known.floors[index] ?? 0, start),
    };
  };

  const setWidth = (index: number, width: number): void => {
    const key = host.columns[index]?.key;
    if (key === undefined) return;
    const known = measure();
    const start = known.starts[index] ?? width;
    const next = Math.max(bounds(index, known).floor, width);
    // A width within half a pixel of the column's start is no width set.
    const kept = Math.abs(next - start) < 0.5 ? undefined : next;
    update((view) => {
      if (view.widths.get(key) === kept) return view;
      const widths = new Map(view.widths);
      if (kept === undefined) widths.delete(key);
      else widths.set(key, kept);
      const { starts } = view;
      return {
        ...view,
        starts:
          starts !== undefined && host.columns.every((column) => starts.has(column.key))
            ? starts
            : new Map(host.columns.map((column, at) => [column.key, known.starts[at] ?? 0])),
        widths,
      };
    });
  };

  const reset = (index: number): void => {
    const key = host.columns[index]?.key;
    if (key === undefined) return;
    // The column goes back to its start width, which the view keeps while another width is set.
    update((view) => {
      if (!view.widths.has(key)) return view;
      const widths = new Map(view.widths);
      widths.delete(key);
      return { ...view, widths };
    });
  };

  const endDrag = (event: PointerEvent<HTMLSpanElement>): void => {
    if (drag.current?.pointerId !== event.pointerId) return;
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
    drag.current = null;
    setResizing(null);
  };

  const known =
    measured.current?.host === host && measured.current.revision === host.revision
      ? measured.current
      : null;
  return {
    edge: (index) => ({
      onDoubleClick: () => reset(index),
      onPointerCancel: endDrag,
      onPointerDown: (event) => {
        if (event.pointerType === "mouse" && event.button !== 0) return;
        event.preventDefault();
        event.currentTarget.setPointerCapture(event.pointerId);
        drag.current = {
          index,
          pointerId: event.pointerId,
          startWidth: bounds(index, measure()).current,
          startX: event.clientX,
        };
        setResizing(index);
      },
      onPointerMove: (event) => {
        const held = drag.current;
        if (held?.pointerId !== event.pointerId) return;
        setWidth(held.index, held.startWidth + event.clientX - held.startX);
      },
      onPointerUp: endDrag,
    }),
    entries: host.columns.map((column, index) => {
      const held = known === null ? undefined : bounds(index, known);
      return {
        id: column.key,
        label: column.label,
        narrower: {
          disabled: held !== undefined && held.current <= held.floor + 0.5,
          onPress: () => {
            const { current, floor } = bounds(index, measure());
            if (current > floor + 0.5) setWidth(index, current - COLUMN_WIDTH_STEP);
          },
        },
        resetWidth: { disabled: !widths.has(column.key), onPress: () => reset(index) },
        wider: {
          onPress: () => setWidth(index, bounds(index, measure()).current + COLUMN_WIDTH_STEP),
        },
      };
    }),
    resizing,
  };
}

/** Where the frame owns the scroll box's tab stop and the table takes no edits, the box is
 *  one named stop of the Tab key while its content is wider than it, and no stop otherwise. */
function useScrollStop(host: MarkdownTableFrameHost): void {
  const { ownsScrollStop, scrollBox, table, takesEdits } = host;
  useEffect(() => {
    if (!ownsScrollStop || takesEdits) return;
    const unmark = () => {
      scrollBox.removeAttribute("tabindex");
      scrollBox.removeAttribute("role");
      scrollBox.removeAttribute("aria-label");
    };
    // The observer's first report comes once the box is laid out, so a first draw reads nothing.
    const observer = new ResizeObserver(() => {
      if (scrollBox.scrollWidth <= scrollBox.clientWidth) {
        unmark();
        return;
      }
      // A box this observer marked already keeps its marks.
      if (scrollBox.getAttribute("tabindex") === "0") return;
      scrollBox.setAttribute("tabindex", "0");
      scrollBox.setAttribute("role", "region");
      scrollBox.setAttribute("aria-label", TABLE_SCROLL_LABEL);
    });
    observer.observe(scrollBox);
    observer.observe(table);
    return () => {
      observer.disconnect();
      unmark();
    };
  }, [ownsScrollStop, scrollBox, table, takesEdits]);
}

/** The table as its model reads it, read again when its host or the host's revision moves. */
function useTableReading(host: MarkdownTableFrameHost): ParsedMarkdownTable {
  const reading = useRef<{
    readonly host: MarkdownTableFrameHost;
    readonly revision: number;
    readonly table: ParsedMarkdownTable;
  } | null>(null);
  let current = reading.current;
  if (current === null || current.host !== host || current.revision !== host.revision) {
    current = { host, revision: host.revision, table: host.readTable() };
    reading.current = current;
  }
  return current.table;
}

/**
 * The part of a frame mounted only while its view is active or **Search and filter** is open,
 * the one that reads the table and builds its model. It shows the rows the model keeps, in
 * its order, while the view is active, and every row in the order of the document once it is
 * not, or once it goes; when the table is read again, it shows them again under the same view.
 * Open, it draws the shared control row in the line above the table and a filter in each header,
 * right of its sort control.
 *
 * A post painted again hands the frame a new host, whose bar and headers the part draws its
 * controls into anew. What the reader was doing in them stays: the column filter that was open
 * is open in its new header, and the search box that held the focus as the paint took it away
 * holds it again in the new bar, with the caret and the selection it had (`searchBox`).
 */
function MarkdownTableModelParts({
  active,
  entries,
  focusAfter,
  host,
  update,
  view,
}: {
  readonly active: boolean;
  readonly entries: readonly ColumnsMenuEntry[];
  readonly focusAfter: RefObject<FocusAfter>;
  readonly host: MarkdownTableFrameHost;
  readonly update: ViewUpdate;
  readonly view: MarkdownTableViewState;
}): ReactNode {
  const parsed = useTableReading(host);
  const model = useMarkdownTableModel({
    onFiltersChange: (filters) => update((current) => ({ ...current, filters })),
    parsed,
    view,
  });
  const search = useRef<HTMLInputElement | null>(null);
  /** The key of the column whose filter is open. */
  const [openFilter, setOpenFilter] = useState<string | null>(null);
  /** The search box that holds the focus, kept after a paint took it away with the focus in it
   *  until the box drawn into the new paint is drawn (`searchBox`). */
  const focusedSearch = useRef<HTMLInputElement | null>(null);
  /**
   * The search box's ref. A box drawn while the box before it has left the page with the focus in
   * it - a post painted again - and nothing has taken the focus since takes the focus, with the
   * caret and the selection the box before had. A box the reader left holds no focus to give
   * back: Chromium fires a `blur` at a box taken away while it is still in the page, so a box
   * still in the page a microtask after its `blur` is one the reader left.
   */
  const searchBox = useCallback((box: HTMLInputElement | null) => {
    search.current = box;
    if (box === null) return;
    const before = focusedSearch.current;
    focusedSearch.current = null;
    if (before !== null && !before.isConnected && focusLost()) {
      box.focus({ preventScroll: true });
      box.setSelectionRange(
        before.selectionStart,
        before.selectionEnd,
        before.selectionDirection ?? undefined
      );
    }
    const held = () => {
      focusedSearch.current = box;
    };
    const left = () =>
      queueMicrotask(() => {
        if (box.isConnected && focusedSearch.current === box) focusedSearch.current = null;
      });
    if (box.ownerDocument.activeElement === box) held();
    box.addEventListener("focus", held);
    box.addEventListener("blur", left);
    return () => {
      box.removeEventListener("focus", held);
      box.removeEventListener("blur", left);
      search.current = null;
    };
  }, []);

  const shown = active ? model.order : null;
  /** The host this part last drew its rows with. */
  const drawnHost = useRef(host);
  useLayoutEffect(() => {
    drawnHost.current = host;
    host.showRows(shown);
  }, [host, shown]);
  // Once this part goes, every row shows again, in the order of the document, and the table takes
  // edits again. Only then: a new host of the same table - a peer's edit of an editor table, a
  // post painted again - is drawn by the effect above alone, so the table is never let go and
  // frozen again in one commit.
  useLayoutEffect(() => () => drawnHost.current.showRows(null), []);
  useLayoutEffect(() => {
    if (focusAfter.current !== "search" || search.current === null) return;
    focusAfter.current = null;
    search.current.focus();
  });
  // A chip a press takes off hands the focus to the chip now at its place, else to the one
  // before it, else to the search box.
  const chipsLine = useRef<HTMLDivElement>(null);
  const noteChipFocus = useFocusPlace(
    () => chipsLine.current,
    () => search.current
  );

  if (!view.open) return null;
  const count = `${model.order.length} of ${rowsText(parsed.rows.length)}`;
  const chips = columnFilterChips(model.table.getAllLeafColumns());
  return (
    <>
      {createPortal(
        // The shared control row holds the search box, **Clear** and the Columns menu; the count
        // and **Close** follow it, and the chips of the filters that are on take a line of their
        // own under it, at every width: a frame has no **Filter** whose panel would list them
        // where the row is too narrow to (`ControlRow`'s `chips`).
        <div className="flex min-w-0 flex-col gap-2">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <ControlRow
              className="min-w-0 grow basis-80"
              clear={() => update(clearedView)}
              clearLabel="Clear"
              columns={{ entries }}
              search={{
                label: "Search this table",
                onChange: (text) => update((current) => ({ ...current, search: text })),
                ref: searchBox,
                value: view.search,
              }}
              size="compact"
            />
            <span className={BAR_COUNT}>{count}</span>
            <button
              className={BAR_BUTTON}
              onClick={() => {
                focusAfter.current = "trigger";
                update((current) => ({ ...clearedView(current), open: false }));
              }}
              type="button"
            >
              Close
            </button>
          </div>
          {chips.length === 0 ? null : (
            // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which chip of the line took the focus, for the hand-off when a commit takes that chip away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the line (`armOnPress`), so the line needs no role of its own.
            <div
              className="flex min-w-0 flex-wrap items-center gap-2"
              {...ARM_ON_PRESS}
              onFocus={noteChipFocus}
              ref={chipsLine}
            >
              {filterChips(chips, "compact")}
            </div>
          )}
        </div>,
        host.bar,
        "bar"
      )}
      {host.headers.map(({ controls }, index) => {
        const key = host.columns[index]?.key;
        const column = key === undefined ? undefined : model.columns.get(key);
        return column === undefined || key === undefined
          ? null
          : createPortal(
              <ColumnFilter
                column={column}
                counts={model.counts.get(key) ?? NO_COUNTS}
                noun={ROW_NOUN}
                onOpenChange={(open) =>
                  setOpenFilter((current) => (open ? key : current === key ? null : current))
                }
                open={openFilter === key}
                size="compact"
                unloaded={NONE_UNLOADED}
              />,
              controls,
              `filter-${index}`
            );
      })}
    </>
  );
}

/**
 * The frame of one table: the count of its rows ("30 rows"), the Columns menu and **Search and
 * filter** in the line above it, and the chip of its sort while one is on; an icon-only sort
 * control in each header, whose press goes A to Z, Z to A, then the order of the document, with
 * `aria-sort` on the header cell while it sorts; and the edge at each header's right, whose drag
 * sets the column's width (`useColumnWidths`). The bar and the header controls take no text
 * selection (`styles.css`). Its model and the open row are `MarkdownTableModelParts`'.
 */
export function MarkdownTableFrame({ host }: { readonly host: MarkdownTableFrameHost }): ReactNode {
  const { stateKey } = host;
  const view = useMarkdownTableView(stateKey);
  const active = tableViewActive(view);
  const update = useCallback<ViewUpdate>((change) => updateTableView(stateKey, change), [stateKey]);
  const widths = useColumnWidths(host, view.widths, update);
  const focusAfter = useRef<FocusAfter>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  useScrollStop(host);

  const { columns, headers } = host;
  const sortColumn = view.sort?.column;
  const sortDesc = view.sort?.desc === true;
  useLayoutEffect(() => {
    headers.forEach(({ cell }, index) => {
      if (columns[index]?.key === sortColumn) {
        cell.setAttribute("aria-sort", sortDesc ? "descending" : "ascending");
      } else {
        cell.removeAttribute("aria-sort");
      }
    });
    return () => {
      for (const { cell } of headers) cell.removeAttribute("aria-sort");
    };
  }, [columns, headers, sortColumn, sortDesc]);

  // A width, a start width, a filter or a sort of a column the table no longer has is let go, so
  // it never comes back on another column of that name.
  useLayoutEffect(() => {
    if (columns.length === 0) return;
    const keys = new Set(columns.map((column) => column.key));
    /** `map` with the entries of the table's columns alone: `map` itself where it holds no other. */
    const kept = <V,>(map: ReadonlyMap<string, V>): ReadonlyMap<string, V> =>
      [...map.keys()].every((key) => keys.has(key))
        ? map
        : new Map([...map].filter(([key]) => keys.has(key)));
    update((current) => {
      const widths = kept(current.widths);
      const starts = current.starts === undefined ? undefined : kept(current.starts);
      const filters = kept(current.filters);
      const sortGone = current.sort !== null && !keys.has(current.sort.column);
      return widths === current.widths &&
        starts === current.starts &&
        filters === current.filters &&
        !sortGone
        ? current
        : {
            ...current,
            ...(starts === undefined ? {} : { starts }),
            filters,
            sort: sortGone ? null : current.sort,
            widths,
          };
    });
  }, [columns, update]);

  useLayoutEffect(() => {
    if (focusAfter.current !== "trigger" || trigger.current === null) return;
    focusAfter.current = null;
    trigger.current.focus();
  });

  const sorted = columns.find((column) => column.key === sortColumn);
  return (
    <>
      {headers.map(({ controls, resize }, index) => {
        const column = columns[index];
        if (column === undefined) return null;
        return [
          createPortal(
            <TableSortButton
              ariaLabel={`Sort by ${column.label}`}
              direction={sortColumn === column.key ? (sortDesc ? "desc" : "asc") : false}
              iconOnly
              onClick={() =>
                update((current) => ({ ...current, sort: nextSort(current.sort, column.key) }))
              }
              size="compact"
            />,
            controls,
            `sort-${index}`
          ),
          createPortal(
            <TableResizeEdge {...widths.edge(index)} resizing={widths.resizing === index} />,
            resize,
            `resize-${index}`
          ),
        ];
      })}
      {view.open
        ? null
        : createPortal(
            <div className="flex flex-wrap items-center gap-2">
              <span className={BAR_COUNT}>{rowsText(host.rowCount)}</span>
              <ColumnsMenu entries={widths.entries} size="compact" />
              <button
                className={BAR_BUTTON}
                onClick={() => {
                  focusAfter.current = "search";
                  update((current) => ({ ...current, open: true }));
                }}
                ref={trigger}
                type="button"
              >
                Search and filter
              </button>
              {view.sort !== null && sorted !== undefined ? (
                <Chip
                  onClick={() => {
                    focusAfter.current = "trigger";
                    update((current) => ({ ...current, sort: null }));
                  }}
                  removable={{ title: "Remove the sort" }}
                  selected
                  size="compact"
                >
                  {`Sorted by ${sorted.label}, ${sortDesc ? "Z to A" : "A to Z"}`}
                </Chip>
              ) : null}
            </div>,
            host.bar,
            "bar"
          )}
      {active || view.open ? (
        <MarkdownTableModelParts
          active={active}
          entries={widths.entries}
          focusAfter={focusAfter}
          host={host}
          update={update}
          view={view}
        />
      ) : null}
    </>
  );
}

/** One frame for each table a place hands over, keyed by its host's id. */
export function MarkdownTableFrames({
  hosts,
}: {
  readonly hosts: readonly MarkdownTableFrameHost[];
}): ReactNode {
  return hosts.map((host) => <MarkdownTableFrame host={host} key={host.id} />);
}
