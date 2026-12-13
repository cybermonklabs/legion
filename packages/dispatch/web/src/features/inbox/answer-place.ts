import { moveTheBox, scrollportHeight, scrollportTop } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { onMarkdownLatePaint } from "../refs/useRenderedMarkdown";
import { PANE_CONTENT_SELECTOR, PANE_SCROLLER_SELECTOR } from "./ReadingView";

/** The question's header (`AskHeader`). A change of the question is one the reader sees happen,
 *  so it moves the place the answer is held at rather than the column. */
const ASK_HEADER_SELECTOR = "[data-ask-header]";
/** Whose turn it is (`AskBody`), a line that draws when a question back lands. */
const ASK_TURN_SELECTOR = "[data-ask-turn-region]";
/** The thread between the question and the answer form (`AskBody`). */
const ASK_THREAD_SELECTOR = "[data-ask-answer-thread]";
/** The answer form the keeper holds (`AskBody`). */
const ASK_FORM_SELECTOR = "[data-ask-answer-form]";

/** The two empty boxes the question card draws around itself in the reading column, which the
 *  keeper grows where a correction needs more scroll than the column has: `above`, before the
 *  card, where a thread that shrank near the column's top needs the column scrolled up past its
 *  start, and `below`, after it, where a short card needs it scrolled down past its end. */
export interface AnswerRoom {
  readonly above: HTMLElement;
  readonly below: HTMLElement;
}

/** Where the keeper last left each column it scrolled, until a watch reads it (below). */
const keeperLeftAt = new WeakMap<HTMLElement, number>();

/** Whether the scroll `scroller` has just made is the keeper's own correction. It answers once
 *  for each correction: the phone view's strip reads it for the scroll event that correction
 *  makes, so a correction does not slide the strip away while every other scroll still does. */
export function theAnswerKeeperMovedIt(scroller: HTMLElement): boolean {
  const left = keeperLeftAt.get(scroller);
  keeperLeftAt.delete(scroller);
  return left === scroller.scrollTop;
}

function heightOf(room: HTMLElement): number {
  return Number.parseFloat(room.style.height) || 0;
}

/**
 * Holds `card`'s answer form on the same line of the reading column while the thread or the turn
 * line above it changes - a reply that arrives, a question back that lands, a reply the thread
 * folds - so a press aimed at Answer still meets it. What the reader does (a press in the thread,
 * a scroll, or a change of thread order), a change of the question itself and a change of the
 * column's width only move the place the form is held at, as does the first paint of a body
 * still empty or pending when the card opened. A card outside the reading column, or one with
 * no answer form, is not held. Returns what stops it.
 */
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
  // The first snapshot can precede the initial bodies' engine or worker answer. Their first
  // paint is the card opening, not a later reply or an edit of an already painted body.
  const initialPaints = new WeakSet(
    card.querySelectorAll<HTMLElement>(
      ".dispatch-markdown:empty, .dispatch-markdown[data-markdown-pending]"
    )
  );
  const releasePaint = onMarkdownLatePaint((element) => {
    if (initialPaints.delete(element)) take();
  });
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
      // Near the column's top a thread that shrank cannot be scrolled back all the way: room
      // before the card takes up what the scroll cannot.
      const short = -(offset + moved);
      if (short > 0) {
        room.above.style.height = `${heightOf(room.above) + short}px`;
        moved += short;
      }
      // A short card has no scroll range. Add only the room the correction needs, after the
      // card, so neither the answer nor the thread changes its own layout.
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
  // A narrower or wider column reflows the thread with nothing written in it, which tells by its
  // own width; a reply leaves the width as it was.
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
    releasePaint();
  };
}
