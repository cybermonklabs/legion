import type { DispatchReadingSurface } from "@legion/contracts";
import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";

import type { DisplayTree } from "../../api/types";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE } from "../../lib/inbox-open-end";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { markdownClassName } from "./markdown-engine";
import { paintInlineMarkdown } from "./paint-inline-markdown";
import { usePlainHeadline } from "./plain-text";
import { RecordIssue } from "./role-holders";
import { SEARCH_HIGHLIGHT_SELECTOR, SearchHighlightClassName } from "./search-highlight";
import type { TaskCommentScope } from "./task-comments";
import type { TextSource } from "./text-references";
import { sameDisplayTree } from "./tree-fragment";
import { useOnWordsComplete } from "./useOnWordsComplete";
import { type DecorateMarkdown, useRenderedMarkdown } from "./useRenderedMarkdown";
import { useTextReferences } from "./useTextReferences";

const CLAMP_CLASS: Record<1 | 2 | 3, string> = {
  1: "line-clamp-1",
  2: "line-clamp-2",
  3: "line-clamp-3",
};

export function MarkdownPreview(props: MarkdownPreviewProps): ReactNode {
  const { fullTitle = false, markdown, source, surface, taskComments, tree } = props;
  const { reads, text: headline } = usePlainHeadline(
    fullTitle === true ? tree : undefined,
    fullTitle === true ? markdown : undefined,
    { source, surface, taskComments }
  );
  const title = typeof fullTitle === "string" ? fullTitle : headline?.text;
  const inboxOpenTiming = useInboxOpenElementTiming();
  const shows = inboxOpenTiming === undefined ? undefined : `${inboxOpenTiming}\0${markdown}`;
  const [completed, setCompleted] = useState<string>();
  const complete = useCallback(() => setCompleted(shows), [shows]);
  if (shows === undefined) {
    return (
      <PreviewRoot {...props} title={title}>
        {reads}
      </PreviewRoot>
    );
  }
  const done = completed === shows;
  return (
    <PreviewRoot
      {...props}
      inboxOpenTiming={inboxOpenTiming}
      key={`${shows}\0${done ? 1 : 0}`}
      onComplete={done ? undefined : complete}
      title={title}
    >
      {reads}
    </PreviewRoot>
  );
}

interface MarkdownPreviewProps {
  className?: string;
  elementTiming?: string;
  fullTitle?: boolean | string;
  highlightClassName?: string;
  lead?: string;
  lines: 1 | 2 | 3;
  linkLook?: "text";
  markdown: string;
  onTextPaint?: (hasWords: boolean) => void;
  source?: TextSource;
  trail?: string;
  surface?: DispatchReadingSurface;
  taskComments: TaskCommentScope;
  tree?: DisplayTree;
  wholeText?: boolean;
}

function PreviewRoot({
  className = "",
  elementTiming,
  highlightClassName = "",
  inboxOpenTiming,
  lead,
  lines,
  linkLook,
  markdown,
  onComplete,
  onTextPaint,
  children,
  source,
  taskComments,
  title,
  trail,
  tree,
  wholeText = false,
}: MarkdownPreviewProps & {
  children: ReactNode;
  inboxOpenTiming?: string;
  onComplete?: () => void;
  title: string | undefined;
}): ReactNode {
  const root = useRef<HTMLSpanElement>(null);
  const paint = useRef<
    | {
        markdown: string;
        tree: DisplayTree | undefined;
        lead: string | undefined;
        hasWords: boolean;
      }
    | undefined
  >(undefined);
  const syncTiming = useCallback(() => {
    const element = root.current;
    if (element === null || inboxOpenTiming !== undefined) return;
    const drawn = paint.current;
    const mark =
      drawn?.markdown === markdown &&
      sameDisplayTree(drawn.tree, tree) &&
      drawn.lead === lead &&
      drawn.hasWords
        ? (elementTiming ?? null)
        : null;
    if (element.getAttribute("elementtiming") === mark) return;
    if (mark === null) element.removeAttribute("elementtiming");
    else element.setAttribute("elementtiming", mark);
  }, [elementTiming, inboxOpenTiming, lead, markdown, tree]);
  const textPaint = (current: boolean) => {
    if (!current) {
      paint.current = undefined;
      syncTiming();
      return;
    }
    const element = root.current;
    if (element === null) return;
    const hasWords = Boolean(element.textContent?.trim());
    paint.current = { markdown, tree, lead, hasWords };
    syncTiming();
    onTextPaint?.(hasWords);
  };
  const decorate = useCallback<DecorateMarkdown>(
    (element) => {
      if (linkLook === "text") {
        for (const link of element.querySelectorAll("[data-markdown-link]")) {
          link.setAttribute("data-link-look", "text");
        }
      }
      if (highlightClassName !== "") {
        for (const mark of element.querySelectorAll<HTMLElement>(SEARCH_HIGHLIGHT_SELECTOR)) {
          mark.className = highlightClassName;
        }
      }
      if (lead !== undefined && lead !== "") {
        element.prepend(document.createTextNode(lead));
      }
      if (trail !== undefined && trail !== "") {
        element.append(document.createTextNode(trail));
      }
    },
    [highlightClassName, lead, linkLook, trail]
  );
  const references = useTextReferences(markdown, source, { wholeText });
  const { isFallback, isPending, portals } = useRenderedMarkdown(
    root,
    markdown,
    tree,
    paintInlineMarkdown,
    {
      pictures: "inline",
      decorate,
      inInboxScope: inboxOpenTiming !== undefined,
      onRendered: textPaint,
      rawHtml: "text",
      references,
      taskComments,
      wholeText,
    }
  );
  useLayoutEffect(syncTiming, [syncTiming]);
  useOnWordsComplete(root, onComplete);
  const timing =
    inboxOpenTiming === undefined
      ? {}
      : { [INBOX_OPEN_TEXT_BOX_ATTRIBUTE]: "", elementtiming: inboxOpenTiming };
  return (
    <span
      className={`${CLAMP_CLASS[lines]} ${markdownClassName} max-w-none ${className}`}
      data-markdown-fallback={isFallback || undefined}
      data-markdown-pending={isPending || undefined}
      data-markdown-preview=""
      ref={root}
      title={title}
      {...timing}
    >
      {children}
      <SearchHighlightClassName.Provider value={highlightClassName}>
        <RecordIssue.Provider value={source?.issue}>{portals}</RecordIssue.Provider>
      </SearchHighlightClassName.Provider>
    </span>
  );
}
