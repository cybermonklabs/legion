/**
 * The frame the Inbox's reading column draws in, and the document it opens at one block.
 *
 * Every flow of the column - a question's (`ReadingPane.tsx`) and a thread's (`ThreadPane.tsx`)
 * - draws under `PaneFrame` with only its own reads and its own effects, and the two that show
 * a document beside the list are one `DocumentPane` over `useDocumentAtBlock`: a question
 * written as a decision block and a comment thread anchored to text of a document are the same
 * placement problem, and the same pane.
 */

import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { quoteAccentBorder } from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";
import type { AskAnswered } from "../ask-body/ask-writes";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import { DOCUMENT_DRAWN_ATTRIBUTE, DocumentView } from "../doc/DocumentView";
import { documentPlace, useDisplayDocumentDefine } from "../doc/document-define";
import { artifactQueryOptions, blockAsksOf, ownerAsksQueryOptions } from "../doc/document-queries";
import { moveTheBox, putTheBoxAt } from "../doc/readers-place";
import { cancelBlockScroll, scrollBlockToTop, scrollElementToTop } from "../doc/scroll-block";
import { placeThread } from "../doc/thread-place";
import { servedAskOfBlock } from "../doc/typed-block-drawing";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { holdSection, type SectionHold } from "./pane-placement";
/** Where the section bar stands in the column's own scrolled content, in pixels. */
interface SectionBar {
  height: number;
  top: number;
}

function blockElement(root: ParentNode, blockId: string): HTMLElement | null {
  return root.querySelector<HTMLElement>(`[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(blockId)}"]`);
}

/**
 * The heading the question's section starts at: the nearest heading of any level before the
 * question's block in the blocks `DocumentView` drew, in document order. A block before any
 * heading has no section, and the column then scrolls to the top and draws no bar.
 */
function sectionHeadingId(content: HTMLElement, blockId: string): string | undefined {
  const blocks = [...content.querySelectorAll<HTMLElement>(BLOCK_ID_SELECTOR)];
  const at = blocks.findIndex((block) => block.dataset.blockId === blockId);
  for (let index = at - 1; index >= 0; index -= 1) {
    const block = blocks[index];
    if (/^H[1-6]$/.test(block.tagName)) {
      return block.dataset.blockId;
    }
  }
  return undefined;
}

/** The bar that marks the section down to the decision block: where the section's heading
 *  stands in the column's own scrolled content, and from there to the foot of that block. Both
 *  are read as single rects on each batch of `DocumentView`'s sliced paint. */
function sectionBarOf(
  content: HTMLElement,
  heading: HTMLElement | null,
  block: HTMLElement
): SectionBar | undefined {
  if (heading === null) {
    return undefined;
  }
  const contentTop = content.getBoundingClientRect().top;
  const top = heading.getBoundingClientRect().top - contentTop;
  const blockRect = block.getBoundingClientRect();
  return { height: blockRect.top - contentTop - top + blockRect.height, top };
}

function sameBar(left: SectionBar | undefined, right: SectionBar | undefined): boolean {
  return left?.height === right?.height && left?.top === right?.top;
}

/**
 * Brings a comment's own mark into the column's visible box, and moves the column as little as
 * it can: a mark above the box comes to its top, a mark below it comes to its foot, and a mark
 * taller than the box comes to its top. A mark already in view moves nothing. `DocumentView`
 * draws a mark as one span for each run of its text, so a range across a link or an emphasis is several
 * spans, and the box measured is the box of all of them. Only the column is moved, so the focus
 * stays where it was, and it is moved through `moveTheBox`, so the document's landing correction,
 * which watches this same column, reads the move as the page's own rather than as the reader
 * taking the column over (`features/doc/readers-place.ts`).
 */
function bringMarkIntoView(content: HTMLElement, markId: string, column: HTMLElement): void {
  const spans = content.querySelectorAll(`[data-id="${CSS.escape(markId)}"]`);
  if (spans.length === 0) {
    return;
  }
  let top = Number.POSITIVE_INFINITY;
  let bottom = Number.NEGATIVE_INFINITY;
  for (const span of spans) {
    const rect = span.getBoundingClientRect();
    top = Math.min(top, rect.top);
    bottom = Math.max(bottom, rect.bottom);
  }
  const box = column.getBoundingClientRect();
  // In whole pixels, rounded toward the mark, since the column scrolls by whole pixels: a
  // fraction rounded away would leave that fraction of the mark outside the box.
  if (top < box.top) {
    moveTheBox(column, -Math.ceil(box.top - top));
  } else if (bottom > box.bottom) {
    moveTheBox(column, Math.min(Math.ceil(bottom - box.bottom), Math.floor(top - box.top)));
  }
}

/** The column's frame: the head above the one scroller every flow draws in, with the section
 *  bar beside the drawn content. The refs are the flow's, which measures and scrolls what it
 *  drew; the card flow measures nothing and passes none. A press in the frame - in its head, in
 *  its body, or in a list either of them opens - arms the page's hand-off at the frame
 *  (`armOnPress`), so the Inbox's own hand-off for a question that goes reads it as the reader's
 *  (`Inbox.tsx`, below `paneScroller`). */
export function PaneFrame({
  children,
  content,
  head,
  label = "Selected question",
  scroller,
  sectionBar,
}: {
  children: ReactNode;
  content?: RefObject<HTMLDivElement | null>;
  head: ReactNode;
  /** What the column is of: a question, or a thread of the reader's own. */
  label?: string;
  scroller?: RefObject<HTMLElement | null>;
  sectionBar?: SectionBar;
}): ReactNode {
  return (
    <section
      aria-label={label}
      className="flex h-full min-h-0 flex-col gap-3"
      data-testid="inbox-pane"
      id="inbox-pane"
      {...ARM_ON_PRESS}
    >
      {head}
      {/* The one scroller every flow draws in is a focus stop of its own, so a reader who has
          read the head can hand the keyboard to the document. Nothing here scrolls it: the
          browser scrolls whichever focusable element holds the focus on the arrow keys, Page
          Up, Page Down, Space, Home and End, so this writes no scrolling code. A labelled
          `<section>` is `role="region"`, and its name is neither a superset nor a subset of
          the enclosing section's name, since Playwright matches an accessible name by
          substring: each of the two names matches only itself. */}
      <section
        aria-label="Question body"
        className={`min-h-0 flex-1 overflow-y-auto outline-none focus-visible:ring-2 ${focusVisibleRing}`}
        data-inbox-pane-scroller=""
        data-testid="inbox-pane-scroller"
        ref={scroller}
        // biome-ignore lint/a11y/noNoninteractiveTabindex: A region is not interactive, and this one is deliberately in the tab order: it is the column's one focus stop, and the keyboard reaches the document through it.
        tabIndex={0}
      >
        {/* The section bar is beside the document, in the scroller's coordinate space. */}
        <div className="relative">
          {sectionBar === undefined ? null : (
            <div
              className={`pointer-events-none absolute left-0 border-l-2 ${quoteAccentBorder}`}
              data-testid="pane-section-bar"
              style={{ height: `${sectionBar.height}px`, top: `${sectionBar.top}px` }}
            />
          )}
          {/* `data-inbox-pane-content` is how the question card's answer keeper finds this box
              (`PANE_CONTENT_SELECTOR`, `answer-place.ts`). */}
          <div className="pl-3" data-inbox-pane-content="" ref={content}>
            {children}
          </div>
        </div>
      </section>
    </section>
  );
}

/** What a column showing a document at one block holds: the refs it measures and scrolls, the
 *  document itself, where the section bar stands, and whether it could be placed at all. */
interface DocumentAtBlock {
  /** The document, once the read lands. */
  readonly artifact: Artifact | undefined;
  /** Whether the whole document is drawn and the pane found the block it was opened at. */
  readonly blockFound: boolean | undefined;
  readonly content: RefObject<HTMLDivElement | null>;
  /** The document cannot be opened beside the list: a read failed or its tree was refused. */
  readonly failed: boolean;
  readonly scroller: RefObject<HTMLDivElement | null>;
  readonly sectionBar: SectionBar | undefined;
  /** The heading of the section the column is opened at, once the block has drawn. */
  readonly sectionBlockId: string | undefined;
  readonly showsDocument: boolean;
  /** Puts the column back at the block it was opened for. */
  readonly skipToBlock: () => void;
}

/**
 * Placement, the section bar and fallback at a document block.
 *
 * The reader owns the pane's scroll position: the pane writes it only while the document it
 * opened is first drawing, or at the reader's own request, and no view in the pane is rebuilt
 * by anything other than a change of the document version it shows.
 *
 * A comment's own mark is brought into view after the section is placed, never in its place.
 */
function useDocumentAtBlock({
  blockId,
  pending,
  item,
  markId,
  ready,
  token,
}: {
  blockId: string | undefined;
  pending: boolean;
  item: string;
  markId: string | null;
  ready: boolean;
  token: string | undefined;
}) {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const [sectionBar, setSectionBar] = useState<SectionBar | undefined>(undefined);
  const [sectionBlockId, setSectionBlockId] = useState<string | undefined>(undefined);
  const [drawnBlock, setDrawnBlock] = useState<{
    item: string;
    id: string | undefined;
    token: string | undefined;
    found: boolean;
  }>();
  const blockFound =
    !pending && drawnBlock?.item === item && drawnBlock.id === blockId && drawnBlock.token === token
      ? drawnBlock.found
      : undefined;
  // This column's placement, while one is on: the hold on the column, and the item it was armed
  // for. The reading effect below arms one for each item the reader opens, the effect after it
  // lets it go, and "Skip to the answer" - a placement of the reader's own, pressed in the head
  // rather than in the column - lets it go early.
  const placement = useRef<{ hold: SectionHold; item: string } | undefined>(undefined);
  // A streamed paint, diagram or picture moves the blocks, so placement runs on every change
  // of the drawn document: the scroll
  // for as long as the placement may still write the column (`pane-placement.ts`), and the bar
  // whenever the blocks move.
  useEffect(() => {
    setSectionBar(undefined);
    setSectionBlockId(undefined);
    const column = scroller.current;
    const drawn = content.current;
    if (column === null || drawn === null || !ready) {
      return;
    }
    // Each new slice can move the heading or let the column scroll further. Keep putting it back
    // until the drawing settles, the limit passes, or the reader takes over.
    if (placement.current?.item !== item) {
      placement.current?.hold.release();
      placement.current = { hold: holdSection(column), item };
    }
    const place = () => {
      // The ref owns the hold, so each pass reads it rather than closing over one: an item the
      // reader has moved on from leaves no hold here to write this column with.
      const hold = placement.current?.hold;
      if (pending) return;
      const complete = drawn.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`) !== null;
      const block = blockId === undefined ? null : blockElement(drawn, blockId);
      if (complete) {
        hold?.drawing();
        const found = block !== null;
        setDrawnBlock((old) =>
          old?.item === item && old.id === blockId && old.token === token && old.found === found
            ? old
            : { item, id: blockId, token, found }
        );
      } else if (block !== null) {
        hold?.drawing();
      }
      if (block === null || blockId === undefined) return;
      const headingId = sectionHeadingId(drawn, blockId);
      // One lookup of the heading for the pass, since `place()` runs on every drawing batch:
      // the scroll below and the bar under it are about the same element.
      const heading = headingId === undefined ? null : blockElement(drawn, headingId);
      // Which section the column is opened at is known as soon as the block is drawn, whether
      // or not the scroll has got there yet: it is what the head's "Open page" opens at. The
      // bar below it is drawn for as long as the document is, placement or none.
      setSectionBlockId(headingId);
      if (hold?.writes() === true && (headingId === undefined || heading !== null)) {
        // A block before any heading has no section, so the column opens at the document's
        // start. That write stays for a document the column already shows: the scroller is one
        // element that outlives the row, so a second question of it would otherwise open at the
        // offset the question before it left. A section whose own heading is not drawn is
        // written not at all, as it is not today: the start of the document is not where it is.
        if (heading === null) {
          putTheBoxAt(column, 0);
        } else {
          scrollElementToTop(heading, column);
        }
        // Then the comment's own mark, which a long section can leave below the column's foot,
        // is brought into view, so the reader sees the range the comment is about. It is placed
        // after the section on every pass, never instead of it.
        if (markId !== null) {
          bringMarkIntoView(drawn, markId, column);
        }
      }
      const bar = sectionBarOf(drawn, heading, block);
      setSectionBar((current) => (sameBar(current, bar) ? current : bar));
    };
    place();
    // A picture or diagram can change geometry without adding a top-level block.
    const drawing = new MutationObserver(place);
    drawing.observe(drawn, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    const resizing = new ResizeObserver(place);
    resizing.observe(drawn);
    return () => {
      drawing.disconnect();
      resizing.disconnect();
    };
  }, [blockId, item, markId, pending, ready, token]);

  // The placement is let go with the item it was armed for, and not with the document the
  // column happens to be showing. React runs every cleanup of a commit before every effect of
  // it, in declaration order, so another item runs the reading cleanup, then this one, then the
  // reading effect: the old hold goes before the new one is armed. A change of `showsDocument`
  // or `blockId` alone runs neither half of this effect, so a read of the document that fails
  // and recovers arms no second placement for the item the reader is still on.
  useEffect(() => {
    return () => {
      placement.current?.hold.release();
      placement.current = undefined;
      // "Skip to the answer" leaves a re-run that watches the column's drawn document until the
      // landing watch's limit (`LIMIT_MS`). Dropped here, it cannot write the next item's column.
      cancelBlockScroll();
    };
  }, [item]);

  const skipToBlock = useCallback(() => {
    const column = scroller.current;
    if (column !== null && blockId !== undefined) {
      // The reader's own placement: the column is theirs from here, so the section's is over.
      // The drawn document is what the skip's re-run watches, so a card, a picture or a font
      // drawing above the block puts the block back at the top rather than pushing it down the
      // column (`scrollBlockToTop`).
      placement.current?.hold.release();
      scrollBlockToTop(blockId, column, content.current ?? undefined);
    }
  }, [blockId]);

  return {
    blockFound,
    content,
    scroller,
    sectionBar,
    sectionBlockId,
    skipToBlock,
  };
}

/** A thread drawn in the document pane, whose `blockId` and `item` the pane already holds. */
export interface PaneThread {
  markId: string | null;
  children: ReactNode;
}

/**
 * The body the column draws in a document: the document opened at one block, under the
 * host's own head, with what it falls back to where the document cannot be opened or the block
 * cannot be placed.
 *
 * The two hosts draw the same pane - a question written as a decision block
 * (`ReadingPane.tsx`) and a thread in its own document (`ThreadPane.tsx`) - and differ only in
 * what they put in it: the head, what the frame is of, what it falls back to, the name the
 * skeleton opens, and whose slot the document carries, the ask's answer or the thread.
 */
export function DocumentPane({
  after,
  anchoredThread,
  artifactId,
  blockId,
  fallback,
  head,
  hostedBlockId,
  issueKey,
  item,
  label,
  loadingName,
  onAskAnswered,
  paneBody,
}: {
  /** What the column draws under the document, or under what it falls back to: Done's record
   *  of the reader's answers and replies on the ask the document holds (`DonePane.tsx`). */
  after?: ReactNode;
  /** The thread drawn under its own block, for a comment thread anchored in the document; a
   *  decision block's ask needs none, because the block draws its own question and thread. A
   *  host that passes one falls back where the document holds no such block: an anchor the
   *  column cannot place leaves the thread nowhere to be drawn. */
  anchoredThread: PaneThread | undefined;
  artifactId: string;
  blockId: string;
  /** What the column draws in this frame instead of the document: the question's own card, or
   *  the thread alone with the text it is anchored to, marked as the host marks it. */
  fallback: ReactNode;
  /** The head above the document, given what the column found in it. */
  head: (document: DocumentAtBlock) => ReactNode;
  /** The block whose ask card the host draws outside this document. Only its inner card is
   *  suppressed; the block and every other card stay in the document. */
  hostedBlockId?: string;
  issueKey: string | null;
  /** The Inbox row the reader opened, which is what the placement is armed for: the ask's id
   *  for a question, the thread's for a thread. It is the item and not the document and block,
   *  because two comment threads anchored to different quotes of one paragraph carry one block
   *  id - keyed by those, the second would arm nothing and open wherever the reader left the
   *  first. An ask id and a thread id are both server-minted ids and do not collide. */
  item: string;
  /** What the frame is of, where it is not a question (`PaneFrame`). */
  label?: string;
  /** The document the skeleton says it is opening. */
  loadingName: string;
  onAskAnswered?: AskAnswered;
  /** The `data-inbox-pane-body` mark the thread column puts on what it drew
   *  (`ThreadPane.tsx`); a question's body carries none. */
  paneBody?: "ask" | "document";
}): ReactNode {
  const artifactQuery = useQuery(artifactQueryOptions(artifactId));
  // The pane draws its threads' anchor marks, so its read asks for them (`marks`), under a key no
  // read without them shares: the live page's text and a reference's preview read
  // `["artifact", id, "text"]`.
  const textQuery = useQuery({
    queryKey: ["artifact", artifactId, "display-text"],
    queryFn: () => api.getArtifactText(artifactId, { blocks: true, marks: true }),
  });
  const issue = useQuery({ ...issueQuery(issueKey ?? undefined), enabled: issueKey !== null });
  const artifact = artifactQuery.data;
  const text = textQuery.data;
  const ownerIssue = artifact === undefined ? issueKey : artifact.issue_key;
  const asks = useQuery({
    ...ownerAsksQueryOptions(artifactId, ownerIssue),
    enabled: artifact !== undefined,
  }).data;
  const blockAsks = useMemo(() => blockAsksOf(asks, artifactId), [artifactId, asks]);
  const [refusal, setRefusal] = useState<{ id: string; token: string }>();
  const failed =
    artifactQuery.isError ||
    textQuery.isError ||
    (refusal?.id === artifactId && refusal.token === text?.token);
  const ready = !failed && artifact !== undefined && text !== undefined;
  const anchorId = anchoredThread === undefined ? undefined : blockId;
  const tree = text?.markdown_tree;
  const path = useQuery({
    queryKey: ["artifact", artifactId, "block-path", anchorId],
    queryFn: () => api.getArtifactBlockPath(artifactId, anchorId ?? ""),
    enabled:
      !failed &&
      anchorId !== undefined &&
      placeThread(tree, anchorId, undefined).kind === "pending",
    retry: false,
  });
  const placement =
    anchorId === undefined
      ? { kind: "placed" as const, id: blockId }
      : placeThread(tree, anchorId, path.isError ? null : path.data);
  const placedId = placement.kind === "placed" ? placement.id : undefined;
  const atBlock = useDocumentAtBlock({
    blockId: placedId,
    pending: placement.kind === "pending",
    item,
    markId: anchoredThread?.markId ?? null,
    ready,
    token: text?.token,
  });
  const definition = useDisplayDocumentDefine(
    atBlock.content,
    documentPlace(artifact),
    blockAsks,
    "d"
  );
  const project = artifact?.project;
  const slug = artifact?.slug;
  const owner = useMemo(
    () =>
      ownerIssue === null && project !== undefined && slug !== undefined
        ? { project, slug }
        : undefined,
    [ownerIssue, project, slug]
  );
  const servedAsk = useCallback(
    (id: string) => servedAskOfBlock(asks ?? [], text, artifactId, id),
    [asks, text, artifactId]
  );
  const isClosed = issue.data !== undefined && issue.data.closed_at !== null;
  const document: DocumentAtBlock = {
    ...atBlock,
    artifact,
    failed,
    showsDocument: !failed && artifact !== undefined,
  };

  const body = (): ReactNode => {
    if (failed || (anchoredThread !== undefined && atBlock.blockFound === false)) {
      return fallback;
    }
    const drawn = !ready ? (
      <LoadingSkeleton label={`Opening ${loadingName}`} />
    ) : (
      <DocumentView
        artifactId={artifactId}
        blockAsks={blockAsks}
        blockReferences
        hostedBlockId={hostedBlockId}
        issueKey={ownerIssue}
        key={artifactId}
        mode="display"
        onAskAnswered={onAskAnswered}
        onRefused={() => setRefusal({ id: artifactId, token: text.token })}
        owner={owner}
        readOnly={isClosed}
        rowResolution={isClosed}
        servedAsk={servedAsk}
        surface="document-pane-body"
        text={{ markdown: text.markdown, tree, blocks: text.blocks }}
        thread={anchoredThread}
        threadAnchor={{ blockId, item }}
        threadPlacement={placement}
      />
    );
    return paneBody === undefined ? drawn : <div data-inbox-pane-body={paneBody}>{drawn}</div>;
  };

  return (
    <PaneFrame
      content={document.content}
      head={head(document)}
      label={label}
      scroller={document.scroller}
      sectionBar={document.sectionBar}
    >
      {definition}
      {body()}
      {after}
    </PaneFrame>
  );
}
