import { schemaCtx } from "@milkdown/kit/core";
import { Clock, Container, Ctx } from "@milkdown/kit/ctx";
import type { Node } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { TableMap } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { runTableAction, runTableInsert, type TableItem } from "../src/table-commands";
import { endOfParagraph } from "./two-editors";

export const MARKED_CELL =
  '<span data-proof="comment" data-id="comment-a1">A1</span> <span data-dispatch="ask" data-id="ask-a1" data-by="user:alice">Q1</span>';
export const TABLE_DOCUMENT = `Peer\n\n| H1 | H2 | H3 |\n| --- | :---: | ---: |\n| ${MARKED_CELL} | A2 | A3 |\n| B1 | B2 | B3 |\n| C1 | C2 | C3 |`;

export function tableContext(view: EditorView): Ctx {
  return new Ctx(new Container(), new Clock()).inject(schemaCtx, view.state.schema);
}

export function documentTable(doc: Node): Node {
  const table = doc.child(1);
  if (table.type.name !== "table") throw new Error("expected a table after the peer paragraph");
  return table;
}

export function placeInCell(view: EditorView, row: number, column: number): void {
  const { doc, tr } = view.state;
  const table = documentTable(doc);
  const map = TableMap.get(table);
  const cell = map.map[row * map.width + column];
  const at = doc.child(0).nodeSize + 1 + cell + 2;
  view.dispatch(tr.setSelection(TextSelection.create(doc, at)));
}

interface TableAction {
  name: "insert" | TableItem;
  markdown: string;
  prepare?(view: EditorView): void;
  place(view: EditorView): void;
  run(view: EditorView): boolean;
  caret: readonly [row: number, column: number];
}

function action(
  name: TableItem,
  row: number,
  column: number,
  caret: TableAction["caret"]
): TableAction {
  return {
    name,
    markdown: TABLE_DOCUMENT,
    place: (view) => placeInCell(view, row, column),
    run: (view) => runTableAction(view, tableContext(view), name),
    caret,
  };
}

export const TABLE_ACTIONS: readonly TableAction[] = [
  {
    name: "insert",
    markdown: "Peer\n\nPlaceholder",
    prepare(view) {
      const at = endOfParagraph(view.state.doc, 1);
      view.dispatch(
        view.state.tr.delete(at - "Placeholder".length, at).setMeta("addToHistory", false)
      );
    },
    place(view) {
      const { doc, tr } = view.state;
      view.dispatch(tr.setSelection(TextSelection.create(doc, endOfParagraph(doc, 1))));
    },
    run: (view) => runTableInsert(view, tableContext(view)),
    caret: [0, 0],
  },
  action("add-row-above", 2, 1, [2, 1]),
  action("add-row-below", 2, 1, [3, 1]),
  action("add-column-left", 2, 1, [2, 1]),
  action("add-column-right", 2, 1, [2, 2]),
  action("delete-row", 3, 1, [2, 1]),
  action("delete-column", 2, 2, [2, 1]),
];
