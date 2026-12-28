import {
  type ReactNode,
  type PointerEvent as ReactPointerEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import type { SaveCommentEdit } from "../conversation/send-request";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { regionOrigin, useCardStack } from "./card-stack";
import { marginReplySendKey } from "./margin-context";
import { ThreadCard } from "./ThreadCard";
import type { CommentActionFailure } from "./useCommentActionQueue";
import {
  type MarginItemAction,
  type MarginOwner,
  type MarkPlacement,
  type Thread,
  threadMarkId,
} from "./useMarginItems";

interface ThreadListProps {
  actionFailure: CommentActionFailure | undefined;
  artifactSlug: string;
  expandedThreadKey: string | undefined;
  editingCommentId: string | undefined;
  savingCommentEditId: string | undefined;
  onEditingChange(id: string | undefined): void;
  hoveredItemId: string | undefined;
  hoveredMarkId: string | undefined;
  isClosed: boolean;
  owner: MarginOwner;
  blockPlacements: ReadonlyMap<string, MarkPlacement>;
  markPlacements: ReadonlyMap<string, MarkPlacement>;
  onAction(id: string, action: MarginItemAction): void;
  onEdit: SaveCommentEdit;
  onRetryAction(): void;
  onSelect(id: string, blockID: string | undefined): void;
  onToggle(key: string): void;
  onToggleResolved(): void;
  pendingActionIds: ReadonlySet<string>;
  resolvedThreads: Thread[];
  foldedAskCount: number;
  selectedItemId?: string;
  showResolved: boolean;
  threads: Thread[];
  viewerLogin: string;
}

function isAnchoredThread(thread: Thread): boolean {
  return (
    thread.anchor !== null &&
    (!thread.anchor.orphaned || typeof thread.anchor.block_id === "string")
  );
}

function placementFor(
  thread: Thread,
  markPlacements: ReadonlyMap<string, MarkPlacement>,
  blockPlacements: ReadonlyMap<string, MarkPlacement>
): MarkPlacement | undefined {
  if (thread.anchor === null) {
    return undefined;
  }
  if (thread.anchor.orphaned) {
    return typeof thread.anchor.block_id === "string"
      ? blockPlacements.get(thread.anchor.block_id)
      : undefined;
  }
  return markPlacements.get(thread.anchor.mark_id);
}

function anchorElementFor(thread: Thread): HTMLElement | null {
  if (thread.anchor === null) {
    return null;
  }
  if (thread.anchor.orphaned) {
    return typeof thread.anchor.block_id === "string"
      ? document.querySelector<HTMLElement>(
          `[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(thread.anchor.block_id)}"]`
        )
      : null;
  }
  return document.querySelector<HTMLElement>(`[data-id="${CSS.escape(thread.anchor.mark_id)}"]`);
}

const threadKey = (thread: Thread): string => thread.key;

export function ThreadList({
  actionFailure,
  artifactSlug,
  expandedThreadKey,
  editingCommentId,
  savingCommentEditId,
  onEditingChange,
  hoveredItemId,
  hoveredMarkId,
  isClosed,
  blockPlacements,
  markPlacements,
  onAction,
  onEdit,
  onRetryAction,
  onSelect,
  onToggle,
  onToggleResolved,
  owner,
  pendingActionIds,
  resolvedThreads,
  foldedAskCount,
  selectedItemId,
  showResolved,
  threads,
  viewerLogin,
}: ThreadListProps): ReactNode {
  const { anchored, discussion } = useMemo(
    () => ({
      anchored: threads.filter((thread) => isAnchoredThread(thread)),
      discussion: threads.filter((thread) => !isAnchoredThread(thread)),
    }),
    [threads]
  );
  const placementOf = (thread: Thread) => placementFor(thread, markPlacements, blockPlacements);
  const { cardRef, height, region, topOf } = useCardStack(
    anchored,
    threadKey,
    placementOf,
    anchorElementFor
  );
  const [pressedLayout, setPressedLayout] = useState<{
    readonly keys: readonly string[];
    readonly height: number;
    readonly origin: number;
    readonly topOf: (key: string) => number;
  }>();
  const [pressedOffset, setPressedOffset] = useState(0);
  const stopPress = useRef<(() => void) | undefined>(undefined);
  useLayoutEffect(() => () => stopPress.current?.(), []);
  useLayoutEffect(() => {
    const stack = region.current;
    if (pressedLayout === undefined || stack === null) return;
    // Keep the held offsets aligned when content above the stack arrives.
    setPressedOffset(pressedLayout.origin - regionOrigin(stack));
  });
  const drawnAnchored = useMemo(() => {
    if (pressedLayout === undefined) return anchored;
    const currentThreads = new Map(anchored.map((thread) => [thread.key, thread]));
    return pressedLayout.keys
      .map((key) => currentThreads.get(key))
      .filter((thread) => thread !== undefined);
  }, [anchored, pressedLayout]);
  const drawnLayout = pressedLayout ?? { height, topOf };
  const offset = pressedLayout === undefined ? 0 : pressedOffset;

  const holdPlacement = (event: ReactPointerEvent<HTMLDivElement>) => {
    const stack = region.current;
    if (
      stack === null ||
      event.button !== 0 ||
      !event.isPrimary ||
      !(event.target instanceof Node) ||
      !event.currentTarget.contains(event.target)
    ) {
      return;
    }
    const { pointerId } = event;
    const origin = regionOrigin(stack);
    stopPress.current?.();
    setPressedLayout((held) => held ?? { keys: anchored.map(threadKey), height, origin, topOf });
    const pressEnd = new AbortController();
    let afterRelease: number | undefined;
    const stop = () => {
      window.clearTimeout(afterRelease);
      pressEnd.abort();
      stopPress.current = undefined;
    };
    const finish = () => {
      stop();
      setPressedLayout(undefined);
    };
    const release = () => {
      afterRelease ??= window.setTimeout(finish, 0);
    };
    const releasePointer = (up: PointerEvent) => {
      if (up.pointerId === pointerId) release();
    };
    const recoverMissedRelease = (move: PointerEvent) => {
      if (move.pointerId === pointerId && (move.buttons & 1) === 0 && afterRelease === undefined) {
        finish();
      }
    };
    const capture = { capture: true, signal: pressEnd.signal };
    window.addEventListener("pointerup", releasePointer, capture);
    window.addEventListener("pointercancel", releasePointer, capture);
    window.addEventListener("pointermove", recoverMissedRelease, capture);
    window.addEventListener("contextmenu", release, capture);
    window.addEventListener("dragend", release, capture);
    window.addEventListener("blur", release, { signal: pressEnd.signal });
    stopPress.current = stop;
  };

  const card = (thread: Thread, composerClassName?: string) => (
    <ThreadCard
      actionFailure={actionFailure?.id === thread.key ? actionFailure : undefined}
      artifactSlug={artifactSlug}
      composerClassName={composerClassName}
      expanded={expandedThreadKey === thread.key}
      editingCommentId={editingCommentId}
      savingCommentEditId={savingCommentEditId}
      onEditingChange={onEditingChange}
      hovered={hoveredItemId === thread.key || hoveredMarkId === threadMarkId(thread)}
      isClosed={isClosed}
      key={thread.key}
      onAction={onAction}
      onEdit={onEdit}
      onRetryAction={onRetryAction}
      onSelect={() => onSelect(thread.key, thread.anchor?.block_id ?? undefined)}
      onToggle={() => onToggle(thread.key)}
      owner={owner}
      selected={selectedItemId === thread.key}
      pendingAction={pendingActionIds.has(thread.key)}
      replyMutationKey={marginReplySendKey(thread.key)}
      thread={thread}
      viewerLogin={viewerLogin}
    />
  );

  return (
    <div className="space-y-3">
      {drawnAnchored.length === 0 ? null : (
        <section
          aria-label="Anchored comments"
          className="relative"
          ref={region}
          style={{
            minHeight: drawnLayout.height,
          }}
        >
          {drawnAnchored.map((thread) => (
            <div
              key={thread.key}
              onPointerDownCapture={holdPlacement}
              ref={cardRef(thread.key)}
              style={{
                left: 0,
                position: "absolute",
                right: 0,
                top: drawnLayout.topOf(thread.key) + offset,
              }}
            >
              {card(thread)}
            </div>
          ))}
        </section>
      )}
      {discussion.length === 0 ? null : (
        <section aria-label="Discussion" className="space-y-3">
          {discussion.map((thread) => card(thread))}
        </section>
      )}
      {resolvedThreads.length + foldedAskCount === 0 ? null : (
        <>
          <button
            aria-expanded={showResolved}
            className="min-h-11 text-sm font-medium"
            onClick={onToggleResolved}
            type="button"
          >
            Resolved ({resolvedThreads.length + foldedAskCount})
          </button>
          {showResolved ? (
            <section aria-label="Resolved" className="space-y-3">
              {resolvedThreads.map((thread) => card(thread))}
            </section>
          ) : null}
        </>
      )}
    </div>
  );
}
