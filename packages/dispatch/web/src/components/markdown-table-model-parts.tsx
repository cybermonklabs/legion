import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { ColumnFilter } from "./ColumnFilter";
import { ControlRow } from "./ControlRow";
import { type ColumnsMenuEntry, ColumnWidthRows } from "./column-width-rows";
import type { RowNoun } from "./DataTable";
import { columnFilterChips, filterChips } from "./filter-chips";
import { ARM_ON_PRESS, useFocusPlace } from "./focus-place";
import {
  BAR_BUTTON,
  BAR_COUNT,
  type FocusAfter,
  rowsText,
  type ViewUpdate,
} from "./markdown-table-bar";
import type { ParsedMarkdownTable } from "./markdown-table-cells";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";
import { useMarkdownTableModel } from "./markdown-table-model";
import { clearedView, type MarkdownTableViewState } from "./markdown-table-state";

/**
 * The part of a Markdown table's frame that builds the table's model, with the table library: a
 * chunk of its own, which `MarkdownTableFrame.tsx` loads before a person first uses a sort, a
 * search or a filter (`loadMarkdownTableModel`).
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
 * A post painted again keeps the same bar and header slots (`useRenderedMarkdown`), so the
 * controls stay mounted across repaints with their state and focus intact.
 */
export function MarkdownTableModelParts({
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
              columns={{ rows: () => <ColumnWidthRows entries={entries} /> }}
              search={{
                label: "Search this table",
                onChange: (text) => update((current) => ({ ...current, search: text })),
                ref: search,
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
