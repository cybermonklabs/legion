import { DisclosureButton } from "@legion/design/ui";
import {
  type ReactNode,
  type RefCallback,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { ownStopOf } from "../../components/focus-place";
import { useFocusHandOff, useHandOn } from "../../hooks/useFocusHandOff";
import { placeInView } from "../../lib/readers-place";
import type { SaveCommentEdit } from "../conversation/send-request";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { useCardStack } from "./card-stack";
import { useMarginHeldReplyIds } from "./margin-context";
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
import { useListedReplies } from "./useMarginReply";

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

interface LeftReplyBox {
  readonly direction: HTMLTextAreaElement["selectionDirection"];
  readonly end: number;
  readonly post: string;
  readonly start: number;
}

function useReplyBoxHandOff(list: RefObject<HTMLElement | null>): RefCallback<HTMLElement> {
  const handOn = useHandOn(({ direction, end, post, start }: LeftReplyBox) => {
    const box = list.current?.querySelector<HTMLTextAreaElement>(
      `[data-thread-reply-editor="${CSS.escape(post)}"] textarea`
    );
    box?.setSelectionRange(start, end, direction);
    return box;
  });
  return useCallback(
    (element: HTMLElement | null) => {
      if (element === null) return undefined;
      return () => {
        const box = element.querySelector("textarea");
        const post = element.firstElementChild?.getAttribute("data-thread-reply-editor");
        if (box === null || post == null || !element.contains(document.activeElement)) return;
        const { selectionDirection: direction, selectionEnd: end, selectionStart: start } = box;
        handOn({ direction, end, post, start });
      };
    },
    [handOn]
  );
}

type HeldFocus =
  | { readonly element: HTMLElement; readonly range?: undefined }
  | {
      readonly element: HTMLInputElement | HTMLTextAreaElement;
      readonly range: readonly [number, number, "backward" | "forward" | "none"];
    };

function focusIn(box: HTMLElement): HeldFocus | undefined {
  const element = document.activeElement;
  if (!(element instanceof HTMLElement) || !box.contains(element)) return undefined;
  if (!(element instanceof HTMLTextAreaElement || element instanceof HTMLInputElement)) {
    return { element };
  }
  const { selectionDirection, selectionEnd, selectionStart } = element;
  if (selectionStart === null || selectionEnd === null) return { element };
  return { element, range: [selectionStart, selectionEnd, selectionDirection ?? "none"] };
}

interface StateKeepingParent {
  moveBefore(node: Node, child: Node | null): void;
}

function keepsState(parent: HTMLElement): parent is HTMLElement & StateKeepingParent {
  return "moveBefore" in parent && parent.isConnected;
}

function moveBox(into: HTMLElement, box: HTMLElement): void {
  if (box.parentNode === into) return;
  const held = focusIn(box);
  if (keepsState(into) && box.isConnected) {
    into.moveBefore(box, null);
  } else {
    into.append(box);
  }
  if (held === undefined || document.activeElement === held.element) return;
  held.element.focus({ preventScroll: true });
  if (held.range !== undefined) held.element.setSelectionRange(...held.range);
}

function useCardBoxes(
  open: readonly Thread[],
  park: RefObject<HTMLElement | null>
): {
  readonly boxFor: (key: string) => HTMLElement;
  readonly slot: (key: string) => RefCallback<HTMLElement>;
} {
  const boxes = useRef(new Map<string, HTMLElement>());
  const slots = useRef(new Map<string, RefCallback<HTMLElement>>());
  const staying = useRef<ReadonlySet<string>>(new Set());
  staying.current = new Set(open.map(threadKey));
  const boxFor = useCallback((key: string) => {
    let box = boxes.current.get(key);
    if (box === undefined) {
      box = document.createElement("div");
      box.style.display = "contents";
      boxes.current.set(key, box);
    }
    return box;
  }, []);
  const slot = useCallback(
    (key: string) => {
      let ref = slots.current.get(key);
      if (ref === undefined) {
        ref = (element: HTMLElement | null) => {
          if (element === null) return undefined;
          const box = boxFor(key);
          moveBox(element, box);
          return () => {
            if (box.parentNode !== element || park.current === null) return;
            if (staying.current.has(key)) moveBox(park.current, box);
          };
        };
        slots.current.set(key, ref);
      }
      return ref;
    },
    [boxFor, park]
  );
  useLayoutEffect(() => {
    const kept = new Set(open.map(threadKey));
    for (const [key, box] of boxes.current) {
      if (kept.has(key)) continue;
      box.remove();
      boxes.current.delete(key);
      slots.current.delete(key);
    }
  }, [open]);
  return { boxFor, slot };
}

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
  const expandedThread = useMemo(
    () =>
      expandedThreadKey === undefined
        ? undefined
        : [...threads, ...resolvedThreads].find((thread) => thread.key === expandedThreadKey),
    [expandedThreadKey, resolvedThreads, threads]
  );
  const replyIn = useListedReplies(expandedThread, useMarginHeldReplyIds());
  const list = useRef<HTMLDivElement>(null);
  const replyBoxMoved = useReplyBoxHandOff(list);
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
  const { boxFor, slot } = useCardBoxes(threads, list);

  const [arrived, setArrived] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (arrived !== null) placeInView(arrived, { block: "nearest" });
  }, [arrived]);
  const cardMoved = useFocusHandOff((left) => {
    const key = left.dataset.threadPlace;
    const moved =
      list.current === null || key === undefined ? null : cardInMargin(list.current, key);
    if (moved === null) return undefined;
    setArrived(moved);
    return moved.contains(document.activeElement) ? undefined : ownStopOf(moved);
  });

  const card = (thread: Thread, composerClassName?: string) => {
    const expanded = expandedThreadKey === thread.key;
    const reply = replyIn(thread);
    return (
      <ThreadCard
        actionFailure={actionFailures.get(thread.key)}
        artifactSlug={artifactSlug}
        composerClassName={composerClassName}
        expanded={expanded}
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
        onToggle={() => {
          if (!expanded && reply.post !== undefined) reply.open(reply.post.id);
          onToggle(thread.key);
        }}
        owner={owner}
        selected={selectedItemId === thread.key}
        pendingAction={pendingActionIds.has(thread.key)}
        reply={reply}
        replyBoxRef={replyBoxMoved}
        thread={thread}
        viewerLogin={viewerLogin}
      />
    );
  };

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
                <div className="contents" ref={slot(thread.key)} />
              </div>
            )
          )}
        </section>
      )}
      {discussion.length === 0 ? null : (
        <section aria-label="Discussion" className="space-y-3">
          {discussion.map((thread) =>
            inPlace(thread, <div className="contents" ref={slot(thread.key)} />)
          )}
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
      {threads.map((thread) => createPortal(card(thread), boxFor(thread.key), thread.key))}
    </div>
  );
}
