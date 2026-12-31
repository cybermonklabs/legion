import { firstFocusableIn } from "../../components/focus-place";
import { holdText, TEXT_BOX_COMING } from "../../components/text-hold";
import { moveTheBox, placeInView, scrollportHeight, scrollportTop } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { inOwnCard } from "./option-digits";
import { PANE_CONTENT_SELECTOR, PANE_SCROLLER_SELECTOR } from "./ReadingView";

const ASK_HEADER_SELECTOR = "[data-ask-header]";
const ASK_TURN_SELECTOR = "[data-ask-turn-region]";
const ASK_THREAD_SELECTOR = "[data-ask-answer-thread]";
const ASK_FORM_SELECTOR = "[data-ask-answer-form]";
const ASK_OPTION_SELECTOR = "[data-ask-option]";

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

export function answerComing(card: Element | null | undefined): boolean {
  return card?.hasAttribute(TEXT_BOX_COMING) === true;
}

export function holdAnswer(place: HTMLElement | null, card: Element | null): void {
  const askId = card?.getAttribute("data-ask-card");
  if (place === null || askId == null) return;
  const cardNow = () => place.querySelector(`[data-ask-card="${CSS.escape(askId)}"]`);
  holdText({
    box: "answer",
    coming: () => answerComing(cardNow()),
    find: () => inOwnCard(cardNow(), "[data-ask-answer]"),
    origin: document.activeElement,
    place,
  });
}

export function focusChangeForm(form: HTMLElement): void {
  const choice = form.ownerDocument.querySelector<HTMLElement>(
    `${ASK_OPTION_SELECTOR}[form="${CSS.escape(form.id)}"]`
  );
  (choice ?? firstFocusableIn(form, () => true))?.focus();
}

export function changeFormIn(place: HTMLElement | null, askId: string): HTMLElement | null {
  return place?.querySelector<HTMLElement>(`[data-ask-answer-form="${CSS.escape(askId)}"]`) ?? null;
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
