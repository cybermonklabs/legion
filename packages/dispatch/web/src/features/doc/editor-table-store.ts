import type { EditorTableFrame, TableFrameOptions } from "@legion/proof-editor";

import { drawRestingLine } from "../../components/markdown-table-resting-line";
import type { EditorFramesKey, Projection } from "./editor-table-frames";

/**
 * The tables one document editor reports, part of the table's own code (`markdown-table-part.ts`),
 * which an editor's build loads with the editor (`createEditor`): each build's tables, kept under
 * the key the editor's hook made (`useEditorTableFrames`), and the store the frames are drawn
 * from (`EditorFrames`, `editor-table-frames-part.tsx`).
 */

/** What one editor's frames are drawn from: the tables each build of the editor reports, by the
 *  build, and what the reference pass found in each frame's copied rows, by the table's `key`. */
export interface FramesState {
  readonly reports: ReadonlyMap<object, readonly EditorTableFrame[]>;
  readonly projections: ReadonlyMap<number, Projection>;
}

/**
 * One editor's store of its `FramesState`, which the frames' own component reads
 * (`EditorFrames`): a report of the editor - each keystroke in a cell - or a projection draws the
 * frames again, never the document component that calls the hook.
 */
export interface FramesStore {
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

/** Each editor's store, by the key its hook made. */
const stores = new WeakMap<EditorFramesKey, FramesStore>();

/** The store of the editor whose hook made `key`, made at its first read. */
export function framesStoreOf(key: EditorFramesKey): FramesStore {
  let store = stores.get(key);
  if (store === undefined) {
    store = createFramesStore();
    stores.set(key, store);
  }
  return store;
}

/**
 * What one build of the editor whose hook made `key` takes (`createEditor`): its `tableFrame`,
 * which keeps each report of its tables in the editor's store (one change of the store for each
 * report, whatever the number of tables) and tells the hook whether any build holds a table now,
 * which draws the frames. A new one for each build, so the last report of an editor torn down
 * never takes away the tables of the one built after it.
 */
export function editorTableFrame(key: EditorFramesKey): TableFrameOptions {
  const store = framesStoreOf(key);
  const build = {};
  return {
    // The line above each table at rest is drawn as the editor builds the table, so a page of
    // many tables draws none of its frames until a person reaches one (`MarkdownTableFrame`).
    drawBar: (bar, node) => drawRestingLine(bar, Math.max(node.childCount - 1, 0)),
    onTablesChange: (tables) => {
      store.change((state) => {
        if (tables.length === 0 && !state.reports.has(build)) return state;
        const reports = new Map(state.reports);
        if (tables.length === 0) reports.delete(build);
        else reports.set(build, tables);
        return { ...state, reports };
      });
      key.report(store.read().reports.size > 0);
    },
  };
}
