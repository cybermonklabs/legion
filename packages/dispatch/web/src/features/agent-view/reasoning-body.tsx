import { useQueryClient } from "@tanstack/react-query";
import {
  type CSSProperties,
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from "react";

import { type NearCards, NO_NEAR_CARDS, useCardNear } from "../../lib/near-cards";
import { rumTracking } from "../../lib/rum";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { heldWords } from "../refs/held-text";
import { cachedReferenceNames } from "../refs/held-text-references";
import { MarkdownBody } from "../refs/MarkdownBody";
import { markdownClassName } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { useFrameCoalesced } from "./useFrameCoalesced";

/** What the thread gives its reasoning parts. */
export interface ReasoningThreadFacts {
  /** Holds the reader's line while parts near them change height (`useLiveFollow`'s
   *  `holdLine`), the block at the reading line for a turn's swap from its held form (`"swap"`);
   *  null outside a thread, which holds no place. */
  readonly holdLine: ((kind?: "swap") => () => void) | null;
  /** The turns of the transcript near the reader (`useNearCards`); outside a thread, a view that
   *  watches nothing and so holds nothing. */
  readonly turns: NearCards;
  /** The width in px of the column the thread draws its turns in, which a part's words fill
   *  (`useColumnWidth`); null where nothing has measured one. */
  readonly width: number | null;
}

/** The thread a part is drawn in (`ReasoningThreadFacts`). */
export const ReasoningThread = createContext<ReasoningThreadFacts>({
  holdLine: null,
  turns: NO_NEAR_CARDS,
  width: null,
});

/** Lets a hold on the reader's line go after the paint's own mutations, which the follow hook
 *  answers in a microtask of its own. */
export function letTheLineGo(release: () => void): void {
  queueMicrotask(release);
}

/** A hold on the reader's line, which a part or a turn takes as it comes near and lets go once
 *  what it drew has formatted (`ReasoningThread`'s `holdLine`). */
export interface LineHold {
  /** Takes a hold where none is out and the view holds the reader's line; whether it took one. */
  readonly take: () => boolean;
  /** Lets the hold go (`letTheLineGo`). */
  readonly letGo: () => void;
  /** The hold's release, handed to whatever keeps the hold from here, the holder's no more. */
  readonly handOver: () => (() => void) | undefined;
}

/** The hold on the reader's line of a part, or of a turn that swaps from its held form (`kind`),
 *  which goes with its holder as the holder leaves the page. */
export function useLineHold(kind?: "swap"): LineHold {
  const { holdLine } = useContext(ReasoningThread);
  const holding = useRef<(() => void) | undefined>(undefined);
  useLayoutEffect(() => () => holding.current?.(), []);
  return useMemo(
    () => ({
      handOver: () => {
        const release = holding.current;
        holding.current = undefined;
        return release;
      },
      letGo: () => {
        const release = holding.current;
        holding.current = undefined;
        if (release !== undefined) letTheLineGo(release);
      },
      take: () => {
        if (holding.current !== undefined || holdLine === null) return false;
        holding.current = holdLine(kind);
        return true;
      },
    }),
    [holdLine, kind]
  );
}

/** Whether the turn a body is drawn in swapped from its held form under a hold on the reader's
 *  line it keeps until its bodies have formatted (`FullTurn`): a body that formats meanwhile keeps
 *  no place of its own (`keepsPlace`). */
export const TurnHoldsTheLine = createContext(false);

/** What a reasoning part reads of the turn it is drawn in, which the turn already holds: the key
 *  the nearness and the follow hook know it by, whether the session still writes it, and whether
 *  it is one of the newest screenful (`FIRST_CARDS`), which is drawn near and held only once the
 *  band lets it go. A part reads it here rather than through selectors of its own, since a replay
 *  draws a hundred and more parts. */
export interface ReasoningTurnFacts {
  readonly newest: boolean;
  readonly running: boolean;
  readonly turn: string;
}

/** The turn a part is drawn in (`ReasoningTurnFacts`); outside a turn, a part is never held. */
export const ReasoningTurn = createContext<ReasoningTurnFacts>({
  newest: true,
  running: false,
  turn: "",
});

/**
 * The width in px of `element`, the column the thread draws its turns in: read at the first draw,
 * so no held block is laid out at a guess, and again whenever its box changes. An element the
 * browser does not draw, of no width, keeps the last width read; null until one is read.
 */
export function useColumnWidth(element: HTMLElement | null): number | null {
  const [width, setWidth] = useState<number | null>(null);
  useLayoutEffect(() => {
    if (element === null) return;
    const measure = () => {
      if (element.clientWidth > 0) setWidth(element.clientWidth);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [element]);
  return width;
}

/** Inter's average character width over English text, in em: Capsize's `xWidthAvg` of the app's
 *  own subset, 978 of its 2048 units, which this prints when run outside the repository (Bun
 *  installs the package an import names only where no `node_modules` holds it):
 *  `bun -e "import { fromFile } from '@capsizecss/unpack@4.0.1/fs'; console.log((await
 *  fromFile('<path of web/src/fonts/inter/InterVariable-subset.woff2>')).xWidthAvg)"`. */
const INTER_CHARACTER_EM = 978 / 2048;

/** The size reasoning's words are drawn at (`text-xs`). */
const REASONING_TEXT_PX = 12;

/** The characters a line holds in a column not measured yet: a guess at a desktop pane's, for a
 *  commit before the thread's column is drawn. */
const UNMEASURED_LINE_CHARS = 95;

/** How many lines a held block's words take in a column `width` px wide; a final line break draws
 *  no line of its own. The block holds this height whatever its words draw to, and the browser
 *  skips their layout far from the screen, so a block far from the reader costs no layout of
 *  its words, and the transcript's height stays near what drawing them would give. */
export function heldLines(text: string, width: number | null): number {
  const lineChars =
    width === null ? UNMEASURED_LINE_CHARS : width / (INTER_CHARACTER_EM * REASONING_TEXT_PX);
  const lines = (text.endsWith("\n") ? text.slice(0, -1) : text).split("\n");
  let count = 0;
  for (const line of lines) count += Math.max(1, Math.ceil(line.length / lineChars));
  return count;
}

/** What a part's formatted body drew before the part was held again: its height, for the text it
 *  drew and at the column width it drew it in. */
interface DrawnBody {
  readonly height: number;
  readonly text: string;
  readonly width: number | null;
}

/** Whether `element` holds the keyboard's focus or an end of the document's selection: a body the
 *  reader is in, which a swap would take the focus out of or cut the selection of. */
export function holdsTheReader(element: Element): boolean {
  if (element.contains(document.activeElement)) return true;
  const selection = document.getSelection();
  return (
    selection !== null &&
    selection.rangeCount > 0 &&
    (element.contains(selection.anchorNode) || element.contains(selection.focusNode))
  );
}

/** Calls `left` once the reader, who was in `element` (`readerIn`), has left it: its focus and its
 *  selection both gone from it, or the element from the page. A focus move fires `focusout` before
 *  the focus lands and a selection is read once it is made, so each is checked a task later. */
export function useReaderLeaves(
  readerIn: boolean,
  element: RefObject<HTMLElement | null>,
  left: (element: HTMLElement | null) => void
): void {
  useEffect(() => {
    if (!readerIn) return;
    let check: ReturnType<typeof setTimeout> | undefined;
    const moved = () => {
      clearTimeout(check);
      check = setTimeout(() => {
        const now = element.current;
        if (now === null || !holdsTheReader(now)) left(now);
      });
    };
    const moves = ["focusin", "focusout", "selectionchange"] as const;
    for (const move of moves) document.addEventListener(move, moved);
    return () => {
      clearTimeout(check);
      for (const move of moves) document.removeEventListener(move, moved);
    };
  }, [element, left, readerIn]);
}

/**
 * The words of an open reasoning part, which every reasoning element of the thread draws.
 *
 * A transcript opens every part it replays at once, a hundred and more, so a part draws its words
 * as plain text without their Markdown marks, each reference the page's cache names drawn by that
 * name (`heldWords`, `cachedReferenceNames`), as a far turn's held form draws them,
 * line breaks kept, in a block that says its formatting is owed
 * (`data-markdown-pending`, `data-markdown-held`), until its turn comes near the reader
 * (`useCardNear`) or is one of the newest screenful, drawn near where the view places a reader
 * who follows; only then does it mount its Markdown body. A held block has a fixed height, its
 * words clipped to it: `heldLines`' estimate, or the height its body drew where the part was
 * formatted before at the same text and column width. The browser lays its words out only as it
 * nears the screen (`content-visibility`), so the commit that draws a page of earlier turns lays
 * out none of their text, and laying them out on a jump moves nothing, however far the estimate
 * is from their own height. A part whose turn leaves the band around the reader is held again,
 * one of the newest screenful included, since the band watches the turns only once the reader is
 * placed; so the swap moves nothing and a transcript the reader has scrolled through whole keeps
 * only the parts near them formatted. A part still being written stays formatted, and so does a
 * body that holds the keyboard's focus or an end of the selection, until the reader leaves it. A
 * landing puts many held parts on screen at once, and their bodies grow or shrink as they format,
 * so the reader's place across that has one keeper: the part takes a hold on the reader's line as
 * its turn comes near (`useCardNear`'s `comingNear`), before the body replaces the text, and lets
 * go at the body's first formatted paint, at a paint that fails with no newer one waiting
 * (`onPaintFailed`), as it is held again, or as it leaves the page, a fold included
 * (`ReasoningThread`'s `holdLine`). The follow hook keeps what is under the middle of the
 * viewport where it stood meanwhile, and a body that formats under the hold keeps no place of its
 * own (`keepsPlace`).
 */
export function ReasoningBody({
  id,
  text,
}: {
  /** The id of the element that holds the words: what the part's toggle controls
   *  (`aria-controls`), the held block or the formatted body's own. */
  id?: string;
  text: string;
}): ReactNode {
  const { newest, running, turn } = useContext(ReasoningTurn);
  const { turns, width } = useContext(ReasoningThread);
  const turnHoldsTheLine = useContext(TurnHoldsTheLine);
  const hold = useLineHold();
  const client = useQueryClient();
  const block = useRef<HTMLDivElement>(null);
  const [lineHeld, setLineHeld] = useState(false);
  const [drawn, setDrawn] = useState<DrawnBody | null>(null);
  const [readerIn, setReaderIn] = useState(false);
  const [, scrollEnded] = useReducer((count: number) => count + 1, 0);
  // Whether the part was last drawn as its held block, so its turn coming near swaps its body in
  // under a hold on the reader's line; a body already drawn would have no paint to let that go.
  const drawnHeld = useRef(false);
  const draft = useFrameCoalesced(text);
  const markdown = running ? draft : text;
  /** Keeps the height `element` draws the body at, for the text and column width it draws. */
  const takeDrawn = useCallback(
    (element: HTMLElement) =>
      setDrawn({ height: element.getBoundingClientRect().height, text: markdown, width }),
    [markdown, width]
  );
  const near = useCardNear(
    turns,
    turn,
    newest,
    () => {
      if (drawnHeld.current && hold.take()) setLineHeld(true);
    },
    () => {
      // Read where the browser has just laid the page out, so the read lays out nothing.
      const element = block.current;
      if (element !== null) {
        takeDrawn(element);
        if (holdsTheReader(element)) setReaderIn(true);
      }
      hold.letGo();
    }
  );
  // The body is held at the height it draws as the reader leaves it.
  const leave = useCallback(
    (element: HTMLElement | null) => {
      if (element !== null) takeDrawn(element);
      setReaderIn(false);
    },
    [takeDrawn]
  );
  useReaderLeaves(readerIn, block, leave);
  const elementTiming = rumTracking() && markdown.trim() !== "" ? "agent-live-content" : undefined;
  // A held part whose turn comes near while the reader's own scroll may still be moving the page
  // keeps its held block until that scroll ends: the follow hook writes nothing meanwhile
  // (`theReaderIsScrolling`), so a body swapped in then would move the reader's line for the
  // frames until it does. A press or a find jump is no such scroll, and swaps at once.
  const waitsForTheScroll =
    near && drawnHeld.current && !readerIn && !running && theReaderIsScrolling();
  useEffect(() => {
    if (!waitsForTheScroll) return;
    const stop = watchTheReadersScroll(scrollEnded);
    // The scroll can end between this render and its effect, with no keeper left to tell.
    if (!theReaderIsScrolling()) scrollEnded();
    return stop;
  }, [waitsForTheScroll]);
  drawnHeld.current = (!near || waitsForTheScroll) && !readerIn && !running;
  if (drawnHeld.current) {
    const words = heldWords(markdown, running ? undefined : cachedReferenceNames(client));
    const size =
      drawn !== null && drawn.text === markdown && drawn.width === width
        ? `${drawn.height}px`
        : `${heldLines(words, width)}lh`;
    return (
      <div
        className={`${markdownClassName} h-(--held-height) max-w-none overflow-hidden whitespace-pre-wrap`}
        data-markdown-held="true"
        data-markdown-pending="true"
        {...{ elementtiming: elementTiming }}
        id={id}
        ref={block}
        style={{ "--held-height": size, contentVisibility: "auto" } as CSSProperties}
      >
        {words}
      </div>
    );
  }
  return (
    // A body that shows its own text, as while the worker parses it, keeps its line breaks as
    // the held block did, so it moves from the held block's height to its text's, and once more
    // as the parse lands, both under the hold.
    <div className="[&>[data-markdown-source]]:whitespace-pre-wrap" id={id} ref={block}>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        elementTiming={elementTiming}
        keepsPlace={!lineHeld && !turnHoldsTheLine}
        markdown={markdown}
        onRendered={hold.letGo}
        onPaintFailed={hold.letGo}
        preservePaintedNodes
        resolveReferences={!running}
        softBreaks="line"
        surface="agent-turn-reasoning"
        wholeText
      />
    </div>
  );
}
