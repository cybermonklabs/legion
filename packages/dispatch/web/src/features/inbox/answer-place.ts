import { moveTheBox, placeInView, scrollportHeight, scrollportTop } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { PANE_CONTENT_SELECTOR, PANE_SCROLLER_SELECTOR } from "./ReadingView";

const ASK_HEADER_SELECTOR = "[data-ask-header]";
const ASK_TURN_SELECTOR = "[data-ask-turn-region]";
const ASK_THREAD_SELECTOR = "[data-ask-answer-thread]";
const ASK_FORM_SELECTOR = "[data-ask-answer-form]";

export interface AnswerRoom {
  readonly above: HTMLElement;
  readonly below: HTMLElement;
}

const keeperLeftAt = new WeakMap<HTMLElement, number>();

export function theAnswerKeeperMovedIt(scroller: HTMLElement): boolean {
  const left = keeperLeftAt.get(scroller);
  keeperLeftAt.delete(scroller);
  return left === scroller.scrollTop;
}

export function keepAnswerVisible(field: HTMLElement): void {
  const scroller = field.closest<HTMLElement>(PANE_SCROLLER_SELECTOR);
  const before = scroller?.scrollTop;
  placeInView(field, { block: "nearest" });
  if (scroller !== null && scroller.scrollTop !== before) {
    keeperLeftAt.set(scroller, scroller.scrollTop);
  }
}

export function focusAnswerField(field: HTMLElement | null | undefined): void {
  if (field == null) return;
  field.focus({ preventScroll: true });
  keepAnswerVisible(field);
}

function heightOf(room: HTMLElement): number {
  return Number.parseFloat(room.style.height) || 0;
}

export function keepAnswerPlace(card: HTMLElement, room: AnswerRoom): () => void {
  const scroller = card.closest<HTMLElement>(PANE_SCROLLER_SELECTOR);
  const content = scroller?.querySelector<HTMLElement>(PANE_CONTENT_SELECTOR);
  const header = card.querySelector<HTMLElement>(ASK_HEADER_SELECTOR);
  const turn = card.querySelector<HTMLElement>(ASK_TURN_SELECTOR);
  const thread = card.querySelector<HTMLElement>(ASK_THREAD_SELECTOR);
  const form = card.querySelector<HTMLElement>(ASK_FORM_SELECTOR);
  if (!scroller || !content || !header || !turn || !thread || !form) return () => {};
  let top = 0;
  let visible = false;
  let readerActing = false;
  let answerFirst = false;
  let releaseAction = 0;
  const take = () => {
    const port = scrollportTop(scroller);
    answerFirst = (form.compareDocumentPosition(thread) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    const answer = form.getBoundingClientRect();
    top = answer.top - port;
    visible = answer.bottom > port && answer.top < port + scrollportHeight(scroller);
  };
  const check = () => {
    if (
      readerActing ||
      answerFirst !==
        ((form.compareDocumentPosition(thread) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0)
    ) {
      take();
      return;
    }
    if (theReaderIsScrolling()) return;
    const port = scrollportTop(scroller);
    let moved = form.getBoundingClientRect().top - port - top;
    if (visible && moved !== 0) {
      const offset = scroller.scrollTop;
      const short = -(offset + moved);
      if (short > 0) {
        room.above.style.height = `${heightOf(room.above) + short}px`;
        moved += short;
      }
      const current = heightOf(room.below);
      const contentBottom = content.getBoundingClientRect().bottom - port + offset - current;
      const needed = Math.max(0, offset + moved + scrollportHeight(scroller) - contentBottom);
      if (needed > current) room.below.style.height = `${needed}px`;
      moveTheBox(scroller, moved);
      if (scroller.scrollTop !== offset) keeperLeftAt.set(scroller, scroller.scrollTop);
    }
    take();
  };
  const readerAction = () => {
    readerActing = true;
    cancelAnimationFrame(releaseAction);
    releaseAction = requestAnimationFrame(() => {
      readerActing = false;
      take();
    });
  };
  thread.addEventListener("click", readerAction, true);
  thread.addEventListener("keydown", readerAction, true);
  take();
  const widths = new WeakMap<Element, number>();
  const sizes = new ResizeObserver((entries) => {
    let reflowed = false;
    for (const { contentRect, target } of entries) {
      const seen = widths.get(target);
      widths.set(target, contentRect.width);
      if (seen !== undefined && seen !== contentRect.width) reflowed = true;
    }
    if (reflowed) take();
    else check();
  });
  sizes.observe(thread);
  for (const element of turn.children) sizes.observe(element);
  const changes = new MutationObserver((records) => {
    let corrected = false;
    let elsewhere = false;
    for (const { addedNodes, removedNodes, target } of records) {
      if (thread.contains(target) || turn.contains(target)) {
        corrected = true;
        if (target !== turn) continue;
        for (const node of removedNodes) {
          if (node instanceof Element) sizes.unobserve(node);
        }
        for (const node of addedNodes) {
          if (node instanceof Element) sizes.observe(node);
        }
      } else if (!form.contains(target)) {
        elsewhere = true;
      }
    }
    if (corrected) check();
    if (elsewhere) take();
  });
  changes.observe(card, { attributes: true, childList: true, characterData: true, subtree: true });
  const headerSize = new ResizeObserver(take);
  headerSize.observe(header);
  scroller.addEventListener("scroll", take, { passive: true });
  const releaseScroll = watchTheReadersScroll((scrolled) => {
    if (scrolled) take();
    else check();
  });
  return () => {
    headerSize.disconnect();
    changes.disconnect();
    sizes.disconnect();
    thread.removeEventListener("click", readerAction, true);
    thread.removeEventListener("keydown", readerAction, true);
    cancelAnimationFrame(releaseAction);
    scroller.removeEventListener("scroll", take);
    releaseScroll();
  };
}

const UNMOVED_POSITIONS: Record<string, true> = { fixed: true, sticky: true };

function lineHolder(content: Element, line: number): Element | null {
  let found: Element | null = null;
  let level = [...content.children];
  while (level.length > 0) {
    let next: Element | null = null;
    for (let index = 0; index < level.length && next === null; index += 1) {
      const child = level[index];
      if (child.getClientRects().length === 0) {
        if (getComputedStyle(child).display === "contents") {
          level.splice(index + 1, 0, ...child.children);
        }
      } else if (
        child.getBoundingClientRect().bottom > line &&
        UNMOVED_POSITIONS[getComputedStyle(child).position] !== true
      ) {
        next = child;
      }
    }
    if (next === null) return found;
    found = next;
    level = [...next.children];
  }
  return found;
}

export interface ReadersLine {
  readonly hold: () => () => void;
  readonly stop: () => void;
}

export function keepTheReadersLine(
  scroller: HTMLElement,
  content: HTMLElement,
  foot: HTMLElement
): ReadersLine {
  let holds = 0;
  let writing = foot.contains(document.activeElement);
  let place: { readonly element: Element; readonly top: number } | undefined;
  let left: number | undefined;
  let acting = false;
  let actingFrame = 0;
  const held = () => holds > 0 || writing;
  const anchor = () => {
    scroller.style.overflowAnchor = held() ? "none" : "";
  };
  const take = () => {
    const port = scrollportTop(scroller);
    const element = lineHolder(content, port + scrollportHeight(scroller) / 2);
    place =
      element === null ? undefined : { element, top: element.getBoundingClientRect().top - port };
  };
  const check = () => {
    if (writing && !foot.contains(document.activeElement)) {
      writing = false;
      anchor();
    }
    const kept = place;
    if (!held() || acting || kept === undefined || !content.contains(kept.element)) {
      take();
      return;
    }
    if (theReaderIsScrolling()) return;
    const moved = kept.element.getBoundingClientRect().top - scrollportTop(scroller) - kept.top;
    if (moved === 0) return;
    moveTheBox(scroller, moved);
    left = scroller.scrollTop;
    keeperLeftAt.set(scroller, left);
  };
  const scrolled = () => {
    const ours = left !== undefined && scroller.scrollTop === left;
    left = undefined;
    if (!ours) take();
  };
  const readerActs = () => {
    acting = true;
    cancelAnimationFrame(actingFrame);
    actingFrame = requestAnimationFrame(() => {
      acting = false;
      take();
    });
  };
  const focusIn = () => {
    writing = true;
    anchor();
  };
  const focusOut = (event: FocusEvent) => {
    if (event.relatedTarget instanceof Node && foot.contains(event.relatedTarget)) return;
    writing = false;
    anchor();
  };
  const mutations = new MutationObserver(check);
  mutations.observe(content, {
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  const sizes = new ResizeObserver(check);
  sizes.observe(content);
  sizes.observe(scroller);
  scroller.addEventListener("scroll", scrolled, { passive: true });
  scroller.addEventListener("click", readerActs, true);
  scroller.addEventListener("keydown", readerActs, true);
  foot.addEventListener("focusin", focusIn);
  foot.addEventListener("focusout", focusOut);
  const releaseScroll = watchTheReadersScroll((itScrolled) => {
    if (itScrolled) take();
    else check();
  });
  take();
  anchor();
  return {
    hold: () => {
      holds += 1;
      anchor();
      let released = false;
      return () => {
        if (released) return;
        released = true;
        holds -= 1;
        anchor();
      };
    },
    stop: () => {
      mutations.disconnect();
      sizes.disconnect();
      scroller.removeEventListener("scroll", scrolled);
      scroller.removeEventListener("click", readerActs, true);
      scroller.removeEventListener("keydown", readerActs, true);
      foot.removeEventListener("focusin", focusIn);
      foot.removeEventListener("focusout", focusOut);
      cancelAnimationFrame(actingFrame);
      releaseScroll();
      scroller.style.overflowAnchor = "";
    },
  };
}
