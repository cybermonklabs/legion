import { moveTheBox } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

/** Holds the answer form in the reading column while its thread changes above it. */
export function keepAnswerPlace(
  scroller: HTMLElement,
  content: HTMLElement,
  thread: HTMLElement,
  form: HTMLElement,
  spacer: HTMLElement
): () => void {
  let top = 0;
  let visible = false;
  const take = () => {
    const port = scroller.getBoundingClientRect();
    const answer = form.getBoundingClientRect();
    top = answer.top - port.top;
    visible = answer.bottom > port.top + scroller.clientTop && answer.top < port.bottom;
  };
  const check = () => {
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
  take();
  const changes = new MutationObserver(check);
  changes.observe(thread, { childList: true, characterData: true, subtree: true });
  const sizes = new ResizeObserver(check);
  sizes.observe(thread);
  scroller.addEventListener("scroll", take, { passive: true });
  const releaseScroll = watchTheReadersScroll((scrolled) => {
    if (scrolled) take();
    else check();
  });
  return () => {
    changes.disconnect();
    sizes.disconnect();
    scroller.removeEventListener("scroll", take);
    releaseScroll();
  };
}
