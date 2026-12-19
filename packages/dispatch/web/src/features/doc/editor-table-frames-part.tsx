import type { EditorTableFrame, ProseMirrorNode } from "@legion/proof-editor";
import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-marks";
import {
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useSyncExternalStore,
} from "react";

import { MarkdownTableFrames } from "../../components/MarkdownTableFrame";
import { readMarkdownTable, readTableColumns } from "../../components/markdown-table-cells";
import { type FramedTableCopy, withoutBlockIds } from "../../components/markdown-table-copy";
import type { MarkdownTableFrameHost } from "../../components/markdown-table-frame-host";
import { registerFramedTables } from "../../components/markdown-table-paint";
import { restingLineIn } from "../../components/markdown-table-resting-line";
import { OUTLINE_ROW } from "../../components/table-scroll-label";
import { registerBodyReferences } from "../refs/copy-references";
import { collectPictureAnchors } from "../refs/DispatchPicture";
import {
  citedReferences,
  loadedEngine,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "../refs/markdown-engine";
import { collectReferenceAnchors, linkifyDispatchRefs, WordedLinksMarked } from "../refs/RefLink";
import { anchorPortals } from "../refs/useRenderedMarkdown";
import { BLOCK_ID_ATTRIBUTE } from "./block-id";
import type { EditorFramesProps, Projection } from "./editor-table-frames";
import { framesStoreOf } from "./editor-table-store";

/**
 * The frames of a document editor's tables, a chunk of its own apart from the page's first load
 * and the table part (`useEditorTableFrames` loads it once the editor reports its first table):
 * the host of each table the editor reports, the rows a sort, a search or a filter shows, painted
 * as a post paints them, and their copy.
 */

/** The marks a post paints of the words its author wrote: the formatting a table's Markdown
 *  writes. A copied row carries none of the editor's own - an authorship, a comment, a
 *  suggestion, an ask - as it carries none of its decorations or the cursors of other people. */
const SHOWN_MARKS: Readonly<Record<string, true>> = {
  emphasis: true,
  inlineCode: true,
  link: true,
  strike_through: true,
  strong: true,
};

/** `node` with only the marks a post paints (`SHOWN_MARKS`), on it and on all it holds: `node`
 *  itself where it and all it holds carry no other mark. */
function withShownMarks(node: ProseMirrorNode): ProseMirrorNode {
  const marks = node.marks.filter((mark) => SHOWN_MARKS[mark.type.name] === true);
  if (node.isText) return marks.length === node.marks.length ? node : node.mark(marks);
  let same = marks.length === node.marks.length;
  const children: ProseMirrorNode[] = [];
  node.forEach((child) => {
    const shown = withShownMarks(child);
    if (shown !== child) same = false;
    children.push(shown);
  });
  return same ? node : node.type.create(node.attrs, children, marks);
}

/**
 * Draws the body rows `order` names of `table`, in that order, into the frame's projected body
 * and shows it: each a copy of its row as the engine's serializer paints a post's - its cells'
 * paragraphs with their links, their formatting and the alignment of their column, no block id
 * of the document and none of the editor's own marks - with its place among the body rows
 * (`TABLE_FRAME_MARKS.row`, which the copy reads). Then the post's reference pass, once over
 * the whole body: each reference the rows' own text cites is linked and readied for the portal
 * that draws its name.
 */
function projectRows(
  frame: EditorTableFrame,
  table: ProseMirrorNode,
  order: readonly number[],
  engine: MarkdownEngine
): Projection {
  const { projected } = frame;
  const document = projected.ownerDocument;
  const rows: HTMLElement[] = [];
  // The text the rows cite from, a line for each block: run together, the words at the end of
  // one cell and the start of the next would read as one.
  let words = "";
  for (const index of order) {
    const row = table.maybeChild(index + 1);
    if (row === null) continue;
    const drawn = engine.serializer.serializeNode(withShownMarks(row), { document });
    if (!(drawn instanceof HTMLElement)) continue;
    withoutBlockIds(drawn);
    drawn.setAttribute(TABLE_FRAME_MARKS.row, String(index));
    rows.push(drawn);
    words += `${row.textBetween(0, row.content.size, "\n", " ")}\n`;
  }
  projected.replaceChildren(...rows);
  projected.hidden = false;
  linkifyDispatchRefs(projected, { cited: citedReferences(words, undefined), facts: {} });
  return {
    pictures: collectPictureAnchors(projected),
    references: collectReferenceAnchors(projected),
    root: projected,
  };
}

/** One table's host, and the editor's table it was built from. */
interface Framed {
  readonly editorFrame: EditorTableFrame;
  readonly host: MarkdownTableFrameHost;
}

/**
 * The frames of one editor's tables, drawn from its store (`framesStoreOf`, by the key of its
 * hook): a host for each table the editor reports, the frame of each, and a portal into each
 * reference and picture of a frame's copied rows.
 */
export function EditorFrames({
  framesKey,
  row,
  stableBlockIds,
  stateKeyPrefix,
  takesEdits,
}: EditorFramesProps): ReactNode {
  const store = framesStoreOf(framesKey);
  const { projections, reports } = useSyncExternalStore(store.subscribe, store.read, store.read);
  const built = useRef(new Map<number, Framed>());
  /** The body rows each frozen table shows, in their order, by the table's `key`. */
  const orders = useRef(new Map<number, readonly number[]>());

  const show = useCallback(
    (frame: EditorTableFrame, table: ProseMirrorNode, order: readonly number[] | null): void => {
      const forget = () =>
        store.change((state) => {
          if (!state.projections.has(frame.key)) return state;
          const projections = new Map(state.projections);
          projections.delete(frame.key);
          return { ...state, projections };
        });
      if (order === null) {
        orders.current.delete(frame.key);
        frame.projected.replaceChildren();
        frame.projected.hidden = true;
        forget();
        return;
      }
      orders.current.set(frame.key, order);
      const draw = (engine: MarkdownEngine) => {
        const projection = projectRows(frame, table, order, engine);
        store.change((state) => ({
          ...state,
          projections: new Map(state.projections).set(frame.key, projection),
        }));
      };
      const engine = loadedEngine();
      if (engine !== undefined) {
        draw(engine);
        return;
      }
      // The rows are painted as a post's are, by the engine, which loads apart from the editor:
      // the rows show once it has, unless another order took this one's place meanwhile.
      frame.projected.replaceChildren();
      frame.projected.hidden = false;
      forget();
      void warmMarkdownRenderer().then(() => {
        const loaded = loadedEngine();
        if (loaded !== undefined && orders.current.get(frame.key) === order) draw(loaded);
      });
    },
    [store]
  );

  /**
   * This editor's tables, for a copy whose selection covers a table frozen here, whole or in
   * part: each with the rows that show, in their order (`copyFramedTables`: the header and the
   * shown rows, no word of the frame). None for a selection that covers no frozen table, which is
   * ProseMirror's to copy, as the document holds it. The page's one copy handler for framed tables
   * reads it at each copy (`registerFramedTables`), with every post's, so a selection over tables
   * of both kinds - or from inside a frame's copied rows, which ProseMirror never sees (the table
   * view's `stopEvent`) - is written once, in the capture phase.
   */
  const readShownTables = useCallback((): readonly FramedTableCopy[] => {
    const frozen = orders.current;
    const tables = [...store.read().reports.values()].flat();
    const selection = tables[0]?.frame.ownerDocument.getSelection();
    const range =
      selection === null || selection === undefined || selection.rangeCount === 0
        ? undefined
        : selection.getRangeAt(0);
    const coversFrozen =
      range !== undefined &&
      !range.collapsed &&
      tables.some(({ frame, key }) => frozen.has(key) && range.intersectsNode(frame));
    return coversFrozen
      ? tables.map((editorFrame) => ({
          frame: editorFrame.frame,
          order: frozen.get(editorFrame.key) ?? null,
          readNode: () => withShownMarks(editorFrame.node),
        }))
      : [];
  }, [store]);

  useLayoutEffect(
    () => registerFramedTables(store, readShownTables, loadedEngine),
    [readShownTables, store]
  );

  const framed = useMemo(() => {
    const kept = new Map<number, Framed>();
    const all: Framed[] = [];
    for (const tables of reports.values()) {
      // The place of the next table inside `row`'s block among that block's tables, in the order
      // of the document, as the row's reading counts them.
      let inRow = 0;
      tables.forEach((editorFrame, ordinal) => {
        const { blockId, key, node, revision } = editorFrame;
        let stateKey = `${stateKeyPrefix}:#${ordinal}`;
        // A block of the editor carries its id on the element it draws (`BLOCK_ID_ATTRIBUTE`).
        if (
          row !== undefined &&
          editorFrame.frame.closest(`[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(row.blockId)}"]`) !== null
        ) {
          stateKey = `${row.tableKey}:${inRow}`;
          inRow += 1;
        } else if (stableBlockIds && blockId !== null) {
          stateKey = `${stateKeyPrefix}:${blockId}`;
        }
        const headers = editorFrame.headers;
        const before = built.current.get(key);
        // A host is the table as it stood at its report: the frame reads it again only once
        // something it reads moved, as a post's frame does at a repaint.
        const same =
          before !== undefined &&
          before.host.stateKey === stateKey &&
          before.host.takesEdits === takesEdits &&
          before.host.revision === revision &&
          before.host.headers.length === headers.length &&
          before.host.headers.every((slot, index) => slot === headers[index]);
        let one = before;
        if (!same || one === undefined) {
          one = {
            editorFrame,
            host: {
              bar: editorFrame.bar,
              colgroup: editorFrame.colgroup,
              columns: readTableColumns(node),
              frame: editorFrame.frame,
              headers,
              id: `editor-table-${key}`,
              // Read as the frame draws: the issue page moves the document's editor into the row
              // a reader edits in, and out of it again, with no report of the editor's.
              get ownsScrollStop() {
                return editorFrame.frame.closest(OUTLINE_ROW) === null;
              },
              readTable: () => readMarkdownTable(node),
              revision,
              restingLine: restingLineIn(editorFrame.bar) !== null,
              rowCount: Math.max(node.childCount - 1, 0),
              scrollBox: editorFrame.scrollBox,
              // The table is frozen while it shows an order, and takes edits again with none.
              showRows: (order) => {
                show(editorFrame, node, order);
                editorFrame.setActive(order !== null);
              },
              stateKey,
              table: editorFrame.table,
              takesEdits,
            },
          };
        }
        kept.set(key, one);
        all.push(one);
      });
    }
    built.current = kept;
    return all;
  }, [reports, row, show, stableBlockIds, stateKeyPrefix, takesEdits]);
  const hosts = useMemo(() => framed.map(({ host }) => host), [framed]);

  // Each reference in the copied rows goes to the page's copy handler, as a post's does, for a
  // copy inside one cell, which the browser writes.
  useLayoutEffect(() => {
    const unregister = [...projections.values()].flatMap(({ references, root }) =>
      references.length === 0 ? [] : [registerBodyReferences(root, references)]
    );
    return () => {
      for (const off of unregister) off();
    };
  }, [projections]);

  return (
    <>
      {hosts.length === 0 ? null : <MarkdownTableFrames hosts={hosts} />}
      {/* The editor's own rows draw a worded link to an issue as its words alone, so the rows a
          sort or a filter shows draw it so too: a column such a link sets keeps its width. */}
      <WordedLinksMarked.Provider value={false}>
        {[...projections].flatMap(([tableKey, { pictures, references }]) =>
          // Each portal keyed by its table and its anchor, apart from every other table's.
          anchorPortals(
            references.map((anchor) => ({ ...anchor, key: `${tableKey}:${anchor.key}` })),
            pictures.map((anchor) => ({ ...anchor, key: `${tableKey}:${anchor.key}` })),
            "block"
          )
        )}
      </WordedLinksMarked.Provider>
    </>
  );
}
