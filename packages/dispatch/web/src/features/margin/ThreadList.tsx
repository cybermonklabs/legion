import { DisclosureButton } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";

import { ownStopOf } from "../../components/focus-place";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import type { SaveCommentEdit } from "../conversation/send-request";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { placeInView } from "../doc/readers-place";
import { useCardStack } from "./card-stack";
import { marginReplySendKey } from "./margin-context";
import { ThreadCard } from "./ThreadCard";
import { cardInMargin } from "./useCardHold";
import type { CommentActionFailure } from "./useCommentActionQueue";
import {
  type MarginItemAction,
  type MarginOwner,
  type MarkPlacement,
  type Thread,
  threadMarkId,
} from "./useMarginItems";

interface ThreadListProps {
  actionFailures: ReadonlyMap<string, CommentActionFailure>;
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
  actionFailures,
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

  const list = useRef<HTMLDivElement>(null);
  const [arrived, setArrived] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (arrived !== null && arrived.closest('[aria-label="Resolved"]') !== null) {
      placeInView(arrived, { block: "nearest" });
    }
  }, [arrived]);
  const cardMoved = useFocusHandOff((left) => {
    const key = left.dataset.threadPlace;
    const moved =
      list.current === null || key === undefined ? null : cardInMargin(list.current, key);
    if (moved === null) return undefined;
    setArrived(moved);
    return ownStopOf(moved);
  });

  const card = (thread: Thread, composerClassName?: string) => (
    <ThreadCard
      actionFailure={actionFailures.get(thread.key)}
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

  const inPlace = (thread: Thread, drawn: ReactNode = card(thread)) => (
    <div data-thread-place={thread.key} key={thread.key} ref={cardMoved}>
      {drawn}
    </div>
  );

  return (
    <div className="space-y-3" ref={list}>
      {anchored.length === 0 ? null : (
        <section
          aria-label="Anchored comments"
          className="relative"
          ref={region}
          style={{
            minHeight: height,
          }}
        >
          {anchored.map((thread) =>
            inPlace(
              thread,
              <div
                ref={cardRef(thread.key)}
                style={{
                  left: 0,
                  position: "absolute",
                  right: 0,
                  top: topOf(thread.key),
                }}
              >
                {card(thread)}
              </div>
            )
          )}
        </section>
      )}
      {discussion.length === 0 ? null : (
        <section aria-label="Discussion" className="space-y-3">
          {discussion.map((thread) => inPlace(thread))}
        </section>
      )}
      {resolvedThreads.length + foldedAskCount === 0 ? null : (
        <>
          <DisclosureButton onClick={onToggleResolved} open={showResolved}>
            {`Resolved (${resolvedThreads.length + foldedAskCount})`}
          </DisclosureButton>
          {showResolved ? (
            <section aria-label="Resolved" className="space-y-3">
              {resolvedThreads.map((thread) => inPlace(thread))}
            </section>
          ) : (
            resolvedThreads
              .filter((thread) => actionFailures.has(thread.key))
              .map((thread) => inPlace(thread))
          )}
        </>
      )}
    </div>
  );
}
