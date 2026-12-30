import { useQuery } from "@tanstack/react-query";
import {
  type CSSProperties,
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useEffect,
  useLayoutEffect,
  useState,
} from "react";

import { issueCommentsKey, whoAmIQuery } from "../../api/queries";
import { useHeldThroughPress } from "../../hooks/useHeldThroughPress";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import {
  heldMarginReply,
  marginReplySendKey,
  useMarginHeldReplyIds,
} from "../margin/margin-context";
import { ThreadCard } from "../margin/ThreadCard";
import {
  type MarginOwner,
  type ThreadComment,
  useMarginCommentActions,
  useMarginCommentEdit,
} from "../margin/useMarginItems";
import { postDeletion } from "../refs/post-marks";
import { EVENT_FRESH } from "../refs/reference-target";
import { quoteInto } from "../threads/quote-reply";
import type { AddressedTextThread } from "./text-comment-landing";

export const TextMarginThread = createContext<AddressedTextThread | undefined>(undefined);
export const KeepTextMargin = createContext<(landing?: AddressedTextThread) => void>(() => {});

function quoteLine(words: HTMLElement, quote: string): DOMRect | undefined {
  if (quote === "") return undefined;
  const text = words.textContent ?? "";
  const offset = text.indexOf(quote);
  if (offset < 0 || text.indexOf(quote, offset + 1) >= 0) return undefined;
  const walker = document.createTreeWalker(words, NodeFilter.SHOW_TEXT);
  const range = document.createRange();
  const end = offset + quote.length;
  let at = 0;
  let started = false;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    const after = at + (node.textContent?.length ?? 0);
    if (!started && offset < after) {
      range.setStart(node, offset - at);
      started = true;
    }
    if (started && end <= after) {
      range.setEnd(node, end - at);
      return range.getClientRects()[0];
    }
    at = after;
  }
  return undefined;
}

function useQuoteTop(
  row: RefObject<HTMLDivElement | null>,
  words: RefObject<HTMLDivElement | null>,
  quote: string | undefined,
  block: string | null | undefined
): number {
  const [top, setTop] = useState(0);
  useEffect(() => {
    const box = row.current;
    const prose = words.current;
    if (box === null || prose === null) return;
    const place = () => {
      const anchored =
        block == null
          ? prose
          : (prose.querySelector<HTMLElement>(`[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(block)}"]`) ??
            prose);
      const line = quote === undefined ? undefined : quoteLine(anchored, quote);
      const lineTop = line === undefined ? prose.getBoundingClientRect().top : line.top;
      setTop(Math.max(0, lineTop - box.getBoundingClientRect().top));
    };
    place();
    const resize = new ResizeObserver(place);
    resize.observe(prose);
    const update = new MutationObserver(place);
    update.observe(prose, { characterData: true, childList: true, subtree: true });
    return () => {
      resize.disconnect();
      update.disconnect();
    };
  }, [block, quote, row, words]);
  return top;
}

export function TextMargin({
  isClosed,
  landing,
  row,
  words,
}: {
  readonly isClosed: boolean;
  readonly landing: AddressedTextThread;
  readonly row: RefObject<HTMLDivElement | null>;
  readonly words: RefObject<HTMLDivElement | null>;
}): ReactNode {
  const { artifactSlug, issueKey, named, thread } = landing;
  const owner: MarginOwner = { key: issueKey, kind: "issue" };
  const actions = useMarginCommentActions(owner, issueCommentsKey(issueKey));
  const viewerLogin = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login ?? "";
  const [editing, setEditing] = useState<string>();
  const { onEdit, savingCommentEditId } = useMarginCommentEdit(actions.editComment);
  const keep = useContext(KeepTextMargin);
  const held = heldMarginReply(thread, useMarginHeldReplyIds());
  const [replyOpenByReader, setReplyOpen] = useState<boolean>();
  const replyOpen = replyOpenByReader ?? (held !== undefined && postDeletion(held) === null);
  const [replyTo, setReplyTo] = useState<{ address: string; post: ThreadComment | undefined }>();
  const addressedReply = thread.replies.find(
    (reply) => reply.id === named && postDeletion(reply) === null
  );
  const selected =
    replyTo !== undefined && (replyOpen || replyTo.address === named)
      ? replyTo.post
      : (held ?? addressedReply);
  const replyTarget = thread.replies.find((reply) => reply.id === selected?.id) ?? selected;
  const replyMutationKey = marginReplySendKey(replyTarget?.id ?? thread.key);
  const openReply = () => {
    const focused = window.document.activeElement?.getAttribute("data-issue-comment-result");
    const focusedReply = thread.replies.find((reply) => reply.id === focused);
    const target = focused === thread.key ? undefined : (focusedReply ?? replyTarget);
    if (target !== undefined && postDeletion(target) !== null) return undefined;
    setReplyTo({ address: named, post: target });
    setReplyOpen(true);
    return marginReplySendKey(target?.id ?? thread.key);
  };
  const toggleReply = () => {
    if (replyOpen) {
      setReplyTo({ address: named, post: replyTarget });
      setReplyOpen(false);
    } else {
      openReply();
    }
  };
  const quoteReply = (blocks: readonly string[]) => {
    const key = replyOpen ? replyMutationKey : openReply();
    if (key !== undefined) quoteInto(key, blocks);
  };
  const editorOpen = replyOpen || editing !== undefined;
  useLayoutEffect(() => {
    if (!editorOpen) return;
    keep(landing);
    return () => keep();
  }, [editorOpen, keep, landing]);
  const quote = thread.anchor?.orphaned === false ? thread.anchor.quote : undefined;
  const top = useQuoteTop(row, words, quote, thread.anchor?.block_id);
  const { drawn, holdThroughPress } = useHeldThroughPress(top);
  return (
    <aside
      aria-label="Comments on text"
      className="min-w-0 self-start @min-[56rem]/issue-tree:pt-[var(--text-margin-top)]"
      data-text-margin=""
      onPointerDownCapture={holdThroughPress}
      style={{ "--text-margin-top": `${drawn}px` } as CSSProperties}
    >
      <ThreadCard
        actionFailure={actions.actionFailures.get(thread.key)}
        artifactSlug={artifactSlug}
        currentReplyId={named}
        editingCommentId={editing}
        expanded
        hovered={false}
        isClosed={isClosed}
        onAction={(id, kind) => actions.mutateItem({ id, kind })}
        onEdit={onEdit}
        onEditingChange={setEditing}
        onQuoteReply={quoteReply}
        onRetryAction={actions.retryItem}
        onToggle={toggleReply}
        owner={owner}
        pendingAction={actions.pendingActionIds.has(thread.key)}
        pulseOrphanBlock={false}
        replyMutationKey={replyMutationKey}
        replyOpen={replyOpen}
        replyTarget={replyTarget}
        savingCommentEditId={savingCommentEditId}
        thread={thread}
        viewerLogin={viewerLogin}
      />
    </aside>
  );
}
