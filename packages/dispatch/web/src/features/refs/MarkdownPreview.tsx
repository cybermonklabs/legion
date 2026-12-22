import type { DispatchReadingSurface } from "@legion/contracts";
import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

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
import { type DecorateMarkdown, useRenderedMarkdown } from "./useRenderedMarkdown";
import { useTextReferences } from "./useTextReferences";

/** How many rendered lines a preview shows before the browser cuts it. Tailwind's `line-clamp-N`
 *  utilities are literal class names here so its scanner emits each rule. Each sets the
 *  `display` the clamp needs, so the root carries no `display` utility of its own: `.block` is
 *  emitted after them in the same layer and would win, and nothing would clamp. */
const CLAMP_CLASS: Record<1 | 2 | 3, string> = {
  1: "line-clamp-1",
  2: "line-clamp-2",
  3: "line-clamp-3",
};

/**
 * A line or two of Markdown someone wrote, formatted and then cut to fit: a search hit's
 * snippet, a hover card's body, a reply quote, a margin card's collapsed root. A stored text is
 * drawn from `tree`, the reading Go made of it, with the same engine and schema as
 * `MarkdownBody`, so bold, code, links and `dispatch://` references render as they do in the
 * full body, and block structure (a heading, a list, a second paragraph) collapses onto one run
 * of inline content as `MarkdownBody`'s `inline` variant does. The clamp is CSS on the rendered
 * element, after the drawing, so a cut never leaves half a mark: the reader sees `**held**` as
 * bold "held" cut by an ellipsis where it overflows, never a stray `**`. A caller that shows
 * only the start of a text cuts the tree, never the markdown (`tree-fragment.ts`), so no cut
 * can leave a dangling delimiter for anything to balance. A Dispatch picture shows as its
 * thumbnail beside its caption (`DispatchPicture`'s `inline`), as `MarkdownBody`'s `inline`
 * variant shows it.
 *
 * Whether a reference in it is a live link is its host's property, never a prop here: a preview
 * drawn inside a link or a button reads as links that are none (`useRenderedMarkdown`'s
 * `inertLinks`), since the host is the one thing a click follows, and a preview a reader reads
 * as a record keeps them real. A host says which it is once, for everything under it
 * (`ReferenceHostIs`).
 * A search row's `linkLook="text"` removes the link styling from those inert links without
 * changing what the host links or what the references display.
 *
 * `lines` is the clamp (`1` is `truncate`-like but keeps the inline markup; `2` and `3` wrap
 * then clamp). `className` styles the element, whose `display` is the clamp's own, so a parent
 * that needs a flex item passes `min-w-0` there as it would for any block.
 * `highlightClassName` styles each run the server marked as matching a search, which rides in
 * the snippet's own tree (`SEARCH_HIGHLIGHT_SELECTOR`). Every mark stays on the words where the
 * server put it, wherever those words are drawn, a reference's included; only a title a
 * reference draws in place of words a mark fell in is marked, whole (`RefLink`), since no
 * character of it is one the server matched. Until the engine has answered (one
 * pre-paint commit once it is loaded on the page) the element is empty; a text with no tree
 * that is too long for the page's own thread holds its own source, clamped, marked
 * `data-markdown-pending`, until the parse worker answers (`markdown-engine.ts`); and when the
 * engine cannot load, or the tree does not fit its schema, the literal source renders as text
 * with `data-markdown-fallback`, as `MarkdownBody` does.
 *
 * A bare issue key, and a `#` and the id of a question block of `source`'s document, read as
 * references too, and link where they name something (`useTextReferences`), as in a full body.
 * A caller whose text is a whole stored text says so (`wholeText`), as it does to `MarkdownBody`.
 *
 * A copy of a selection that holds a reference the preview drew writes the reference's address,
 * as a copy of a full body does (`copy-references.ts`): the Conversation's collapsed card, which
 * is a turn's whole default view there, is such a preview.
 *
 * Inside the selected Inbox result's scope (`useInboxOpenElementTiming`) the element is the text
 * box Chromium times the preview's words in (`INBOX_OPEN_TEXT_BOX_ATTRIBUTE`), wherever the
 * preview is drawn there: a reference card's, a reply quote's. Chromium times an element's first
 * paint of words only, so the element is built again for each identifier and each text, and once
 * more where its words stand complete only after it was drawn: a text still parsing shows its
 * source first, and one whose engine is still loading shows nothing. Outside a scope it carries
 * none of this.
 */
export function MarkdownPreview(props: MarkdownPreviewProps): ReactNode {
  const { fullTitle = false, markdown, source, surface, taskComments, tree } = props;
  // The whole text for a pointer reader is the one plain-text projection, where a reference
  // reads as its target's own name rather than as its short form (`PlainText`), by the facts
  // the body beside it is drawn with: the record the text is (`source`), and what its markdown
  // cites. A text with no tree is one Dispatch does not store, and its own source is all that
  // projection can read (`useMarkdownHeadline`).
  const { reads, text: title } = usePlainHeadline(
    fullTitle ? tree : undefined,
    fullTitle ? markdown : undefined,
    { source, surface, taskComments }
  );
  const inboxOpenTiming = useInboxOpenElementTiming();
  const shows = inboxOpenTiming === undefined ? undefined : `${inboxOpenTiming}\0${markdown}`;
  /** The identifier and text whose words stood complete only after their element was drawn. */
  const [completed, setCompleted] = useState<string>();
  const complete = useCallback(() => setCompleted(shows), [shows]);
  if (shows === undefined) return <PreviewRoot {...props} reads={reads} title={title?.text} />;
  // Built once more, and never again for this identifier and text: the root built then can be
  // drawn pending again where the engine no longer holds the text's parse, and each completion
  // would ask for another root, and another parse.
  const done = completed === shows;
  return (
    <PreviewRoot
      {...props}
      inboxOpenTiming={inboxOpenTiming}
      key={`${shows}\0${done ? 1 : 0}`}
      onComplete={done ? undefined : complete}
      reads={reads}
      title={title?.text}
    />
  );
}

interface MarkdownPreviewProps {
  /** Styles the element: its place in a layout, a margin, a colour. Not its size: a `text-*` or
   *  `leading-*` utility here is overridden by `.dispatch-markdown`'s `font-size: inherit;
   *  line-height: inherit` (styles.css), a rule in no layer, so a caller that sizes the text
   *  sets the size on a wrapper around the preview. A host that cuts the line itself, as a
   *  `truncate` line does, passes `inline`: the preview is then the host's inline text and the
   *  host's ellipsis ends it, where under a `white-space: nowrap` host the clamp would have no
   *  second line to cut and would clip the words with no ellipsis. */
  className?: string;
  /** The `elementtiming` the element takes once a paint of the current text shows words, outside
   *  an Inbox scope; inside one the element carries the open's identifier instead. */
  elementTiming?: string;
  /** Whether a pointer reader sees the whole text on hover, for a surface whose text is long
   *  enough to be cut: its plain words, as `TruncatedText`'s `title` offers, never its source. */
  fullTitle?: boolean;
  highlightClassName?: string;
  /** The app's own words before the text, plain and never parsed: a reply quote's
   *  `Replying to Planner — `. Clamped with the text as one line. */
  lead?: string;
  lines: 1 | 2 | 3;
  /** Show inert links as surrounding text instead of styling them as links. */
  linkLook?: "text";
  markdown: string;
  /** Whether the finished preview contains nonblank text, not markup or image attributes. */
  onTextPaint?: (hasWords: boolean) => void;
  /** The record this text is - the ask, comment, message or document version whose text it is
   *  (`TextSource`); none for text of no record, which links no `#id`. */
  source?: TextSource;
  /** The app's own mark after the text, plain and never parsed: the "…" of a search hit's snippet
   *  that the server cut out of a longer text. Clamped with the text, so a text the clamp cuts
   *  shows the clamp's own ellipsis alone. */
  trail?: string;
  /** The row of the reading list this preview is drawn on (`DISPATCH_READING_SURFACES`). The
   *  preview draws nothing from it: it names the surface a mount draws, which is how the list's
   *  unit test ties each mount to its row (`surface-lists.test.ts`), and the plain-text title
   *  is drawn on the same surface. */
  surface?: DispatchReadingSurface;
  /** Which `<!-- -->` nodes of `tree` are the task form's comment, which the preview and its
   *  title draw as nothing (`TaskCommentScope`): `WHOLE_TEXT` for a complete stored text and the
   *  producer's cut scope for a tree or text cut out of one. */
  taskComments: TaskCommentScope;
  /** The reading Go made of this stored text, which the preview draws; absent only for a text
   *  Dispatch does not store (`MarkdownBody`). */
  tree?: DisplayTree;
  /** Whether `markdown` is a whole stored text read from its start (`TextExtent.wholeText`):
   *  a record's own body or field, a search snippet as the server spells it, or a write the
   *  server has not stored yet, whose one leading U+FEFF is a byte order mark. Left out for a
   *  piece of a text - a quoted excerpt, a block of a document - in which a leading U+FEFF is its
   *  first character (`MarkdownBody`'s `wholeText`). */
  wholeText?: boolean;
}

/** Whether the words in `root` stand as they will be shown: some are drawn, and neither the root
 *  nor anything in it is still formatting or the literal text drawn while the text parses
 *  (`data-markdown-source`), which the formatting replaces before the root says it is no longer
 *  pending. */
function wordsComplete(root: HTMLElement): boolean {
  return (
    root.textContent !== "" &&
    !root.hasAttribute("data-markdown-pending") &&
    root.querySelector("[data-markdown-pending], [data-markdown-source]") === null
  );
}

/** The preview's element and what draws it. In an Inbox scope it carries `inboxOpenTiming`, and
 *  once its words stand complete after it was drawn it calls `onComplete`, in a commit of its own
 *  in the mutation's microtask, so the element its owner builds again stands before the browser
 *  paints and no frame shows the complete words in this one. */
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
  reads,
  source,
  taskComments,
  title,
  trail,
  tree,
  wholeText = false,
}: MarkdownPreviewProps & {
  inboxOpenTiming?: string;
  onComplete?: () => void;
  /** What reads the facts the title is projected by (`usePlainHeadline`). */
  reads: ReactNode;
  /** The whole text for a pointer reader, where the preview offers one. */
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
      drawn?.markdown === markdown && drawn.tree === tree && drawn.lead === lead && drawn.hasWords
        ? (elementTiming ?? null)
        : null;
    if (element.getAttribute("elementtiming") === mark) return;
    if (mark === null) element.removeAttribute("elementtiming");
    else element.setAttribute("elementtiming", mark);
  }, [elementTiming, inboxOpenTiming, lead, markdown, tree]);
  const textPaint = (current: boolean) => {
    if (!current) return;
    const element = root.current;
    if (element === null) return;
    // The same text reading controls the mark here and the card's fallback.
    const hasWords = Boolean(element.textContent?.trim());
    paint.current = { markdown, tree, lead, hasWords };
    syncTiming();
    onTextPaint?.(hasWords);
  };
  const decorate = useCallback<DecorateMarkdown>(
    (element) => {
      // The marks the paint drew; a mark a reference draws is React's, and it reads the class
      // from the context around the portals.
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
      // In an Inbox scope the element times its own words, as a part's text box times an inline
      // body's: the source it shows while the text parses is an element of its own, and it is
      // pending while its engine loads.
      inInboxScope: inboxOpenTiming !== undefined,
      // A preview shows a body, so raw HTML in one reads as the text it shows: an HTML comment
      // draws as nothing and any other raw HTML as its own characters (`MarkdownBody`).
      onRendered: elementTiming === undefined && onTextPaint === undefined ? undefined : textPaint,
      rawHtml: "text",
      references,
      taskComments,
      wholeText,
    }
  );
  useLayoutEffect(syncTiming, [syncTiming]);
  // After the paint's own layout effect, so an element painted in the commit that mounts it is
  // complete here and asks for nothing.
  useLayoutEffect(() => {
    const element = root.current;
    if (onComplete === undefined || element === null || wordsComplete(element)) return;
    const watch = new MutationObserver(() => {
      if (!wordsComplete(element)) return;
      watch.disconnect();
      flushSync(onComplete);
    });
    watch.observe(element, {
      attributeFilter: ["data-markdown-pending"],
      characterData: true,
      childList: true,
      subtree: true,
    });
    return () => watch.disconnect();
  }, [onComplete]);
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
      {reads}
      {/* Each reference drawn reads its role by the issue the record is on (`RecordIssue`). */}
      <SearchHighlightClassName.Provider value={highlightClassName}>
        <RecordIssue.Provider value={source?.issue}>{portals}</RecordIssue.Provider>
      </SearchHighlightClassName.Provider>
    </span>
  );
}
