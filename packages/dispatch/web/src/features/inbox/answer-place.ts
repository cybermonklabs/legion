import { moveTheBox } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

/** Holds the answer form in the reading column while the card changes above it. */
export function keepAnswerPlace(
  scroller: HTMLElement,
  content: HTMLElement,
  card: HTMLElement,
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
  // A press in the thread can reveal earlier replies. That growth belongs to the reader, not
  // the arriving-reply keeper; take the new place through the frame that draws their action.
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
  const changes = new MutationObserver(check);
  changes.observe(card, { attributes: true, childList: true, characterData: true, subtree: true });
  const sizes = new ResizeObserver(check);
  sizes.observe(thread);
  sizes.observe(card);
  scroller.addEventListener("scroll", take, { passive: true });
  const releaseScroll = watchTheReadersScroll((scrolled) => {
    if (scrolled) take();
    else check();
  });
  return () => {
    changes.disconnect();
    sizes.disconnect();
    thread.removeEventListener("click", readerAction, true);
    thread.removeEventListener("keydown", readerAction, true);
    cancelAnimationFrame(releaseAction);
    scroller.removeEventListener("scroll", take);
    releaseScroll();
  };
}
