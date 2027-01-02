import {
  activateTableSortOnTouch,
  markScrollStop,
  tableResizePress,
} from "@legion/proof-editor/table-frame-dom";
import { REVEAL_ROWS_EVENT } from "@legion/proof-editor/table-rows";
import {
  lazy,
  type ReactNode,
  Suspense,
  useLayoutEffect,
  useMemo,
  useSyncExternalStore,
} from "react";
import { cancelColumnDrag } from "../../components/markdown-table-resize";
import type { MarkdownTableViews } from "../../components/markdown-table-state";
import { updateRowTableOverflow } from "../../components/scroll-box-names";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { importWhenOnline } from "../shell/DeploymentResilience";
import type { MarkdownTableFrames } from "./MarkdownTableFrame";
import type { DecorateMarkdown } from "./markdown-anchors";
import type { TableClipboardEngine } from "./markdown-table-copy";
import type { PostTableEntry } from "./markdown-table-post-host";
import { needsTableControls, tablePress } from "./markdown-table-press";

let controls: Promise<{ default: typeof MarkdownTableFrames }> | undefined;

export function loadMarkdownTableFrames() {
  controls ??= importWhenOnline(() =>
    import("./MarkdownTableFrame").then(({ MarkdownTableFrames }) => ({
      default: MarkdownTableFrames,
    }))
  );
  return controls;
}

const Frames = lazy(loadMarkdownTableFrames);

export function PostTableFrames({
  decorateRows,
  engine,
  frames,
  views,
}: {
  readonly decorateRows?: DecorateMarkdown;
  readonly engine: TableClipboardEngine;
  readonly frames: readonly PostTableEntry[];
  readonly views: MarkdownTableViews;
}): ReactNode {
  const press = useMemo(() => {
    const keys = new Map(frames.map(({ frame, stateKey }) => [frame, stateKey] as const));
    return tablePress(views, (frame) => keys.get(frame), false);
  }, [frames, views]);
  useLayoutEffect(() => {
    const sizes =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver(() => {
            const measured = frames.map(({ frame: { scrollBox } }) => ({
              scrollBox,
              overflowing: scrollBox.scrollWidth > scrollBox.clientWidth,
            }));
            for (const { scrollBox, overflowing } of measured) {
              if (!updateRowTableOverflow(scrollBox, overflowing)) {
                markScrollStop(scrollBox, SCROLLER_LABELS.table, overflowing);
              }
            }
          });
    const cleanups = frames.map(({ frame }) => {
      sizes?.observe(frame.scrollBox);
      sizes?.observe(frame.table);
      function pressControl({ target }: Event): void {
        if (!(target instanceof Node)) return;
        if (frame.columnsButton.contains(target)) {
          press.onPress(frame, { kind: "columns" });
          return;
        }
        if (frame.search.contains(target)) {
          press.onPress(frame, { kind: "search" });
          return;
        }
        const column = frame.headers.findIndex(({ sort }) => sort.contains(target));
        if (column >= 0) press.onPress(frame, { kind: "sort", column });
      }
      function touchEnd(event: TouchEvent): void {
        activateTableSortOnTouch(event, () => pressControl(event));
      }
      function pointerDown(event: PointerEvent): void {
        const resize = tableResizePress(frame, event);
        if (resize !== undefined) press.onPress(frame, resize);
      }
      function reveal(): void {
        press.onPress(frame, { kind: "all-rows" });
        frame.readPaging();
      }
      frame.frame.addEventListener("click", pressControl);
      frame.frame.addEventListener("touchend", touchEnd, { passive: false });
      frame.frame.addEventListener("pointerdown", pointerDown);
      frame.frame.addEventListener(REVEAL_ROWS_EVENT, reveal);
      return () => {
        frame.frame.removeEventListener("click", pressControl);
        frame.frame.removeEventListener("touchend", touchEnd);
        frame.frame.removeEventListener("pointerdown", pointerDown);
        cancelColumnDrag(frame);
        frame.frame.removeEventListener(REVEAL_ROWS_EVENT, reveal);
      };
    });
    return () => {
      sizes?.disconnect();
      for (const cleanup of cleanups) cleanup();
    };
  }, [frames, press]);
  useSyncExternalStore(views.subscribe, views.revision, views.revision);
  if (!frames.some(({ frame, stateKey }) => needsTableControls(frame, views.read(stateKey)))) {
    return null;
  }
  return (
    <Suspense fallback={null}>
      <Frames
        decorateRows={decorateRows}
        engine={engine}
        frames={frames}
        stable={false}
        takeSearchFocus={press.takeSearchFocus}
        views={views}
      />
    </Suspense>
  );
}
