import type { TableFrameHost, TableFramePress } from "@legion/proof-editor/table-frame-dom";
import { beginColumnDrag } from "../../components/markdown-table-resize";
import {
  type MarkdownTableView,
  type MarkdownTableViews,
  tableViewActive,
} from "../../components/markdown-table-state";
import { tableColumnKey, tableColumnKeys } from "./markdown-table-cells";

export function needsTableControls(frame: TableFrameHost, view: MarkdownTableView): boolean {
  return (
    view.open ||
    tableViewActive(view) ||
    view.page !== null ||
    view.widths.size > 0 ||
    view.columnsOpen ||
    frame.node.childCount > frame.pageSize + 1
  );
}

export function tablePress(
  views: MarkdownTableViews,
  keyOf: (frame: TableFrameHost) => string | undefined,
  stable: boolean
) {
  const focusSearch = new WeakSet<TableFrameHost>();
  return {
    takeSearchFocus: (frame: TableFrameHost): boolean => focusSearch.delete(frame),
    onPress(frame: TableFrameHost, press: TableFramePress): void {
      const stateKey = keyOf(frame);
      if (stateKey === undefined) return;
      switch (press.kind) {
        case "all-rows":
          views.update(stateKey, (view) =>
            view.allRows ? view : { ...view, allRows: true, page: null }
          );
          return;
        case "columns":
          views.update(stateKey, (view) =>
            view.columnsOpen ? view : { ...view, columnsOpen: true }
          );
          return;
        case "resize":
          beginColumnDrag(
            frame,
            press.column,
            press.event,
            views,
            stateKey,
            tableColumnKeys(frame.node, stable)
          );
          return;
        case "search":
          focusSearch.add(frame);
          views.update(stateKey, (view) => ({ ...view, open: true }));
          return;
        case "sort": {
          const cell = frame.node.firstChild?.maybeChild(press.column);
          if (cell == null) return;
          const column = tableColumnKey(cell, press.column, stable);
          views.update(stateKey, (view) => {
            const before = view.sort;
            const sort =
              before?.column !== column
                ? { column, descending: false }
                : before.descending
                  ? null
                  : { column, descending: true };
            return { ...view, sort };
          });
          return;
        }
        default:
          throw new Error(`Unknown table press: ${String(press satisfies never)}`);
      }
    },
  };
}
