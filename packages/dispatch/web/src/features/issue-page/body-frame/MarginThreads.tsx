import { type ReactNode, useMemo, useState } from "react";
import { createPortal } from "react-dom";

import { useCardStack } from "../../margin/card-stack";
import { ThreadCard, type ThreadCardProps } from "../../margin/ThreadCard";
import { authorText, pageChrome } from "../page-structure";
import { TEXT_COMMENT_ANSWERS, TEXT_THREAD_WORDS } from "../page-words";
import { useBodyFrame } from "./BodyFrame";
import { useTextCommentComposerState } from "./TextCommentComposer";
import {
  formatThreadQuote,
  layoutMarginThreads,
  type ReaderTextCommentEntry,
  type TextCommentThread,
  textCommentPlacement,
} from "./text-comments";

export interface MarginThreadEntry extends TextCommentThread {
  readonly parentId: string | null;
  /** Positions relative to the main column's top, supplied by its shared read/layout. */
  readonly quoteTop: number;
  readonly nodeTop: number;
  readonly quoteElement?: HTMLElement | null;
  readonly nodeElement?: HTMLElement | null;
}

export type MarginThreadCardProps = Omit<
  ThreadCardProps,
  "anchorNodeId" | "anchorParentId" | "displayQuote" | "expanded" | "rootKind" | "thread"
>;

export interface MarginThreadsProps {
  /** Mount the side instance after all main-column stops. Inline instances belong after each
   * node's facts and before its children (inside MemoSurface for the memo). Only one mode draws. */
  readonly mode: "side" | "inline";
  readonly threads: readonly MarginThreadEntry[];
  /** All controls, deliveries and kept edits remain the existing shared card's own. */
  readonly cardProps: (entry: MarginThreadEntry) => MarginThreadCardProps;
  readonly focusedThreadId?: string;
  readonly onFocusThread?: (id: string) => void;
  /** The same column holds a composer, rather than creating a second document margin. */
  readonly composer?: ReactNode;
  /** MemoSurface's section, not its words wrapper. A portal puts threads below the memo text. */
  readonly inlineHost?: HTMLElement;
}

const threadKey = (entry: MarginThreadEntry) => entry.thread.key;
const anchorElement = (entry: MarginThreadEntry) =>
  entry.orphaned === true || entry.thread.anchor?.orphaned === true
    ? (entry.nodeElement ?? null)
    : (entry.quoteElement ?? entry.nodeElement ?? null);
const placementOf = (entry: MarginThreadEntry) => ({
  pos: 0,
  top:
    entry.orphaned === true || entry.thread.anchor?.orphaned === true
      ? entry.nodeTop
      : entry.quoteTop,
});

/** This adapter never fetches a node or thread. Records arrive with the outline's pages and
 * remain the same objects in every view, including resolved, agent and memo threads. */
export function MarginThreads({
  mode,
  threads,
  cardProps,
  focusedThreadId,
  onFocusThread,
  composer,
  inlineHost,
}: MarginThreadsProps): ReactNode {
  const frame = useBodyFrame();
  const writing = useTextCommentComposerState().selection !== undefined;
  const [selected, setSelected] = useState<string>();
  const focused = focusedThreadId ?? selected;
  const drawn = frame.margin === mode;
  const ordered = useMemo(
    () =>
      layoutMarginThreads(
        threads
          .filter((entry) => textCommentPlacement(entry) === "thread")
          .map((entry) => ({
            entry,
            height: 0,
            key: entry.thread.key,
            nodeTop: entry.nodeTop,
            orphaned: entry.orphaned === true || entry.thread.anchor?.orphaned === true,
            quoteTop: entry.quoteTop,
          }))
      ).map(({ item }) => item.entry),
    [threads]
  );
  const side = drawn && mode === "side";
  const { cardRef, height, region, topOf } = useCardStack(
    side ? ordered : [],
    threadKey,
    placementOf,
    anchorElement
  );
  const pinned = ordered.find((entry) => entry.thread.key === focused);
  // Translate the shared non-overlap stack intact. Nothing is clipped to pin the focused card.
  const shift =
    side && pinned !== undefined ? placementOf(pinned).top - topOf(pinned.thread.key) : 0;
  if (!drawn || (ordered.length === 0 && composer == null)) return null;

  const card = (entry: MarginThreadEntry) => {
    const props = cardProps(entry);
    return (
      <>
        {entry.nodeQuote === undefined ? null : (
          <blockquote className="mb-2 border-l-2 pl-2" {...authorText}>
            {formatThreadQuote(entry.nodeQuote.quote)}
          </blockquote>
        )}
        {entry.nodeQuote?.orphaned === true ? (
          <p {...pageChrome}>{TEXT_COMMENT_ANSWERS.quoteGone}</p>
        ) : null}
        <ThreadCard
          {...props}
          anchorNodeId={entry.nodeId}
          anchorParentId={entry.parentId}
          displayQuote={formatThreadQuote}
          expanded
          hideReplyComposer={props.hideReplyComposer === true || writing}
          onSelect={() => {
            setSelected(entry.thread.key);
            onFocusThread?.(entry.thread.key);
            props.onSelect?.();
          }}
          rootKind={entry.rootKind}
          selected={focused === entry.thread.key}
          thread={entry.thread}
        />
      </>
    );
  };

  if (mode === "inline") {
    const stack = (
      <section
        aria-label={TEXT_THREAD_WORDS.onText}
        className="min-w-0 space-y-2"
        data-inline-threads=""
      >
        {ordered.map((entry) => (
          <div className="min-w-0 w-full" key={entry.thread.key}>
            {card(entry)}
          </div>
        ))}
        {composer}
      </section>
    );
    return inlineHost === undefined ? stack : createPortal(stack, inlineHost);
  }

  return (
    <aside
      aria-label={TEXT_THREAD_WORDS.onText}
      className="relative min-w-0 w-full [overflow-wrap:anywhere]"
      data-margin-column=""
    >
      <section
        aria-label={TEXT_THREAD_WORDS.threads}
        className="relative"
        ref={region}
        style={{ minHeight: Math.max(0, height + shift) }}
      >
        {ordered.map((entry) => (
          <div
            className="absolute inset-x-0 min-w-0"
            key={entry.thread.key}
            ref={cardRef(entry.thread.key)}
            style={{ top: topOf(entry.thread.key) + shift }}
          >
            {card(entry)}
          </div>
        ))}
      </section>
      {composer}
    </aside>
  );
}

/** Mark only the served anchor's actual range. The underline also survives forced colours. */
export function ThreadQuote({
  children,
  focused = false,
  threadId,
}: {
  readonly children: ReactNode;
  readonly focused?: boolean;
  readonly threadId: string;
}): ReactNode {
  return (
    <mark
      data-quote-thread={threadId}
      style={{
        backgroundColor: focused ? "Highlight" : "color-mix(in srgb, Highlight 20%, transparent)",
        color: "inherit",
        textDecorationLine: "underline",
        textDecorationStyle: focused ? "double" : "solid",
      }}
      title="Comment on this text"
    >
      {children}
    </mark>
  );
}

/** Contents uses the same reader index for every view, not a second filtered comment list. */
export function ReaderTextCommentLink({
  children,
  entry,
  href,
}: {
  readonly children: ReactNode;
  readonly entry: ReaderTextCommentEntry;
  readonly href: string;
}): ReactNode {
  return (
    <a
      data-comment-entry=""
      data-comment-target-kind={entry.targetKind}
      data-to={entry.id}
      href={href}
    >
      {children}
    </a>
  );
}
