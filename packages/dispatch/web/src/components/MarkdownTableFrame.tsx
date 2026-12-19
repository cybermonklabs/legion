import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-marks";
import {
  lazy,
  memo,
  type PointerEvent,
  type ReactNode,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
} from "react";
import { createPortal, flushSync } from "react-dom";

import { importWhenOnline } from "../features/shell/DeploymentResilience";

import { Chip } from "./Chip";
import { COLUMN_WIDTH_STEP, type ColumnsMenuEntry } from "./column-width-rows";
import type { FocusAfter, ViewUpdate } from "./markdown-table-bar";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";
import type { MarkdownTableModelParts as ModelParts } from "./markdown-table-model-parts";
import { frameLineButtons, RestingLine, restingLineIn } from "./markdown-table-resting-line";
import {
  type MarkdownTableViewState,
  nextSort,
  readTableView,
  tableViewActive,
  updateTableView,
  useMarkdownTableView,
} from "./markdown-table-state";
import { TableResizeEdge } from "./TableHeaderControls";
import { TableSortButton } from "./TableSortButton";
import { TABLE_SCROLL_LABEL } from "./table-scroll-label";

/**
 * The frame of a Markdown table: the controls React draws, with `createPortal`, into
 * the elements a place hands it (`MarkdownTableFrameHost`) - the line above the table, a sort
 * control and an edge to drag in each header, and once **Search and filter** is open, the shared
 * control row and a filter in each header. Its view is kept in the page's store
 * (`markdown-table-state.ts`), and its model is built only while a view is on or the row is open,
 * by a part that loads apart from the frame (`markdown-table-model-parts.tsx`).
 */

/** The import of the model part's chunk: the build's own, or a test's
 *  (`importMarkdownTableModelForTests`). Dynamic so that the part, with the table library, is a
 *  chunk of its own, apart from the page's first load; under the app's policy for a chunk that
 *  fails (`importWhenOnline`), as the editor's own chunks are. */
const importModelParts = () => importWhenOnline(() => import("./markdown-table-model-parts"));
let importChunk = importModelParts;

/** The model part, once its chunk is in. */
let modelParts: typeof ModelParts | undefined;
/** The load of the model part's chunk, while it is out and once it is in; none after one that
 *  failed, so the next load tries again. */
let modelPartsLoad: Promise<typeof ModelParts> | undefined;

/**
 * Loads the chunk of the part that builds a table's model, with the table library, once. A frame
 * starts the load as it draws its header controls (`useFirstUse`), so a first press on a
 * control finds the part in; a test that draws the part loads it first.
 */
export function loadMarkdownTableModel(): Promise<typeof ModelParts> {
  modelPartsLoad ??= importChunk().then(
    (loaded) => {
      modelParts = loaded.MarkdownTableModelParts;
      return loaded.MarkdownTableModelParts;
    },
    (error: unknown) => {
      modelPartsLoad = undefined;
      throw error;
    }
  );
  return modelPartsLoad;
}

/** Has the next load of the model part's chunk come from `load`, a test's held import, or from
 *  the build's own again with `null`. */
export function importMarkdownTableModelForTests(load: typeof importModelParts | null): void {
  importChunk = load ?? importModelParts;
}

/**
 * The model part, drawn once its chunk is in. A press made before then - a sort, **Search and
 * filter** - is kept in the view, and the part draws it as it mounts. A chunk already in is handed
 * over in the same render, through a thenable that calls back at once, so the part shows no
 * fallback where the frame's controls loaded it first.
 */
const LazyModelParts = lazy(() => {
  const loaded = modelParts;
  if (loaded === undefined) return loadMarkdownTableModel().then((part) => ({ default: part }));
  const ready = {
    // biome-ignore lint/suspicious/noThenProperty: a thenable on purpose - `lazy` reads one that called back before `then` returned as resolved, and draws the part in this render rather than after a microtask.
    then: (resolve: (module: { readonly default: typeof ModelParts }) => void) =>
      resolve({ default: loaded }),
  };
  // `lazy`'s type names a promise; it calls `then` alone.
  return ready as unknown as Promise<{ readonly default: typeof ModelParts }>;
});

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
    readonly edge: HTMLSpanElement;
    readonly frame: HTMLElement;
    readonly index: number;
    readonly pointerId: number;
    readonly startWidth: number;
    readonly startX: number;
  } | null>(null);
  const [resizing, setResizing] = useState<number | null>(null);

  // End a drag whose host replaced its frame or dropped capture on the edge: a repaint that took
  // the edge off the page drops pointer capture in the browser, so a release elsewhere would never
  // reach `onPointerUp`.
  useLayoutEffect(() => {
    const held = drag.current;
    if (held === null) return;
    if (
      held.frame !== host.frame ||
      !held.edge.isConnected ||
      !held.edge.hasPointerCapture(held.pointerId)
    ) {
      if (held.edge.hasPointerCapture(held.pointerId)) {
        held.edge.releasePointerCapture(held.pointerId);
      }
      drag.current = null;
      setResizing(null);
    }
  }, [host]);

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
          edge: event.currentTarget,
          frame: host.frame,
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
        if (event.buttons === 0) {
          endDrag(event);
          return;
        }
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

/** How long a frame waits for the browser to be idle before it draws its controls all the same. */
const HEADER_CONTROLS_WAIT_MS = 1000;

/**
 * Starts loading the model part's chunk, for a press that may come. A load that fails is tried
 * again as the part is drawn, which shows its error.
 */
function preloadModelParts(): void {
  loadMarkdownTableModel().catch(() => undefined);
}

/**
 * Whether the frame draws its controls: each header's sort control and the edge that resizes its
 * column, and, where the place drew the line above the table at rest itself (`restingLine`), the
 * whole frame. A page of many tables draws its tables first; the controls follow once the browser
 * is idle, or sooner at the first pointer over the frame or focus in it - Tab stops on the line
 * above the table before any header - or as soon as `needed`: while the table has a view of a
 * person's, its widths, a sort, a search or a filter, or **Search and filter** is open, whose
 * filters stand right of the sort controls. From then on they stay. Pointer entry or focus draws
 * them within its own event (`flushSync`), before a subsequent mouse press or key. A touch can
 * keep the target chosen before that mount, so the first tap can draw a control without pressing
 * it. A press already down on the place's line is let finish there, and its click goes to the
 * frame's own control at the same place. Until then each header's controls slot keeps the
 * sort control's size (`styles.css`), so no column is wider or narrower once they come. Where the
 * browser has no idle callback, they are drawn at once. The model part's chunk starts loading
 * with them.
 */
function useFirstUse(host: MarkdownTableFrameHost, needed: boolean): boolean {
  const { bar, frame } = host;
  const [wanted, setWanted] = useState(() => typeof requestIdleCallback !== "function");
  if (needed && !wanted) setWanted(true);
  useEffect(() => {
    if (wanted) {
      preloadModelParts();
      return;
    }
    let pressing = false;
    // Once: the focus the frame's first draw hands on to its own line is in the frame too.
    let drawn = false;
    const draw = () => {
      if (drawn) return;
      drawn = true;
      preloadModelParts();
      flushSync(() => setWanted(true));
    };
    let idle = 0;
    const whenIdle = () => {
      if (pressing) {
        idle = requestIdleCallback(whenIdle, { timeout: HEADER_CONTROLS_WAIT_MS });
        return;
      }
      preloadModelParts();
      setWanted(true);
    };
    idle = requestIdleCallback(whenIdle, { timeout: HEADER_CONTROLS_WAIT_MS });
    const focused = () => {
      if (!pressing) draw();
    };
    const down = () => {
      pressing = true;
    };
    const up = () => {
      pressing = false;
    };
    const clicked = (event: MouseEvent) => {
      const resting = restingLineIn(bar);
      const pressed = event.target instanceof Element ? event.target.closest("button") : null;
      if (resting === null || pressed === null || !resting.contains(pressed)) return;
      const at = [...resting.querySelectorAll("button")].indexOf(pressed);
      event.preventDefault();
      event.stopPropagation();
      draw();
      frameLineButtons(bar)[at]?.click();
    };
    frame.addEventListener("pointerover", draw);
    frame.addEventListener("focusin", focused);
    frame.addEventListener("pointerdown", down, true);
    frame.addEventListener("pointerup", up, true);
    frame.addEventListener("pointercancel", up, true);
    frame.addEventListener("click", clicked, true);
    return () => {
      cancelIdleCallback(idle);
      frame.removeEventListener("pointerover", draw);
      frame.removeEventListener("focusin", focused);
      frame.removeEventListener("pointerdown", down, true);
      frame.removeEventListener("pointerup", up, true);
      frame.removeEventListener("pointercancel", up, true);
      frame.removeEventListener("click", clicked, true);
    };
  }, [bar, frame, wanted]);
  return wanted || needed;
}

/**
 * The frame of one table: the count of its rows ("30 rows"), the Columns menu and **Search and
 * filter** in the line above it, and the chip of its sort while one is on; an icon-only sort
 * control in each header, whose press goes A to Z, Z to A, then the order of the document, with
 * `aria-sort` on the header cell while it sorts; and the edge at each header's right, whose drag
 * sets the column's width (`useColumnWidths`), both drawn after the line (`useFirstUse`). Where
 * the place drew the line at rest itself (`drawRestingLine`), the frame draws nothing until its
 * first use, and then takes the place's line away for its own. The bar and the header controls
 * take no text selection (`styles.css`). Its model and the open row are the model part's
 * (`markdown-table-model-parts.tsx`), which loads apart: until it is in, a press stays in the
 * view and the line stays at rest.
 */
export function MarkdownTableFrame({ host }: { readonly host: MarkdownTableFrameHost }): ReactNode {
  const view = useMarkdownTableView(host.stateKey);
  // A table a person used keeps what they made of it, its widths among them, from its first draw.
  const wanted = useFirstUse(host, tableViewActive(view) || view.open || view.widths.size > 0);
  if (host.restingLine === true && !wanted) return null;
  return <LiveFrame headerControls={wanted} host={host} />;
}

/** The frame's controls, drawn: its line, and its header controls once `headerControls`. */
function LiveFrame({
  headerControls,
  host,
}: {
  readonly headerControls: boolean;
  readonly host: MarkdownTableFrameHost;
}): ReactNode {
  const { stateKey } = host;
  const view = useMarkdownTableView(stateKey);
  const active = tableViewActive(view);
  const update = useCallback<ViewUpdate>((change) => updateTableView(stateKey, change), [stateKey]);
  const widths = useColumnWidths(host, view.widths, update);
  const focusAfter = useRef<FocusAfter>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  useScrollStop(host);

  // The line the place drew at rest goes once this frame's own stands beside it, in the same
  // commit, and the focus on one of its controls moves to the frame's control at the same place.
  useLayoutEffect(() => {
    const resting = restingLineIn(host.bar);
    if (resting === null) return;
    const focused = resting.ownerDocument.activeElement;
    const buttons: Element[] = [...resting.querySelectorAll("button")];
    const at = focused === null ? -1 : buttons.indexOf(focused);
    resting.remove();
    if (at !== -1) frameLineButtons(host.bar)[at]?.focus();
  }, [host.bar]);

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
  const restingLine = createPortal(
    <RestingLine
      chip={
        view.sort !== null && sorted !== undefined ? (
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
        ) : null
      }
      entries={widths.entries}
      onOpen={() => {
        focusAfter.current = "search";
        update((current) => ({ ...current, open: true }));
      }}
      rowCount={host.rowCount}
      triggerRef={trigger}
    />,
    host.bar,
    "bar"
  );
  return (
    <>
      {headerControls
        ? headers.map(({ controls, resize }, index) => {
            const column = columns[index];
            if (column === undefined) return null;
            return [
              createPortal(
                <TableSortButton
                  ariaLabel={`Sort by ${column.label}`}
                  direction={sortColumn === column.key ? (sortDesc ? "desc" : "asc") : false}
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
          })
        : null}
      {view.open ? null : restingLine}
      {active || view.open ? (
        <Suspense fallback={view.open ? restingLine : null}>
          <LazyModelParts
            active={active}
            entries={widths.entries}
            focusAfter={focusAfter}
            host={host}
            update={update}
            view={view}
          />
        </Suspense>
      ) : null}
    </>
  );
}

/** A frame drawn again only when its host is another one or its own view moves: a place hands
 *  over its hosts again at each report of its tables - each batch of an editor's build - and a
 *  frame whose host it kept draws nothing again then. */
const KeptFrame = memo(MarkdownTableFrame);

/** One frame for each table a place hands over, keyed by its host's id. */
export function MarkdownTableFrames({
  hosts,
}: {
  readonly hosts: readonly MarkdownTableFrameHost[];
}): ReactNode {
  return hosts.map((host) => <KeptFrame host={host} key={host.id} />);
}
