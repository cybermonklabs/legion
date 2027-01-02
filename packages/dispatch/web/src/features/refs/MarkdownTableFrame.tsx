import { Button, Chip } from "@legion/design/ui";
import { TABLE_FRAME_MARKS, type TableFrameHost } from "@legion/proof-editor/table-frame-dom";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { ColumnFilter } from "../../components/ColumnFilter";
import { ColumnsMenu } from "../../components/ColumnsMenu";
import {
  COLUMN_WIDTH_STEP,
  type ColumnsMenuEntry,
  ColumnWidthRows,
} from "../../components/column-width-rows";
import { CONTROL } from "../../components/control-names";
import type { RowNoun } from "../../components/DataTable";
import { columnFilterChips, filterChips } from "../../components/filter-chips";
import { ARM_ON_PRESS, useFocusPlace } from "../../components/focus-place";
import { ControlRow } from "../../components/list/ControlRow";
import {
  type MarkdownTableColumn,
  type MarkdownTableModel,
  useMarkdownTableModel,
} from "../../components/markdown-table-model";
import {
  applyColumnWidths,
  columnWidthBounds,
  resetWidth,
  setWidth,
} from "../../components/markdown-table-resize";
import {
  EMPTY_VIEW,
  type MarkdownTableView,
  type MarkdownTableViews,
  type TablePage,
  tableViewActive,
} from "../../components/markdown-table-state";
import { PageControls } from "../../components/Pager";
import { registerBodyReferences } from "./copy-references";
import { collectPictureAnchors } from "./DispatchPicture";
import type { DecorateMarkdown } from "./markdown-anchors";
import { citedReferences } from "./markdown-engine";
import { MarkdownPortals } from "./markdown-portals";
import { cellText, readMarkdownTable, tableColumnKeys } from "./markdown-table-cells";
import {
  recordTableCopyOrder,
  registerTableCopies,
  type TableClipboardEngine,
  tableProjection,
} from "./markdown-table-copy";
import { needsTableControls } from "./markdown-table-press";
import { collectReferenceAnchors, linkifyDispatchRefs, WordedLinksMarked } from "./RefLink";

const ROWS = { many: "rows", one: "row" };
const NOUN: RowNoun = { ...ROWS, group: { many: "groups", one: "group" }, line: ROWS };
const NO_UNLOADED: readonly string[] = [];
const NO_COLUMNS: readonly MarkdownTableColumn[] = [];
const ALL_ROWS = Number.MAX_SAFE_INTEGER;
const PAGE_SIZES = [25, 50, 100, ALL_ROWS] as const;

interface FrameEntry {
  readonly frame: TableFrameHost;
  readonly stateKey: string;
}

interface FrameProps extends FrameEntry {
  readonly decorateRows?: DecorateMarkdown;
  readonly engine: TableClipboardEngine;
  readonly stable: boolean;
  readonly takeSearchFocus: (frame: TableFrameHost) => boolean;
  readonly view: MarkdownTableView;
  readonly views: MarkdownTableViews;
}

function ModeledTableFrame(props: FrameProps): ReactNode {
  const { frame, stable, stateKey, view, views } = props;
  const node = frame.node;
  const reading = useMemo(() => readMarkdownTable(node, stable), [node, stable]);
  const keys = useMemo(() => new Set(reading.columns.map(({ key }) => key)), [reading]);
  const current = useMemo(() => {
    const sort = view.sort === null || keys.has(view.sort.column) ? view.sort : null;
    const filters = [...view.filters].filter(([key]) => keys.has(key));
    return sort === view.sort && filters.length === view.filters.size
      ? view
      : { ...view, filters: new Map(filters), sort };
  }, [keys, view]);
  const model = useMarkdownTableModel(reading, current, (filters) => {
    views.update(stateKey, (before) => ({ ...before, filters }));
  });
  useLayoutEffect(() => {
    if (current !== view) views.update(stateKey, (before) => (before === view ? current : before));
  }, [current, stateKey, view, views]);
  return <MarkdownTableFrame {...props} columns={reading.columns} model={model} view={current} />;
}

function TableColumnsMenu({
  frame,
  stable,
  stateKey,
  view,
  views,
}: Pick<FrameProps, "frame" | "stable" | "stateKey" | "view" | "views">): ReactNode {
  const { columns, columnsButton, node } = frame;
  const open = view.columnsOpen;
  const keys = useMemo(() => (open ? tableColumnKeys(node, stable) : []), [node, open, stable]);
  const [atFloor, setAtFloor] = useState<readonly boolean[]>([]);

  useLayoutEffect(() => {
    const wasFocused = columnsButton.ownerDocument.activeElement === columnsButton;
    columnsButton.hidden = true;
    if (wasFocused) {
      const replacement = columns.querySelector<HTMLButtonElement>(
        `button[data-control="${CONTROL.columnsMenu}"]`
      );
      replacement?.focus({ preventScroll: true });
    }
    return () => {
      const restoreFocus = columns.contains(columns.ownerDocument.activeElement);
      columnsButton.hidden = false;
      if (restoreFocus) columnsButton.focus({ preventScroll: true });
    };
  }, [columns, columnsButton]);
  useLayoutEffect(() => {
    if (open) {
      setAtFloor(
        columnWidthBounds(frame, keys, view).map(({ current, floor }) => current <= floor + 0.5)
      );
    }
  }, [frame, keys, open, view]);

  const adjust = (index: number, by: number): void => {
    const bound = columnWidthBounds(frame, keys, views.read(stateKey))[index];
    if (bound !== undefined) setWidth(frame, keys, index, bound.current + by, views, stateKey);
  };

  return (
    <ColumnsMenu
      onOpenChange={(next) =>
        views.update(stateKey, (before) =>
          before.columnsOpen === next ? before : { ...before, columnsOpen: next }
        )
      }
      open={open}
      rows={() => (
        <ColumnWidthRows
          entries={keys.map((key, index): ColumnsMenuEntry => {
            const cell = node.firstChild?.maybeChild(index);
            const label = (cell == null ? "" : cellText(cell)) || `Column ${index + 1}`;
            return {
              id: key,
              label,
              narrower: {
                disabled: atFloor[index] === true,
                onPress: () => adjust(index, -COLUMN_WIDTH_STEP),
              },
              resetWidth: {
                disabled: !view.widths.has(key),
                onPress: () => resetWidth(frame, keys, index, views, stateKey),
              },
              wider: { onPress: () => adjust(index, COLUMN_WIDTH_STEP) },
            };
          })}
        />
      )}
      size="compact"
    />
  );
}

function MarkdownTableFrame({
  columns = NO_COLUMNS,
  decorateRows,
  engine,
  frame,
  model,
  stable,
  stateKey,
  takeSearchFocus,
  view,
  views,
}: FrameProps & {
  readonly columns?: readonly MarkdownTableColumn[];
  readonly model?: MarkdownTableModel;
}): ReactNode {
  const node = frame.node;
  const { starts, widths } = view;
  const search = useRef<HTMLInputElement>(null);
  const chipsLine = useRef<HTMLFieldSetElement>(null);
  const [filter, setFilter] = useState<string | null>(null);
  const focusChip = useFocusPlace(
    () => chipsLine.current,
    () => search.current
  );
  const active = tableViewActive(view);
  const sourceCount = Math.max(0, node.childCount - 1);
  const ordered = model?.order;
  const matchingCount = ordered?.length ?? sourceCount;
  const page = view.page ?? { index: 0, size: frame.pageSize };
  const pageCount = Math.max(1, Math.ceil(matchingCount / page.size));
  const pageIndex = Math.min(page.index, pageCount - 1);
  const start = pageIndex * page.size;
  const stop = Math.min(start + page.size, matchingCount);
  const transform = active || view.page !== null;
  const projectedOrder = useMemo(() => {
    if (!transform) return null;
    return (
      ordered?.slice(start, stop) ??
      Array.from({ length: stop - start }, (_, index) => start + index)
    );
  }, [ordered, start, stop, transform]);
  const projection = useMemo(() => {
    if (projectedOrder === null) return null;
    const rows = tableProjection(frame, projectedOrder, engine);
    const body = frame.table.ownerDocument.createElement("tbody");
    body.append(rows);
    decorateRows?.(body);
    const words = projectedOrder
      .map((index) => {
        const row = node.maybeChild(index + 1);
        return row?.textBetween(0, row.content.size, "\n", " ") ?? "";
      })
      .join("\n");
    linkifyDispatchRefs(body, { cited: citedReferences(words, undefined), facts: {} });
    return {
      pictures: collectPictureAnchors(body),
      references: collectReferenceAnchors(body),
      rows: Array.from(body.childNodes),
    };
  }, [decorateRows, engine, frame, node, projectedOrder]);

  useLayoutEffect(() => {
    const keys = widths.size === 0 ? [] : tableColumnKeys(node, stable);
    applyColumnWidths(frame, keys, { starts, widths });
  }, [frame, frame.revision, node, stable, starts, widths]);

  useLayoutEffect(() => {
    const rows = projection === null ? null : frame.table.ownerDocument.createDocumentFragment();
    if (projection !== null) rows?.append(...projection.rows);
    frame.showRows(rows);
    if (projection !== null) return registerBodyReferences(frame.projected, projection.references);
  }, [frame, projection]);
  useLayoutEffect(() => {
    recordTableCopyOrder(frame, active ? ordered : undefined);
    return () => recordTableCopyOrder(frame, undefined);
  }, [active, frame, ordered]);
  useLayoutEffect(() => () => frame.showRows(null), [frame]);
  useLayoutEffect(() => {
    frame.readPaging();
    frame.resting.hidden = view.open;
    if (view.open && takeSearchFocus(frame)) search.current?.focus({ preventScroll: true });
    frame.headers.forEach(({ cell }, index) => {
      if (view.sort !== null && view.sort.column === columns[index]?.key) {
        cell.setAttribute("aria-sort", view.sort.descending ? "descending" : "ascending");
      } else cell.removeAttribute("aria-sort");
    });
  });
  useLayoutEffect(
    () => () => {
      frame.resting.hidden = false;
      for (const { cell } of frame.headers) cell.removeAttribute("aria-sort");
    },
    [frame]
  );
  useLayoutEffect(() => {
    if (view.page !== null && pageIndex !== view.page.index) {
      views.update(stateKey, (before) =>
        before !== view || before.page === null
          ? before
          : { ...before, page: { ...before.page, index: pageIndex } }
      );
    }
    if (filter !== null && !columns.some(({ key }) => filter === key)) setFilter(null);
  }, [columns, filter, pageIndex, stateKey, view, views]);

  const change = (update: (before: MarkdownTableView) => MarkdownTableView) =>
    views.update(stateKey, update);
  const setPage = (page: TablePage) => change((before) => ({ ...before, page }));
  const sortIndex = columns.findIndex(({ key }) => key === view.sort?.column);
  const sorted = columns[sortIndex];
  const sortChip =
    sorted === undefined || view.sort === null ? null : (
      <Chip
        data-control={CONTROL.chip}
        label={`Sorted by ${sorted.label}, ${view.sort.descending ? "Z to A" : "A to Z"}`}
        onClick={() => {
          (view.open ? search.current : frame.headers[sortIndex]?.sort)?.focus({
            preventScroll: true,
          });
          change((before) => ({ ...before, sort: null }));
        }}
        removable
        selected
        size="compact"
      />
    );
  const count = `${matchingCount} of ${sourceCount} ${sourceCount === 1 ? "row" : "rows"}`;
  const large = sourceCount > frame.pageSize;
  const paged = view.page !== null || (large && (active || !view.allRows));
  const columnsMenu = (
    <TableColumnsMenu frame={frame} stable={stable} stateKey={stateKey} view={view} views={views} />
  );
  return (
    <>
      {view.open ? null : createPortal(columnsMenu, frame.columns, "columns")}
      {view.open && model !== undefined
        ? createPortal(
            <div className="flex min-w-0 flex-col gap-2">
              <div className="flex min-w-0 flex-wrap items-center gap-2">
                <ControlRow
                  className="grow basis-40"
                  search={{
                    label: "Search this table",
                    onChange: (value) => change((before) => ({ ...before, search: value })),
                    ref: search,
                    value: view.search,
                  }}
                  size="compact"
                />
                <Button
                  onClick={() => {
                    setFilter(null);
                    change((before) => ({
                      ...EMPTY_VIEW,
                      allRows: before.allRows,
                      columnsOpen: before.columnsOpen,
                      open: true,
                      starts: before.starts,
                      widths: before.widths,
                    }));
                  }}
                  size="compact"
                >
                  Clear
                </Button>
                <span aria-live="polite" data-markdown-table-count="">
                  {count}
                </span>
                {columnsMenu}
                <Button
                  onClick={() => {
                    frame.resting.hidden = false;
                    frame.search.focus({ preventScroll: true });
                    change((before) => ({
                      ...EMPTY_VIEW,
                      allRows: before.allRows,
                      columnsOpen: before.columnsOpen,
                      starts: before.starts,
                      widths: before.widths,
                    }));
                  }}
                  size="compact"
                >
                  Close
                </Button>
              </div>
              <fieldset
                aria-label="Sort and filters in use"
                className="flex min-w-0 flex-wrap items-center gap-2"
                {...ARM_ON_PRESS}
                onFocus={focusChip}
                ref={chipsLine}
              >
                {sortChip}
                {filterChips(columnFilterChips(model.table.getAllLeafColumns()), "compact")}
              </fieldset>
            </div>,
            frame.bar,
            "search"
          )
        : createPortal(sortChip, frame.resting, "sort-state")}
      {view.open && model !== undefined
        ? frame.headers.map(({ filters }, index) => {
            const column = model.table.getAllLeafColumns()[index];
            const key = columns[index]?.key;
            return column === undefined || key === undefined
              ? null
              : createPortal(
                  <ColumnFilter
                    column={column}
                    counts={model.counts[index]}
                    noun={NOUN}
                    onOpenChange={(next) =>
                      setFilter((before) => (next ? key : before === key ? null : before))
                    }
                    open={filter === key}
                    size="compact"
                    unloaded={NO_UNLOADED}
                  />,
                  filters,
                  key
                );
          })
        : null}
      {paged || large
        ? createPortal(
            <div className="flex flex-wrap items-center gap-2">
              {(frame.editable || !paged) && !active ? (
                <Button
                  onClick={() => change((before) => ({ ...before, allRows: paged, page: null }))}
                  size="compact"
                >
                  {paged ? "Edit table cells" : "Read by page"}
                </Button>
              ) : null}
              {paged ? (
                <PageControls
                  canNext={pageIndex + 1 < pageCount}
                  canPrevious={pageIndex > 0}
                  line={ROWS}
                  next={() => setPage({ ...page, index: pageIndex + 1 })}
                  pageCount={pageCount}
                  pageIndex={pageIndex}
                  pageSize={page.size}
                  pageSizes={PAGE_SIZES}
                  previous={() => setPage({ ...page, index: pageIndex - 1 })}
                  rowsOnPages={matchingCount}
                  setPageSize={(size) => setPage({ index: 0, size })}
                  testId="markdown-table-pager"
                  total={view.open ? false : undefined}
                />
              ) : null}
            </div>,
            frame.pager,
            "pager"
          )
        : null}
      {projection === null ? null : (
        <WordedLinksMarked.Provider value={false}>
          <MarkdownPortals
            asks={[]}
            Card={undefined}
            paragraphs={[]}
            pictures={projection.pictures}
            pictureVariant="block"
            preserving={false}
            references={projection.references}
          />
        </WordedLinksMarked.Provider>
      )}
    </>
  );
}

export function MarkdownTableFrames({
  decorateRows,
  engine,
  frames,
  stable,
  takeSearchFocus,
  views,
}: {
  readonly decorateRows?: DecorateMarkdown;
  readonly engine: TableClipboardEngine;
  readonly frames: readonly FrameEntry[];
  readonly stable: boolean;
  readonly takeSearchFocus: (frame: TableFrameHost) => boolean;
  readonly views: MarkdownTableViews;
}): ReactNode {
  useLayoutEffect(() => {
    const documentFrames = frames
      .map(({ frame }) => frame)
      .filter(({ frame }) => !frame.hasAttribute(TABLE_FRAME_MARKS.node));
    return registerTableCopies(documentFrames, engine, true);
  }, [engine, frames]);
  return frames.map(({ frame, stateKey }) => {
    const view = views.read(stateKey);
    const modeled = view.open || tableViewActive(view);
    if (!needsTableControls(frame, view)) return null;
    const Frame = modeled ? ModeledTableFrame : MarkdownTableFrame;
    return (
      <Frame
        decorateRows={decorateRows}
        engine={engine}
        frame={frame}
        key={frame.key}
        stable={stable}
        stateKey={stateKey}
        takeSearchFocus={takeSearchFocus}
        view={view}
        views={views}
      />
    );
  });
}
