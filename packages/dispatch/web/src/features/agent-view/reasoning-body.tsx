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
import { useCachedReferenceNames } from "../refs/held-text-references";
import { MarkdownBody } from "../refs/MarkdownBody";
import { markdownClassName } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { heldLines } from "./turn-frames";
import { useFrameCoalesced } from "./useFrameCoalesced";

export interface ReasoningThreadFacts {
  readonly holdLine: ((kind?: "swap") => () => void) | null;
  readonly turns: NearCards;
  readonly width: number | null;
}

export const ReasoningThread = createContext<ReasoningThreadFacts>({
  holdLine: null,
  turns: NO_NEAR_CARDS,
  width: null,
});

export function letTheLineGo(release: () => void): void {
  queueMicrotask(release);
}

export interface LineHold {
  readonly take: () => boolean;
  readonly letGo: () => void;
  readonly handOver: () => (() => void) | undefined;
}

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

export const TurnHoldsTheLine = createContext(false);

export interface ReasoningTurnFacts {
  readonly newest: boolean;
  readonly running: boolean;
  readonly turn: string;
}

export const ReasoningTurn = createContext<ReasoningTurnFacts>({
  newest: true,
  running: false,
  turn: "",
});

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

interface DrawnBody {
  readonly height: number;
  readonly text: string;
  readonly width: number | null;
}

export function holdsTheReader(element: Element): boolean {
  if (element.contains(document.activeElement)) return true;
  const selection = document.getSelection();
  return (
    selection !== null &&
    selection.rangeCount > 0 &&
    (element.contains(selection.anchorNode) || element.contains(selection.focusNode))
  );
}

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

export function ReasoningBody({ id, text }: { id?: string; text: string }): ReactNode {
  const { newest, running, turn } = useContext(ReasoningTurn);
  const { turns, width } = useContext(ReasoningThread);
  const turnHoldsTheLine = useContext(TurnHoldsTheLine);
  const hold = useLineHold();
  const names = useCachedReferenceNames(!running);
  const block = useRef<HTMLDivElement>(null);
  const [lineHeld, setLineHeld] = useState(false);
  const [drawn, setDrawn] = useState<DrawnBody | null>(null);
  const [readerIn, setReaderIn] = useState(false);
  const [, scrollEnded] = useReducer((count: number) => count + 1, 0);
  const drawnHeld = useRef(false);
  const draft = useFrameCoalesced(text);
  const markdown = running ? draft : text;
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
      const element = block.current;
      if (element !== null) {
        takeDrawn(element);
        if (holdsTheReader(element)) setReaderIn(true);
      }
      hold.letGo();
    }
  );
  const leave = useCallback(
    (element: HTMLElement | null) => {
      if (element !== null) takeDrawn(element);
      setReaderIn(false);
    },
    [takeDrawn]
  );
  useReaderLeaves(readerIn, block, leave);
  const elementTiming = rumTracking() && markdown.trim() !== "" ? "agent-live-content" : undefined;
  const waitsForTheScroll =
    near && drawnHeld.current && !readerIn && !running && theReaderIsScrolling();
  useEffect(() => {
    if (!waitsForTheScroll) return;
    const stop = watchTheReadersScroll(scrollEnded);
    if (!theReaderIsScrolling()) scrollEnded();
    return stop;
  }, [waitsForTheScroll]);
  drawnHeld.current = (!near || waitsForTheScroll) && !readerIn && !running;
  if (drawnHeld.current) {
    const words = heldWords(markdown, names);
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
