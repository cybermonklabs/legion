import { type ReactNode, useCallback, useMemo, useRef, useState } from "react";
import type { PriorityRow } from "../../api/types";
import {
  DataTable,
  DataTableGroupRow,
  type DataTableNames,
  type RowNoun,
  useDataTable,
} from "../../components/DataTable";
import type { PagerOptions } from "../../components/Pager";
import { useTableLayout } from "../../components/table-layout";
import { useTableAddress } from "../../lib/page-address";
import { textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { ALL_ROWS, PAGE_SIZES } from "../project/issues-table-model";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { NOTHING_KEPT, usedOn } from "./field-arrival";
import { ChangedMeanwhile } from "./InPlaceField";
import { newPriorityActionIn, useNewPriority } from "./NewPriority";
import { PRIORITY_COLUMN_DEFS, PriorityRowActionsContext } from "./priorities-columns";
import {
  buildPriorityItems,
  matchesPrioritySearch,
  PRIORITY_COLUMNS,
  PRIORITY_COLUMNS_BY_ID,
  PRIORITY_GROUP_ATTRIBUTE,
  PRIORITY_LAYOUT,
  PRIORITY_LINK_ATTRIBUTE,
  PRIORITY_PHONE_HIDDEN,
  PRIORITY_ROW_ATTRIBUTE,
  PRIORITY_SORTING,
  type PriorityItem,
  rankMove,
} from "./priorities-model";
import { TableToolbar } from "./priority-table-controls";
import { compareHeadings, facetCounts, headingOf } from "./priority-table-model";
import { TableBodyRow } from "./priority-table-rows";
import { priorityTableGrammar } from "./priority-table-view";
import { type EditedText, textWriteLabel, usePriorityWrites } from "./priority-writes";

const EMPTY_FACETS: ReadonlyMap<string, number> = new Map();
/** What a row of this table is, which its filters, its pager and its group headings count in. */
const NOUN: RowNoun = {
  group: { one: "group", many: "groups" },
  line: { one: "row", many: "rows" },
  many: "priorities",
  one: "priority",
};
/** The priorities table's own words, which the table core reads and never invents: its rows'
 *  attributes, and the keys that walk them under ids of their own, beside the issue tables'
 *  `list-*` keys of the page's other tabs. It is its tab's one table, so `j` and `k` walk it
 *  from anywhere the focus is in no other table. It selects nothing, so it names no select key. */
const NAMES: DataTableNames = {
  groupAttribute: PRIORITY_GROUP_ATTRIBUTE,
  keymap: {
    next: { id: "priorities-next", keys: "j", label: "Next priority" },
    open: { id: "priorities-open", keys: "o", label: "Open priority" },
    openOnEnter: { id: "priorities-open-enter", keys: "Enter", label: "Open the focused priority" },
    previous: { id: "priorities-previous", keys: "k", label: "Previous priority" },
    scope: "project",
  },
  linkAttribute: PRIORITY_LINK_ATTRIBUTE,
  rowAttribute: PRIORITY_ROW_ATTRIBUTE,
};
/** The line under the table: the page sizes the issue tables offer, and its own test id. */
const PAGER: PagerOptions = {
  allRows: ALL_ROWS,
  pageSizes: PAGE_SIZES,
  testId: "priorities-table-pager",
};
/** The whole key the priorities table keeps its layout under: one table, one deployment, one
 *  stored layout, under the key the page has always written it to. */
const LAYOUT_KEY = "dispatch.project-table.priorities";
/** The address prefix of this table's own view, so the fault lists keep their own. */
const VIEW_PREFIX = "p";
/** This table's view in the address. A module-level constant, since `useTableAddress` memoizes
 *  the view it reads on its identity. */
const VIEW_ADDRESS = priorityTableGrammar(VIEW_PREFIX, PRIORITY_COLUMNS, PRIORITY_SORTING);
/** The priorities a table draws while it draws none. */
const NONE_DRAWN: readonly string[] = [];
/** The one text of a priority a row writes: its description. A title is written on the
 *  priority's own page, so a refused write of one is that page's, or the shell's line's. */
const ROW_TEXTS: readonly EditedText[] = ["description"];

/**
 * The priorities themselves: one row per priority in the one order, with the counts that say
 * what is happening under each. A reader who may write a priority adds one, writes its
 * description and moves it in the order here - by a drag, by the keys of its grip, or by its
 * Move up and Move down - and renames it on its own page, which its title links to; every reader
 * opens a row, which shows the whole of that priority's description. The work advancing a
 * priority is listed on that priority's own page, so this tab draws one table and the keys that
 * walk and open its rows (`j`, `k`, `o`, Enter) are this table's alone; it selects no row, so
 * `x` is none of its keys. The reader's own texts kept beside a priority's description
 * (`ChangedMeanwhile`) stand beside its row, or above the table while the view leaves the row
 * out.
 *
 * Its groups, in this order, each on a line of its own: Toolbar (search, filters, columns and New
 * priority), Kept texts (the reader's texts kept for rows the view leaves out,
 * `ChangedMeanwhile`) and Table (the rows, in their own box that scrolls sideways with its key
 * columns pinned at the left, the data-table exception of the Layout rule in `web/src/AGENTS.md`,
 * then the pager).
 */
export function PrioritiesTable({ rows }: { rows: readonly PriorityRow[] }): ReactNode {
  const { params, view, setFilters, setGrouping, setPagination, setSearch, setSorting } =
    useTableAddress(VIEW_ADDRESS);
  // On a desktop the title fills the box: it takes the width the other shown columns leave, so
  // the table fits the window and nothing scrolls sideways (`PRIORITY_LAYOUT`'s `fills`). A
  // phone draws the place and the title alone, whatever the reader shows, at their own widths
  // and taking the whole box (`useTableLayout`'s `phone`), with no resize edge (`resizable`), and
  // the title's cell names what the others hold (`PRIORITY_PHONE_HIDDEN`); what the reader shows
  // stays theirs, since a change under Columns writes the reader's own visibility, never this
  // one. The rule is the phone's, not the box's: a box as narrow as a phone's off a phone draws
  // the columns the reader shows, and their edges, and scrolls sideways inside itself.
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const stored = useTableLayout(LAYOUT_KEY, PRIORITY_LAYOUT, { phone });
  const visibility = useMemo(
    () => (phone ? { ...stored.visibility, ...PRIORITY_PHONE_HIDDEN } : stored.visibility),
    [phone, stored.visibility]
  );
  const layout = { ...stored, visibility };
  const { attachAbove, boxWidth } = layout;
  const [openId, setOpenId] = useState<string>();
  const [dragging, setDragging] = useState<string>();
  const [openFilter, setOpenFilter] = useState<string>();
  const section = useRef<HTMLElement>(null);
  const newPriority = useNewPriority({ opener: () => newPriorityActionIn(section.current) });
  const items = useMemo(() => buildPriorityItems(rows), [rows]);
  const order = useMemo(() => items.map((item) => item.priority.id), [items]);
  // A drag writes the place the reader can see. Under another sort, a grouping or a page of
  // rows that is not the whole order, where a row lands is not where it was dropped, so neither
  // the handle nor its Move up and Move down is drawn at all.
  const canReorder =
    view.grouping.length === 0 &&
    view.sorting.length === 1 &&
    view.sorting[0]?.id === "order" &&
    view.sorting[0]?.desc === false;

  const onDragEnd = useCallback(() => setDragging(undefined), []);
  const onOpen = useCallback(
    (item: PriorityItem) =>
      setOpenId((was) => (was === item.priority.id ? undefined : item.priority.id)),
    []
  );
  const model = useDataTable<PriorityItem>({
    rows: items,
    columns: PRIORITY_COLUMN_DEFS,
    getRowId: (item) => item.priority.id,
    layout,
    names: NAMES,
    resizable: !phone,
    state: {
      sorting: view.sorting,
      grouping: view.grouping,
      columnFilters: view.filters,
      globalFilter: view.search,
      pagination: { pageIndex: view.page, pageSize: view.pageSize },
    },
    onSortingChange: setSorting,
    onGroupingChange: setGrouping,
    onColumnFiltersChange: setFilters,
    onGlobalFilterChange: setSearch,
    onPaginationChange: setPagination,
    viewKey: params.toString(),
    search: {
      column: "title",
      filterFn: (row, _id, search: string) => matchesPrioritySearch(row.original, search),
    },
    groupOrder: {
      compare: (id, a, b) => compareHeadings(PRIORITY_COLUMNS_BY_ID, id, a, b),
      heading: (id, item) => headingOf(PRIORITY_COLUMNS_BY_ID, id, item),
    },
  });
  const { table } = model;
  // The priorities the table draws now: the rows of the page and view the reader is on, drawn or
  // scrolled away, and not those a filter, another page or a closed group leaves out. Each
  // drawn one's refused descriptions are the table's to settle with the reader
  // (`usePriorityWrites`); one it does not draw stays on the shell's line, with the reader's
  // text to copy, and so does every refused title.
  const drawnKey = model.displayRows
    .filter(({ row }) => !row.getIsGrouped())
    .map(({ row }) => row.original.priority.id)
    .join("\n");
  const drawn = useMemo(() => (drawnKey === "" ? NONE_DRAWN : drawnKey.split("\n")), [drawnKey]);
  const { canWrite, describe, keep, keeping, kept, keptMadeOn, patch } = usePriorityWrites(
    drawn,
    ROW_TEXTS
  );

  const move = useCallback(
    (item: PriorityItem, onto: string) => {
      const rank = rankMove(order, item.priority.id, onto);
      if (rank === undefined) return;
      patch.mutate({
        id: item.priority.id,
        input: { rank },
        label: `Move the priority “${item.priority.title}” in the order`,
      });
    },
    [order, patch.mutate]
  );
  const onDescribe = useCallback(
    (item: PriorityItem, description: string, from: string, on: string) =>
      describe(
        item.priority.id,
        description,
        from,
        on,
        textWriteLabel("description", item.priority.title, description)
      ),
    [describe]
  );
  const onMove = useCallback(
    (item: PriorityItem, by: -1 | 1) => {
      const onto = order[order.indexOf(item.priority.id) + by];
      if (onto !== undefined) move(item, onto);
    },
    [move, order]
  );
  // The press's own click focuses its button (`focusedPress`), which stands in the moved row, so
  // the focus goes with the row to its new place once the read after the write draws it there:
  // React draws a moved row by moving its node, and gives the focus back to the node it moved.
  const onPressMove = useCallback(
    (item: PriorityItem, by: -1 | 1) => {
      // A drop lands only on a drawn row, so the press takes its neighbour from the rows the
      // table draws: this page, after the search, the filters and the sort.
      const shown = table.getRowModel().rows;
      const place = shown.findIndex((row) => row.id === item.priority.id);
      const onto = place === -1 ? undefined : shown[place + by];
      if (onto !== undefined) move(item, onto.id);
    },
    [move, table]
  );
  const keptDescription = useCallback(
    (id: string, held: string) => kept(id, "description", held),
    [kept]
  );
  const keepDescription = useCallback(
    (id: string, texts: readonly string[]) => keep(id, "description", texts),
    [keep]
  );
  const descriptionMadeOn = useCallback(
    (id: string, text: string) => keptMadeOn(id, "description", text),
    [keptMadeOn]
  );
  // One object while nothing a row can do changes: every cell reads it
  // (`PriorityRowActionsContext`), and is drawn again when it changes.
  const actions = useMemo(
    () => ({
      canReorder,
      canWrite,
      compact: phone,
      dragging,
      kept: keptDescription,
      keptMadeOn: descriptionMadeOn,
      onDragEnd,
      onDragStart: setDragging,
      onDescribe,
      onKeep: keepDescription,
      onMove,
      onOpen,
      onPressMove,
      openId,
    }),
    [
      canReorder,
      canWrite,
      descriptionMadeOn,
      dragging,
      keepDescription,
      keptDescription,
      onDescribe,
      onDragEnd,
      onMove,
      onOpen,
      onPressMove,
      openId,
      phone,
    ]
  );
  // The reader's descriptions kept beside a priority the table no longer draws - one the other
  // person's change took out of the search, or onto another page - which no row shows, so they
  // are shown above the table, each as its editor would show it. One the reader uses there is
  // written over the description the page reads, which no editor stands over: they chose it. It
  // is made on what its own write was made on, as the page holds it, through each kept text the
  // click lets go (`usedOn`), and else on the description it goes over.
  const undrawn = keeping.flatMap(({ id }) => {
    const item = drawn.includes(id) ? undefined : items.find((one) => one.priority.id === id);
    if (item === undefined) return [];
    const mine = keptDescription(id, item.priority.description);
    return mine.length === 0 ? [] : [{ item, mine }];
  });
  const facets = useMemo(
    () =>
      openFilter === undefined
        ? EMPTY_FACETS
        : facetCounts(
            items,
            PRIORITY_COLUMNS_BY_ID,
            openFilter,
            view.filters,
            view.search,
            matchesPrioritySearch
          ),
    [items, openFilter, view.filters, view.search]
  );
  const visibleColumns = table.getVisibleLeafColumns().length;

  return (
    <section aria-label="Priorities" className="space-y-3" ref={section}>
      <div className="space-y-3" ref={attachAbove}>
        <TableToolbar
          actions={newPriority.action === undefined ? undefined : [newPriority.action]}
          layout={layout}
          phone={phone}
          searchLabel="Search priorities"
          table={table}
        />
        {/* What New priority opens stands under the bar, outside it. */}
        {newPriority.form}
        {undrawn.map(({ item, mine }) => (
          <ChangedMeanwhile
            key={item.priority.id}
            label={`Description of ${item.order}`}
            mine={mine}
            onKeepTheirs={() => keepDescription(item.priority.id, NOTHING_KEPT)}
            onUse={(text) => {
              const { description, id } = item.priority;
              const known = usedOn(text, mine, (one) => descriptionMadeOn(id, one));
              keepDescription(id, NOTHING_KEPT);
              // Nothing here reads whether it landed, and the promise never rejects
              // (`writeText` in ./priority-writes.ts).
              void onDescribe(item, text, description, known ?? description);
            }}
          />
        ))}
      </div>

      <PriorityRowActionsContext.Provider value={actions}>
        <DataTable
          empty="No priorities match these filters."
          filterCounts={facets}
          fitRows
          label="Priorities table"
          model={model}
          noun={NOUN}
          pager={PAGER}
          onOpenFilterChange={setOpenFilter}
          openFilter={openFilter}
          renderGroup={({ entry: { continued, row, shown }, index, measure }) => {
            const heading = String(row.groupingValue ?? "");
            const leaves = row.getLeafRows().filter((leaf) => !leaf.getIsGrouped()).length;
            const counted = `${leaves} ${leaves === 1 ? NOUN.one : NOUN.many}`;
            // What the reader can see under this heading, which a page boundary can make fewer
            // than the group holds: "1 of 2 priorities" rather than a count of rows not here.
            const count = (shown ?? leaves) === leaves ? counted : `${shown} of ${counted}`;
            return (
              <DataTableGroupRow
                columns={visibleColumns}
                expanded={row.getIsExpanded()}
                heading={
                  <>
                    {heading}
                    {continued ? (
                      <span className={`font-normal ${textMutedOnSurfaceMuted}`}>(continued)</span>
                    ) : null}
                    <span className={`font-normal ${textMutedOnSurfaceMuted}`}>{count}</span>
                  </>
                }
                index={index}
                label={`${row.getIsExpanded() ? "Collapse" : "Expand"} ${heading}, ${count}${continued ? ", continued" : ""}`}
                measure={measure}
                onToggle={row.getToggleExpandedHandler()}
                width={Math.max(180, boxWidth - 20)}
              />
            );
          }}
          renderRow={({ row, index, measure }) => (
            <TableBodyRow
              dragging={dragging}
              index={index}
              measure={measure}
              onDrop={(onto) => {
                const item = items.find((candidate) => candidate.priority.id === dragging);
                setDragging(undefined);
                if (item !== undefined) move(item, onto);
              }}
              label={`${row.original.order} ${row.original.priority.title}`}
              row={row}
            />
          )}
          scrollTestId="priorities-table-scroll"
          size="compact"
          // A phone draws `#` beside the one cell that holds the rest of the row, too narrow for
          // a filter's touch target beside its sort's.
          sortOnlyOnPhone="order"
        />
      </PriorityRowActionsContext.Provider>
    </section>
  );
}
