import { Button, Chip } from "@legion/design/ui";
import type { TableFrameHost } from "@legion/proof-editor/table-frame-dom";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { ColumnFilter } from "../../components/ColumnFilter";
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
  EMPTY_VIEW,
  type MarkdownTableView,
  type MarkdownTableViews,
  type TablePage,
  tableViewActive,
} from "../../components/markdown-table-state";
import { PageControls } from "../../components/Pager";
import { registerBodyReferences } from "../refs/copy-references";
import { collectPictureAnchors } from "../refs/DispatchPicture";
import { citedReferences, loadedEngine, type MarkdownEngine } from "../refs/markdown-engine";
import { collectReferenceAnchors, linkifyDispatchRefs, WordedLinksMarked } from "../refs/RefLink";
import { MarkdownPortals } from "../refs/useRenderedMarkdown";
import { readMarkdownTable } from "./markdown-table-cells";
import { copyVisibleTables, tableProjection } from "./markdown-table-copy";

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

type RecordCopyOrder = (frame: TableFrameHost, order: readonly number[] | undefined) => void;

interface FrameProps extends FrameEntry {
  readonly engine: MarkdownEngine;
  readonly stable: boolean;
  readonly takeSearchFocus: (frame: TableFrameHost) => boolean;
  readonly view: MarkdownTableView;
  readonly views: MarkdownTableViews;
  readonly recordCopyOrder: RecordCopyOrder;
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

function MarkdownTableFrame({
  columns = NO_COLUMNS,
  engine,
  frame,
  model,
  recordCopyOrder,
  stateKey,
  takeSearchFocus,
  view,
  views,
}: FrameProps & {
  readonly columns?: readonly MarkdownTableColumn[];
  readonly model?: MarkdownTableModel;
}): ReactNode {
  const node = frame.node;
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
  }, [engine, frame, node, projectedOrder]);

  useLayoutEffect(() => {
    const rows = projection === null ? null : frame.table.ownerDocument.createDocumentFragment();
    if (projection !== null) rows?.append(...projection.rows);
    frame.showRows(rows);
    if (projection !== null) return registerBodyReferences(frame.projected, projection.references);
  }, [frame, projection]);
  useLayoutEffect(() => {
    recordCopyOrder(frame, active ? ordered : undefined);
    return () => recordCopyOrder(frame, undefined);
  }, [active, frame, ordered, recordCopyOrder]);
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
  return (
    <>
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
  frames,
  stable,
  takeSearchFocus,
  views,
}: {
  readonly frames: readonly FrameEntry[];
  readonly stable: boolean;
  readonly takeSearchFocus: (frame: TableFrameHost) => boolean;
  readonly views: MarkdownTableViews;
}): ReactNode {
  const engine = loadedEngine();
  const copyOrders = useMemo(() => new WeakMap<TableFrameHost, readonly number[]>(), []);
  const recordCopyOrder = useMemo<RecordCopyOrder>(
    () => (frame, order) => {
      if (order === undefined) copyOrders.delete(frame);
      else copyOrders.set(frame, order);
    },
    [copyOrders]
  );
  useLayoutEffect(() => {
    const document = frames[0]?.frame.frame.ownerDocument;
    if (document === undefined || engine === undefined) return;
    const copy = (event: ClipboardEvent) =>
      copyVisibleTables(
        event,
        frames.map(({ frame }) => frame),
        engine,
        copyOrders
      );
    document.addEventListener("copy", copy, true);
    document.addEventListener("cut", copy, true);
    return () => {
      document.removeEventListener("copy", copy, true);
      document.removeEventListener("cut", copy, true);
    };
  }, [copyOrders, engine, frames]);
  if (engine === undefined) return null;
  return frames.map(({ frame, stateKey }) => {
    const view = views.read(stateKey);
    const modeled = view.open || tableViewActive(view);
    if (
      !modeled &&
      view.page === null &&
      view.widths.size === 0 &&
      !view.columnsOpen &&
      frame.node.childCount <= frame.pageSize + 1
    ) {
      return null;
    }
    const Frame = modeled ? ModeledTableFrame : MarkdownTableFrame;
    return (
      <Frame
        engine={engine}
        frame={frame}
        key={frame.key}
        recordCopyOrder={recordCopyOrder}
        stable={stable}
        stateKey={stateKey}
        takeSearchFocus={takeSearchFocus}
        view={view}
        views={views}
      />
    );
  });
}
