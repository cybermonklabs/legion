import { kindTakesCompact, wordsWidth } from "@legion/design/compositions";
import {
  createContext,
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useState,
} from "react";

import { dsGhostControl } from "../../components/design-controls";
import { scrollsSideways } from "../../components/scroll-box-names";
import { useTooltips } from "../../components/tooltips";
import { dsCardHead } from "../../theme/classes";
import {
  type DrawnHead,
  HeadControlsPlace,
  HeadIssuePlace,
  HeadKindPlace,
  HeadRefusalPlace,
} from "./head-parts";
import { ItemStepButtons } from "./phone-controls";
import { ReadingViewSlotsContext } from "./reading-view-slots";

export interface PaneItemNav {
  readonly listHidden: boolean;
  readonly next: ((event: MouseEvent) => void) | undefined;
  readonly previous: ((event: MouseEvent) => void) | undefined;
  readonly toggleList: () => void;
}

export const PaneItemNavContext = createContext<PaneItemNav | null>(null);

export function usePaneItemNav(): PaneItemNav | null {
  return useContext(PaneItemNavContext);
}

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

const WIDE_HEAD_REM = 44;
const READERS_BLOCKS = "p, h1, h2, h3, h4, h5, h6, li, pre, blockquote, table, figure";

function holdsOneLine(line: HTMLElement): boolean | undefined {
  if (line.clientWidth === 0) return undefined;
  const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
  return line.clientWidth >= WIDE_HEAD_REM * rem;
}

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

function ListShape({ hidden }: { hidden: boolean }): ReactNode {
  return (
    <svg aria-hidden="true" className="size-4" fill="none" viewBox="0 0 16 16">
      <rect
        height="11"
        rx="1.5"
        stroke="currentColor"
        strokeWidth="1.25"
        width="13"
        x="1.5"
        y="2.5"
      />
      <path d="M6 2.5v11" stroke="currentColor" strokeWidth="1.25" />
      <path
        d={hidden ? "M9.25 6.25 11 8l-1.75 1.75" : "M11 6.25 9.25 8 11 9.75"}
        stroke="currentColor"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.25"
      />
    </svg>
  );
}

function ListToggle({ hidden, onToggle }: { hidden: boolean; onToggle: () => void }): ReactNode {
  const tooltips = useTooltips();
  const name = hidden ? "Show the list" : "Hide the list";
  return (
    // biome-ignore lint/plugin/native-control: the pane head's ghost control (dsGhostControl: 28 px tall, 36 px on a coarse pointer), drawn as the head's other controls are, with its own list shape; the design IconButton draws a bordered square sized by the window's width, takes no className and has no list shape
    <button
      aria-label={name}
      className={dsGhostControl}
      data-inbox-list-toggle=""
      onClick={onToggle}
      title={tooltips ? name : undefined}
      type="button"
    >
      <ListShape hidden={hidden} />
    </button>
  );
}

function useKindInWords(
  frame: RefObject<HTMLDivElement | null>,
  { issue, kind }: DrawnHead["head"],
  wide: boolean
): boolean {
  const [inWords, setInWords] = useState(true);
  const title = issue?.issue?.title;
  const named = title ?? issue?.document?.name ?? issue?.session?.name;
  const kindName = kind?.kind;
  useLayoutEffect(() => {
    const head = frame.current;
    const place = head?.querySelector("[data-ask-head-issue]");
    const mark = head?.querySelector("[data-ask-kind]");
    const glyph = mark?.querySelector("[data-ask-glyph]");
    const word = mark?.querySelector("[data-ask-kind-word]");
    if (!head || !place || !mark || !glyph || !word) return;
    const measure = () => {
      if (head.clientWidth === 0) return;
      const placeWidth = place.getBoundingClientRect().width;
      const titleBox = place.querySelector("[data-card-issue-title]");
      const link = place.querySelector("a") ?? place;
      const wordRange = document.createRange();
      wordRange.selectNodeContents(word);
      setInWords(
        !kindTakesCompact({
          controls: 0,
          headGap: 0,
          key: titleBox === null ? 0 : placeWidth - titleBox.getBoundingClientRect().width,
          kind:
            glyph.getBoundingClientRect().width +
            (Number.parseFloat(getComputedStyle(mark).columnGap) || 0) +
            wordRange.getBoundingClientRect().width,
          outer: head.clientWidth,
          sameLine: false,
          showIssue: true,
          title:
            titleBox === null || title === undefined
              ? wordsWidth(link, link.textContent ?? "")
              : wordsWidth(titleBox, title),
          width: placeWidth + mark.getBoundingClientRect().width,
        })
      );
    };
    measure();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(place);
    document.fonts?.addEventListener("loadingdone", measure);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", measure);
    };
  }, [frame, kindName, named, title, wide]);
  return inWords;
}

function HeadSteps({
  drawn,
  kindInWords,
  nav,
}: {
  drawn: DrawnHead;
  kindInWords: boolean;
  nav: PaneItemNav;
}): ReactNode {
  const { kind } = drawn.head;
  const fitted: DrawnHead =
    kind === undefined
      ? drawn
      : { ...drawn, head: { ...drawn.head, kind: { ...kind, compact: !kindInWords } } };
  return (
    <span className="flex shrink-0 items-center gap-1" data-pane-head-steps="">
      <HeadKindPlace drawn={fitted} />
      <ItemStepButtons className={dsGhostControl} next={nav.next} previous={nav.previous} />
      <ListToggle hidden={nav.listHidden} onToggle={nav.toggleList} />
    </span>
  );
}

export function PaneItemHead({
  copy,
  drawn,
  frame,
}: {
  copy: string | undefined;
  drawn: DrawnHead;
  frame: RefObject<HTMLDivElement | null>;
}): ReactNode {
  const nav = usePaneItemNav();
  const [line, setLine] = useState<HTMLDivElement | null>(null);
  const [wide, setWide] = useState(false);
  const kindInWords = useKindInWords(frame, drawn.head, wide);
  useLayoutEffect(() => {
    if (line === null) return;
    const column = line.closest<HTMLElement>("[data-inbox-pane-content]");
    const measure = () => {
      column?.style.setProperty("--pane-head-line", `${line.getBoundingClientRect().height}px`);
      const fits = holdsOneLine(line);
      if (fits !== undefined) setWide(fits);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(line);
    return () => observer.disconnect();
  }, [line]);
  return (
    <div className="contents" data-ask-card-actions="" data-ask-card-head="" data-ask-copy={copy}>
      <div
        // biome-ignore lint/plugin/literal-style: the pane's first head line keeps main's strip layer (z-10, as PhoneReadingView's reading strip), above the column's text and below the head's menus; its notes lie inside it at z-20
        className="sticky top-0 z-10 rounded-t-lg"
        data-pane-head-line=""
        ref={setLine}
      >
        <div
          className={`@container/askhead relative grid items-center gap-x-2 rounded-t-lg px-4 py-2 max-md:px-3 ${wide ? "grid-cols-[minmax(0,1fr)_auto_auto]" : "grid-cols-[minmax(0,1fr)_auto]"} ${dsCardHead}`}
          ref={frame}
        >
          {drawn.head.issue === undefined ? <span /> : <HeadIssuePlace drawn={drawn} />}
          {wide ? <HeadControlsPlace drawn={drawn} /> : null}
          {nav === null ? (
            <HeadKindPlace drawn={drawn} />
          ) : (
            <HeadSteps drawn={drawn} kindInWords={kindInWords} nav={nav} />
          )}
          <HeadRefusalPlace drawn={drawn} />
        </div>
      </div>
      {wide ? null : (
        <div
          className={`@container/askhead relative px-4 pb-2 max-md:px-3 ${dsCardHead}`}
          data-pane-head-second=""
        >
          <HeadControlsPlace drawn={drawn} />
        </div>
      )}
    </div>
  );
}
