import { lazy, type ReactNode, Suspense, useLayoutEffect, useMemo, useState } from "react";

import type { PictureAnchor } from "../refs/DispatchPicture";
import type { ReferenceAnchor } from "../refs/RefLink";
import { importWhenOnline } from "../shell/DeploymentResilience";

/**
 * The frame of each table a document editor draws: the editor's tables (`@legion/proof-editor`'s
 * `EditorTableFrame`, from its `tableFrame` option) handed to the frame Dispatch draws its
 * controls with (`components/MarkdownTableFrame.tsx`), each as the host the frame takes
 * (`MarkdownTableFrameHost`). While a sort, a search or a filter is on, the editor hides the
 * table's own rows, which take edits, and the host draws the rows that show into the frame's
 * second body, as copies painted the way a post paints a table; a copy of the table then writes
 * what shows. This module keeps only what the page's first load reads: the key each build of the
 * editor reports its tables under, whether one has, and the load of the frames. The store of the
 * reports and each build's `tableFrame` are the table part's (`editor-table-store.ts`, loaded with
 * the editor), and the hosts, the copied rows and the frames a chunk of their own
 * (`editor-table-frames-part.tsx`), which loads once the editor first reports a table.
 */

/** The references and pictures the reference pass found in a frame's copied rows, which the
 *  frames' portals draw into: what `useRenderedMarkdown` finds in a painted post. */
export interface Projection {
  readonly root: HTMLElement;
  readonly references: readonly ReferenceAnchor[];
  readonly pictures: readonly PictureAnchor[];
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

/** The key one editor's tables are kept under in the table part (`editor-table-store.ts`), which
 *  each build of the editor reports them to (`createEditor`'s `tableFrames`). */
export interface EditorFramesKey {
  /** Says whether some build of the editor holds a table now, which draws the frames. */
  readonly report: (reported: boolean) => void;
}

/** A key whose reports reach only the frames' own component (`FramesOnceReported`, through
 *  `listen`), so no report draws the document component that made it. */
interface ListenedFramesKey extends EditorFramesKey {
  /** Hands each report to `shown`, the last one first. */
  readonly listen: (shown: (reported: boolean) => void) => void;
}

function createFramesKey(): ListenedFramesKey {
  let last = false;
  let show = (_reported: boolean) => {};
  return {
    listen: (shown) => {
      show = shown;
      shown(last);
    },
    report: (reported) => {
      last = reported;
      show(reported);
    },
  };
}

/** What the frames' component (`EditorFrames`, `editor-table-frames-part.tsx`) takes: the hook's
 *  options and the key of its store. */
export type EditorFramesProps = EditorTableFramesOptions & { readonly framesKey: EditorFramesKey };

export interface EditorTableFrames {
  /** What each build of the editor takes (`createEditor`'s `tableFrames`), which it reports its
   *  tables to. */
  readonly framesKey: EditorFramesKey;
  /** The frames, and the names of the references in their copied rows: drawn under the same
   *  React tree as the document, so they have its providers. */
  readonly frames: ReactNode;
}

/** The frames' component (`editor-table-frames-part.tsx`): a chunk of its own, apart from the
 *  page's first load and the table part, loaded under the app's policy for a chunk that fails
 *  (`importWhenOnline`). */
const LazyEditorFrames = lazy(() =>
  importWhenOnline(() => import("./editor-table-frames-part")).then((part) => ({
    default: part.EditorFrames,
  }))
);

/** The frames once some build of the editor reports a table, which loads their chunk: an editor
 *  of no table loads none of it. Until the chunk is in, each table shows the line and the header
 *  slots the editor drew, and nothing in its frame mounts; the controls then mount into them. */
function FramesOnceReported({
  framesKey,
  ...props
}: EditorTableFramesOptions & { readonly framesKey: ListenedFramesKey }): ReactNode {
  const [reported, setReported] = useState(false);
  useLayoutEffect(() => framesKey.listen(setReported), [framesKey]);
  return reported ? (
    <Suspense fallback={null}>
      <LazyEditorFrames framesKey={framesKey} {...props} />
    </Suspense>
  ) : null;
}

/**
 * Frames each table one editor draws: each build of the editor reports its tables under the key
 * this makes (`framesKey`), and the frames are drawn in a component of their own
 * (`FramesOnceReported`, then `EditorFrames`), so neither a report nor a projection draws the
 * document again. A table's view - its widths, its sort, its search and filters - is kept in the
 * page's store under `${stateKeyPrefix}:${blockId}`, or `${stateKeyPrefix}:#${n}` for the n-th
 * table where the block ids are minted at each load, so it stays while the editor is built again;
 * a table inside `row`'s block, under `${row.tableKey}:${n}` for the n-th of that block's tables,
 * the key its reading keeps it under.
 */
export function useEditorTableFrames({
  row,
  stateKeyPrefix,
  stableBlockIds,
  takesEdits,
}: EditorTableFramesOptions): EditorTableFrames {
  const [framesKey] = useState(createFramesKey);
  // One element while what it reads stays, so a render of the document leaves the frames alone.
  const frames = useMemo(
    () => (
      <FramesOnceReported
        framesKey={framesKey}
        row={row}
        stableBlockIds={stableBlockIds}
        stateKeyPrefix={stateKeyPrefix}
        takesEdits={takesEdits}
      />
    ),
    [framesKey, row, stableBlockIds, stateKeyPrefix, takesEdits]
  );
  return { frames, framesKey };
}
