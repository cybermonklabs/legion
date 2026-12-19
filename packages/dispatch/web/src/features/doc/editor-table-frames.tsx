import type { EditorTableFrame, TableFrameOptions } from "@legion/proof-editor";
import {
  lazy,
  type ReactNode,
  Suspense,
  useCallback,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";

import type { PictureAnchor } from "../refs/DispatchPicture";
import { loadedTablePart } from "../refs/markdown-engine";
import type { ReferenceAnchor } from "../refs/RefLink";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { EditorOptions } from "./editor";

/**
 * The frame of each table a document editor draws: the editor's tables (`@legion/proof-editor`'s
 * `EditorTableFrame`, from its `tableFrame` option) handed to the frame Dispatch draws its
 * controls with (`components/MarkdownTableFrame.tsx`), each as the host the frame takes
 * (`MarkdownTableFrameHost`). While a sort, a search or a filter is on, the editor hides the
 * table's own rows, which take edits, and the host draws the rows that show into the frame's
 * second body, as copies painted the way a post paints a table; a copy of the table then writes
 * what shows. The hosts, the copied rows and the frames are a chunk of their own
 * (`editor-table-frames-part.tsx`), which loads once the editor first reports a table: this
 * module keeps only what the editor's build reads and the store the frames are drawn from.
 */

/** The references and pictures the reference pass found in a frame's copied rows, which the
 *  frames' portals draw into: what `useRenderedMarkdown` finds in a painted post. */
export interface Projection {
  readonly root: HTMLElement;
  readonly references: readonly ReferenceAnchor[];
  readonly pictures: readonly PictureAnchor[];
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

/** What the frames' component (`EditorFrames`, `editor-table-frames-part.tsx`) takes: the hook's
 *  options and its store. */
export type EditorFramesProps = EditorTableFramesOptions & { readonly store: FramesStore };

export interface EditorTableFrames {
  /** What one build of the editor takes (`createEditor`): its `tableFrame`, which reports its
   *  tables here. A new one for each build, so the last report of an editor torn down never takes
   *  away the tables of the one built after it. */
  readonly editorOptions: () => Required<Pick<EditorOptions, "tableFrame">>;
  /** The frames, and the names of the references in their copied rows: drawn under the same
   *  React tree as the document, so they have its providers. */
  readonly frames: ReactNode;
}

/** The frames' component (`editor-table-frames-part.tsx`): a chunk of its own, apart from the
 *  page's first load, loaded under the app's policy for a chunk that fails (`importWhenOnline`). */
const LazyEditorFrames = lazy(() =>
  importWhenOnline(() => import("./editor-table-frames-part")).then((part) => ({
    default: part.EditorFrames,
  }))
);

/** The frames once some build of the editor reports a table, which loads their chunk: an editor
 *  of no table loads none of it. Until the chunk is in, each table shows the line and the header
 *  slots the editor drew, and nothing in its frame mounts; the controls then mount into them. */
function FramesOnceReported(props: EditorFramesProps): ReactNode {
  const { store } = props;
  const snapshot = () => store.read().reports.size > 0;
  const reported = useSyncExternalStore(store.subscribe, snapshot, snapshot);
  return reported ? (
    <Suspense fallback={null}>
      <LazyEditorFrames {...props} />
    </Suspense>
  ) : null;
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
      drawBar: (bar, node) =>
        loadedTablePart().drawRestingLine(bar, Math.max(node.childCount - 1, 0)),
      onTablesChange,
    };
    return { tableFrame };
  }, [store]);

  // One element while what it reads stays, so a render of the document leaves the frames alone.
  const frames = useMemo(
    () => (
      <FramesOnceReported
        row={row}
        stableBlockIds={stableBlockIds}
        stateKeyPrefix={stateKeyPrefix}
        store={store}
        takesEdits={takesEdits}
      />
    ),
    [row, stableBlockIds, stateKeyPrefix, store, takesEdits]
  );
  return { editorOptions, frames };
}
