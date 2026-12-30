import {
  type CSSProperties,
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { scrollsSideways } from "../../components/scroll-box-names";
import { dsCardHead } from "../../theme/classes";
import {
  type DrawnHead,
  HeadControlsPlace,
  HeadIssuePlace,
  HeadKindPlace,
  HeadRefusalPlace,
  type HeadSteps,
} from "./head-parts";
import { widestKind } from "./kind-fit";
import { PANE_HEAD_CONTAINER } from "./pane-head-tight";
import { ReadingViewSlotsContext } from "./reading-view-slots";

export const PaneItemNavContext = createContext<HeadSteps | null>(null);

const InPaneCardColumn = createContext(false);

export function PaneItemHeadHost({ children }: { children: ReactNode }): ReactNode {
  return <InPaneCardColumn value={true}>{children}</InPaneCardColumn>;
}

export function usePaneItemHead(): boolean {
  const inColumn = useContext(InPaneCardColumn);
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  return inColumn && !inReadingView;
}

const ARROWS_STAY_WITH = [
  "input",
  "select",
  "textarea",
  "[contenteditable]:not([contenteditable=false])",
  "table",
  "[aria-haspopup]",
  ...[
    "grid",
    "listbox",
    "menu",
    "menubar",
    "radiogroup",
    "separator",
    "slider",
    "spinbutton",
    "tablist",
    "toolbar",
    "tree",
    "treegrid",
  ].map((role) => `[role=${role}]`),
].join(", ");

function inABoxThatScrollsSideways(element: Element | null): boolean {
  for (let box = element; box !== null; box = box.parentElement) {
    if (box.matches("[data-inbox-pane-scroller]")) return false;
    if (scrollsSideways(box)) return true;
  }
  return false;
}

export function arrowsStayWith(element: Element | null): boolean {
  return element?.closest(ARROWS_STAY_WITH) != null || inABoxThatScrollsSideways(element);
}

const READERS_BLOCKS = "p, h1, h2, h3, h4, h5, h6, li, pre, blockquote, table, figure";

const KEPT_PLACES = new WeakMap<HTMLElement, { block: Element; scrollTop: number }>();

function readersBlock(scroller: HTMLElement): Element | undefined {
  const kept = KEPT_PLACES.get(scroller);
  if (kept?.block.isConnected && Math.abs(scroller.scrollTop - kept.scrollTop) < 1) {
    return kept.block;
  }
  const edge =
    scroller.querySelector("[data-pane-head-line]")?.getBoundingClientRect().bottom ??
    scroller.getBoundingClientRect().top;
  return [...scroller.querySelectorAll(READERS_BLOCKS)].find(
    (one) => !one.closest("[data-pane-head-line]") && one.getBoundingClientRect().top >= edge
  );
}

const SETTLING_FRAMES = 8;
const READER_MOVES = ["keydown", "pointerdown", "touchstart", "wheel"] as const;
const HOLDS = new WeakMap<HTMLElement, () => void>();

export function keepThePlaceAcross(scroller: HTMLElement | null, change: () => void): void {
  if (scroller !== null) HOLDS.get(scroller)?.();
  if (scroller === null || scroller.scrollTop < 1) {
    change();
    return;
  }
  const block = readersBlock(scroller);
  const before = block?.getBoundingClientRect().top ?? 0;
  change();
  if (block === undefined || !block.isConnected) return;
  const place = () => {
    scroller.scrollTop += block.getBoundingClientRect().top - before;
    KEPT_PLACES.set(scroller, { block, scrollTop: scroller.scrollTop });
  };
  place();
  let frames = SETTLING_FRAMES;
  let frame = 0;
  const letGo = () => {
    frames = 0;
    cancelAnimationFrame(frame);
    for (const move of READER_MOVES) window.removeEventListener(move, letGo, true);
    if (HOLDS.get(scroller) === letGo) HOLDS.delete(scroller);
  };
  const hold = () => {
    if (!block.isConnected || frames-- <= 0) {
      letGo();
      return;
    }
    place();
    frame = requestAnimationFrame(hold);
  };
  for (const move of READER_MOVES) {
    window.addEventListener(move, letGo, { capture: true, passive: true });
  }
  HOLDS.set(scroller, letGo);
  frame = requestAnimationFrame(hold);
}

function PaneKindPlace({ drawn }: { drawn: DrawnHead }): ReactNode {
  const place = useRef<HTMLSpanElement>(null);
  const [room, setRoom] = useState<number>();
  const kindName = drawn.head.kind?.kind;
  const listHidden = drawn.head.steps?.list.hidden === true;
  // biome-ignore lint/correctness/useExhaustiveDependencies: the kind is the trigger: a commit that draws another kind redraws its mark, and the effect reads the words' room from the mark as that commit left it
  useLayoutEffect(() => {
    const kind = place.current?.querySelector("[data-ask-kind]");
    const word = kind?.querySelector("[data-ask-kind-word]");
    if (kind == null || word == null) return;
    const measure = () => setRoom(widestKind(kind, word));
    measure();
    const head = place.current?.closest("[data-pane-head-line]");
    const observer =
      head == null || typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver(measure);
    if (head != null) observer?.observe(head);
    document.fonts?.addEventListener("loadingdone", measure);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", measure);
    };
  }, [kindName]);
  return (
    <span
      className={`-col-start-2 row-start-1 flex justify-end self-center justify-self-end ${listHidden ? "@min-[51rem]/askhead:min-w-(--pane-kind-room)" : ""}`}
      data-pane-head-kind-place=""
      ref={place}
      style={
        room === undefined ? undefined : ({ "--pane-kind-room": `${room}px` } as CSSProperties)
      }
    >
      <HeadKindPlace drawn={drawn} inPane />
    </span>
  );
}

// biome-ignore lint/plugin/literal-style: the pane's first head line keeps main's strip layer (z-10, as PhoneReadingView's reading strip), above the column's text and below the head's menus; its notes lie inside it at z-20
const STUCK_LINE = "sticky top-0 z-10 rounded-t-lg";

export function PaneItemHead({
  copy,
  drawn,
  frame,
}: {
  copy: string | undefined;
  drawn: DrawnHead;
  frame: RefObject<HTMLDivElement | null>;
}): ReactNode {
  const steps = useContext(PaneItemNavContext);
  const placed: DrawnHead = steps === null ? drawn : { ...drawn, head: { ...drawn.head, steps } };
  const line = useRef<HTMLDivElement>(null);
  const oneLine = !drawn.phone;
  useLayoutEffect(() => {
    const element = line.current;
    if (element === null) return;
    const column = element.closest<HTMLElement>("[data-inbox-pane-content]");
    const measure = () =>
      column?.style.setProperty("--pane-head-line", `${element.getBoundingClientRect().height}px`);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return (
    <div
      className={
        oneLine
          ? `${STUCK_LINE} ${steps === null ? "@container/askhead" : PANE_HEAD_CONTAINER} grid grid-cols-[minmax(0,1fr)_auto] gap-x-2`
          : "contents"
      }
      data-ask-card-actions=""
      data-ask-card-head=""
      data-ask-copy={copy}
    >
      <div
        className={oneLine ? "col-span-full row-start-1 grid grid-cols-subgrid" : STUCK_LINE}
        data-pane-head-line=""
        ref={line}
      >
        <div
          className={`relative grid items-center gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${oneLine ? "col-span-full grid-cols-subgrid" : "@container/askhead grid-cols-[minmax(0,1fr)_auto]"} ${dsCardHead}`}
          ref={frame}
        >
          {placed.stacked ? <HeadIssuePlace drawn={placed} /> : <span />}
          {steps === null ? (
            <HeadKindPlace drawn={placed} inPane />
          ) : (
            <PaneKindPlace drawn={placed} />
          )}
          <HeadRefusalPlace drawn={placed} />
        </div>
      </div>
      <div
        className={
          oneLine
            ? "relative col-start-1 row-start-1 min-w-0 self-center py-2 pl-4"
            : `@container/askhead relative px-4 pb-2 max-md:px-3 ${dsCardHead}`
        }
        data-pane-head-second={oneLine ? undefined : ""}
      >
        <HeadControlsPlace below={!oneLine} drawn={placed} />
      </div>
    </div>
  );
}
