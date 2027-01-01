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
import { useMarginHeldReplyIds } from "../margin/margin-context";
import { ThreadCard } from "../margin/ThreadCard";
import {
  type MarginOwner,
  type ThreadComment,
  useMarginCommentActions,
  useMarginCommentEdit,
} from "../margin/useMarginItems";
import { useMarginReply } from "../margin/useMarginReply";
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

function namesAgent(
  { author }: ThreadComment,
  mentions: NonNullable<ThreadComment["mentions"]>
): boolean {
  return author.kind === "session" || mentions.length > 0;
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
  const actions = useMarginCommentActions(owner, issueCommentsKey(issueKey), [
    thread.root.comment,
    ...thread.replies,
  ]);
  const viewerLogin = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login ?? "";
  const [editing, setEditing] = useState<string>();
  const { onEdit, savingCommentEditId } = useMarginCommentEdit(actions.editComment);
  const keep = useContext(KeepTextMargin);
  const held = useMarginHeldReplyIds();
  const reply = useMarginReply(thread, { expanded: true, held, named });
  const openReply = (mentionAgent: boolean) => {
    const active = window.document.activeElement;
    const editorPost = active
      ?.closest("[data-thread-reply-editor]")
      ?.getAttribute("data-thread-reply-editor");
    const focusedPost = active?.matches("[data-thread-reply]")
      ? undefined
      : active?.closest("[data-issue-comment-result]")?.getAttribute("data-issue-comment-result");
    const target = editorPost ?? focusedPost ?? named;
    if (reply.isOpen && reply.post?.id === target) {
      const field = active
        ?.closest("[data-text-margin]")
        ?.querySelector<HTMLTextAreaElement>("[data-thread-reply-editor] textarea:not(:disabled)");
      if (
        mentionAgent &&
        namesAgent(reply.post, reply.post.mentions ?? []) &&
        !(reply.mentions !== undefined && namesAgent(reply.post, reply.mentions)) &&
        field?.value === ""
      ) {
        return reply.open(target, { mentionAgent });
      }
      field?.focus();
      return reply.mutationKey;
    }
    for (const post of [target, named, thread.key]) {
      const key = reply.open(post, { mentionAgent });
      if (key !== undefined) return key;
    }
    return undefined;
  };
  const quoteReply = (blocks: readonly string[]) => {
    const key = reply.isOpen ? reply.mutationKey : openReply(false);
    if (key !== undefined) quoteInto(key, blocks);
  };
  const editorOpen = reply.isOpen || editing !== undefined;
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
        onAction={(id, kind) =>
          actions.mutateItem(
            kind === "reject" ? { anchor: thread.root.comment.anchor, id, kind } : { id, kind }
          )
        }
        onEdit={onEdit}
        onEditingChange={setEditing}
        onOpenReply={() => openReply(true)}
        onQuoteReply={quoteReply}
        onRetryAction={actions.retryItem}
        onToggle={reply.close}
        owner={owner}
        pendingAction={actions.pendingActionIds.has(thread.key)}
        pulseOrphanBlock={false}
        reply={reply}
        savingCommentEditId={savingCommentEditId}
        thread={thread}
        viewerLogin={viewerLogin}
      />
    </aside>
  );
}
