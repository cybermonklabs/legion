import type { EditorTableFrame, TableFrameOptions } from "@legion/proof-editor";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { MarkdownTableFrames } from "../../components/MarkdownTableFrame";
import {
  cellText,
  markdownTableColumns,
  readMarkdownTable,
} from "../../components/markdown-table-cells";
import { copyFramedTables, type FramedTableCopy } from "../../components/markdown-table-copy";
import type { MarkdownTableFrameHost } from "../../components/markdown-table-frame-host";
import { registerBodyReferences } from "../refs/copy-references";
import {
  collectPictureAnchors,
  DispatchPicture,
  type PictureAnchor,
} from "../refs/DispatchPicture";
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
  RefLink,
} from "../refs/RefLink";
import { registerFramedTables } from "../refs/useRenderedMarkdown";
import type { EditorOptions } from "./editor";

/**
 * The frame of each table a document editor draws (INFRA-1722): the editor's tables
 * (`@legion/proof-editor`'s `EditorTableFrame`, from its `tableFrame` option) handed to the frame
 * Dispatch draws its controls with (`components/MarkdownTableFrame.tsx`), each as the host the
 * frame takes (`MarkdownTableFrameHost`). While a sort, a search or a filter is on, the editor
 * hides the table's own rows, which take edits, and the host draws the rows that show into the
 * frame's second body, as copies painted the way a post paints a table; a copy of the table then
 * writes what shows.
 */

/** A row of the new issue page's outline, whose `RowText` owns the tab stop of each box in its
 *  words that scrolls, a table frame's among them. */
const OUTLINE_ROW = "[data-node-row]";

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

/** `node` with only the marks a post paints (`SHOWN_MARKS`), on it and on all it holds. */
function withShownMarks(node: ProseMirrorNode): ProseMirrorNode {
  const marks = node.marks.filter((mark) => SHOWN_MARKS[mark.type.name] === true);
  if (node.isText) return marks.length === node.marks.length ? node : node.mark(marks);
  const children: ProseMirrorNode[] = [];
  node.forEach((child) => {
    children.push(withShownMarks(child));
  });
  return node.type.create(node.attrs, children, marks);
}

/** The references and pictures the reference pass found in a frame's copied rows, which the
 *  hook's portals draw into: what `useRenderedMarkdown` finds in a painted post. */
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
 * (`data-markdown-table-row`, which the copy reads). Then the post's reference pass, once over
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
    drawn.removeAttribute("data-block-id");
    for (const identified of drawn.querySelectorAll("[data-block-id]")) {
      identified.removeAttribute("data-block-id");
    }
    drawn.setAttribute("data-markdown-table-row", String(index));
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

/** One table's host, and what it was built from. */
interface Framed {
  readonly editorFrame: EditorTableFrame;
  readonly host: MarkdownTableFrameHost;
  readonly stateKey: string;
  readonly takesEdits: boolean;
}

/** What `useEditorTableFrames` frames: one editor's tables, and the store key they share. */
export interface EditorTableFramesOptions {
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
   *  tables here, and the copy of a table frozen in it. A new one for each build, so the last
   *  report of an editor torn down never takes away the tables of the one built after it. */
  readonly editorOptions: () => Required<Pick<EditorOptions, "copyShownTables" | "tableFrame">>;
  /** The frames, and the names of the references in their copied rows: drawn under the same
   *  React tree as the document, so they have its providers. */
  readonly frames: ReactNode;
}

/**
 * Frames each table one editor draws (INFRA-1722, R1-R7): keeps the tables the editor reports
 * (`TableFrameOptions.onTablesChange`, one state update for each report, whatever the number of
 * tables), hands each to the frame as its host, and draws the frames. A table's view - its
 * widths, its sort, its search and filters - is kept in the page's store under
 * `${stateKeyPrefix}:${blockId}`, or `${stateKeyPrefix}:#${n}` for the n-th table where the block
 * ids are minted at each load, so it stays while the editor is built again.
 */
export function useEditorTableFrames({
  stateKeyPrefix,
  stableBlockIds,
  takesEdits,
}: EditorTableFramesOptions): EditorTableFrames {
  /** The tables each build of the editor reports, by the build. */
  const [reports, setReports] = useState<ReadonlyMap<object, readonly EditorTableFrame[]>>(
    () => new Map()
  );
  /** What the reference pass found in each frame's copied rows, by the table's `key`. */
  const [projections, setProjections] = useState<ReadonlyMap<number, Projection>>(() => new Map());
  /** The body rows each frozen table shows, in their order, by the table's `key`. */
  const orders = useRef(new Map<number, readonly number[]>());
  const built = useRef(new Map<number, Framed>());
  const framedNow = useRef<readonly Framed[]>([]);

  const show = useCallback(
    (frame: EditorTableFrame, table: ProseMirrorNode, order: readonly number[] | null): void => {
      const forget = () =>
        setProjections((current) => {
          if (!current.has(frame.key)) return current;
          const next = new Map(current);
          next.delete(frame.key);
          return next;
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
        setProjections((current) => new Map(current).set(frame.key, projection));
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
    []
  );

  const framed = useMemo(() => {
    const kept = new Map<number, Framed>();
    const all: Framed[] = [];
    for (const tables of reports.values()) {
      tables.forEach((editorFrame, ordinal) => {
        const { blockId, key, node, revision } = editorFrame;
        const stateKey =
          stableBlockIds && blockId !== null
            ? `${stateKeyPrefix}:${blockId}`
            : `${stateKeyPrefix}:#${ordinal}`;
        const headers = editorFrame.headers;
        const before = built.current.get(key);
        // A host is the table as it stood at its report: the frame reads it again only once
        // something it reads moved, as a post's frame does at a repaint.
        const same =
          before !== undefined &&
          before.stateKey === stateKey &&
          before.takesEdits === takesEdits &&
          before.host.revision === revision &&
          before.host.headers.length === headers.length &&
          before.host.headers.every((slot, index) => slot === headers[index]);
        let one = before;
        if (!same || one === undefined) {
          const labels: string[] = [];
          node.firstChild?.forEach((cell) => {
            labels.push(cellText(cell));
          });
          one = {
            editorFrame,
            host: {
              bar: editorFrame.bar,
              colgroup: editorFrame.colgroup,
              columns: markdownTableColumns(labels),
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
              rowCount: Math.max(node.childCount - 1, 0),
              scrollBox: editorFrame.scrollBox,
              setActive: editorFrame.setActive,
              showRows: (order) => show(editorFrame, node, order),
              stateKey,
              table: editorFrame.table,
              takesEdits,
            },
            stateKey,
            takesEdits,
          };
        }
        kept.set(key, one);
        all.push(one);
      });
    }
    built.current = kept;
    return all;
  }, [reports, show, stableBlockIds, stateKeyPrefix, takesEdits]);

  useLayoutEffect(() => {
    framedNow.current = framed;
  }, [framed]);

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
    const tables = framedNow.current;
    const selection = tables[0]?.host.frame.ownerDocument.getSelection();
    const range =
      selection === null || selection === undefined || selection.rangeCount === 0
        ? undefined
        : selection.getRangeAt(0);
    const coversFrozen =
      range !== undefined &&
      !range.collapsed &&
      tables.some(
        ({ editorFrame }) => frozen.has(editorFrame.key) && range.intersectsNode(editorFrame.frame)
      );
    return coversFrozen
      ? tables.map(({ editorFrame }) => ({
          frame: editorFrame.frame,
          order: frozen.get(editorFrame.key) ?? null,
          readNode: () => withShownMarks(editorFrame.node),
        }))
      : [];
  }, []);

  useLayoutEffect(() => registerFramedTables(framedNow, readShownTables), [readShownTables]);

  /**
   * The editor's own copy (`EditorOptions.copyShownTables`, ProseMirror's `handleDOMEvents.copy`):
   * answers whether the copy is written - by the page's handler for framed tables before it, or by
   * this call, with what shows of the frozen tables the selection covers. A copy that covers none
   * is ProseMirror's.
   */
  const copyShownTables = useCallback(
    (event: ClipboardEvent): boolean => {
      if (event.defaultPrevented) return true;
      const tables = readShownTables();
      const engine = loadedEngine();
      return tables.length > 0 && engine !== undefined && copyFramedTables(event, tables, engine);
    },
    [readShownTables]
  );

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

  const editorOptions = useCallback(() => {
    const build = {};
    const onTablesChange = (tables: readonly EditorTableFrame[]) =>
      setReports((current) => {
        if (tables.length === 0 && !current.has(build)) return current;
        const next = new Map(current);
        if (tables.length === 0) next.delete(build);
        else next.set(build, tables);
        return next;
      });
    const tableFrame: TableFrameOptions = { onTablesChange };
    return { copyShownTables, tableFrame };
  }, [copyShownTables]);

  const hosts = useMemo(() => framed.map(({ host }) => host), [framed]);
  const frames = (
    <>
      <MarkdownTableFrames hosts={hosts} />
      {[...projections].flatMap(([tableKey, { pictures, references }]) => [
        ...references.map(({ address, anchor, host, key, marked, reads, route, text, wordsKept }) =>
          createPortal(
            <RefLink
              address={address}
              anchor={anchor}
              marked={marked}
              reads={reads}
              route={route}
              text={text}
              wordsKept={wordsKept}
            />,
            host,
            `${tableKey}:${key}`
          )
        ),
        ...pictures.map(({ anchor, caption, key, route }) =>
          createPortal(
            <DispatchPicture caption={caption} route={route} variant="block" />,
            anchor,
            `${tableKey}:${key}`
          )
        ),
      ])}
    </>
  );
  return { editorOptions, frames };
}
