import type { EditorTableFrame, ProseMirrorNode, TableFrameOptions } from "@legion/proof-editor";
import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-dom";
import {
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { MarkdownTableFrames } from "../../components/MarkdownTableFrame";
import { readMarkdownTable, readTableColumns } from "../../components/markdown-table-cells";
import { type FramedTableCopy, withoutBlockIds } from "../../components/markdown-table-copy";
import type { MarkdownTableFrameHost } from "../../components/markdown-table-frame-host";
import { drawRestingLine, restingLineIn } from "../../components/markdown-table-resting-line";
import { OUTLINE_ROW } from "../../components/table-scroll-label";
import { registerBodyReferences } from "../refs/copy-references";
import { collectPictureAnchors, type PictureAnchor } from "../refs/DispatchPicture";
import {
  citedReferences,
  loadedEngine,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "../refs/markdown-engine";
import {
  collectReferenceAnchors,
  linkifyDispatchRefs,
  type ReferenceAnchor,
  WordedLinksMarked,
} from "../refs/RefLink";
import { anchorPortals, registerFramedTables } from "../refs/useRenderedMarkdown";
import { BLOCK_ID_ATTRIBUTE } from "./block-id";
import type { EditorOptions } from "./editor";

/**
 * The frame of each table a document editor draws: the editor's tables (`@legion/proof-editor`'s
 * `EditorTableFrame`, from its `tableFrame` option) handed to the frame Dispatch draws its
 * controls with (`components/MarkdownTableFrame.tsx`), each as the host the frame takes
 * (`MarkdownTableFrameHost`). While a sort, a search or a filter is on, the editor hides the
 * table's own rows, which take edits, and the host draws the rows that show into the frame's
 * second body, as copies painted the way a post paints a table; a copy of the table then writes
 * what shows.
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

/** The references and pictures the reference pass found in a frame's copied rows, which the
 *  frames' portals draw into: what `useRenderedMarkdown` finds in a painted post. */
interface Projection {
  readonly root: HTMLElement;
  readonly references: readonly ReferenceAnchor[];
  readonly pictures: readonly PictureAnchor[];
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

/** What one editor's frames are drawn from: the tables each build of the editor reports, by the
 *  build, and what the reference pass found in each frame's copied rows, by the table's `key`. */
interface FramesState {
  readonly reports: ReadonlyMap<object, readonly EditorTableFrame[]>;
  readonly projections: ReadonlyMap<number, Projection>;
}

/**
 * The hook's store of its `FramesState`, which the frames' own component reads
 * (`EditorFrames`): a report of the editor - each keystroke in a cell - or a projection draws the
 * frames again, never the document component that calls the hook.
 */
interface FramesStore {
  readonly read: () => FramesState;
  readonly subscribe: (listener: () => void) => () => void;
  /** Changes the state and tells the frames, unless `change` answers the state as it was. */
  readonly change: (change: (state: FramesState) => FramesState) => void;
}

function createFramesStore(): FramesStore {
  let state: FramesState = { projections: new Map(), reports: new Map() };
  const listeners = new Set<() => void>();
  return {
    change: (change) => {
      const next = change(state);
      if (next === state) return;
      state = next;
      for (const listener of [...listeners]) listener();
    },
    read: () => state,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

/** One block of the document whose tables a reading elsewhere keeps under a key of its own: the
 *  block a row of the new issue page is, whose words draw the tables the editor of that row
 *  holds (`issue-page/useNodeEditing.ts`'s `edit`). */
export interface EditorRowTables {
  readonly blockId: string;
  /** The key the reading keeps the block's tables under: the n-th table inside the block is
   *  `${tableKey}:${n}`, as the n-th table of a body is (`MarkdownBody`'s `tableKey`). */
  readonly tableKey: string;
}

/** What `useEditorTableFrames` frames: one editor's tables, and the store key they share. */
export interface EditorTableFramesOptions {
  /** The block whose tables are kept as its reading keeps them, where the editor is drawn for a
   *  row of the new issue page: the row's words and its editor then draw a table of the row
   *  under one view. Every other table is kept under `stateKeyPrefix`. */
  readonly row?: EditorRowTables | undefined;
  /** The place's part of each table's key in the store (`markdown-table-state.ts`): the live
   *  document `artifact:<artifact id>:live`, a version `artifact:<artifact id>:v<version>`, a
   *  priority's description `priority:<priority id>`. */
  readonly stateKeyPrefix: string;
  /** Whether the editor's block ids stay a table's own across a build of the editor, as the live
   *  document's collaborative ones do: each table is then keyed by its block id, and by its place
   *  among the document's tables for a load that mints new ids (`setMarkdown`,
   *  `setDocumentJSON`). */
  readonly stableBlockIds: boolean;
  /** Whether the editor takes edits (its access is `edit`). */
  readonly takesEdits: boolean;
}

export interface EditorTableFrames {
  /** What one build of the editor takes (`createEditor`): its `tableFrame`, which reports its
   *  tables here. A new one for each build, so the last report of an editor torn down never takes
   *  away the tables of the one built after it. */
  readonly editorOptions: () => Required<Pick<EditorOptions, "tableFrame">>;
  /** The frames, and the names of the references in their copied rows: drawn under the same
   *  React tree as the document, so they have its providers. */
  readonly frames: ReactNode;
}

/**
 * The frames of one editor's tables, drawn from the hook's store (`FramesStore`): a host for each
 * table the editor reports, the frame of each, and a portal into each reference and picture of a
 * frame's copied rows.
 */
function EditorFrames({
  row,
  show,
  stableBlockIds,
  stateKeyPrefix,
  store,
  takesEdits,
}: EditorTableFramesOptions & {
  readonly show: (
    frame: EditorTableFrame,
    table: ProseMirrorNode,
    order: readonly number[] | null
  ) => void;
  readonly store: FramesStore;
}): ReactNode {
  const { projections, reports } = useSyncExternalStore(store.subscribe, store.read, store.read);
  const built = useRef(new Map<number, Framed>());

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
      <MarkdownTableFrames hosts={hosts} />
      {/* The editor's own rows draw a worded link to an issue as its words alone, so the rows a
          sort or a filter shows draw it so too: a column such a link sets keeps its width. */}
      <WordedLinksMarked.Provider value={false}>
        {[...projections].flatMap(([tableKey, { pictures, references }]) =>
          anchorPortals(references, pictures, "block", { keyPrefix: `${tableKey}:` })
        )}
      </WordedLinksMarked.Provider>
    </>
  );
}

/**
 * Frames each table one editor draws: keeps the tables the editor reports
 * (`TableFrameOptions.onTablesChange`, one change of the hook's store for each report, whatever
 * the number of tables), hands each to the frame as its host, and draws the frames in a component
 * of their own (`EditorFrames`), so neither a report nor a projection draws the document again. A
 * table's view - its widths, its sort, its search and filters - is kept in the page's store under
 * `${stateKeyPrefix}:${blockId}`, or `${stateKeyPrefix}:#${n}` for the n-th table where the block
 * ids are minted at each load, so it stays while the editor is built again; a table inside `row`'s
 * block, under `${row.tableKey}:${n}` for the n-th of that block's tables, the key its reading
 * keeps it under.
 */
export function useEditorTableFrames({
  row,
  stateKeyPrefix,
  stableBlockIds,
  takesEdits,
}: EditorTableFramesOptions): EditorTableFrames {
  const [store] = useState(createFramesStore);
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

  useLayoutEffect(() => registerFramedTables(store, readShownTables), [readShownTables, store]);

  const editorOptions = useCallback(() => {
    const build = {};
    const onTablesChange = (tables: readonly EditorTableFrame[]) =>
      store.change((state) => {
        if (tables.length === 0 && !state.reports.has(build)) return state;
        const reports = new Map(state.reports);
        if (tables.length === 0) reports.delete(build);
        else reports.set(build, tables);
        return { ...state, reports };
      });
    // The line above each table at rest is drawn as the editor builds the table, so a page of
    // many tables draws none of its frames until a person reaches one (`MarkdownTableFrame`).
    const tableFrame: TableFrameOptions = {
      drawBar: (bar, node) => drawRestingLine(bar, Math.max(node.childCount - 1, 0)),
      onTablesChange,
    };
    return { tableFrame };
  }, [store]);

  // One element while what it reads stays, so a render of the document leaves the frames alone.
  const frames = useMemo(
    () => (
      <EditorFrames
        row={row}
        show={show}
        stableBlockIds={stableBlockIds}
        stateKeyPrefix={stateKeyPrefix}
        store={store}
        takesEdits={takesEdits}
      />
    ),
    [row, show, stableBlockIds, stateKeyPrefix, store, takesEdits]
  );
  return { editorOptions, frames };
}
