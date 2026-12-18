/**
 * The frame the Inbox's reading column draws in, and the live document it opens at one block.
 *
 * Every flow of the column - a question's (`ReadingPane.tsx`) and a thread's (`ThreadPane.tsx`)
 * - draws under `PaneFrame` with only its own reads and its own effects, and the two that show
 * a document beside the list are one `DocumentPane` over `useDocumentAtBlock`: a question
 * written as a decision block and a comment thread anchored to text of a document are the same
 * placement problem, and the same pane. The column's `DocumentOwner` draws that pane for every
 * flow in one place, so the document stays built while the reader moves between them; Done's
 * answered ask draws its pane under an owner of its own (`DonePane.tsx`).
 */

import type { BlockReadiness } from "@legion/contracts/dispatch-api-v2";
import {
  type DocumentJSON,
  drawDisplayTree,
  findBlockHost,
  type ProseMirrorNode,
} from "@legion/proof-editor/display";
import { foldAnchor } from "@legion/proof-editor/fold-anchor";
import {
  hashKey,
  type QueryKey,
  queryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  createContext,
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";

import { api } from "../../api/client";
import { askThreadQuery, issueQuery, whoAmIQuery } from "../../api/queries";
import { owesRefresh, subscribeHeardRefreshes } from "../../api/query-refresh";
import type { Artifact, Ask, AskRead, AskWithTrees, AuthenticatedUser } from "../../api/types";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { InboxOpenPaintScope, useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_BODY_ATTRIBUTE, PRESS_LIMIT_MS } from "../../lib/timing-contract";
import { quoteAccentBorder } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  focusVisibleRing,
  surfaceBg,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { markdownText } from "../ask-body/ask-text";
import type { AskAnswered } from "../ask-body/ask-writes";
import { AskBlockFooter, AskBlockHeaderContent } from "../doc/AskBlockFooter";
import {
  type AskBlockFooterHost,
  askBlockFooterChoice,
  askBlockHeaderChoice,
  askRowAsNew,
  type PlacedAskBlock,
  samePlacedBlock,
} from "../doc/ask-block-footer";
import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR } from "../doc/block-id";
import {
  DOCUMENT_DRAWN_ATTRIBUTE,
  liveTextQueryOptions,
  ProofDocument,
  type ProofDocumentProps,
} from "../doc/ProofDocument";
import { moveTheBox, placeInView, putTheBoxAt } from "../doc/readers-place";
import {
  cancelBlockScroll,
  scrollBlockToTop,
  scrollElementToTop,
  visibleTop,
} from "../doc/scroll-block";
import { askBlockFacts, servedAskOfBlock } from "../doc/typed-block-drawing";
import { tagHolders } from "../refs/MarkdownBody";
import { loadedEngine } from "../refs/markdown-engine";
import type { DocumentOwner as ProjectDocument } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import { AskFactsUnknown } from "./AskCard";
import { hasPendingAskThreadInvalidation } from "./ask-thread-freshness";
import { DOCUMENT_SETTLE_MS } from "./column-limit";
import { decisionReadinessQuery, readinessNode, retirementOf } from "./decision-readiness";
import {
  type DocumentThreadPlacement,
  DocumentThreadPlacementContext,
} from "./document-thread-placement";
import { InboxOpenContext, type InboxOpenTiming, useInboxOpenResult } from "./inbox-open-timing";
import { holdSection, type SectionHold } from "./pane-placement";

/**
 * How long the reads an item's early stage draws from - a thread's own read, or a decision's
 * readiness and its owner's closed state - may stay out before its document is built without
 * waiting for them: the open's 200 ms target. Reads answered within the target are the open's
 * normal case, whose first draw the editor's build must not delay; reads still out past it have
 * missed the target already, so the document is built then and shows at its section in about the
 * base's time.
 */
export const EARLY_READ_GRACE_MS = 200;

/** The document the column shows, under the document page's own key. */
export const artifactQueryOptions = (artifactId: string) =>
  queryOptions({
    queryFn: () => api.getArtifact(artifactId),
    queryKey: ["artifact", artifactId],
  });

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

/** Where what the column was opened for - a comment's own mark, or a decision's card - stands on
 *  the screen, or nothing where the document draws none of it. The editor draws a mark as one
 *  span for each run of its text, so a range across a link or an emphasis is several spans, and
 *  the box measured is the box of all of them. */
function boxOf(
  content: HTMLElement,
  selector: string
): { readonly bottom: number; readonly top: number } | undefined {
  const spans = content.querySelectorAll(selector);
  if (spans.length === 0) {
    return undefined;
  }
  let top = Number.POSITIVE_INFINITY;
  let bottom = Number.NEGATIVE_INFINITY;
  for (const span of spans) {
    // A mark a fold hides is brought into view at its fold.
    const rect = foldAnchor(span).getBoundingClientRect();
    top = Math.min(top, rect.top);
    bottom = Math.max(bottom, rect.bottom);
  }
  return { bottom, top };
}

/** How far the column moves to bring what stands from `top` to `bottom` on the screen into its
 *  visible box, as little as it can: what is above the box comes to its top, what is below it
 *  comes to its foot, and what is taller than the box comes to its top. What is already in view
 *  moves nothing. In whole pixels, rounded toward what is brought in, since the column scrolls by
 *  whole pixels: a fraction rounded away would leave that fraction outside the box. */
function leastMove(top: number, bottom: number, box: VisibleBox): number {
  if (top < box.top) return -Math.ceil(box.top - top);
  if (bottom > box.bottom) {
    return Math.min(Math.ceil(bottom - box.bottom), Math.floor(top - box.top));
  }
  return 0;
}

/** The part of the column that counts as in view: from its visible top (`visibleTop`), under the
 *  band its scroll padding keeps clear for the phone's strip, to its foot. */
interface VisibleBox {
  readonly bottom: number;
  readonly height: number;
  readonly top: number;
}

function visibleBox(column: HTMLElement): VisibleBox {
  const { bottom } = column.getBoundingClientRect();
  const top = visibleTop(column);
  return { bottom, height: bottom - top, top };
}

/**
 * Brings what the column was opened for - a comment's own mark, or a decision's card - into the
 * column's visible box by the least move (`leastMove`). Only the column is moved, so the focus
 * stays where it was, and it is moved through `moveTheBox`, so the document's landing correction,
 * which watches this same column, reads the move as the page's own rather than as the reader
 * taking the column over (`features/doc/readers-place.ts`).
 */
function bringIntoView(
  content: HTMLElement,
  selector: string,
  column: HTMLElement,
  hiddenOnly: boolean
): void {
  const at = boxOf(content, selector);
  if (at === undefined) {
    return;
  }
  const box = visibleBox(column);
  // A decision's card the base's section placement already shows, whole or cut by the foot,
  // stays where the base leaves it: only a card wholly out of view is brought in.
  if (hiddenOnly && at.top < box.bottom && at.bottom > box.top) return;
  moveTheBox(column, leastMove(at.top, at.bottom, box));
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
  /** Whether the editor has drawn the block the column is opened at; undefined until the editor
   *  has drawn the whole document, and false once a whole document holding no such block is
   *  drawn. */
  readonly blockFound: boolean | undefined;
  readonly content: RefObject<HTMLDivElement | null>;
  /** Whether this document's live editor stands in the column with the whole document drawn, as
   *  the latest pass over the column read it: every decision block it holds then draws its own
   *  card. Another document's drawn editor says nothing of this one. */
  readonly editorDrawn: boolean;
  /** The document cannot be opened beside the list: the read failed, or its own admission did. */
  readonly failed: boolean;
  /** The thread of `item` fell back to standing alone, which no drawing pass places: the turn the
   *  early stage opened at keeps its place through that change, and the column is the reader's
   *  from there, with the browser's own scroll anchoring back on (`pane-placement.ts`). */
  readonly fellBack: (item: string) => void;
  /** Holds the reader's turn of the early stage in the column once the thread stands under its
   *  block, with the comment's mark brought into view beside it while the column may still be
   *  written (`keepTheirTurn`). */
  readonly holdTheirTurn: (turn: TheirTurn) => void;
  readonly isClosed: boolean;
  readonly onUnavailable: () => void;
  readonly ownerRead: boolean;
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
  /** Whether the column may still be written for the open item: no press, scroll, touch or key
   *  of the reader's in it yet, no scroll of it by anybody else, and its drawing not yet settled
   *  (`pane-placement.ts`, which names the scrolls that leave it held). */
  readonly writes: () => boolean;
}

/** The turn of an early thread the column holds in place, and where it stands under the column's
 *  visible top (`visibleTop`): the one the early stage opened at, from that scroll, while the
 *  column may be written, and the one the reader left in view once they have taken the column
 *  over. */
interface TheirTurn {
  readonly element: HTMLElement;
  readonly top: number;
}

/** A thread drawn alone before its document places it (`DocumentPane`). */
interface EarlyThread {
  /** The thread stands alone above the document with its turns drawn, so the reader reads it
   *  there: no section or mark is placed over it. */
  readonly holds: () => boolean;
  /** The thread stands alone still to open: not under its block, neither opened there nor its
   *  read given up. The placement's clocks wait for it (`holdSection`). Online every attempt of
   *  the read ends within its deadline and retries, so it opens or gives up; while the browser is
   *  offline the read is paused, and the column stays held until the reader acts or selects
   *  another item. */
  readonly opening: () => boolean;
  /** The thread stands under its block, has told where it opens and opens in this layout phase
   *  (`DocumentThreadPlacement.opened`): selected in a document already drawn, its block takes it
   *  before it tells. No section or mark is placed over it first. */
  readonly opensUnderBlock: () => boolean;
  /** The turn the early stage and then the placement hold in place. */
  readonly theirTurn: RefObject<TheirTurn | undefined>;
}

/** `element` as the reader's turn: where it stands under the column's visible top now. */
function turnAt(element: HTMLElement, column: HTMLElement): TheirTurn {
  return { element, top: element.getBoundingClientRect().top - visibleTop(column) };
}

/** Puts the reader's turn back where it stood under the column's visible top. Given the
 *  comment's mark, the same write also brings the whole mark into view by the least scroll that
 *  keeps the turn's start inside the column, so the reader sees the words the comment is about
 *  beside the turn the early stage showed them. Where no scroll shows the whole mark with the
 *  turn's start inside the column, the turn keeps its place and nothing else moves: a scroll part
 *  of the way would show no more of the mark and hide most of the turn. One write for both, so no
 *  frame shows the turn kept and the mark not yet brought. */
function keepTheirTurn(
  turn: TheirTurn,
  column: HTMLElement,
  mark?: { readonly content: HTMLElement; readonly selector: string }
): void {
  if (!turn.element.isConnected) return;
  const box = visibleBox(column);
  const kept = turn.element.getBoundingClientRect().top - box.top - turn.top;
  const at = mark === undefined ? undefined : boxOf(mark.content, mark.selector);
  if (at === undefined) {
    moveTheBox(column, kept);
    return;
  }
  // Once kept, a further move of `m` whole pixels leaves the turn's start `turn.top - m` under the
  // column's visible top, and the mark from `at.top - kept - m` to `at.bottom - kept - m` on the
  // screen: the moves from `least` to `most` show the whole mark with the turn's start inside the
  // column.
  const least = Math.max(
    Math.ceil(at.bottom - kept - box.bottom),
    Math.floor(turn.top - box.height) + 1
  );
  const most = Math.min(Math.floor(at.top - kept - box.top), Math.floor(turn.top));
  moveTheBox(column, kept + (least > most ? 0 : Math.min(Math.max(least, 0), most)));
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
 *
 * A thread with an early stage (`early`) holds the column from the press, since the reader reads
 * that stage before the document is placed: once they act in the column, nothing here scrolls
 * it. While the stage stands alone above the document nothing is placed over it, and the turn it
 * opened at is kept where that scroll put it; once the thread stands under its block, that turn
 * is held in the column instead of the section, with the comment's mark brought into view beside
 * it (`keepTheirTurn`). A thread that falls back to standing alone opens there unless the reader
 * has acted, and then lets the column go; one whose card would stand wholly outside the column
 * where the column stood opens all the same, as the base's lone thread does.
 */
function useDocumentAtBlock({
  artifactId,
  blockId,
  early,
  inView,
  inViewHiddenOnly,
  roomFree,
  issueKey,
  item,
}: {
  artifactId: string;
  blockId: string;
  early: EarlyThread | undefined;
  /** What the column brings into view once its section is placed: the comment's own mark, for a
   *  thread anchored to text, or the decision's card. */
  inView: string | null;
  /** Whether `inView` is brought in only where the section leaves it wholly out of view, as a
   *  decision's card is; a comment's mark is brought in whole. */
  inViewHiddenOnly: boolean;
  /** The document is drawn with no room (a retired one's current text, `RetiredContext`): its
   *  placement follows that drawing at once, with no settle and no read of the live text. */
  roomFree: boolean;
  issueKey: string | null;
  item: string;
}): DocumentAtBlock {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const [sectionBar, setSectionBar] = useState<SectionBar | undefined>(undefined);
  const [sectionBlockId, setSectionBlockId] = useState<string | undefined>(undefined);
  // Whether the editor has drawn the block the column is opened at; undefined until the whole
  // document is drawn. A document that holds no such block is an anchor the column cannot
  // place, which is what its host falls back from.
  const [found, setFound] = useState<{ readonly item: string; readonly found: boolean }>();
  const blockFound = found?.item === item ? found.found : undefined;
  // The document whose live editor stands drawn in the column, as the latest pass read it.
  const [drawnEditor, setDrawnEditor] = useState<string | undefined>(undefined);
  // This column's placement, while one is on: the hold on the column, and the item it was armed
  // for. An early thread arms one at its press, since the reader reads its early stage before the
  // document is placed; a question with no early stage arms one once its document shows. The
  // effect below lets it go with its item, and "Skip to the answer" - a placement of the reader's
  // own, pressed in the head rather than in the column - lets it go early.
  const placement = useRef<{ hold: SectionHold; item: string } | undefined>(undefined);
  const settled = useSettledOnDocument(artifactId);
  const earlyRef = useRef(early);
  earlyRef.current = early;
  // What comes into view with the reader's turn: a comment's mark. A decision's card holds the
  // turn itself, which comes alone.
  const mark = inViewHiddenOnly ? null : inView;
  const hasEarly = early !== undefined;
  // A layout effect, so the hold is armed before the thread's own effects tell the early stage's
  // turn, and let go in the same phase. The placement is let go with the item it was armed for,
  // and not with the document the column happens to be showing, so a read of the document that
  // fails and recovers arms no second placement for the item the reader is still on.
  useLayoutEffect(() => {
    const column = scroller.current;
    if (hasEarly && column !== null) {
      placement.current = {
        hold: holdSection(column, { opening: () => earlyRef.current?.opening() === true }),
        item,
      };
    }
    return () => {
      placement.current?.hold.release();
      placement.current = undefined;
      // "Skip to the answer" leaves a re-run that watches the column's drawn document until the
      // landing watch's limit (`LIMIT_MS`). Dropped here, it cannot write the next item's column.
      cancelBlockScroll();
    };
  }, [hasEarly, item]);

  const user = useQuery(whoAmIQuery()).data;
  const issue = useQuery({
    ...issueQuery(issueKey ?? undefined),
    enabled: issueKey !== null,
  });
  const artifactQuery = useQuery({ ...artifactQueryOptions(artifactId), enabled: settled });
  // The read the document page's own editor is admitted by: the server answers it `409
  // DOC_SCHEMA` for a tree outside the Proof schema, and the page offers a repair or a rebuild
  // for what it says. A column beside a list offers neither, so it reads the text itself, under
  // the page's own key, and falls back to the card rather than mounting a document that cannot
  // open.
  const textQuery = useQuery({
    ...liveTextQueryOptions(artifactId),
    enabled: settled && !roomFree,
  });

  const artifact = artifactQuery.data;
  // A document whose own admission failed after this column's read succeeded falls back too: the
  // page answers that with a repair or a rebuild prompt, which a column beside a list never
  // shows, so the document reports it here instead (`onUnavailable`). The report names the
  // document it is about, so selecting another row is not answered with the last one's failure.
  const [unavailable, setUnavailable] = useState<string | undefined>(undefined);
  const failed =
    !roomFree && (artifactQuery.isError || textQuery.isError || unavailable === artifactId);
  const showsDocument = roomFree || (!failed && artifact !== undefined);

  // The editor draws its blocks after the socket syncs, and a diagram or a picture moves them
  // again afterwards, so the placement runs on every change of the drawn document: the scroll
  // for as long as the placement may still write the column (`pane-placement.ts`), and the bar
  // whenever the blocks move. The first pass runs in the commit that shows the document, and each
  // later one in the frame of the change it answers, so the scroll comes before the browser
  // paints what it brings into view: what Chromium paints out of view, it times as painted out
  // of view, and times no more.
  useLayoutEffect(() => {
    setSectionBar(undefined);
    setSectionBlockId(undefined);
    setFound(undefined);
    setDrawnEditor(undefined);
    const column = scroller.current;
    const drawn = content.current;
    if (column === null || drawn === null || !showsDocument) {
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
      placement.current = {
        hold: holdSection(column, { opening: () => earlyRef.current?.opening() === true }),
        item,
      };
    }
    const place = () => {
      // The ref owns the hold, so each pass reads it rather than closing over one: an item the
      // reader has moved on from leaves no hold here to write this column with.
      const hold = placement.current?.hold;
      // A document still being drawn says nothing about the block: the editor builds it a batch
      // of blocks at a time, from the top, so a block deep in the document is missing for as
      // long as the build has not reached it. Only the drawn document - every block of it in the
      // editor - says the block is not there (`DOCUMENT_DRAWN_ATTRIBUTE`).
      const documentDrawn = drawn.querySelector(`[${DOCUMENT_DRAWN_ATTRIBUTE}]`) !== null;
      setDrawnEditor(documentDrawn ? artifactId : undefined);
      const block = blockElement(drawn, blockId);
      if (block === null) {
        if (!documentDrawn) {
          return;
        }
        // The document stands drawn in the column, which is what the clocks are of, even where
        // the block the column was opened at is not one of its blocks.
        hold?.drawing();
        setFound((current) =>
          current?.item === item && !current.found ? current : { found: false, item }
        );
        return;
      }
      // The clocks are of the placement's own drawing, which starts once nothing stands over it,
      // or once the whole document has drawn with the early stage still over it: a block drawn by
      // a view of its own - a typed block, an `ask` - holds no slot for the thread
      // (`installTypedBlocks`), so the thread stands alone over it for good.
      const early = earlyRef.current?.holds() === true;
      if (!early || documentDrawn) hold?.drawing();
      setFound((current) =>
        current?.item === item && current.found ? current : { found: true, item }
      );
      const headingId = sectionHeadingId(drawn, blockId);
      // One lookup of the heading for the pass, since `place()` runs on every drawing batch:
      // the scroll below and the bar under it are about the same element.
      const heading = headingId === undefined ? null : blockElement(drawn, headingId);
      // Which section the column is opened at is known as soon as the block is drawn, whether
      // or not the scroll has got there yet: it is what the head's "Open page" opens at. The
      // bar below it is drawn for as long as the document is, placement or none.
      setSectionBlockId(headingId);
      if (hold?.writes() === true && !early && earlyRef.current?.opensUnderBlock() !== true) {
        const turn = earlyRef.current?.theirTurn.current;
        if (turn !== undefined) {
          // The reader was reading the thread's early stage: the turn they read stays in the
          // column, and the section is not scrolled to over it.
          keepTheirTurn(
            turn,
            column,
            mark === null ? undefined : { content: drawn, selector: mark }
          );
        } else if (headingId === undefined || heading !== null) {
          // A block before any heading has no section, so the column opens at the document's
          // start. That write stays for a document the column already shows: the scroller is
          // one element that outlives the row, so a second question of it would otherwise open
          // at the offset the question before it left. A section whose own heading is not drawn
          // is written not at all, as it is not today: the start of the document is not where
          // it is.
          if (heading === null) {
            putTheBoxAt(column, 0);
          } else {
            scrollElementToTop(heading, column);
          }
          // Then what the column was opened for - the comment's own mark, or the decision's
          // card - which a long section can leave below the column's foot, is brought into view,
          // so the reader sees the range the comment is about, or the question to answer. It is
          // placed after the section on every pass, never instead of it.
          if (inView !== null) {
            bringIntoView(drawn, inView, column, inViewHiddenOnly);
          }
        }
      }
      const bar = sectionBarOf(drawn, heading, block);
      setSectionBar((current) => (sameBar(current, bar) ? current : bar));
    };
    // The mutations of one frame are one pass, at the frame. A resize is answered in its own
    // callback, which the browser runs after the frame's animation frames and before it paints:
    // the cell widths a table's drawer writes in an animation frame after this pass's
    // (`drawCellLineWidths`) move what stands under the table in that same paint.
    let frame: number | undefined;
    const nextFrame = () => {
      frame ??= requestAnimationFrame(() => {
        frame = undefined;
        place();
      });
    };
    place();
    // The editor moves its blocks by more than it adds them: a picture or a diagram that draws
    // where a node view already stood changes no child of `drawn`, so attributes and text are
    // watched beside them.
    const drawing = new MutationObserver(nextFrame);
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
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, [artifactId, blockId, inView, inViewHiddenOnly, item, mark, showsDocument]);

  const skipToBlock = useCallback(() => {
    const column = scroller.current;
    if (column !== null) {
      // The reader's own placement: the column is theirs from here, so the section's is over.
      // The drawn document is what the skip's re-run watches, so a card, a picture or a font
      // drawing above the block puts the block back at the top rather than pushing it down the
      // column (`scrollBlockToTop`).
      placement.current?.hold.release();
      scrollBlockToTop(blockId, column, content.current ?? undefined);
    }
  }, [blockId]);

  const writes = useCallback(() => placement.current?.hold.writes() === true, []);

  // The early stage's turn is kept where the scroll that opened it put it, on every change of what
  // the column holds, as the placed stage's is above, a resize in its own callback: the browser's
  // own anchoring is off while the hold is on (`pane-placement.ts`), and an earlier turn edited
  // live or a picture drawn above it would otherwise push it down the column.
  useEffect(() => {
    const column = scroller.current;
    const drawn = content.current;
    if (!hasEarly || column === null || drawn === null) {
      return;
    }
    const keep = () => {
      const turn = earlyRef.current?.theirTurn.current;
      if (turn !== undefined && earlyRef.current?.holds() === true && writes()) {
        keepTheirTurn(turn, column);
      }
    };
    let frame: number | undefined;
    const nextFrame = () => {
      frame ??= requestAnimationFrame(() => {
        frame = undefined;
        keep();
      });
    };
    const changes = new MutationObserver(nextFrame);
    changes.observe(drawn, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    const sizes = new ResizeObserver(keep);
    sizes.observe(drawn);
    return () => {
      changes.disconnect();
      sizes.disconnect();
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, [hasEarly, writes]);

  const fellBack = useCallback(
    (fallen: string) => {
      const column = scroller.current;
      const turn = earlyRef.current?.theirTurn.current;
      if (placement.current?.item !== fallen) return;
      if (column !== null && turn !== undefined && writes()) keepTheirTurn(turn, column);
      placement.current.hold.release();
    },
    [writes]
  );

  const holdTheirTurn = useCallback(
    (turn: TheirTurn) => {
      const column = scroller.current;
      const drawn = content.current;
      if (column === null) return;
      keepTheirTurn(
        turn,
        column,
        mark !== null && drawn !== null && writes() ? { content: drawn, selector: mark } : undefined
      );
    },
    [mark, writes]
  );

  return {
    artifact,
    blockFound,
    content,
    editorDrawn: drawnEditor === artifactId,
    failed,
    fellBack,
    holdTheirTurn,
    isClosed: issue.data !== undefined && issue.data.closed_at !== null,
    onUnavailable: () => setUnavailable(artifactId),
    ownerRead: issueKey === null || issue.isSuccess || issue.isError,
    ready: settled && artifact !== undefined && user !== undefined && textQuery.data !== undefined,
    scroller,
    sectionBar,
    sectionBlockId,
    showsDocument,
    skipToBlock,
    user,
    writes,
  };
}

/** The live document in the column, with whatever its host draws under one of its blocks. */
function PaneDocument({
  anchoredThread,
  artifact,
  document,
  keptDecisionFooters,
  onAskAnswered,
  selectedDecision,
  user,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  artifact: Artifact;
  document: DocumentAtBlock;
  keptDecisionFooters: ProofDocumentProps["keptDecisionFooters"];
  onAskAnswered?: AskAnswered;
  selectedDecision: ProofDocumentProps["selectedDecision"];
  user: AuthenticatedUser;
}): ReactNode {
  return (
    <ProofDocument
      anchoredThread={anchoredThread}
      artifact={artifact}
      highlight={undefined}
      isClosed={document.isClosed}
      keptDecisionFooters={keptDecisionFooters}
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
      selectedDecision={selectedDecision}
      showDiff={false}
      surface="pane"
      user={user}
    />
  );
}

/** The column carries no version picker: which version it shows is the question's, never the
 *  reader's. */
function noVersionChange(): void {}

/** A comment thread anchored in the document: drawn once, standing alone until the document
 *  places it under its block, and moved there whole, so what the reader holds in it - a draft,
 *  its caret, a fold, a reply still out - goes with it. */
export interface PaneThread {
  /** The thread alone around `host`, the element its body is drawn in: before the document
   *  places it, and, with `fallback`, where the document cannot be opened or holds no such
   *  block. */
  readonly alone: (host: ReactNode, fallback: boolean) => ReactNode;
  readonly blockId: string;
  /** The thread itself; `placed` says whether it stands under its block, and `fallback` whether
   *  it stands alone in place of a document that cannot be opened or holds no such block. */
  readonly body: (placed: boolean, fallback: boolean) => ReactNode;
  readonly markId: string | null;
}

/** A question written as a decision block: drawn at its press from the block's readiness
 *  (`decisionReadinessQuery`), and its footer moved into the block once the editor draws it. */
interface PaneDecision {
  readonly ask: Ask & Pick<AskWithTrees, "question_tree">;
  /** The Inbox's own read of the ask's thread, which the card under the block is seeded from;
   *  undefined where the column's own read of it already holds it. */
  readonly initialThread: AskRead | undefined;
  /** The open this question's press timed, whose result the early form is once its readiness is
   *  in; undefined where the row's own flow watches for the result. */
  readonly open: InboxOpenTiming | undefined;
  /** The project document holding the block, for an ask on no issue. */
  readonly owner: ProjectDocument | undefined;
}

export interface DocumentPaneProps {
  /** What the column draws under the document, or under what it falls back to: Done's record
   *  of the reader's answers and replies on the ask the document holds (`DonePane.tsx`). */
  after?: ReactNode;
  artifactId: string;
  blockId: string;
  /** The decision block's ask; a comment thread has none. */
  decision?: PaneDecision;
  /** What the column draws in this frame instead of the document, for a question: its own card,
   *  or the ask's thread alone with the text it is anchored to. */
  fallback?: ReactNode;
  /** The head above the document, given what the column found in it. */
  head: (document: DocumentAtBlock) => ReactNode;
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
  /** The comment thread anchored in the document; a decision block's ask has none, because the
   *  block draws its own question and thread. */
  thread?: PaneThread;
}

/** Where a reading column's flows hand their document to the column's one owner of it. */
const DocumentOwnerContext = createContext<((pane: DocumentPaneProps) => () => void) | undefined>(
  undefined
);

/**
 * The reading column's one owner of the document it shows. A comment thread is drawn by
 * `ThreadPane`, a decision block's question by `ReadingPane` and its Reply row by
 * `AskThreadPane`, so moving between them changes the components above the document; each hands
 * its `DocumentPane` here instead, and this draws it in one place, so moving between threads and
 * questions of one document keeps that document's room, its Y.Doc and its one built editor.
 */
export function DocumentOwner({ children }: { children: ReactNode }): ReactNode {
  const [pane, setPane] = useState<DocumentPaneProps | undefined>(undefined);
  const hand = useCallback((next: DocumentPaneProps) => {
    setPane(next);
    return () => setPane((current) => (current === next ? undefined : current));
  }, []);
  return (
    <DocumentOwnerContext value={hand}>
      {children}
      {pane === undefined ? null : <DocumentPaneBody {...pane} />}
    </DocumentOwnerContext>
  );
}

/** The props a host hands whose objects it builds afresh at each render, compared one level in. */
const HANDED_OBJECTS: readonly string[] = ["decision", "thread"];

/** Whether `left` and `right` hold the same values at the same keys, the objects at `deeper` keys
 *  compared the same way one level down. */
function sameFields(left: object, right: object, deeper: readonly string[] = []): boolean {
  const ours: readonly (readonly [string, unknown])[] = Object.entries(left);
  const theirs = new Map<string, unknown>(Object.entries(right));
  if (ours.length !== theirs.size) return false;
  return ours.every(([key, was]) => {
    if (!theirs.has(key)) return false;
    const is = theirs.get(key);
    if (Object.is(was, is)) return true;
    return (
      deeper.includes(key) &&
      typeof was === "object" &&
      was !== null &&
      typeof is === "object" &&
      is !== null &&
      sameFields(was, is)
    );
  });
}

/**
 * The body the column draws in a document: the live document opened at one block, under the
 * host's own head, with what it falls back to where the document cannot be opened or the block
 * cannot be placed. Under a `DocumentOwner` it is drawn by that owner; a flow hands its own
 * changes up in the commit it makes them.
 *
 * A host is drawn again whenever the Inbox is, and hands a pane only where it differs from the
 * one it last handed, so the document under the owner is drawn again only for a change of what
 * it draws, never in a second commit of its own after every render of the host. Its `decision`
 * and `thread` are built at each render, so they are compared field by field; every field of
 * theirs is replaced, never written in place, whenever what it says changes: the ask, its thread
 * and the row's document are cache data, the open is one object per press, and the functions
 * and elements a host hands are kept while what they draw is (`ReadingPane`, `ThreadPane`,
 * `DonePane`).
 */
export function DocumentPane(pane: DocumentPaneProps): ReactNode {
  const hand = useContext(DocumentOwnerContext);
  // The host's answer callback is new at each render and is called only when an ask is answered,
  // so the pane hands one callback of its own that calls the host's latest.
  const answered = useRef(pane.onAskAnswered);
  answered.current = pane.onAskAnswered;
  const onAskAnswered = useCallback<AskAnswered>((askId) => answered.current?.(askId), []);
  const next: DocumentPaneProps = {
    ...pane,
    onAskAnswered: pane.onAskAnswered === undefined ? undefined : onAskAnswered,
  };
  const handed = useRef(next);
  if (!sameFields(handed.current, next, HANDED_OBJECTS)) {
    handed.current = next;
  }
  const kept = handed.current;
  useLayoutEffect(() => hand?.(kept), [hand, kept]);
  return hand === undefined ? <DocumentPaneBody {...kept} /> : null;
}

/** What the early form of a decision draws from, once every fact it needs has answered; `ended`
 *  where one never will, which leaves the question to the column's path with no early form, and
 *  `unreadable` where its document is authoritatively retired but the facts its actions need could
 *  not be read. */
type EarlyDecision =
  | { readonly kind: "ended" }
  | { readonly kind: "unreadable" }
  | { readonly kind: "waiting" }
  | ({ readonly kind: "ready"; readonly retired: boolean } & PlacedAskBlock);

function earlyDecisionOf(
  readiness: BlockReadiness | undefined,
  failed: boolean,
  /** Whether the document's present read says it is retired, read only once the readiness read
   *  failed; undefined until it answers. */
  retiredOnFailure: boolean | undefined,
  ownerRead: boolean,
  isClosed: boolean,
  { ask, artifactId, blockId }: { ask: Ask; artifactId: string; blockId: string }
): EarlyDecision {
  if (readiness === undefined) {
    if (!failed || retiredOnFailure === undefined) return { kind: "waiting" };
    return { kind: retiredOnFailure ? "unreadable" : "ended" };
  }
  // A retired document's room is refused, and the projection gives the disposition apart from
  // retirement. Any other refusal takes the column's path, as the base does; a retired one whose
  // block or disposition could not be read grants nothing and completes nothing.
  const retirement = retirementOf(readiness);
  if (readiness.admission.state === "refused" && retirement === undefined) return { kind: "ended" };
  const node = readinessNode(readiness);
  if (node === undefined) return { kind: retirement === undefined ? "ended" : "unreadable" };
  if (retirement === "unknown") return { kind: "unreadable" };
  if (!ownerRead) return { kind: "waiting" };
  const served = servedAskOfBlock(
    [ask],
    { asks: readiness.ask === null ? [] : [readiness.ask], markdown: "" },
    artifactId,
    blockId
  );
  return {
    facts: askBlockFacts(node, served),
    kind: "ready",
    readOnly: isClosed || (retirement ?? readiness.admission.state) === "read_only",
    retired: retirement !== undefined,
    rowResolution: isClosed,
  };
}

/**
 * Whether the answer the query `queryKey` names holds was composed before a change an event
 * reported. An event's refresh marks the reads it can change stale and records the read it owes
 * them (`refreshQueries`, `owesRefresh`), and the debt holds from the event's arrival, before the
 * feed's batch hands the refresh over (`hearRefresh`, read with `heard`). An answer is superseded
 * while it is marked or owed, whenever it was read: a read already out when the event came lands
 * composed before it, and its success clears the mark but not the debt. It stays superseded until
 * a read begun after the event lands - the one owed, or the column's own -, whose answer settles
 * the event's debt; a read that fails leaves the query marked (TanStack marks a failed fetch
 * invalidated).
 */
function useSupersededAnswer(queryKey: QueryKey): boolean {
  const client = useQueryClient();
  const hash = hashKey(queryKey);
  const store = useMemo(() => {
    const cache = client.getQueryCache();
    return {
      read: () => {
        const query = cache.get(hash);
        if (query?.state.data === undefined) return false;
        return query.state.isInvalidated || owesRefresh(client, query, true);
      },
      subscribe: (changed: () => void) => {
        const stopHearing = subscribeHeardRefreshes(client, changed);
        const stopWatching = cache.subscribe((event) => {
          if (event.type === "updated" && event.query.queryHash === hash) changed();
        });
        return () => {
          stopHearing();
          stopWatching();
        };
      },
    };
  }, [client, hash]);
  return useSyncExternalStore(store.subscribe, store.read);
}

/**
 * The two hosts draw the same pane - a question written as a decision block
 * (`ReadingPane.tsx`) and a thread in its own document (`ThreadPane.tsx`) - and differ only in
 * what they put in it: the head, what the frame is of, what it falls back to, the name the
 * skeleton opens, and whose slot the document carries, the ask's answer or the thread.
 *
 * A comment thread is drawn at its press, before and whatever its document's reads do: alone,
 * in place of the skeleton (the early stage), as its fall-back draws it but for the quote, the
 * document's own words, which come with the document (`ThreadPane.tsx`). A decision is drawn
 * early once its block's readiness, its ask and its owner's closed state have all answered: the
 * block's header, its question and the footer the placed card would choose for the same facts,
 * all at once; until then it draws the skeleton, and a readiness read that fails leaves it to
 * the path with no early form. Its document is built once the selection has settled on it and
 * that first content has drawn - or the reads it draws from gave up, or stayed out past the open's
 * target (`EARLY_READ_GRACE_MS`), or the open's bound passed - so the build never delays that
 * draw; reads still out past the target have missed it already, and the document is built as the
 * base builds it. A document already built for another item of it stays. Once the editor draws the
 * block, the thread, or the decision's footer, moves into it with no further press: it is drawn
 * once, through a portal into an element this pane owns, and that element is moved into the
 * block's slot, so React keeps every instance in it. A decision's footer has an element of its
 * own, so the footer its block received stays in that block, drawn as the block's own, while the
 * reader selects other decisions or threads of the document.
 *
 * Memoized: its owner is drawn again with every render of the column above it, and draws it with
 * the pane last handed, which `DocumentPane` keeps while it draws the same.
 */
const DocumentPaneBody = memo(function DocumentPaneBody({
  after,
  artifactId,
  blockId,
  decision,
  fallback,
  head,
  issueKey,
  item,
  label,
  loadingName,
  onAskAnswered,
  paneBody,
  thread,
}: DocumentPaneProps): ReactNode {
  const [threadHost] = useState(() => window.document.createElement("div"));
  // The decision's header and question, drawn once into an element of their own, which a retired
  // document's context moves into its block, so the question's painted element is kept.
  const [questionHost] = useState(() => window.document.createElement("div"));
  // Whether the element stands in the document's slot under its block.
  const [placed, setPlaced] = useState(false);
  const placedRef = useRef(false);
  // The item whose first content has drawn, given up its read, or outlived the open's bound.
  const [drawnItem, setDrawnItem] = useState<string | undefined>(undefined);
  // The item whose early stage's reads have stayed out past `EARLY_READ_GRACE_MS` with nothing yet
  // drawn: a thread's own read (`placement.reading`), or a decision's early-form reads.
  const [readingItem, setReadingItem] = useState<string | undefined>(undefined);
  // The document whose editor this pane has built.
  const [builtFor, setBuiltFor] = useState<string | undefined>(undefined);
  // The decision whose early form drew before its block did, and the one whose block the
  // document drew first: only the first moves its footer, so a placed card never swaps its own.
  const [earlyItem, setEarlyItem] = useState<string | undefined>(undefined);
  const [lateItem, setLateItem] = useState<string | undefined>(undefined);
  // The item the column is on, and whether its early form has drawn since the column moved to it:
  // a form drawn on an earlier visit went when the column left the item.
  const [visit, setVisit] = useState({ drawn: false, item });
  if (visit.item !== item) setVisit({ drawn: false, item });
  const [placedBlock, setPlacedBlock] = useState<
    { readonly block: PlacedAskBlock; readonly item: string } | undefined
  >(undefined);
  // The selected decision's footer until its block receives it, and the footers the blocks of the
  // built document received, by ask id, which go with their blocks or with the document.
  const [earlyFooter, setEarlyFooter] = useState<
    { readonly footer: DecisionFooter; readonly item: string } | undefined
  >(undefined);
  const [kept, setKept] = useState<{
    readonly artifactId: string | undefined;
    readonly footers: ReadonlyMap<string, DecisionFooter>;
  }>({ artifactId: undefined, footers: new Map() });
  const releaseFooter = useCallback((askId: string, footer: DecisionFooter) => {
    setKept((current) => {
      if (current.footers.get(askId) !== footer) return current;
      const footers = new Map(current.footers);
      footers.delete(askId);
      return { artifactId: current.artifactId, footers };
    });
  }, []);
  const keptFooter = decision === undefined ? undefined : kept.footers.get(item);
  if (decision !== undefined && keptFooter === undefined && earlyFooter?.item !== item) {
    setEarlyFooter({ footer: createDecisionFooter(item, blockId, releaseFooter), item });
  }
  const currentFooter =
    decision === undefined
      ? undefined
      : (keptFooter ?? (earlyFooter?.item === item ? earlyFooter.footer : undefined));
  // The element the item's own content is drawn in: the thread's, or the decision's footer's.
  const host = currentFooter?.element ?? threadHost;
  const itemRef = useRef(item);
  itemRef.current = item;
  const theirTurn = useRef<TheirTurn | undefined>(undefined);
  // Whether the item's thread is done opening - opened standing alone (`placement.opened`), or its
  // own read gave up (`placement.failed`) - and whether it fell back before that: a thread that
  // falls back first, its read still out or answered under its block, still opens as a thread the
  // pane shows alone does, and lets the column go only once that opening is made or will never be.
  const openingDone = useRef(false);
  const fellBeforeOpening = useRef(false);
  // Where the thread said it opens while it stands alone - its first unread reply, or null where
  // it opens where it stands - and undefined while it stands under its block or has said nothing.
  const standingOpen = useRef<HTMLElement | null | undefined>(undefined);
  // A fall-back whose card would stand wholly outside the column, which opens at its first unread
  // reply once the thread says where that is, even with the column the reader's.
  const fallenOutside = useRef(false);
  const hasThread = thread !== undefined;
  const hasEarly = hasThread || decision !== undefined;
  // What stands in the element once the item's first content has drawn there.
  const drawnSelector = hasThread
    ? `[data-inbox-thread="${CSS.escape(item)}"]`
    : `[data-inbox-decision-footer="${CSS.escape(item)}"]`;
  const drawnSelectorRef = useRef(drawnSelector);
  drawnSelectorRef.current = drawnSelector;
  // A thread tells where it opens in the commit that draws its turns, and its layout effects run
  // before this pane's: in the commit that selects it, the item is started afresh below, and its
  // placement armed (`useDocumentAtBlock`), only after it told. Its opening waits until then
  // (`toldOpen`), so the scroll still comes before the browser paints that commit.
  const startedFor = useRef<string | undefined>(undefined);
  const toldOpen = useRef<
    { readonly firstUnread: HTMLElement | null; readonly threadId: string } | undefined
  >(undefined);
  const early = useMemo<EarlyThread | undefined>(
    () =>
      hasEarly
        ? {
            holds: () =>
              !placedRef.current && host.querySelector(drawnSelectorRef.current) !== null,
            opening: () => hasThread && !placedRef.current && !openingDone.current,
            opensUnderBlock: () =>
              placedRef.current && toldOpen.current?.threadId === itemRef.current,
            theirTurn,
          }
        : undefined,
    [hasEarly, hasThread, host]
  );
  // The turn, and whether the thread is done opening or fell back, are of `item`: the next item's
  // placement holds no turn the reader read in this one. Ahead of the placement's own effects, so
  // its first pass for the item reads no turn of the item before.
  useLayoutEffect(() => {
    theirTurn.current = undefined;
    openingDone.current = false;
    fellBeforeOpening.current = false;
    standingOpen.current = undefined;
    fallenOutside.current = false;
    startedFor.current = item;
  }, [item]);
  const readiness = useQuery({
    ...decisionReadinessQuery(artifactId, blockId),
    enabled: decision !== undefined,
  });
  // The ask as the Inbox's own read of its thread holds it, which the card's answer and reply
  // writes update, over the row it was opened from: older data never replaces an early answer.
  // The key is shared, so this observer keeps the read's own function and sends it only for an
  // early form that waits on its newer answer (below): a `skipToken` here would replace the
  // function every other reader's refresh runs.
  const askThread = useQuery({
    ...askThreadQuery(decision?.ask.id ?? item),
    enabled: false,
    initialData: decision?.initialThread,
  });
  const decisionAsk = decision === undefined ? undefined : (askThread.data?.ask ?? decision.ask);
  // The early form draws the block's facts from its readiness and the ask's record from that read
  // of the ask, and an event can change either. An answer of either composed before such a change
  // is read again: until the item's early form has drawn on this visit, the column takes the
  // decision as still out, so no footer is chosen and no result is completed from facts already
  // gone. A form already drawn stays until the newer answer lands. An ask event that came while
  // the Inbox's list read was out, before the ask's thread was cached, marked nothing on it but
  // the feed's record (`hasPendingAskThreadInvalidation`), so the ask seeded from that list counts
  // as superseded until a read of it lands on this visit. An ask whose read failed on this visit
  // holds nothing, since no newer answer of it is coming, and the form cannot be stranded; one
  // that failed on an earlier visit is read again. The observer's key is the item's, so the reads
  // since it moved to the ask (`isFetchedAfterMount`) are this visit's.
  const readinessSuperseded = useSupersededAnswer(
    decisionReadinessQuery(artifactId, blockId).queryKey
  );
  const askSuperseded = useSupersededAnswer(askThreadQuery(decision?.ask.id ?? item).queryKey);
  const queryClient = useQueryClient();
  const askPending =
    decision !== undefined &&
    !askThread.isFetchedAfterMount &&
    hasPendingAskThreadInvalidation(queryClient, decision.ask);
  const formUndrawn =
    decision !== undefined && !(visit.item === item && visit.drawn) && keptFooter === undefined;
  const readinessHeld = formUndrawn && readinessSuperseded;
  const askHeld =
    formUndrawn &&
    (askSuperseded || askPending) &&
    !(askThread.isError && askThread.isFetchedAfterMount);
  const readinessAnswer = readinessHeld || askHeld ? undefined : readiness.data;
  // An early form waiting on a newer answer reads it itself, at once, rather than when the second
  // the scheduler holds its own read to ends: a read begun after the change settles the change's
  // debt as it lands (`owesRefresh`). Each read is sent only while its own answer is superseded: a
  // current one would land no newer, and the form, still waiting on the other, would send it
  // again as each landed. Not once the readiness read has failed, which ends the early stage
  // instead, nor where the block drew its own card first.
  const readsAgain =
    readinessHeld &&
    readiness.data !== undefined &&
    !readiness.isError &&
    readiness.fetchStatus === "idle" &&
    lateItem !== item;
  const { refetch } = readiness;
  useEffect(() => {
    if (readsAgain) void refetch({ cancelRefetch: false });
  }, [readsAgain, refetch]);
  const asksAgain =
    askHeld &&
    askThread.data !== undefined &&
    askThread.fetchStatus === "idle" &&
    lateItem !== item;
  const { refetch: readAskAgain } = askThread;
  useEffect(() => {
    if (asksAgain) void readAskAgain({ cancelRefetch: false });
  }, [asksAgain, readAskAgain]);
  // A retired document whose disposition and block the readiness gives is drawn with no room,
  // so nothing it draws waits for the settle that keeps a held key from opening rooms.
  const roomFree =
    decision !== undefined &&
    readinessAnswer !== undefined &&
    (retirementOf(readinessAnswer) === "writable" ||
      retirementOf(readinessAnswer) === "read_only") &&
    readinessNode(readinessAnswer) !== undefined;
  const document = useDocumentAtBlock({
    artifactId,
    blockId,
    early,
    inView:
      thread !== undefined
        ? thread.markId === null
          ? null
          : `[data-id="${CSS.escape(thread.markId)}"]`
        : decision === undefined
          ? null
          : `[data-ask-card="${CSS.escape(item)}"], [data-ask-record="${CSS.escape(item)}"]`,
    inViewHiddenOnly: thread === undefined,
    issueKey,
    item,
    roomFree,
  });
  const { artifact, blockFound, failed, user } = document;
  // Where the readiness read fails, the document's present read says whether it is retired: the
  // server's own fact, with no room. A refusal of that read says nothing of retirement.
  const retirementRead = useQuery({
    enabled: decision !== undefined && readiness.isError,
    queryFn: ({ signal }) => api.artifactRetired(artifactId, signal),
    queryKey: ["artifact", artifactId, "retired"],
  });
  const retiredOnFailure = !readiness.isError
    ? undefined
    : retirementRead.isSuccess
      ? retirementRead.data
      : retirementRead.isError
        ? false
        : undefined;
  const earlyForm =
    decisionAsk === undefined
      ? undefined
      : earlyDecisionOf(
          readinessAnswer,
          readiness.isError,
          retiredOnFailure,
          document.ownerRead,
          document.isClosed,
          { artifactId, ask: decisionAsk, blockId }
        );
  // A malformed block's early form draws the block's own content, every paragraph and list of it,
  // as the base's placed block does above its malformed footer; a well-formed one draws its
  // question alone, its options being the footer's.
  const malformed = earlyForm?.kind === "ready" && earlyForm.facts.malformedReason !== undefined;
  const malformedNode = useMemo(
    () => (malformed && readinessAnswer !== undefined ? readinessNode(readinessAnswer) : undefined),
    [malformed, readinessAnswer]
  );
  // A decision whose early form's reads stay out past the open's target is built into its
  // document then, as a thread whose own read does (`placement.reading`).
  const earlyReadsOut = decision !== undefined && earlyForm?.kind === "waiting";
  useEffect(() => {
    if (!earlyReadsOut) return;
    const grace = window.setTimeout(() => setReadingItem(item), EARLY_READ_GRACE_MS);
    return () => {
      window.clearTimeout(grace);
      setReadingItem((current) => (current === item ? undefined : current));
    };
  }, [earlyReadsOut, item]);
  // A retired document whose disposition is known opens no live room: its question completes
  // from its readiness, and its current text is drawn without one (`RetiredContext`). One whose
  // facts could not be read opens none either, and shows its fall-back as a failed open.
  const retired = earlyForm?.kind === "ready" && earlyForm.retired;
  const unreadable = earlyForm?.kind === "unreadable";
  // A decision whose block holds the footer it received is neither: that footer stays its block's
  // whatever its readiness reads now.
  const fresh = keptFooter === undefined && earlyItem !== item && lateItem !== item;
  if (decision !== undefined && blockFound === true && fresh) {
    setLateItem(item);
  }
  // A block the live editor has drawn draws its own card, however early the readiness answered.
  // Once that editor has drawn the whole document, the early form draws no more: where the block
  // is not there, the base draws the document with no card, and so does the column, even over an
  // early form already drawn (`blockGone`). Until then it draws at once, as at the press. A
  // retired document opens no live editor, so there the early form draws even where the block
  // drew first.
  if (
    earlyForm?.kind === "ready" &&
    keptFooter === undefined &&
    earlyItem !== item &&
    (retired || (lateItem !== item && !document.editorDrawn))
  ) {
    setEarlyItem(item);
  }
  if (earlyItem === item && earlyForm?.kind === "ready" && visit.item === item && !visit.drawn) {
    setVisit({ drawn: true, item });
  }
  const blockGone = decision !== undefined && !retired && blockFound === false;
  if ((earlyForm?.kind === "ended" || lateItem === item) && drawnItem !== item) {
    setDrawnItem(item);
  }
  const movesFooter =
    decision !== undefined &&
    (keptFooter !== undefined || (earlyItem === item && earlyForm?.kind === "ready"));
  // A decision whose document fails while its early form's reads are still out waits for every one
  // of them - its readiness, the newer answer a superseded readiness or ask waits for, and its
  // owner's closed state: its readiness says whether the question takes the base's fall-back or
  // completes as a retired one with no room, so neither that fall-back nor a result comes before
  // they are in.
  const fallsBack =
    !retired && !unreadable && !earlyReadsOut && (failed || (hasThread && blockFound === false));
  // Where the column stood as the fall-back's first render began: its commit takes the document
  // away, and the browser has clamped the column to what is left before any effect can read it.
  const fallFrom = useRef<{ readonly item: string; readonly top: number } | undefined>(undefined);
  if (!fallsBack) {
    fallFrom.current = undefined;
  } else if (fallFrom.current?.item !== item && document.scroller.current !== null) {
    fallFrom.current = { item, top: document.scroller.current.scrollTop };
  }
  // The question's result is drawn once its early form is, or once the column is on the base's
  // path: the form ended, the block placed with its readiness still out, or the card fallen back.
  useInboxOpenResult(
    decision?.open,
    decision !== undefined &&
      !unreadable &&
      (earlyForm?.kind !== "waiting" || lateItem === item || fallsBack)
      ? decision.ask
      : undefined,
    item,
    "ask"
  );
  // A failed document builds nothing, though a decision's fall-back waits for its readiness.
  const builds =
    !retired &&
    !unreadable &&
    !fallsBack &&
    !failed &&
    document.ready &&
    artifact !== undefined &&
    user !== undefined &&
    (!hasEarly || drawnItem === item || readingItem === item || builtFor === artifactId);
  if (builds && builtFor !== artifactId) setBuiltFor(artifactId);
  // The footers the blocks received go with the built document whose blocks hold them.
  const keptFor = builds ? artifactId : undefined;
  if (kept.artifactId !== keptFor) setKept({ artifactId: keptFor, footers: new Map() });

  // The item's first content has drawn once it stands in the element with no Markdown still
  // parsing, and two frames have passed; the open's bound is the most the build waits.
  useLayoutEffect(() => {
    if (!hasEarly) return;
    let frame: number | undefined;
    let drawn = false;
    const complete = () =>
      host.querySelector(drawnSelector) !== null &&
      host.querySelector("[data-markdown-pending]") === null;
    const check = () => {
      if (drawn || frame !== undefined || !complete()) return;
      frame = requestAnimationFrame(() => {
        frame = requestAnimationFrame(() => {
          frame = undefined;
          if (!complete()) return;
          drawn = true;
          setDrawnItem(item);
        });
      });
    };
    const watch = new MutationObserver(check);
    watch.observe(host, { attributes: true, childList: true, subtree: true });
    check();
    const bound = window.setTimeout(() => setDrawnItem(item), PRESS_LIMIT_MS);
    return () => {
      watch.disconnect();
      window.clearTimeout(bound);
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, [drawnSelector, hasEarly, host, item]);

  const writes = document.writes;
  const scroller = document.scroller;
  const fellBack = document.fellBack;
  // The placement's keeper of a turn, read when it runs, so neither the opening below nor the
  // effect that keeps a placed turn is made again with each mark it brings into view.
  const holdTheirTurn = useRef(document.holdTheirTurn);
  holdTheirTurn.current = document.holdTheirTurn;
  // The thread's own rule picks the turn it opens at; the scroll is this column's, and only while
  // the reader has not taken the column over, or for a fall-back whose card would stand wholly
  // outside the column. A thread standing alone opens at its first unread reply, or where it
  // stands. One under its block is placed with its section, which the reader may already be
  // reading when its read lands, and opens again only once it falls back to standing alone -
  // unless its block took it in the commit that selects it (`selecting`), its read already held,
  // as in a document already drawn: then nothing of the section has been shown, and it opens
  // there once, at its first unread reply or else its first turn, and the placement keeps that
  // turn, with the comment's mark where both fit.
  const openThread = useCallback(
    (threadId: string, firstUnread: HTMLElement | null, selecting: boolean) => {
      const column = scroller.current;
      if (threadId !== itemRef.current) return;
      if (placedRef.current) {
        if (!selecting || openingDone.current) return;
        openingDone.current = true;
        const opensAt = firstUnread ?? host.querySelector<HTMLElement>("[data-inbox-thread-turn]");
        if (opensAt === null || column === null || !writes()) return;
        placeInView(opensAt, { block: "start" });
        theirTurn.current = turnAt(opensAt, column);
        holdTheirTurn.current(theirTurn.current);
        return;
      }
      openingDone.current = true;
      standingOpen.current = firstUnread;
      if (firstUnread !== null && column !== null && (writes() || fallenOutside.current)) {
        placeInView(firstUnread, { block: "start" });
        // Where that scroll put it, wherever the column's end stopped it: the early stage keeps
        // it there, and so does the placement once the thread stands under its block.
        theirTurn.current = turnAt(firstUnread, column);
      }
      fallenOutside.current = false;
      if (fellBeforeOpening.current) fellBack(threadId);
    },
    [fellBack, host, scroller, writes]
  );
  const placement = useMemo<DocumentThreadPlacement>(
    () => ({
      failed: (threadId) => {
        if (threadId !== itemRef.current) return;
        setDrawnItem(threadId);
        openingDone.current = true;
        if (fellBeforeOpening.current) fellBack(threadId);
      },
      opened: (threadId, firstUnread) => {
        if (startedFor.current === threadId) openThread(threadId, firstUnread, false);
        else toldOpen.current = { firstUnread, threadId };
      },
      reading: (threadId) => {
        if (threadId !== itemRef.current) return () => {};
        const grace = window.setTimeout(() => setReadingItem(threadId), EARLY_READ_GRACE_MS);
        return () => {
          window.clearTimeout(grace);
          setReadingItem((current) => (current === threadId ? undefined : current));
        };
      },
    }),
    [fellBack, openThread]
  );
  // After the item is started afresh, and its placement armed, in this commit's layout phase.
  useLayoutEffect(() => {
    const told = toldOpen.current;
    toldOpen.current = undefined;
    if (told !== undefined) openThread(told.threadId, told.firstUnread, true);
  });

  const holdQuestion = useCallback(
    (target: HTMLElement) => {
      moveThreadHost(questionHost, target);
      return undefined;
    },
    [questionHost]
  );
  const holdAlone = useCallback(
    (target: HTMLElement) => {
      moveThreadHost(host, target);
      return undefined;
    },
    [host]
  );
  const hasDecision = decision !== undefined;
  const holdUnderBlock = useCallback(
    (target: HTMLElement) => {
      const column = scroller.current;
      const opened = theirTurn.current;
      // A reader who has not acted reads the turn the early stage opened at, where it was kept,
      // and a decision's section is placed; one who has taken the column over reads whatever they
      // left in view: of a decision, its question where that is in view, which its block draws
      // again in the live editor, and otherwise its footer, whose answer box they may be typing in.
      if (
        column !== null &&
        early?.holds() === true &&
        (!writes() || opened === undefined || !host.contains(opened.element))
      ) {
        theirTurn.current = !hasDecision
          ? turnInView(host, column)
          : writes()
            ? undefined
            : (questionTurn(questionHost, target, column) ?? turnInView(host, column));
      }
      moveThreadHost(host, target);
      placedRef.current = true;
      standingOpen.current = undefined;
      fallenOutside.current = false;
      setPlaced(true);
      return () => {
        placedRef.current = false;
        setPlaced(false);
      };
    },
    [early, hasDecision, host, questionHost, scroller, writes]
  );
  // The element left the early stage, which goes once this commit draws: the turn the reader was
  // reading is put back where it stood, whether or not they have taken the column over since,
  // since neither the stage's going nor the document's coming above it is a move of theirs. The
  // comment's mark comes into view with it only while the column may still be written. Once, as
  // the element moves: a mark that changes afterwards moves no turn, and keeping one then would
  // undo whatever the reader has scrolled since.
  useLayoutEffect(() => {
    const turn = theirTurn.current;
    if (placed && turn !== undefined) holdTheirTurn.current(turn);
  }, [placed]);
  // A thread that falls back stands alone for good, with no drawing pass to place it: it lets the
  // column go once it is done opening, and a document that comes back before then leaves the
  // placement on. Its card opens at its first unread reply where it would stand wholly outside the
  // column where the column stood, as the base's lone thread opens, even once the column is the
  // reader's; while any part of it is in the column, the column stays where the reader has it. A
  // fall-back that ends, its document back, opens nothing the reader has not asked for.
  useLayoutEffect(() => {
    fellBeforeOpening.current = false;
    fallenOutside.current = false;
    if (!hasThread || !fallsBack) return;
    const column = scroller.current;
    const card = host.closest("[data-inbox-pane-fallback]");
    const from = fallFrom.current;
    const outside =
      column !== null && card !== null && from?.item === item && outsideAt(card, column, from.top);
    if (!openingDone.current) {
      fellBeforeOpening.current = true;
      fallenOutside.current = outside;
      return;
    }
    // A column still held keeps the reply the thread opened at in place (`fellBack`).
    const held = writes();
    fellBack(item);
    if (!outside || held) return;
    const opensAt = standingOpen.current;
    if (opensAt === undefined) fallenOutside.current = true;
    else if (opensAt !== null) placeInView(opensAt, { block: "start" });
  }, [fallsBack, fellBack, hasThread, host, item, scroller, writes]);
  // The placed result is named for the open's profile timeline (`io-recorder`), on the selected
  // item's element alone.
  useLayoutEffect(() => {
    if (!placed || fallsBack) return;
    host.dataset.inboxPlaced = item;
    return () => {
      delete host.dataset.inboxPlaced;
    };
  }, [fallsBack, host, item, placed]);
  // The selected decision's block tells what it reads, and hands over the footer it would draw
  // itself, which the footer draws once another item is selected; the block has then received
  // the footer, which stays its block's.
  const onPlaced = useMemo(
    () =>
      currentFooter === undefined
        ? undefined
        : (block: PlacedAskBlock, own: ReactNode) => {
            currentFooter.report(own);
            setPlacedBlock((current) =>
              current?.item === item && samePlacedBlock(current.block, block)
                ? current
                : { block, item }
            );
            setKept((current) =>
              current.footers.get(item) === currentFooter
                ? current
                : {
                    artifactId: current.artifactId,
                    footers: new Map(current.footers).set(item, currentFooter),
                  }
            );
          },
    [currentFooter, item]
  );

  const underBlock = placed && !fallsBack;
  // A footer its block holds stands there from the commit that selects its decision again.
  const footerInBlock = underBlock || keptFooter !== undefined;
  // Under its block the decision's footer is chosen from what the placed block reads then, over
  // the ask the Inbox read, so a block whose facts changed since its readiness shows the footer
  // the base chooses for them. Its ask is the selected ask's row of its owner's ask list, which
  // the placed block reads, as the base's card draws it, so whose turn the question is moves when
  // that list does - but only where that row is as new as the Inbox's read: a row the list read
  // before an edit or hand-on the Inbox's read holds would draw the question as it stood and drop
  // a pick of an option the edit added. The Inbox's read stands there, where the block reads no
  // row of that ask yet - none at all, or another ask's of the same block - and for the early form.
  const decisionBlock = !movesFooter
    ? undefined
    : footerInBlock && placedBlock?.item === item
      ? placedBlock.block
      : earlyForm?.kind === "ready"
        ? earlyForm
        : undefined;
  const blockAsk = decisionBlock?.ask;
  const footerAsk =
    blockAsk !== undefined &&
    decisionAsk !== undefined &&
    blockAsk.id === decisionAsk.id &&
    askRowAsNew(blockAsk, decisionAsk)
      ? blockAsk
      : decisionAsk;
  const decisionFooter =
    decisionAsk === undefined || decisionBlock === undefined
      ? undefined
      : askBlockFooterChoice({ ...decisionBlock, ask: footerAsk });
  const decisionHeader =
    decision === undefined ||
    decisionAsk === undefined ||
    decisionFooter === undefined ||
    earlyForm?.kind !== "ready" ? null : (
      <>
        <AskBlockHeaderContent
          ask={decisionAsk}
          choice={askBlockHeaderChoice(decisionFooter, earlyForm.facts, decisionAsk)}
          facts={earlyForm.facts}
          owner={decision.owner}
        />
        {earlyForm.retired ? (
          <p className={`mb-2 text-sm font-medium ${textMutedOnSurfaceMuted}`}>
            This document is retired.
          </p>
        ) : null}
      </>
    );
  const alone = (): ReactNode => {
    if (thread !== undefined) {
      return underBlock ? null : thread.alone(<ThreadHost hold={holdAlone} />, fallsBack);
    }
    if (unreadable) {
      // The press's own fall-back, drawn with nothing that needs the unknown facts, and out of
      // the open: a failed open has no result to time.
      return (
        <div data-inbox-pane-body={paneBody} data-inbox-pane-fallback="">
          <p className={`text-sm font-medium ${textMutedOnSurfaceMuted}`}>
            This document is retired.
          </p>
          <p className={`mt-1 mb-2 text-sm ${dangerText}`}>
            This question's facts could not be read.
          </p>
          <InboxOpenContext value={undefined}>
            <AskFactsUnknown value>{fallback}</AskFactsUnknown>
          </InboxOpenContext>
        </div>
      );
    }
    if (fallsBack) return fallback;
    if (
      decision === undefined ||
      decisionAsk === undefined ||
      decisionFooter === undefined ||
      earlyForm?.kind !== "ready"
    ) {
      return null;
    }
    if (footerInBlock || blockGone) return null;
    return (
      <div data-inbox-pane-body={paneBody} data-inbox-pane-early="">
        <InboxOpenPaintScope threadId={item}>
          <section
            aria-label="Decision"
            className={`rounded-xl border p-4 ${borderDefault} ${surfaceBg}`}
            data-inbox-decision={item}
          >
            <ThreadHost hold={holdQuestion} />
            <ThreadHost hold={holdAlone} />
          </section>
        </InboxOpenPaintScope>
      </div>
    );
  };
  // The editor stands at one place in this tree for a thread and for a question alike, so a move
  // between them in one document keeps it. The skeleton stands only where no early form does, and
  // where a failed document waits for its decision's readiness.
  const drawsDocument =
    thread === undefined
      ? (!failed || earlyReadsOut) && !unreadable && (builds || decisionFooter === undefined)
      : builds;
  const selectedFooter =
    decision === undefined ||
    decisionAsk === undefined ||
    decisionFooter === undefined ||
    decisionBlock === undefined ? undefined : (
      <AskBlockFooter
        ask={footerAsk}
        choice={decisionFooter}
        detached={false}
        facts={decisionBlock.facts}
        inBody={false}
        onAnswered={onAskAnswered}
        owner={decision.owner}
        sourceRetired={earlyForm?.kind === "ready" && earlyForm.retired}
      />
    );
  // Every decision footer the pane draws: those the blocks received, and the selected decision's
  // before its block receives it.
  const decisionFooters = new Map(kept.footers);
  if (keptFooter === undefined && currentFooter !== undefined && selectedFooter !== undefined) {
    decisionFooters.set(item, currentFooter);
  }
  const keptHosts = new Map(
    [...kept.footers].flatMap(([askId, footer]) =>
      askId === item ? [] : [[footer.blockId, footer.host] as const]
    )
  );
  const body = (
    <>
      {alone()}
      {/* The context waits, as a live document's build does, for the early form's first content
          to draw: placing it moves the question's own painted element into the block's header
          and the footer under it, so the open's result is the early form's paint. */}
      {retired &&
      earlyForm?.kind === "ready" &&
      decisionFooter !== undefined &&
      drawnItem === item ? (
        <RetiredContext
          artifactId={artifactId}
          blockId={blockId}
          holdQuestion={holdQuestion}
          hold={holdUnderBlock}
          item={item}
        />
      ) : null}
      {drawsDocument ? (
        <div data-inbox-pane-body={paneBody}>
          {builds ? (
            <PaneDocument
              anchoredThread={
                thread === undefined
                  ? undefined
                  : {
                      blockId: thread.blockId,
                      children: <ThreadHost hold={holdUnderBlock} />,
                      markId: thread.markId,
                    }
              }
              artifact={artifact}
              document={document}
              keptDecisionFooters={keptHosts}
              onAskAnswered={onAskAnswered}
              selectedDecision={
                decision === undefined
                  ? undefined
                  : {
                      blockId,
                      footer:
                        onPlaced === undefined ||
                        (keptFooter === undefined && decisionFooter === undefined)
                          ? undefined
                          : { host: <ThreadHost hold={holdUnderBlock} />, onPlaced },
                      threadId: item,
                    }
              }
              user={user}
            />
          ) : (
            <LoadingSkeleton label={`Opening ${loadingName}`} />
          )}
        </div>
      ) : null}
      {thread !== undefined
        ? createPortal(
            <DocumentThreadPlacementContext value={placement}>
              <InboxOpenPaintScope threadId={item}>
                {thread.body(underBlock, fallsBack)}
              </InboxOpenPaintScope>
            </DocumentThreadPlacementContext>,
            host
          )
        : null}
      {[...decisionFooters].map(([askId, footer]) => (
        <DecisionFooterPortal
          footer={footer}
          key={askId}
          selected={askId === item ? { drawn: selectedFooter, item } : undefined}
        />
      ))}
      {decisionHeader !== null &&
      earlyForm?.kind === "ready" &&
      decisionAsk !== undefined &&
      (!footerInBlock || retired)
        ? createPortal(
            <InboxOpenPaintScope threadId={item}>
              {decisionHeader}
              {malformedNode === undefined ? (
                <div className="mt-2" data-ask-question="" {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: "" }}>
                  {markdownText({
                    markdown: earlyForm.facts.question,
                    source: askTextSource(decisionAsk),
                    surface: "ask-card-question",
                    tree:
                      earlyForm.facts.question === decisionAsk.question
                        ? decisionAsk.question_tree
                        : undefined,
                  })}
                </div>
              ) : (
                <BlockContent node={malformedNode} />
              )}
            </InboxOpenPaintScope>,
            questionHost
          )
        : null}
    </>
  );

  return (
    <PaneFrame
      content={document.content}
      head={head(document)}
      label={label}
      scroller={document.scroller}
      sectionBar={fallsBack ? undefined : document.sectionBar}
    >
      {body}
      {after}
    </PaneFrame>
  );
});

/** A decision block's own content - its paragraphs and lists - drawn read-only by proof-editor's
 *  display entry as the editor draws the block's content, with none of the block's chrome. Inside
 *  an Inbox result each text holder is built tagged with the body's identifier, as the Markdown
 *  painter builds its own (`tagHolders`), and built again for a new one. */
export function BlockContent({ node }: { node: ProseMirrorNode }): ReactNode {
  const identifier = useInboxOpenElementTiming();
  const root = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = root.current;
    const engine = loadedEngine();
    if (element === null || engine === undefined) return;
    const drawn = drawDisplayTree(engine.schema.topNodeType.create(null, node), {
      schema: engine.schema,
      serializer: engine.serializer,
    });
    const blocks = [...(drawn.querySelector("[data-proof-block-content]")?.childNodes ?? [])];
    for (const block of blocks) tagHolders(block, identifier);
    element.replaceChildren(...blocks);
  }, [identifier, node]);
  return (
    <div
      className="dispatch-markdown mt-2"
      ref={root}
      {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: identifier === undefined ? undefined : "" }}
    />
  );
}

/** How a block of the retired text waits for the view: `waitForView`. */
const WAITING_STYLE = {
  "contain-intrinsic-block-size": "auto 1lh",
  "content-visibility": "auto",
  "overflow-clip-margin": "8px",
} as const;

function stopWaiting(block: HTMLElement): void {
  for (const property of Object.keys(WAITING_STYLE)) block.style.removeProperty(property);
  block.removeEventListener("contentvisibilityautostatechange", stopWaitingOnceDrawn);
}

/** A waiting block's listener, which takes it out of waiting the first time the browser draws it
 *  (`waitForView`). */
function stopWaitingOnceDrawn(event: Event): void {
  const drawn = (event as Event & { readonly skipped?: boolean }).skipped === false;
  if (drawn && event.currentTarget instanceof HTMLElement) stopWaiting(event.currentTarget);
}

/**
 * Leaves the blocks of `root`, the retired text, that the open does not show out of layout until
 * they near the view (`content-visibility: auto`), so a long text's open lays out the decision's
 * section and four screens either side of it: every block more than four screens past the one
 * holding `block`, and every block more than four screens above the section's heading, waits.
 *
 * The browser lays a waiting block out once it stands within a margin of the view, a screen and a
 * half in Chromium, at its own height. The column opens at most a screen from the section (a kept
 * turn, or a card brought into view), so four screens laid out either side keep every waiting block
 * outside that margin in the open's first frame, which lays out nothing more. Nothing of the
 * section waits: the column's placement measures its heading and the block, and the section bar
 * stands at the heading's place in the column's content and follows a move of it a frame later, so
 * a waiting block above the heading that the reader's scroll brings into layout moves the heading
 * only while it stands more than a screen below the view. Without a heading the column opens at
 * the text's start, so nothing above the block waits.
 *
 * A waiting block stands at one line's height, no taller than any block that holds a line of text,
 * so one that comes into layout as the reader scrolls down grows and pulls no block the browser
 * judged far from view into it unpainted; only a block shorter than a line, such as a rule,
 * shrinks then, by less than a line. The containment that waiting brings stays on a block while it
 * is drawn, and would clip what it paints to its box, a long unbroken word past the column's edge
 * among it, and keep its overflow out of the column's scroll. So a block stops waiting the first
 * time the browser draws it, which is while it nears the view, and from then draws as it would
 * have. That containment kept its children's margins from collapsing through its edges, so a block
 * whose first or last child carries one, a list or a quote, can lose up to that margin as it stops,
 * and what stands under it moves up by as much. Its clip edge stands clear of its box for a frame
 * drawn before that, so a focus ring round a link that starts a line is not cut. A block holding
 * preformatted text, whose lines do not wrap, never waits, so its lines widen the column's scroll
 * from the first frame.
 */
function waitForView(root: HTMLElement, block: HTMLElement, blockId: string): void {
  const topLevel = (element: HTMLElement): HTMLElement => {
    let top = element;
    while (top.parentElement !== null && top.parentElement !== root) top = top.parentElement;
    return top;
  };
  /** Every block from `from` on, nearest first, set waiting, but one holding preformatted text. */
  const waiting = (from: Element | null, step: (each: Element) => Element | null) => {
    const blocks: HTMLElement[] = [];
    for (let each = from; each !== null; each = step(each)) {
      if (
        each instanceof HTMLElement &&
        !each.matches("pre") &&
        each.querySelector("pre") === null
      ) {
        for (const [property, value] of Object.entries(WAITING_STYLE)) {
          each.style.setProperty(property, value);
        }
        each.addEventListener("contentvisibilityautostatechange", stopWaitingOnceDrawn);
        blocks.push(each);
      }
    }
    return blocks;
  };
  const placed = topLevel(block);
  const headingId = sectionHeadingId(root, blockId);
  const heading = headingId === undefined ? null : blockElement(root, headingId);
  const sides = [
    {
      blocks: waiting(placed.nextElementSibling, (each) => each.nextElementSibling),
      near: 0,
      span: (last: HTMLElement) =>
        last.getBoundingClientRect().bottom - placed.getBoundingClientRect().bottom,
    },
  ];
  if (heading !== null) {
    sides.push({
      blocks: waiting(
        topLevel(heading).previousElementSibling,
        (each) => each.previousElementSibling
      ),
      near: 0,
      span: (last: HTMLElement) =>
        heading.getBoundingClientRect().top - last.getBoundingClientRect().top,
    });
  }
  // Each round lets twice as many blocks out as the last on each side still short of its four
  // screens, and reads every side after writing every side, so a round lays the text out once.
  const room = 4 * window.innerHeight;
  for (let batch = 4, open = sides; open.length > 0; batch *= 2) {
    for (const side of open) {
      const end = Math.min(side.blocks.length, side.near + batch);
      for (const each of side.blocks.slice(side.near, end)) stopWaiting(each);
      side.near = end;
    }
    open = open.filter(
      (side) => side.near < side.blocks.length && side.span(side.blocks[side.near - 1]) < room
    );
  }
}

/**
 * A retired document's current text, which no live room opens: drawn read-only by proof-editor's
 * display entry, with no editor or collaboration, from the text read's display tree and its block
 * reading. The selected decision's header is drawn into its block's header slot and its footer's
 * element moved into the footer slot, so what the reader holds in it stays. Its row of the
 * reading list is `inbox-retired-document` (`DISPATCH_READING_SURFACES`): the display draws the
 * tree as the editor does, so the renderer has no mount here.
 */
function RetiredContext({
  artifactId,
  blockId,
  holdQuestion,
  hold,
  item,
}: {
  artifactId: string;
  blockId: string;
  /** Takes the decision's header and question, drawn once by the pane, into the block. */
  holdQuestion: (target: HTMLElement) => (() => void) | undefined;
  hold: (target: HTMLElement) => (() => void) | undefined;
  item: string;
}): ReactNode {
  const text = useQuery({
    queryFn: () => api.getArtifactTextWithBlocks(artifactId),
    queryKey: ["artifact", artifactId, "text", "blocks"],
  });
  const root = useRef<HTMLDivElement>(null);
  const [slots, setSlots] = useState<
    | { readonly footer: HTMLElement; readonly header: HTMLElement }
    | "missing"
    | "undrawable"
    | undefined
  >(undefined);
  useLayoutEffect(() => {
    const element = root.current;
    const engine = loadedEngine();
    const answer = text.data;
    if (element === null || engine === undefined || answer === undefined) return;
    const tree = answer.markdown_tree as DocumentJSON | undefined;
    let drawn: DocumentFragment | undefined;
    try {
      drawn =
        tree === undefined
          ? undefined
          : drawDisplayTree(tree, {
              blockIds: answer.blocks?.map((block) => block.id),
              schema: engine.schema,
              serializer: engine.serializer,
            });
    } catch {
      // A tree holding what this build's schema lacks draws nothing, and the question stays.
      element.replaceChildren();
      setSlots("undrawable");
      return;
    }
    element.replaceChildren(...(drawn === undefined ? [] : [drawn]));
    const block = findBlockHost(element, blockId);
    const headerSlot = block?.querySelector<HTMLElement>("[data-dispatch-ask-header]") ?? null;
    const footerSlot = block?.querySelector<HTMLElement>("[data-dispatch-ask-footer]") ?? null;
    if (block === null || headerSlot === null || footerSlot === null) {
      setSlots("missing");
      return;
    }
    block.setAttribute("data-inbox-decision", item);
    // The pane's own question stands in the header slot, so the block's source copy of it hides.
    block.querySelector<HTMLElement>("[data-proof-block-content]")?.setAttribute("hidden", "");
    waitForView(element, block, blockId);
    setSlots({ footer: footerSlot, header: headerSlot });
  }, [blockId, item, text.data]);
  return (
    <div data-inbox-retired-context="">
      {text.isError || slots === "undrawable" ? (
        <p className={`mt-2 text-sm ${dangerText}`}>
          The document's current text could not be read.
        </p>
      ) : null}
      {slots === "missing" ? (
        <p className={`mt-2 text-sm ${dangerText}`}>
          The document's current text holds no such question.
        </p>
      ) : null}
      <div className="dispatch-markdown mt-3" ref={root} />
      {typeof slots === "object"
        ? createPortal(<ThreadHost hold={holdQuestion} />, slots.header)
        : null}
      {typeof slots === "object" ? createPortal(<ThreadHost hold={hold} />, slots.footer) : null}
    </div>
  );
}

/** Where a thread's element is held: an empty element of its own, which takes the thread's
 *  element into it as it mounts. */
function ThreadHost({
  hold,
}: {
  hold: (target: HTMLElement) => (() => void) | undefined;
}): ReactNode {
  const target = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (target.current !== null) return hold(target.current);
  }, [hold]);
  return <div ref={target} />;
}

/** A decision's footer element, which the pane draws the decision's footer into through a portal
 *  of its own (`DecisionFooterPortal`): alone in the early form, then in its block's footer slot,
 *  where it stays once the block has received it. */
interface DecisionFooter {
  readonly blockId: string;
  readonly element: HTMLElement;
  /** What the block draws in place of its own footer while its decision is not the selected one:
   *  it holds the element in its slot and hands over the footer it would draw itself. */
  readonly host: AskBlockFooterHost;
  /** The footer the block last handed over. */
  readonly own: () => ReactNode;
  readonly report: (own: ReactNode) => void;
  readonly subscribe: (listener: () => void) => () => void;
}

/** The release of each decision footer's element, which a holder that takes another element in
 *  its place calls (`moveThreadHost`). */
const footerReleases = new WeakMap<Element, () => void>();

/** A decision's footer element, released once it leaves its block: once the block goes from the
 *  document while another decision is selected, or once another ask's footer takes its place in
 *  the block, so the footers kept are those the document's blocks hold. */
function createDecisionFooter(
  askId: string,
  blockId: string,
  release: (askId: string, footer: DecisionFooter) => void
): DecisionFooter {
  const element = window.document.createElement("div");
  const listeners = new Set<() => void>();
  let own: ReactNode;
  const report = (next: ReactNode) => {
    own = next;
    for (const listener of listeners) listener();
  };
  // A block the editor draws again takes the element into its new slot in the same commit, so
  // only an element left out of the page has lost its block.
  const hold = (target: HTMLElement) => {
    moveThreadHost(element, target);
    return () =>
      queueMicrotask(() => {
        if (!element.isConnected) release(askId, footer);
      });
  };
  const footer: DecisionFooter = {
    blockId,
    element,
    host: { host: <ThreadHost hold={hold} />, onPlaced: (_block, next) => report(next) },
    own: () => own,
    report,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
  footerReleases.set(element, () => release(askId, footer));
  return footer;
}

/** One decision's footer in its element: the selected decision's as the pane draws it, and any
 *  other's as its block would draw it itself. Both are one tree, so a change of selection mounts
 *  none of it again, and only the selected one carries the open's scope and mark. */
function DecisionFooterPortal({
  footer,
  selected,
}: {
  footer: DecisionFooter;
  /** The selected decision, and its footer as the pane draws it where the pane can yet. */
  selected: { readonly drawn: ReactNode; readonly item: string } | undefined;
}): ReactNode {
  const own = useSyncExternalStore(footer.subscribe, footer.own);
  return createPortal(
    <InboxOpenPaintScope threadId={selected?.item}>
      <div data-inbox-decision-footer={selected?.item}>{selected?.drawn ?? own}</div>
    </InboxOpenPaintScope>,
    footer.element
  );
}

/** The first turn of the thread in `host` that reaches below the column's visible top, which is
 *  the turn the reader is reading, or the thread itself, or the decision's footer, where none
 *  does. */
function turnInView(host: HTMLElement, column: HTMLElement): TheirTurn | undefined {
  const top = visibleTop(column);
  const turns = host.querySelectorAll<HTMLElement>("[data-inbox-thread-turn]");
  const element =
    [...turns].find((turn) => turn.getBoundingClientRect().bottom > top) ??
    host.querySelector<HTMLElement>("[data-inbox-thread], [data-inbox-decision-footer]");
  return element === null ? undefined : turnAt(element, column);
}

/** A decision's question as the reader's turn once its footer moves into `footerSlot`: the
 *  question the block draws in the live editor, held where the early form's question stands under
 *  the column's visible top now. Undefined where the early question is out of the column's view,
 *  which leaves the reader on what they scrolled to, and where the block shows no question of its
 *  own - a retired document's context hides its block's text and takes the early form's question
 *  itself.
 */
function questionTurn(
  questionHost: HTMLElement,
  footerSlot: HTMLElement,
  column: HTMLElement
): TheirTurn | undefined {
  const early = questionHost.querySelector<HTMLElement>("[data-ask-question]");
  const content = footerSlot
    .closest("[data-dispatch-ask-block]")
    ?.querySelector<HTMLElement>(":scope > [data-proof-block-content]");
  const question = content?.firstElementChild;
  if (early === null || content == null || content.hidden || !(question instanceof HTMLElement)) {
    return undefined;
  }
  const box = visibleBox(column);
  const { bottom, top } = early.getBoundingClientRect();
  if (bottom <= box.top || top >= box.bottom) return undefined;
  return { element: question, top: top - box.top };
}

/** Whether `element`, drawn in `column`'s content, would stand wholly outside the column's visible
 *  box (`visibleBox`) with the column scrolled to `top`: a card whose foot stands within the band
 *  the column keeps clear for the phone's strip counts as out of view. */
function outsideAt(element: Element, column: HTMLElement, top: number): boolean {
  const box = visibleBox(column);
  const rect = element.getBoundingClientRect();
  const start = rect.top - box.top + column.scrollTop;
  return start + rect.height <= top || start >= top + box.height;
}

/** Moves the thread's element into `target`, keeping the focus, the caret and the selection in it.
 *  A removal drops all three, and the browser's own move (`moveBefore`) keeps the focus but is not
 *  held to keep a selection, so whatever the move changed is put back. A holder holds one
 *  element: moving one in takes out the one held before, such as the footer of the decision
 *  selected before, and a decision footer taken out so is released (`footerReleases`). */
function moveThreadHost(host: HTMLElement, target: HTMLElement): void {
  for (const held of [...target.children]) {
    if (held === host) continue;
    held.remove();
    footerReleases.get(held)?.();
  }
  if (host.parentElement === target) return;
  const page = host.ownerDocument;
  const active = page.activeElement;
  const focused = active instanceof HTMLElement && host.contains(active) ? active : undefined;
  const field =
    focused instanceof HTMLTextAreaElement || focused instanceof HTMLInputElement
      ? {
          direction: focused.selectionDirection ?? undefined,
          element: focused,
          end: focused.selectionEnd,
          start: focused.selectionStart,
        }
      : undefined;
  const selection = page.getSelection();
  const range =
    selection?.anchorNode && selection.focusNode && host.contains(selection.anchorNode)
      ? {
          anchor: selection.anchorNode,
          anchorOffset: selection.anchorOffset,
          focus: selection.focusNode,
          focusOffset: selection.focusOffset,
        }
      : undefined;
  const into = target as HTMLElement & { moveBefore?: (node: Node, child: Node | null) => void };
  if (typeof into.moveBefore === "function" && host.isConnected && target.isConnected) {
    into.moveBefore(host, null);
  } else {
    target.append(host);
  }
  if (focused !== undefined && page.activeElement !== focused) {
    focused.focus({ preventScroll: true });
  }
  if (field !== undefined && field.start !== null && field.end !== null) {
    if (
      field.element.selectionStart !== field.start ||
      field.element.selectionEnd !== field.end ||
      (field.element.selectionDirection ?? undefined) !== field.direction
    ) {
      field.element.setSelectionRange(field.start, field.end, field.direction);
    }
  } else if (
    range !== undefined &&
    (selection?.anchorNode !== range.anchor ||
      selection.anchorOffset !== range.anchorOffset ||
      selection.focusNode !== range.focus ||
      selection.focusOffset !== range.focusOffset)
  ) {
    selection?.setBaseAndExtent(range.anchor, range.anchorOffset, range.focus, range.focusOffset);
  }
}
