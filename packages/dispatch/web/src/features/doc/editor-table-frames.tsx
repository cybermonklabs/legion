import type { EditorTableFrame, TableFrameOptions } from "@legion/proof-editor";
import { lazy, type ReactNode, Suspense, useMemo, useSyncExternalStore } from "react";
import {
  type MarkdownTableViews,
  tableViewActive,
  useMarkdownTableViews,
} from "../../components/markdown-table-state";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { MarkdownTableFrames } from "./MarkdownTableFrame";
import { tableColumnKey } from "./markdown-table-cells";

let controlsCode: Promise<{ readonly default: typeof MarkdownTableFrames }> | undefined;

export function loadEditorTableFrames() {
  controlsCode ??= importWhenOnline(async () => {
    const [controls, engine] = await Promise.all([
      import("./MarkdownTableFrame"),
      import("../refs/markdown-engine"),
    ]);
    await engine.warmMarkdownRenderer();
    return { default: controls.MarkdownTableFrames };
  });
  return controlsCode;
}

const Frames = lazy(loadEditorTableFrames);

export interface DocumentTableFrame {
  readonly frame: EditorTableFrame;
  readonly stateKey: string;
}

interface FrameReports {
  build(): TableFrameOptions;
  read(): readonly DocumentTableFrame[];
  takeSearchFocus(frame: EditorTableFrame): boolean;
  subscribe(listener: () => void): () => void;
}

function reportTables(views: MarkdownTableViews, scope: string, stable: boolean): FrameReports {
  const listeners = new Set<() => void>();
  const focusSearch = new WeakSet<EditorTableFrame>();
  let reports: readonly DocumentTableFrame[] = [];
  let current = 0;
  const keyOf = (frame: EditorTableFrame): string => {
    const id: unknown = frame.node.attrs.blockId;
    return stable && typeof id === "string" && id !== ""
      ? `${scope}:id:${id}`
      : `${scope}:table:${frame.index}`;
  };
  return {
    read: () => reports,
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    build() {
      const build = ++current;
      return {
        allRows(frame) {
          return build === current && views.read(keyOf(frame)).allRows;
        },
        onChange(frames) {
          if (build !== current) return;
          reports = frames.map((frame) => ({ frame, stateKey: keyOf(frame) }));
          for (const listener of listeners) listener();
        },
        onPress(frame, press) {
          if (build !== current) return;
          const stateKey = keyOf(frame);
          if (press.kind === "all-rows") {
            views.update(stateKey, (view) =>
              view.allRows ? view : { ...view, allRows: true, page: null }
            );
            return;
          }
          if (press.kind === "search") {
            focusSearch.add(frame);
            views.update(stateKey, (view) => ({ ...view, open: true }));
            return;
          }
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
        },
      };
    },
    takeSearchFocus: (frame) => focusSearch.delete(frame),
  };
}

export interface EditorTables {
  readonly reports: FrameReports;
  readonly stable: boolean;
  readonly views: MarkdownTableViews;
}

export function EditorTableControls({ tables }: { readonly tables: EditorTables }): ReactNode {
  const { reports, stable, views } = tables;
  const frames = useSyncExternalStore(reports.subscribe, reports.read, reports.read);
  useSyncExternalStore(views.subscribe, views.revision, views.revision);
  const interactive = frames.some(({ frame, stateKey }) => {
    const view = views.read(stateKey);
    return (
      view.open ||
      tableViewActive(view) ||
      view.page !== null ||
      frame.node.childCount > frame.pageSize + 1
    );
  });
  return !interactive ? null : (
    <Suspense fallback={null}>
      <Frames
        frames={frames}
        stable={stable}
        takeSearchFocus={reports.takeSearchFocus}
        views={views}
      />
    </Suspense>
  );
}

export function useEditorTableFrames(
  artifact: string,
  version?: number,
  stable = true
): {
  readonly indexedTableKey: string;
  readonly openTableFrames: () => TableFrameOptions;
  readonly tables: EditorTables;
} {
  const views = useMarkdownTableViews();
  return useMemo(() => {
    const scope = JSON.stringify([artifact, version ?? null]);
    const reports = reportTables(views, scope, stable);
    return {
      indexedTableKey: `${scope}:table`,
      openTableFrames: reports.build,
      tables: { reports, stable, views },
    };
  }, [artifact, stable, version, views]);
}
