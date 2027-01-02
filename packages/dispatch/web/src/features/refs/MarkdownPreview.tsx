import type { DispatchReadingSurface, DisplayTree } from "@legion/contracts";
import { type ReactNode, useCallback, useLayoutEffect, useRef } from "react";

import type { DecorateMarkdown } from "./markdown-anchors";
import { markdownClassName, plainHeadlineText } from "./markdown-engine";
import { paintAgentInlineMarkdown, paintInlineMarkdown } from "./paint-inline-markdown";
import { usePlainHeadline } from "./plain-text";
import { RecordIssue } from "./role-holders";
import { SEARCH_HIGHLIGHT_SELECTOR, SearchHighlightClassName } from "./search-highlight";
import type { TaskCommentScope } from "./task-comments";
import { isSessionPost, type TextSource } from "./text-references";
import { sameDisplayTree } from "./tree-fragment";
import { MarkdownPortals, useRenderedMarkdown } from "./useRenderedMarkdown";
import { useTextReferences } from "./useTextReferences";

const CLAMP_CLASS: Record<1 | 2 | 3, string> = {
  1: "line-clamp-1",
  2: "line-clamp-2",
  3: "line-clamp-3",
};

export function MarkdownPreview({
  className = "",
  elementTiming,
  fetchProjectKeys = false,
  fullTitle = false,
  highlightClassName = "",
  lead,
  lines,
  linkLook,
  markdown,
  onTextPaint,
  source,
  trail,
  surface,
  taskComments,
  tree,
  wholeText = false,
}: {
  className?: string;
  elementTiming?: string;
  fetchProjectKeys?: boolean;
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
    const drawn = paint.current;
    const mark =
      drawn?.markdown === markdown &&
      sameDisplayTree(drawn.tree, tree) &&
      drawn.lead === lead &&
      drawn.hasWords
        ? (elementTiming ?? null)
        : null;
    if (element === null || element.getAttribute("elementtiming") === mark) return;
    if (mark === null) element.removeAttribute("elementtiming");
    else element.setAttribute("elementtiming", mark);
  }, [elementTiming, lead, markdown, tree]);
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
  const references = useTextReferences(markdown, source, { fetchProjectKeys, wholeText });
  const { isFallback, isPending, portals } = useRenderedMarkdown(
    root,
    markdown,
    tree,
    isSessionPost(source) ? paintAgentInlineMarkdown : paintInlineMarkdown,
    {
      pictures: "inline",
      decorate,
      onRendered: textPaint,
      rawHtml: "text",
      references,
      taskComments,
      wholeText,
    }
  );
  useLayoutEffect(syncTiming, [syncTiming]);
  const { reads, text: title } = usePlainHeadline(
    fullTitle === true ? tree : undefined,
    fullTitle === true ? markdown : undefined,
    { source, surface, taskComments }
  );
  return (
    <span
      className={`${CLAMP_CLASS[lines]} ${markdownClassName} max-w-none ${className}`}
      data-markdown-fallback={isFallback || undefined}
      data-markdown-pending={isPending || undefined}
      data-markdown-preview=""
      ref={root}
      title={typeof fullTitle === "string" ? fullTitle : plainHeadlineText(title)}
    >
      {reads}
      {}
      <SearchHighlightClassName.Provider value={highlightClassName}>
        <RecordIssue.Provider value={source?.issue}>
          <MarkdownPortals {...portals} />
        </RecordIssue.Provider>
      </SearchHighlightClassName.Provider>
    </span>
  );
}
