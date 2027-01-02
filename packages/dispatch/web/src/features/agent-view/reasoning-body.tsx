import {
  type CSSProperties,
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
} from "react";

import { type NearCards, NO_NEAR_CARDS, useCardNear } from "../../lib/near-cards";
import { theReaderIsScrolling, watchTheReadersScroll } from "../../lib/readers-scroll";
import { rumTracking } from "../../lib/rum";
import { MarkdownBody } from "../refs/MarkdownBody";
import { markdownClassName } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import type { LineHold } from "./use-live-follow";
import { useFrameCoalesced } from "./useFrameCoalesced";

export interface ReasoningThreadFacts {
  readonly holdLine: LineHold;
  readonly landOn?: ((shown: HTMLElement) => void) | undefined;
  readonly turns: NearCards;
  readonly width: number | null;
}

export const ReasoningThread = createContext<ReasoningThreadFacts>({
  holdLine: undefined,
  turns: NO_NEAR_CARDS,
  width: null,
});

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

const INTER_CHARACTER_EM = 978 / 2048;

const REASONING_TEXT_PX = 12;

const UNMEASURED_LINE_CHARS = 95;

export function heldLines(text: string, width: number | null): number {
  const lineChars =
    width === null ? UNMEASURED_LINE_CHARS : width / (INTER_CHARACTER_EM * REASONING_TEXT_PX);
  const lines = (text.endsWith("\n") ? text.slice(0, -1) : text).split("\n");
  let count = 0;
  for (const line of lines) count += Math.max(1, Math.ceil(line.length / lineChars));
  return count;
}

interface DrawnBody {
  readonly height: number;
  readonly text: string;
  readonly width: number | null;
}

function holdsTheReader(element: Element): boolean {
  if (element.contains(document.activeElement)) return true;
  const selection = document.getSelection();
  return (
    selection !== null &&
    selection.rangeCount > 0 &&
    (element.contains(selection.anchorNode) || element.contains(selection.focusNode))
  );
}

export function ReasoningBody({
  id,
  tableKey,
  text,
}: {
  id?: string;
  tableKey?: string | undefined;
  text: string;
}): ReactNode {
  const { newest, running, turn } = useContext(ReasoningTurn);
  const { holdLine, turns, width } = useContext(ReasoningThread);
  const holding = useRef<(() => void) | undefined>(undefined);
  const block = useRef<HTMLDivElement>(null);
  const [lineHeld, setLineHeld] = useState(false);
  const [drawn, setDrawn] = useState<DrawnBody | null>(null);
  const [readerIn, setReaderIn] = useState(false);
  const [, scrollEnded] = useReducer((count: number) => count + 1, 0);
  const drawnHeld = useRef(false);
  const draft = useFrameCoalesced(text);
  const markdown = running ? draft : text;
  const letGo = useCallback(() => {
    const release = holding.current;
    holding.current = undefined;
    if (release !== undefined) queueMicrotask(release);
  }, []);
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
      if (holding.current !== undefined || holdLine === undefined || !drawnHeld.current) return;
      holding.current = holdLine();
      setLineHeld(true);
    },
    () => {
      const element = block.current;
      if (element !== null) {
        takeDrawn(element);
        if (holdsTheReader(element)) setReaderIn(true);
      }
      letGo();
    }
  );
  useLayoutEffect(() => () => holding.current?.(), []);
  useEffect(() => {
    if (!readerIn) return;
    let check: ReturnType<typeof setTimeout> | undefined;
    const left = () => {
      clearTimeout(check);
      check = setTimeout(() => {
        const element = block.current;
        if (element === null || holdsTheReader(element)) return;
        takeDrawn(element);
        setReaderIn(false);
      });
    };
    const moves = ["focusin", "focusout", "selectionchange"] as const;
    for (const move of moves) document.addEventListener(move, left);
    return () => {
      clearTimeout(check);
      for (const move of moves) document.removeEventListener(move, left);
    };
  }, [readerIn, takeDrawn]);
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
    const size =
      drawn !== null && drawn.text === markdown && drawn.width === width
        ? `${drawn.height}px`
        : `${heldLines(markdown, width)}lh`;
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
        {markdown}
      </div>
    );
  }
  return (
    <div className="[&>[data-markdown-source]]:whitespace-pre-wrap" id={id} ref={block}>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        elementTiming={elementTiming}
        keepsPlace={!lineHeld}
        markdown={markdown}
        onRendered={letGo}
        onPaintFailed={letGo}
        preservePaintedNodes
        resolveReferences={!running}
        softBreaks="line"
        surface="agent-turn-reasoning"
        tableKey={tableKey}
        wholeText
      />
    </div>
  );
}
