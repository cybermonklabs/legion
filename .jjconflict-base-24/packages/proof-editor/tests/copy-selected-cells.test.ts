import { expect, spyOn, test } from "bun:test";
import type { Node as ProseMirrorNode, ResolvedPos, Slice } from "@milkdown/kit/prose/model";
import { CellSelection, cellAround, fixTables, tableEditingKey } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import type * as Y from "yjs";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
import { type Clipboard, pasteHtml, placeCaret, withDomGlobals } from "./paste";

interface ShortRowTable {
  name: string;
  markdown: string;
  drawn: { unrepaired: number[]; repaired: number[] };
}

const T2: ShortRowTable = {
  drawn: { repaired: [2, 2, 2], unrepaired: [2, 1, 2] },
  markdown: "| h1 | h2 |\n| --- | --- |\n| x |\n| a | b |\n",
  name: "T2",
};

const T3: ShortRowTable = {
  drawn: { repaired: [2, 2, 2, 2], unrepaired: [2, 2, 1, 2] },
  markdown: "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| c | d |\n",
  name: "T3",
};

const SECOND_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";

const PARAGRAPH = "After the tables.";

interface Drag {
  table: ShortRowTable;
  from: string;
  to: string;
  copies: string[][];
}

const DRAGS: Drag[] = [
  {
    copies: [["table_header:h2"], ["table_cell:"], ["table_cell:b"]],
    from: "h2",
    table: T2,
    to: "b",
  },
  {
    copies: [
      ["table_cell:x", "table_cell:"],
      ["table_cell:a", "table_cell:b"],
    ],
    from: "x",
    table: T2,
    to: "b",
  },
  {
    copies: [["table_cell:b"], ["table_cell:"], ["table_cell:d"]],
    from: "b",
    table: T3,
    to: "d",
  },
  {
    copies: [
      ["table_cell:a", "table_cell:b"],
      ["table_cell:x", "table_cell:"],
      ["table_cell:c", "table_cell:d"],
    ],
    from: "a",
    table: T3,
    to: "d",
  },
];

interface Target {
  name: string;
  inTheCopiedTable: boolean;
  caret(doc: ProseMirrorNode): number;
}

const TARGETS: Target[] = [
  {
    caret: (doc) => endOfText(doc, "a"),
    inTheCopiedTable: true,
    name: "with the caret in a of the same table",
  },
  {
    caret: (doc) => endOfText(doc, "1"),
    inTheCopiedTable: false,
    name: "with the caret in 1 of the second table",
  },
  {
    caret: (doc) => endOfText(doc, PARAGRAPH),
    inTheCopiedTable: false,
    name: "with the caret at the end of the paragraph after both tables",
  },
];

const DOM_GLOBALS = ["HTMLElement", "CSSStyleRule"] as const;

const EDITING = { access: "edit", blockSchema: serverBlockSchema } as const;

type NodeJson = {
  type: string;
  attrs?: Record<string, unknown>;
  content?: NodeJson[];
  marks?: unknown[];
  text?: string;
};

function withoutBlockIds(node: NodeJson): NodeJson {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

function textOf(node: NodeJson): string {
  return node.text ?? (node.content ?? []).map(textOf).join("");
}

function cellsAndText({ editor, yjsDocument }: Blocks) {
  const read = (blocks: NodeJson[]) =>
    blocks.map((block) =>
      block.type === "table"
        ? (block.content ?? []).map((row) =>
            (row.content ?? []).map((cell) => `${cell.type}:${textOf(cell)}`)
          )
        : `${block.type}:${textOf(block)}`
    );
  return { editor: read(editor), yjsDocument: read(yjsDocument) };
}

interface Blocks {
  editor: NodeJson[];
  yjsDocument: NodeJson[];
}

function blocksHeld(view: EditorView, ydoc: Y.Doc): Blocks {
  const blocksOf = (doc: ProseMirrorNode) =>
    withoutBlockIds(doc.toJSON() as NodeJson).content ?? [];
  const tree = yXmlFragmentToProseMirrorRootNode(
    ydoc.getXmlFragment("prosemirror"),
    view.state.schema
  );
  return { editor: blocksOf(view.state.doc), yjsDocument: blocksOf(tree) };
}

function cellsPerRow(doc: ProseMirrorNode): number[] {
  const table = doc.firstChild;
  if (table?.type.spec.tableRole !== "table") throw new Error("the document opens with no table");
  const counts: number[] = [];
  table.forEach((row) => {
    counts.push(row.childCount);
  });
  return counts;
}

function endOfText(doc: ProseMirrorNode, text: string): number {
  const ends: number[] = [];
  doc.descendants((node, pos) => {
    if (node.isText && node.text === text) ends.push(pos + text.length);
    return true;
  });
  if (ends.length !== 1) {
    throw new Error(`the document holds ${ends.length} text nodes reading ${JSON.stringify(text)}`);
  }
  return ends[0];
}

function cellHolding(doc: ProseMirrorNode, text: string): ResolvedPos {
  const $cell = cellAround(doc.resolve(endOfText(doc, text)));
  if ($cell === null) throw new Error(`"${text}" stands in no cell`);
  return $cell;
}

function dragAcross(view: EditorView, from: string, to: string): void {
  const $anchor = cellHolding(view.state.doc, from);
  view.dispatch(
    view.state.tr
      .setSelection(new CellSelection($anchor, cellHolding(view.state.doc, to)))
      .setMeta(tableEditingKey, $anchor.pos)
  );
  view.dispatch(view.state.tr.setMeta(tableEditingKey, -1));
}

function cellsOf(slice: Slice): string[][] {
  const rows: string[][] = [];
  slice.content.forEach((row) => {
    rows.push(row.children.map((cell) => `${cell.type.name}:${cell.textContent}`));
  });
  return rows;
}

interface Copied {
  cells: string[][];
  clipboard: Required<Clipboard>;
}

function copySelection(view: EditorView): Copied {
  const content = spyOn(CellSelection.prototype, "content");
  try {
    const clipboardData = new window.DataTransfer();
    view.dom.dispatchEvent(
      new window.ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData })
    );
    const taken = content.mock.results.map((result) => result.value as Slice);
    if (taken.length !== 1) {
      throw new Error(`the copy took the cell selection's slice ${taken.length} times, not once`);
    }
    const [slice] = taken;
    return {
      cells: cellsOf(slice),
      clipboard: {
        html: clipboardData.getData("text/html"),
        text: clipboardData.getData("text/plain"),
      },
    };
  } finally {
    content.mockRestore();
  }
}

interface Run {
  copied: Copied;
  writtenByTheDragAndTheCopy: number;
  beforeThePaste: Blocks;
  afterThePaste: Blocks;
}

async function copyAndPaste(drag: Drag, target: Target, repaired: boolean): Promise<Run> {
  let run: Run | undefined;
  await withMarksEditor(
    "",
    ({ handle, view, ydoc }) => {
      handle.setMarkdown(`${drag.table.markdown}\n${SECOND_TABLE}\n${PARAGRAPH}\n`);
      expect(
        cellsPerRow(view.state.doc),
        "the load did not leave the table's short row as written"
      ).toEqual(drag.table.drawn.unrepaired);
      if (repaired) {
        const repair = fixTables(view.state);
        if (repair === undefined) throw new Error("fixTables found nothing to repair");
        view.dispatch(repair);
        expect(cellsPerRow(view.state.doc), "fixTables left the short row short").toEqual(
          drag.table.drawn.repaired
        );
      }
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });

      dragAcross(view, drag.from, drag.to);
      const copied = withDomGlobals(DOM_GLOBALS, () => copySelection(view));
      const writtenByTheDragAndTheCopy = updates;

      placeCaret(view, target.caret(view.state.doc));
      const beforeThePaste = blocksHeld(view, ydoc);
      withDomGlobals(DOM_GLOBALS, () =>
        pasteHtml(view, copied.clipboard.html, copied.clipboard.text)
      );
      run = {
        afterThePaste: blocksHeld(view, ydoc),
        beforeThePaste,
        copied,
        writtenByTheDragAndTheCopy,
      };
    },
    EDITING
  );
  if (run === undefined) throw new Error("the editor never ran the copy and paste");
  return run;
}

function whatThePasteWrote(target: Target, { afterThePaste }: Run): Blocks {
  const written = (blocks: NodeJson[]) => (target.inTheCopiedTable ? blocks : blocks.slice(1));
  return {
    editor: written(afterThePaste.editor),
    yjsDocument: written(afterThePaste.yjsDocument),
  };
}

for (const drag of DRAGS) {
  const { copies, from, table, to } = drag;
  const dragName = `${table.name}, a drag from ${from} to ${to}`;
  const selectedTexts = new Set(copies.flat().map((cell) => cell.slice(cell.indexOf(":") + 1)));
  const unselectedHeaders = ["h1", "h2"].filter((header) => !selectedTexts.has(header));

  test(`${dragName}: the copy carries the selected cells alone, as the repaired table's copy does, and writes nothing`, async () => {
    const unrepaired = await copyAndPaste(drag, TARGETS[0], false);
    const repaired = await copyAndPaste(drag, TARGETS[0], true);
    expect(repaired.copied.cells, "the repaired table's copy carries other cells").toEqual(copies);
    expect(
      {
        cells: unrepaired.copied.cells,
        text: unrepaired.copied.clipboard.text,
        writtenByTheDragAndTheCopy: unrepaired.writtenByTheDragAndTheCopy,
      },
      "the copy of the table held with its short row carried a cell the drag did not select, or otherwise than the repaired table's copy, or the drag or the copy wrote to the Yjs document"
    ).toEqual({
      cells: copies,
      text: repaired.copied.clipboard.text,
      writtenByTheDragAndTheCopy: 0,
    });
    for (const header of unselectedHeaders) {
      expect(
        unrepaired.copied.clipboard.text,
        `the clipboard text holds ${header}, which the drag did not select`
      ).not.toContain(header);
      expect(
        unrepaired.copied.clipboard.html,
        `the clipboard HTML holds ${header}, which the drag did not select`
      ).not.toContain(`>${header}<`);
    }
  });

  for (const target of TARGETS) {
    test(`${dragName}: its paste ${target.name} writes what the repaired table's paste writes, in the editor and in the Yjs document`, async () => {
      const unrepaired = await copyAndPaste(drag, target, false);
      const repaired = await copyAndPaste(drag, target, true);
      const written = whatThePasteWrote(target, unrepaired);
      const writtenRepaired = whatThePasteWrote(target, repaired);
      const otherwise =
        "the paste of the copy from the table held with its short row wrote otherwise than the same paste from the table repaired, in the editor or in the Yjs document";
      expect(cellsAndText(written), otherwise).toEqual(cellsAndText(writtenRepaired));
      expect(written, otherwise).toEqual(writtenRepaired);
      if (!target.inTheCopiedTable) {
        const { afterThePaste: after, beforeThePaste: before } = unrepaired;
        expect(
          { editor: after.editor[0], yjsDocument: after.yjsDocument[0] },
          "a paste outside the copied table, the document's first block, changed it"
        ).toEqual({ editor: before.editor[0], yjsDocument: before.yjsDocument[0] });
      }
    });
  }
}
