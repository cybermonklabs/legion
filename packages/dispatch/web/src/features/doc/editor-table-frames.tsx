import type { EditorTableFrame, TableFrameOptions } from "@legion/proof-editor";
import { lazy, type ReactNode, Suspense, useMemo, useSyncExternalStore } from "react";
import type { MarkdownTableFrames } from "../../components/MarkdownTableFrame";
import { tableColumnKey } from "../../components/markdown-table-cells";
import {
  type MarkdownTableViews,
  tableViewActive,
  useMarkdownTableViews,
} from "../../components/markdown-table-state";
import { importWhenOnline } from "../shell/DeploymentResilience";

let controlsCode: Promise<{ readonly default: typeof MarkdownTableFrames }> | undefined;

export function loadEditorTableFrames() {
  controlsCode ??= importWhenOnline(async () => {
    const [controls, engine] = await Promise.all([
      import("../../components/MarkdownTableFrame"),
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
        onChange(frames) {
          if (build !== current) return;
          reports = frames.map((frame, index) => {
            const id: unknown = frame.node.attrs.blockId;
            const table =
              stable && typeof id === "string" && id !== "" ? `id:${id}` : `table:${index}`;
            return { frame, stateKey: `${scope}:${table}` };
          });
          for (const listener of listeners) listener();
        },
        onPress(frame, press) {
          if (build !== current) return;
          const report = reports.find((one) => one.frame === frame);
          if (report === undefined) return;
          if (press.kind === "search") {
            focusSearch.add(frame);
            views.update(report.stateKey, (view) => ({ ...view, open: true }));
            return;
          }
          const cell = frame.node.firstChild?.maybeChild(press.column);
          if (cell == null) return;
          const column = tableColumnKey(cell, press.column, stable);
          views.update(report.stateKey, (view) => {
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

function DrawTableFrames({
  reports,
  stable,
  views,
}: {
  readonly reports: FrameReports;
  readonly stable: boolean;
  readonly views: MarkdownTableViews;
}): ReactNode {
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
  readonly openTableFrames: () => TableFrameOptions;
  readonly tableControls: ReactNode;
} {
  const views = useMarkdownTableViews();
  return useMemo(() => {
    const reports = reportTables(views, JSON.stringify([artifact, version ?? null]), stable);
    return {
      openTableFrames: reports.build,
      tableControls: <DrawTableFrames reports={reports} stable={stable} views={views} />,
    };
  }, [artifact, stable, version, views]);
}
