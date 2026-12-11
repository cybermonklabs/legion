import { moveTheBox } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

/** Holds the answer form in place as its thread or turn line changes. */
export function keepAnswerPlace(
  scroller: HTMLElement,
  content: HTMLElement,
  card: HTMLElement,
  header: HTMLElement,
  turn: HTMLElement,
  thread: HTMLElement,
  form: HTMLElement,
  spacer: HTMLElement
): () => void {
  let top = 0;
  let visible = false;
  let readerActing = false;
  let releaseAction = 0;
  const take = () => {
    const port = scroller.getBoundingClientRect();
    const answer = form.getBoundingClientRect();
    top = answer.top - port.top;
    visible = answer.bottom > port.top + scroller.clientTop && answer.top < port.bottom;
  };
  const check = () => {
    if (readerActing) {
      take();
      return;
    }
    if (theReaderIsScrolling()) return;
    const port = scroller.getBoundingClientRect();
    const moved = form.getBoundingClientRect().top - port.top - top;
    if (visible && moved !== 0) {
      // A short card has no scroll range. Add only the room the correction needs, after the
      // answer, so neither the answer nor the thread changes its own layout.
      const offset = scroller.scrollTop;
      const current = Number.parseFloat(spacer.style.height) || 0;
      const contentBottom =
        content.getBoundingClientRect().bottom - port.top - scroller.clientTop + offset - current;
      const needed = Math.max(0, offset + moved + scroller.clientHeight - contentBottom);
      if (needed > current) spacer.style.height = `${needed}px`;
      moveTheBox(scroller, moved);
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
  const sizes = new ResizeObserver(check);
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
