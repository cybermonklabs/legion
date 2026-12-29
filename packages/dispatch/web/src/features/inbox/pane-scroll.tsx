import {
  createContext,
  type ReactNode,
  type Ref,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { quoteAccentBorder } from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";
import { HeldFootSlot, HoldReadersLine } from "../ask-body/held-foot";
import { keepTheReadersLine, type ReadersLine } from "./answer-place";

export interface SectionBar {
  height: number;
  top: number;
}

export interface PaneScroll {
  readonly after?: ReactNode;
  readonly content?: RefObject<HTMLDivElement | null>;
  readonly scroller?: RefObject<HTMLElement | null>;
  readonly sectionBar?: SectionBar;
}

export const PaneScrollContext = createContext<PaneScroll | null>(null);

export function usePaneScroll(): PaneScroll | null {
  return useContext(PaneScrollContext);
}

export const PANE_FILL = "flex min-h-0 flex-1 flex-col";

export const PANE_CARD_COLUMN = `${PANE_FILL} overflow-clip`;

export function PaneScroller({
  children,
  contentRef,
  inCard,
  pane,
  scrollerRef,
}: {
  children: ReactNode;
  contentRef?: Ref<HTMLDivElement>;
  inCard: boolean;
  pane: PaneScroll;
  scrollerRef?: Ref<HTMLElement>;
}): ReactNode {
  const { content, scroller, sectionBar } = pane;
  return (
    <section
      aria-label="Question body"
      className={`min-h-0 flex-1 overflow-y-auto outline-none focus-visible:ring-2 ${inCard ? "focus-visible:ring-inset" : ""} ${focusVisibleRing}`}
      data-inbox-pane-scroller=""
      data-testid="inbox-pane-scroller"
      ref={scrollerRef ?? scroller}
      // biome-ignore lint/a11y/noNoninteractiveTabindex: A region is not interactive, and this one is deliberately in the tab order: it is the column's one focus stop, and the keyboard reaches the document through it.
      tabIndex={0}
    >
      <div className="relative">
        {sectionBar === undefined ? null : (
          <div
            className={`pointer-events-none absolute left-0 border-l-2 ${quoteAccentBorder}`}
            data-testid="pane-section-bar"
            style={{ height: `${sectionBar.height}px`, top: `${sectionBar.top}px` }}
          />
        )}
        <div
          className={inCard ? undefined : sectionBar === undefined ? "xl:pl-3" : "pl-3"}
          data-inbox-pane-content=""
          ref={contentRef ?? content}
        >
          {children}
        </div>
      </div>
    </section>
  );
}

export function PaneCardColumn({
  children,
  pane,
}: {
  children: ReactNode;
  pane: PaneScroll;
}): ReactNode {
  const [slot, setSlot] = useState<HTMLDivElement | null>(null);
  const scroller = useRef<HTMLElement | null>(null);
  const content = useRef<HTMLDivElement | null>(null);
  const line = useRef<ReadersLine | null>(null);
  const paneScroller = pane.scroller;
  const paneContent = pane.content;
  const setScroller = useCallback(
    (node: HTMLElement | null) => {
      scroller.current = node;
      if (paneScroller !== undefined) paneScroller.current = node;
    },
    [paneScroller]
  );
  const setContent = useCallback(
    (node: HTMLDivElement | null) => {
      content.current = node;
      if (paneContent !== undefined) paneContent.current = node;
    },
    [paneContent]
  );
  useLayoutEffect(() => {
    if (slot === null || scroller.current === null || content.current === null) return;
    const kept = keepTheReadersLine(scroller.current, content.current, slot);
    line.current = kept;
    return () => {
      line.current = null;
      kept.stop();
    };
  }, [slot]);
  const hold = useCallback(() => line.current?.hold() ?? (() => {}), []);
  return (
    <>
      <PaneScroller contentRef={setContent} inCard pane={pane} scrollerRef={setScroller}>
        {slot === null ? null : (
          <PaneScrollContext value={null}>
            <HoldReadersLine value={hold}>
              <HeldFootSlot value={slot}>{children}</HeldFootSlot>
            </HoldReadersLine>
            {pane.after}
          </PaneScrollContext>
        )}
      </PaneScroller>
      <div className="shrink-0" data-held-foot-slot="" ref={setSlot} />
    </>
  );
}
