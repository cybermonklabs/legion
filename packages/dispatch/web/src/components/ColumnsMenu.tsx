import type { Column, Table } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { checkboxAccent, surfaceMutedHoverBg } from "../theme/classes";
import { focusVisibleRing, textMutedOnSurface } from "../theme/shell-classes";
import { CONTROL, type ControlSize } from "./control-names";
import { focusedPress } from "./held-press";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";
import { reorder, type TableLayoutModel } from "./table-layout";

export interface ColumnsMenuProps<TData> {
  /** How the trigger is drawn (`PanelTriggerAppearance`): in the control bar's look where the bar
   *  draws the menu, quiet. A menu outside any bar is given none and keeps `PanelTrigger`'s own
   *  look. */
  readonly appearance?: PanelTriggerAppearance;
  /** The table whose columns the menu shows, hides, moves and sizes. */
  readonly table: Table<TData>;
  /** The table's layout (`useTableLayout`): the order a Move saves, and the widths the reader
   *  set, which say when a width item is held and when Default width is. */
  readonly layout: TableLayoutModel;
  readonly size?: ControlSize;
}

/** How far one press of Narrower or Wider moves a column's edge: 24 px, the margin's step, which
 *  each press writes as a 24 px drag of the edge would (`steppedWidth`). */
const COLUMN_WIDTH_STEP = 24;

/** The width a drag of `column`'s edge by `by` px saves. TanStack's resize handler (8.21.3,
 *  `ColumnSizing.ts`'s `updateOffset`) starts from the width the column is drawn at and writes
 *  the moved width rounded to the hundredth, never below 0 and with no clamp to the column's
 *  minimum, so a column dragged under its minimum is saved there and drawn at the minimum. */
function steppedWidth<TData>(column: Column<TData, unknown>, by: number): number {
  return Math.round(Math.max(column.getSize() + by, 0) * 100) / 100;
}

/**
 * The order a press of Move left (`way` -1) or Move right (1) of column `id` saves: the order a
 * drop of a header onto another saves for the same move of the drawn columns, so the press and
 * the drag make one write. `order` is what a drop rewrites, every leaf id in the table's order,
 * hidden ones included (`DataTable`'s `columnOrder`), and `visible` the columns a drop may land
 * on, drawn and unpinned, in the order they are drawn: a drop on a pinned header writes nothing.
 *
 * Move left is the drop of the column onto the one drawn before it. Move right is its drop onto
 * the one drawn after its neighbour, or, where the neighbour is the last drawn, the neighbour's
 * drop onto it, which only a neighbour whose header drags can make. Undefined where no drop makes
 * the move, and the press is held: the first column a drop reaches moves no further left, the
 * last no further right, and neither does one before a last column whose header does not drag.
 */
function movedOrder<TData>(
  order: readonly string[],
  visible: readonly Column<TData, unknown>[],
  id: string,
  way: -1 | 1
): string[] | undefined {
  const at = visible.findIndex((column) => column.id === id);
  if (at === -1) return undefined;
  if (way === -1) {
    const onto = visible[at - 1];
    return onto === undefined ? undefined : reorder(order, id, onto.id);
  }
  const next = visible[at + 1];
  if (next === undefined) return undefined;
  const past = visible[at + 2];
  if (past !== undefined) return reorder(order, id, past.id);
  return next.getCanSort() ? reorder(order, next.id, id) : undefined;
}

/** The picture each kind of item draws, on a 16 px grid. */
const GLYPHS = {
  left: "M13 8H3M7 4 3 8l4 4",
  right: "M3 8h10M9 4l4 4-4 4",
  narrower: "M8 3v10M1 8h4M3 6l2 2-2 2M15 8h-4M13 6l-2 2 2 2",
  wider: "M8 3v10M5 8H1M3 6 1 8l2 2M11 8h4M13 6l2 2-2 2",
  reset: "M3.5 5.5A5 5 0 1 1 3 9M3 2.5v3h3",
} as const;

/** One item of a column's controls: a 24 px button, at every width and font, that says what it
 *  does by its picture and its accessible name. Its press focuses it first (`focusedPress`), so
 *  the focus stays on it where the browser's pointer press gives it none, and the panel stays
 *  open; held, it does nothing and keeps the focus. */
function Item({
  glyph,
  held,
  label,
  press,
}: {
  glyph: keyof typeof GLYPHS;
  held: boolean;
  label: string;
  press: () => void;
}): ReactNode {
  return (
    <button
      aria-label={label}
      className={`inline-flex size-[24px] shrink-0 items-center justify-center rounded refused:cursor-default refused:opacity-40 ${surfaceMutedHoverBg} ${textMutedOnSurface} ${focusVisibleRing}`}
      type="button"
      {...focusedPress(held, press)}
    >
      <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
        <path
          d={GLYPHS[glyph]}
          stroke="currentColor"
          strokeLinecap="round"
          strokeLinejoin="round"
          strokeWidth="1.5"
        />
      </svg>
    </button>
  );
}

/**
 * One column's entry: nothing for a column the reader may not hide whose header neither drags
 * nor draws an edge. Its groups, in this order: Label (the show and hide tick box where the
 * reader may hide the column, and the column's name) and Controls (Move left and Move right for
 * a drawn column whose header drags - drawn, unpinned and sortable, `DataTable`'s drag source -
 * then Narrower, Wider and Default width for a drawn column whose edge is drawn, pinned ones
 * included). Where the panel is too narrow for both, Controls wraps under Label.
 */
function ColumnEntry<TData>({
  column,
  layout,
  order,
  table,
  visible,
}: {
  column: Column<TData, unknown>;
  layout: TableLayoutModel;
  order: readonly string[];
  table: Table<TData>;
  visible: readonly Column<TData, unknown>[];
}): ReactNode {
  const { id } = column;
  const drawn = column.getIsVisible();
  const moves = drawn && column.getIsPinned() !== "left" && column.getCanSort();
  const sizes = drawn && column.getCanResize();
  if (!column.getCanHide() && !moves && !sizes) return null;
  // The name its definition gives a header that draws no words (`ColumnMeta.name`), else its
  // header's words.
  const name = column.columnDef.meta?.name ?? String(column.columnDef.header);
  const left = moves ? movedOrder(order, visible, id, -1) : undefined;
  const right = moves ? movedOrder(order, visible, id, 1) : undefined;
  const saved = layout.sizing[id];
  const narrower = steppedWidth(column, -COLUMN_WIDTH_STEP);
  const wider = steppedWidth(column, COLUMN_WIDTH_STEP);
  return (
    <div className="flex flex-wrap items-center gap-x-1 gap-y-0.5">
      {column.getCanHide() ? (
        <label
          className={`flex min-w-0 flex-1 items-center gap-2 rounded px-2 py-1 ${surfaceMutedHoverBg}`}
        >
          <input
            checked={drawn}
            className={checkboxAccent}
            onChange={column.getToggleVisibilityHandler()}
            type="checkbox"
          />
          {name}
        </label>
      ) : (
        <span className="min-w-0 flex-1 px-2 py-1">{name}</span>
      )}
      {moves || sizes ? (
        <div className="flex shrink-0 gap-1 px-1">
          {moves ? (
            <>
              <Item
                glyph="left"
                held={left === undefined}
                label={`Move ${name} left`}
                press={() => {
                  if (left !== undefined) layout.setOrder(left);
                }}
              />
              <Item
                glyph="right"
                held={right === undefined}
                label={`Move ${name} right`}
                press={() => {
                  if (right !== undefined) layout.setOrder(right);
                }}
              />
            </>
          ) : null}
          {/* Each width goes through the table, as the edge's drag writes it: to the reader's
              own widths, which the layout saves (`onColumnSizingChange`). */}
          {sizes ? (
            <>
              <Item
                glyph="narrower"
                held={narrower === saved}
                label={`Make ${name} narrower`}
                press={() => table.setColumnSizing((old) => ({ ...old, [id]: narrower }))}
              />
              <Item
                glyph="wider"
                held={wider === saved}
                label={`Make ${name} wider`}
                press={() => table.setColumnSizing((old) => ({ ...old, [id]: wider }))}
              />
              <Item
                glyph="reset"
                held={saved === undefined}
                label={`${name} default width`}
                press={() => column.resetSize()}
              />
            </>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

/**
 * The one columns menu: a trigger and the panel that says which of a table's columns are shown,
 * and moves and sizes each of them by presses alone, the way a drag of its header or of its edge
 * does (WCAG 2.2, 2.5.7). It is drawn in the page's control row (`ControlRow`), beside the View
 * menu and, on the project List, the Filters trigger, and keeps its own open state.
 *
 * The panel lists the table's leaf columns in the order the table defines them, whatever order
 * the reader moved them into, so an entry stays where it is under the pointer and the focus
 * while its column moves: one entry each (`ColumnEntry`). Each item makes the write of the drag
 * it stands for, and nothing else - no sort, filter or visibility - and the panel stays open:
 *
 * - Move left and Move right save, through `layout.setOrder`, the order a drop of a header onto
 *   another saves for the same move (`movedOrder`, `reorder`), held where no drop makes it;
 * - Narrower and Wider write, through `table.setColumnSizing`, the width a 24 px drag of the
 *   column's edge writes (`steppedWidth`), each held only where that width is the one the reader
 *   saved, the one case a 24 px drag would change nothing either;
 * - Default width is the edge's double click (`column.resetSize()`), held while the reader has
 *   set no width.
 */
export function ColumnsMenu<TData>({
  appearance,
  layout,
  size,
  table,
}: ColumnsMenuProps<TData>): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <PanelTrigger
      align="right"
      appearance={appearance}
      control={CONTROL.columnsMenu}
      label="Columns"
      onOpenChange={setOpen}
      open={open}
      size={size}
    >
      {() => {
        const order = table.getAllLeafColumns().map((column) => column.id);
        const visible = table
          .getVisibleLeafColumns()
          .filter((column) => column.getIsPinned() !== "left");
        return table
          .getAllFlatColumns()
          .filter((column) => column.columns.length === 0)
          .map((column) => (
            <ColumnEntry
              column={column}
              key={column.id}
              layout={layout}
              order={order}
              table={table}
              visible={visible}
            />
          ));
      }}
    </PanelTrigger>
  );
}
