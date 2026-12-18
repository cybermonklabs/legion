/**
 * The frame the Inbox's reading column draws in, and the live document it opens at one block.
 *
 * Every flow of the column - a question's (`ReadingPane.tsx`) and a thread's (`ThreadPane.tsx`)
 * - draws under `PaneFrame` with only its own reads and its own effects, and the two that show
 * a document beside the list are one `DocumentPane` over `useDocumentAtBlock`: a question
 * written as a decision block and a comment thread anchored to text of a document are the same
 * placement problem, and the same pane.
 */

import { foldAnchor } from "@legion/proof-editor/fold-anchor";
import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { artifactQueryOptions, issueQuery, whoAmIQuery } from "../../api/queries";
import type { Artifact, AuthenticatedUser } from "../../api/types";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { quoteAccentBorder } from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";
import type { AskAnswered } from "../ask-body/ask-writes";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "../doc/editor-attributes";
import { liveTextQueryOptions, ProofDocument, type ProofDocumentProps } from "../doc/ProofDocument";
import { moveTheBox, putTheBoxAt, thePageLeftItThere } from "../doc/readers-place";
import { cancelBlockScroll, scrollBlockToTop, scrollElementToTop } from "../doc/scroll-block";
import { holdSection, type SectionHold } from "./pane-placement";
import { ReadingViewSlotsContext } from "./reading-view-slots";

/**
 * How long the column waits after the last change of the selected question before it opens
 * another document. Each document mount opens a websocket, a Y.Doc and an editor, so a reader
 * holding `j` down a list of thirty questions opens one room, not thirty.
 */
export const DOCUMENT_SETTLE_MS = 200;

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
 * question's block. The plan reads it off the loaded ProseMirror document; a pane holds no
 * editor handle, so it reads the blocks the editor drew, which stand in the same order. A block
 * before any heading has no section, and the column then scrolls to the top and draws no bar.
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
 *  are read as single rects - the margin's `blockOffsets` measures every block in the document,
 *  and this runs on every batch of mutations a live document makes. */
function sectionBarOf(
  content: HTMLElement,
  heading: HTMLElement | null,
  block: HTMLElement
): SectionBar | undefined {
  if (heading === null) {
    return undefined;
  }
  const contentTop = content.getBoundingClientRect().top;
  // A heading or block a fold hides is measured at its fold, where the reader sees it.
  const top = foldAnchor(heading).getBoundingClientRect().top - contentTop;
  const blockRect = foldAnchor(block).getBoundingClientRect();
  return { height: blockRect.top - contentTop - top + blockRect.height, top };
}

function sameBar(left: SectionBar | undefined, right: SectionBar | undefined): boolean {
  return left?.height === right?.height && left?.top === right?.top;
}

/**
 * Brings a comment's own mark into the column's visible box, and moves the column as little as
 * it can: a mark above the box comes to its top, a mark below it comes to its foot, and a mark
 * taller than the box comes to its top. A mark already in view moves nothing. The editor draws a
 * mark as one span for each run of its text, so a range across a link or an emphasis is several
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
    // A mark a fold hides is brought into view at its fold.
    const rect = foldAnchor(span).getBoundingClientRect();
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

/** Whether the column has settled on this document: it follows the selection only once the
 *  selection has stood still for `DOCUMENT_SETTLE_MS`, and two questions in one document never
 *  change it. */
export function useSettledOnDocument(artifactId: string): boolean {
  const [settled, setSettled] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (settled === artifactId) {
      return;
    }
    const timer = window.setTimeout(() => setSettled(artifactId), DOCUMENT_SETTLE_MS);
    return () => window.clearTimeout(timer);
  }, [artifactId, settled]);
  return settled === artifactId;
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
  // In the phone's reading view the card takes the window's width, so the column adds no inset
  // of its own: the card's own 12 px padding is the content edge there (the triage's item 3).
  // A flow that draws the section bar keeps the inset at every width, since the bar stands in
  // that room.
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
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
        {/* The bar is drawn beside the editor rather than inside it: a class Dispatch writes into
            editor DOM is read back as a document edit. */}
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
          <div
            className={inReadingView && sectionBar === undefined ? undefined : "pl-3"}
            data-inbox-pane-content=""
            ref={content}
          >
            {children}
          </div>
        </div>
      </section>
    </section>
  );
}

/** What a column showing a document at one block holds: the refs it measures and scrolls, the
 *  document itself, where the section bar stands, and whether it could be placed at all. */
export interface DocumentAtBlock {
  /** The document, once the read lands. */
  readonly artifact: Artifact | undefined;
  /** Whether the editor has drawn the block the column is opened at; undefined until the editor
   *  has drawn the whole document, and false once a whole document holding no such block is
   *  drawn. */
  readonly blockFound: boolean | undefined;
  readonly content: RefObject<HTMLDivElement | null>;
  /** The document cannot be opened beside the list: the read failed, or its own admission did. */
  readonly failed: boolean;
  readonly isClosed: boolean;
  readonly onUnavailable: () => void;
  /** Every read the document needs has landed, so it can be drawn. */
  readonly ready: boolean;
  readonly scroller: RefObject<HTMLDivElement | null>;
  readonly sectionBar: SectionBar | undefined;
  /** The heading of the section the column is opened at, once the block has drawn. */
  readonly sectionBlockId: string | undefined;
  readonly showsDocument: boolean;
  /** Puts the column back at the block it was opened for. */
  readonly skipToBlock: () => void;
  readonly user: AuthenticatedUser | undefined;
}

/**
 * The live document opened at one block: the read, the placement, the section bar and the
 * fall-back every body that shows a document beside the list shares.
 *
 * The reader owns the pane's scroll position: the pane writes it only while the document it
 * opened is first drawing, or at the reader's own request, and no view in the pane is rebuilt
 * by anything other than a change of the document version it shows.
 *
 * The column follows the selection only once it has settled (`useSettledOnDocument`), reads the
 * document under the document page's own keys, and reports whether the editor has drawn the
 * block it was opened at: a question written as a decision block, and a comment thread anchored
 * to text of a document, are the same placement problem, and this is the one answer to it. A
 * comment's own mark is brought into view after the section is placed, never in its place.
 */
function useDocumentAtBlock({
  artifactId,
  blockId,
  issueKey,
  item,
  markId,
}: {
  artifactId: string;
  /** The block the column is opened at; undefined where there is none to place, which reads
   *  no document and shows none, so the host draws its fall-back (`DocumentPane`). */
  blockId: string | undefined;
  issueKey: string | null;
  item: string;
  /** The comment's own mark, for a thread anchored to text; null for a decision block. */
  markId: string | null;
}): DocumentAtBlock {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const [sectionBar, setSectionBar] = useState<SectionBar | undefined>(undefined);
  const [sectionBlockId, setSectionBlockId] = useState<string | undefined>(undefined);
  // Whether the editor has drawn the block the column is opened at; undefined until the whole
  // document is drawn. A document that holds no such block is an anchor the column cannot
  // place, which is what its host falls back from.
  const [blockFound, setBlockFound] = useState<boolean | undefined>(undefined);
  // This column's placement, while one is on: the hold on the column, the item it was armed
  // for, and whether it has opened the column at the document's start yet, which a block before
  // any heading asks of it. The reading effect below arms one for each item the reader opens, the
  // effect after it lets it go, and "Skip to the answer" - a placement of the reader's own,
  // pressed in the head rather than in the column - lets it go early.
  const placement = useRef<{ hold: SectionHold; item: string; opened: boolean } | undefined>(
    undefined
  );
  const settled = useSettledOnDocument(artifactId);

  const user = useQuery(whoAmIQuery()).data;
  const issue = useQuery({
    ...issueQuery(issueKey ?? undefined),
    enabled: issueKey !== null,
  });
  // Nothing is read for a column with no block to open the document at: it shows its fall-back.
  const placeable = blockId !== undefined;
  const artifactQuery = useQuery({
    ...artifactQueryOptions(artifactId),
    enabled: settled && placeable,
  });
  // The read the document page's own editor is admitted by: the server answers it `409
  // DOC_SCHEMA` for a tree outside the Proof schema, and the page offers a repair or a rebuild
  // for what it says. A column beside a list offers neither, so it reads the text itself, under
  // the page's own key, and falls back to the card rather than mounting a document that cannot
  // open.
  const textQuery = useQuery({
    ...liveTextQueryOptions(artifactId),
    enabled: settled && placeable,
  });

  const artifact = artifactQuery.data;
  // A document whose own admission failed after this column's read succeeded falls back too: the
  // page answers that with a repair or a rebuild prompt, which a column beside a list never
  // shows, so the document reports it here instead (`onUnavailable`). The report names the
  // document it is about, so selecting another row is not answered with the last one's failure.
  const [unavailable, setUnavailable] = useState<string | undefined>(undefined);
  const failed = artifactQuery.isError || textQuery.isError || unavailable === artifactId;
  const showsDocument = placeable && !failed && artifact !== undefined;

  // The editor draws its blocks after the socket syncs, and a diagram or a picture moves them
  // again afterwards, so the placement runs on every change of the drawn document: the scroll
  // for as long as the placement may still write the column (`pane-placement.ts`), and the bar
  // whenever the blocks move.
  useEffect(() => {
    setSectionBar(undefined);
    setSectionBlockId(undefined);
    setBlockFound(undefined);
    const column = scroller.current;
    const drawn = content.current;
    if (column === null || drawn === null || blockId === undefined || !showsDocument) {
      return;
    }
    // One scroll is never enough for a section deep in a document: the editor draws its blocks
    // in pieces, so the first scroll is clamped by a column still shorter than the document,
    // and every block that lands above the heading afterwards pushes it down again. So the
    // column is put back at its section on every drawing pass, until the drawing settles, the
    // limit passes or the reader moves the column (`pane-placement.ts`). One placement is armed
    // for each item the reader opens, and no document of that item's is placed twice.
    if (placement.current?.item !== item) {
      placement.current?.hold.release();
      placement.current = { hold: holdSection(column), item, opened: false };
    }
    const place = () => {
      // The ref owns the hold, so each pass reads it rather than closing over one: an item the
      // reader has moved on from leaves no hold here to write this column with.
      const placing = placement.current;
      const hold = placing?.hold;
      const block = blockElement(drawn, blockId);
      if (block === null) {
        // A document still being drawn says nothing about the block: the editor builds it a
        // batch of blocks at a time, from the top, so a block deep in the document is missing
        // for as long as the build has not reached it. Only the drawn document - every block
        // of it in the editor - says the block is not there (`DOCUMENT_DRAWN_ATTRIBUTE`).
        if (drawn.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`) === null) {
          return;
        }
        // The document stands drawn in the column, which is what the clocks are of, even where
        // the block the column was opened at is not one of its blocks. The bar goes with the
        // block: it marked a section of a document the column no longer shows, and drawn beside
        // the fall-back it stood far below the thread and kept the column's whole old height as
        // blank scroll under it.
        hold?.drawing();
        setBlockFound(false);
        setSectionBar(undefined);
        return;
      }
      hold?.drawing();
      setBlockFound(true);
      const headingId = sectionHeadingId(drawn, blockId);
      // One lookup of the heading for the pass, since `place()` runs on every drawing batch:
      // the scroll below and the bar under it are about the same element.
      const heading = headingId === undefined ? null : blockElement(drawn, headingId);
      // Which section the column is opened at is known as soon as the block is drawn, whether
      // or not the scroll has got there yet: it is what the head's "Open page" opens at. The
      // bar below it is drawn for as long as the document is, placement or none.
      setSectionBlockId(headingId);
      if (
        placing !== undefined &&
        placing.hold.writes() &&
        (headingId === undefined || heading !== null)
      ) {
        // A block before any heading has no section, so the column opens at the document's
        // start. That write stays for a document the column already shows: the scroller is one
        // element that outlives the row, so a second question of it would otherwise open at the
        // offset the question before it left. A section whose own heading is not drawn is
        // written not at all, as it is not today: the start of the document is not where it is.
        //
        // The start is opened once for the item. What the editor draws after it lands below the
        // column's top and moves nothing there, so a later pass puts the column back at the start
        // only where the page's own place-keeping moved it (`thePageLeftItThere`). A move of
        // anybody else's - the browser's find, an assistive technology, a script's
        // `scrollIntoView` - is the reader's, whose column this is (`pane-placement.ts`), and is
        // left where it went. The pane's own head and the thread drawn in the document can leave
        // a short document's foot below the column's first screen, so such a move is how a
        // reader reaches it, and a pass that wrote the start back would move the words they had
        // brought into view out from under their next press.
        if (heading === null) {
          if (!placing.opened || thePageLeftItThere(column)) {
            putTheBoxAt(column, 0);
          }
          placing.opened = true;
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
    // The editor moves its blocks by more than it adds them: a picture or a diagram that draws
    // where a node view already stood changes no child of `drawn`, so attributes and text are
    // watched beside them.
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
  }, [blockId, item, markId, showsDocument]);

  // The placement is let go with the item it was armed for, and not with the document the
  // column happens to be showing. React runs every cleanup of a commit before every effect of
  // it, in declaration order, so another item runs the reading cleanup, then this one, then the
  // reading effect: the old hold goes before the new one is armed. A change of `showsDocument`
  // or `blockId` alone runs neither half of this effect, so a read of the document that fails
  // and recovers arms no second placement for the item the reader is still on.
  // biome-ignore lint/correctness/useExhaustiveDependencies: `item` is what this effect is of - it holds the placement for as long as that item is the open one - and the release below reads only refs.
  useEffect(() => {
    return () => {
      placement.current?.hold.release();
      placement.current = undefined;
      // "Skip to the answer" leaves a re-run that watches the column's drawn document until the
      // landing watch's limit (`LIMIT_MS`). Dropped here, it cannot write the next item's column.
      cancelBlockScroll();
    };
  }, [item]);

  // An item with no block to place opens at the start of the column, as a pane of its own does:
  // the scroller is one element that outlives the row, so its fall-back would otherwise open at
  // the offset the row before it left. Written in the layout pass, so it lands before the
  // thread's own opening scroll in that fall-back, a passive effect (`ThreadBody.tsx`). It is of
  // the item alone, and reads the block as that item opens: a row read again that comes to name
  // no block is the same item, whose column stays where the reader has it.
  useLayoutEffect(() => {
    const column = scroller.current;
    if (column !== null && blockId === undefined) {
      putTheBoxAt(column, 0);
    }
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
    artifact,
    blockFound,
    content,
    failed,
    isClosed: issue.data !== undefined && issue.data.closed_at !== null,
    onUnavailable: () => setUnavailable(artifactId),
    ready: settled && artifact !== undefined && user !== undefined && textQuery.data !== undefined,
    scroller,
    sectionBar,
    sectionBlockId,
    showsDocument,
    skipToBlock,
    user,
  };
}

/** The live document in the column, with whatever its host draws under one of its blocks. */
function PaneDocument({
  anchoredThread,
  artifact,
  document,
  hostedBlockId,
  onAskAnswered,
  user,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  artifact: Artifact;
  document: DocumentAtBlock;
  hostedBlockId: string | undefined;
  onAskAnswered?: AskAnswered;
  user: AuthenticatedUser;
}): ReactNode {
  return (
    <ProofDocument
      anchoredThread={anchoredThread}
      artifact={artifact}
      highlight={undefined}
      hostedBlockId={hostedBlockId}
      isClosed={document.isClosed}
      key={artifact.id}
      onAskAnswered={onAskAnswered}
      onUnavailable={document.onUnavailable}
      onVersionChange={noVersionChange}
      owner={
        artifact.issue_key === null
          ? {
              artifactId: artifact.id,
              kind: "document",
              project: artifact.project,
              slug: artifact.slug,
            }
          : { kind: "issue", key: artifact.issue_key }
      }
      showDiff={false}
      surface="pane"
      user={user}
    />
  );
}

/** The column carries no version picker: which version it shows is the question's, never the
 *  reader's. */
function noVersionChange(): void {}

/**
 * The body the column draws in a document: the live document opened at one block, under the
 * host's own head, with what it falls back to where the document cannot be opened or the block
 * cannot be placed.
 *
 * The two hosts draw the same pane - a question written as a decision block
 * (`ReadingPane.tsx`) and a thread in its own document (`ThreadPane.tsx`) - and differ only in
 * what they put in it: the head, what the frame is of, what it falls back to, the name the
 * skeleton opens, and whose slot the document carries, the ask's answer or the thread.
 */
export function DocumentPane({
  anchoredThread,
  around,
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
  /** The thread drawn under its own block, for a comment thread anchored in the document; a
   *  decision block's ask needs none, because the block draws its own question and thread. A
   *  host that passes one falls back where the document holds no such block: an anchor the
   *  column cannot place leaves the thread nowhere to be drawn. */
  anchoredThread: ProofDocumentProps["anchoredThread"];
  /** What the column draws around the document: the ask's card, whose question stands over it
   *  and whose thread and answer box under it (`ReadingPane.tsx`; the design's Part 2, 9.6 row
   *  3). A host that passes none draws the document alone, as the thread column does. It is
   *  handed what the column found in the document as well, so the card's own head can open the
   *  page at the section the column is scrolled to and its document's head can offer the way
   *  back to the block (`DocumentAtBlock`). */
  around?: (document: ReactNode, at: DocumentAtBlock) => ReactNode;
  artifactId: string;
  /** The block the column opens the document at; undefined where the host has none to place,
   *  and the pane then reads no document and draws its fall-back: an anchor that names no block
   *  (`ThreadPane.tsx`). */
  blockId: string | undefined;
  /** What the column draws in this frame instead of the document: the question's own card, or
   *  the thread alone with the text it is anchored to, marked as the host marks it. It is drawn
   *  at the one place of the frame whatever it stands in for - a read that failed, a block the
   *  document no longer holds, or no block at all - so a move between those keeps it mounted,
   *  with the column it stands in. */
  fallback: ReactNode;
  /** The head above the document, given what the column found in it; none where the card's own
   *  frame head carries every control of the item (the design's Part 2, 9.4). */
  head?: ((document: DocumentAtBlock) => ReactNode) | null;
  /** The block whose own card the host draws around this document, so the block draws none of
   *  its own: the question and the answer would otherwise stand twice (`ProofDocument`). */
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
  const document = useDocumentAtBlock({
    artifactId,
    blockId,
    issueKey,
    item,
    markId: anchoredThread?.markId ?? null,
  });
  const { artifact, blockFound, failed, user } = document;

  const body = (): ReactNode => {
    if (blockId === undefined || failed || (anchoredThread !== undefined && blockFound === false)) {
      return fallback;
    }
    const opened =
      !document.ready || artifact === undefined || user === undefined ? (
        <LoadingSkeleton label={`Opening ${loadingName}`} />
      ) : (
        <PaneDocument
          anchoredThread={anchoredThread}
          artifact={artifact}
          document={document}
          hostedBlockId={hostedBlockId}
          onAskAnswered={onAskAnswered}
          user={user}
        />
      );
    // The card the host draws around the document stands whether the document has opened or
    // not: its question and its answer wait on no read of the document's.
    const drawn = around === undefined ? opened : around(opened, document);
    return paneBody === undefined ? drawn : <div data-inbox-pane-body={paneBody}>{drawn}</div>;
  };

  return (
    <PaneFrame
      content={document.content}
      head={head === undefined || head === null ? null : head(document)}
      label={label}
      scroller={document.scroller}
      sectionBar={document.sectionBar}
    >
      {body()}
    </PaneFrame>
  );
}
