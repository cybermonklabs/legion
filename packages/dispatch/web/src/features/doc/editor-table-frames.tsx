import type { TableFrameOptions } from "@legion/proof-editor";
import type { TableFrameHost } from "@legion/proof-editor/table-frame-dom";
import {
  type ComponentProps,
  type ComponentType,
  lazy,
  type ReactNode,
  Suspense,
  useMemo,
  useSyncExternalStore,
} from "react";
import {
  type MarkdownTableViews,
  useMarkdownTableViews,
} from "../../components/markdown-table-state";
import type { MarkdownTableFrames } from "../refs/MarkdownTableFrame";
import { needsTableControls, tablePress } from "../refs/markdown-table-press";
import { importWhenOnline } from "../shell/DeploymentResilience";

type UnboundFrames = Omit<ComponentProps<typeof MarkdownTableFrames>, "engine">;
let controlsCode: Promise<{ readonly default: ComponentType<UnboundFrames> }> | undefined;

export function loadEditorTableFrames() {
  controlsCode ??= importWhenOnline(async () => {
    const [controls, engine] = await Promise.all([
      import("../refs/MarkdownTableFrame"),
      import("../refs/markdown-engine"),
    ]);
    await engine.warmMarkdownRenderer();
    const renderer = engine.loadedEngine();
    if (renderer === undefined) throw new Error("The Markdown renderer did not load.");
    const BoundEditorFrames = (props: UnboundFrames): ReactNode => (
      <controls.MarkdownTableFrames {...props} engine={renderer} />
    );
    return { default: BoundEditorFrames };
  });
  return controlsCode;
}

const Frames = lazy(loadEditorTableFrames);

export interface DocumentTableFrame {
  readonly frame: TableFrameHost;
  readonly stateKey: string;
}

interface FrameReports {
  build(): TableFrameOptions;
  read(): readonly DocumentTableFrame[];
  takeSearchFocus(frame: TableFrameHost): boolean;
  subscribe(listener: () => void): () => void;
}

function reportTables(views: MarkdownTableViews, scope: string, stable: boolean): FrameReports {
  const listeners = new Set<() => void>();
  let reports: readonly DocumentTableFrame[] = [];
  let current = 0;
  const keyOf = (frame: TableFrameHost): string => {
    const id: unknown = frame.node.attrs.blockId;
    return stable && typeof id === "string" && id !== ""
      ? `${scope}:id:${id}`
      : `${scope}:table:${frame.index}`;
  };
  const press = tablePress(views, keyOf, stable);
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
        onPress(frame, pressEvent) {
          if (build === current) press.onPress(frame, pressEvent);
        },
      };
    },
    takeSearchFocus: press.takeSearchFocus,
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
  const interactive = frames.some(({ frame, stateKey }) =>
    needsTableControls(frame, views.read(stateKey))
  );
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
