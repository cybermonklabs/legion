import { mermaidDrawsSettled, mermaidDrawsWaiting } from "../refs/mermaid-diagrams";
import {
  acrossTheBox,
  scrollportTop,
  thePageLeftIt,
  thePageWillScroll,
  whatScrolls,
  whereTheReaderIs,
} from "./readers-place";
import {
  aPressIsHeldNow,
  followThePress,
  movesTheReader,
  THE_READERS_EVENTS,
  thePageMovedIt,
} from "./readers-scroll";

const LIMIT_MS = 30_000;

const CORRECTION_SCROLL_MS = 250;

const STILL_PX = 1;

type SelectionPoints = Pick<Selection, "anchorNode" | "anchorOffset" | "focusNode" | "focusOffset">;

function selectionNow(): SelectionPoints | null {
  const selection = document.getSelection();
  if (selection === null) return null;
  const { anchorNode, anchorOffset, focusNode, focusOffset } = selection;
  return { anchorNode, anchorOffset, focusNode, focusOffset };
}

function sameSelection(a: SelectionPoints | null, b: SelectionPoints | null): boolean {
  return (
    a?.anchorNode === b?.anchorNode &&
    a?.anchorOffset === b?.anchorOffset &&
    a?.focusNode === b?.focusNode &&
    a?.focusOffset === b?.focusOffset
  );
}

export function refocusWhenSettled(refocus: () => void, drawn?: HTMLElement): () => void {
  const diagrams = mermaidDrawsWaiting();
  if (!diagrams && drawn === undefined) return () => {};
  let done = false;
  let frame: number | undefined;
  let limit: number | undefined;
  let sizes: ResizeObserver | undefined;
  const heard =
    drawn === undefined
      ? THE_READERS_EVENTS
      : THE_READERS_EVENTS.filter((type) => type !== "scroll");
  const carryingBox = (): HTMLElement | null => (drawn === undefined ? null : whatScrolls(drawn));
  const whereTheDocumentStands = (): number => {
    if (drawn === undefined) return 0;
    return drawn.getBoundingClientRect().top - scrollportTop(carryingBox());
  };
  let left = whereTheReaderIs(carryingBox());
  let leftAcross = acrossTheBox(carryingBox());
  let stood = whereTheDocumentStands();
  let correcting: number | undefined;
  const remember = (box: HTMLElement | null) => {
    left = whereTheReaderIs(box);
    leftAcross = acrossTheBox(box);
    stood = whereTheDocumentStands();
  };
  let thePagesSelection = selectionNow();
  const stop = () => {
    if (done) return;
    done = true;
    if (frame !== undefined) window.cancelAnimationFrame(frame);
    window.clearTimeout(limit);
    window.clearTimeout(correcting);
    sizes?.disconnect();
    for (const type of heard) window.removeEventListener(type, acted, true);
    window.removeEventListener("focusin", focused, true);
    window.removeEventListener("scroll", scrolled, true);
    document.removeEventListener("selectionchange", selected);
    releaseThePress();
  };
  let theReaderActed = false;
  const acted = (event: Event) => {
    if (event.type !== "scroll" && (event.type !== "keydown" || event instanceof KeyboardEvent)) {
      theReaderActed = true;
    }
    if (movesTheReader(event)) stop();
  };
  const focused = (event: Event) => {
    if (drawn !== undefined && event.target instanceof Node && drawn.contains(event.target)) {
      return;
    }
    if (!theReaderActed) return;
    stop();
  };
  const corrected = (box: HTMLElement | null) => {
    if (drawn === undefined) return;
    remember(box);
    window.clearTimeout(correcting);
    correcting = window.setTimeout(() => {
      correcting = undefined;
      remember(carryingBox());
    }, CORRECTION_SCROLL_MS);
  };
  const scrolled = (event: Event) => {
    const box = carryingBox();
    const at = whereTheReaderIs(box);
    const across = acrossTheBox(box);
    const pressHeld = aPressIsHeldNow();
    if (!pressHeld && at === left && across === leftAcross) return;
    if (thePageMovedIt(box)) {
      corrected(box);
      return;
    }
    if (across === leftAcross && Math.abs(whereTheDocumentStands() - stood) < STILL_PX) {
      remember(box);
      return;
    }
    if (movesTheReader(event)) {
      stop();
      return;
    }
    if (correcting !== undefined || frame !== undefined) {
      remember(box);
      return;
    }
    stop();
  };
  const selected = () => {
    if (drawn === undefined) return;
    const selection = document.getSelection();
    if (selection === null || sameSelection(selection, thePagesSelection)) return;
    const { anchorNode, focusNode } = selection;
    if (
      (anchorNode !== null && drawn.contains(anchorNode)) ||
      (focusNode !== null && drawn.contains(focusNode))
    ) {
      stop();
    }
  };
  const moving = () => {
    if (done || frame !== undefined) return;
    frame = window.requestAnimationFrame(() => {
      frame = undefined;
      if (done) return;
      const box = carryingBox();
      const from = whereTheReaderIs(box);
      const fromAcross = acrossTheBox(box);
      const selectedBefore = selectionNow();
      if (drawn !== undefined) thePageWillScroll(box);
      refocus();
      if (
        drawn !== undefined &&
        (whereTheReaderIs(box) !== from || acrossTheBox(box) !== fromAcross)
      ) {
        thePageLeftIt(box);
      }
      const selectedAfter = selectionNow();
      if (!sameSelection(selectedBefore, selectedAfter)) thePagesSelection = selectedAfter;
      corrected(box);
    });
  };
  for (const type of heard) {
    window.addEventListener(type, acted, { capture: true, passive: true });
  }
  window.addEventListener("focusin", focused, { capture: true, passive: true });
  const releaseThePress = followThePress();
  if (drawn !== undefined) {
    window.addEventListener("scroll", scrolled, { capture: true, passive: true });
    document.addEventListener("selectionchange", selected);
  }
  corrected(carryingBox());
  limit = window.setTimeout(stop, LIMIT_MS);
  if (drawn !== undefined) {
    const box = carryingBox();
    const scrollHeight = () =>
      box === null ? document.documentElement.scrollHeight : box.scrollHeight;
    const viewHeight = () =>
      box === null ? document.documentElement.clientHeight : box.clientHeight;
    let height = drawn.getBoundingClientRect().height;
    let boxHeight = scrollHeight();
    sizes = new ResizeObserver(() => {
      const drawnHeight = drawn.getBoundingClientRect().height;
      const boxScrollHeight = scrollHeight();
      const lengthenedAtItsEnd =
        boxScrollHeight > boxHeight && whereTheReaderIs(box) + viewHeight() >= boxHeight - STILL_PX;
      boxHeight = boxScrollHeight;
      if (drawnHeight === height && !lengthenedAtItsEnd) return;
      height = drawnHeight;
      moving();
    });
    sizes.observe(drawn);
    // A box's scroll height changes only as what it holds is resized: the page's body where the
    // page carries the document, and the box's own children where a column does.
    for (const content of box === null ? [document.body] : box.children) sizes.observe(content);
  }
  if (diagrams) void mermaidDrawsSettled().then(moving);
  return stop;
}
