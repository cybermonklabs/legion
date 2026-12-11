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
  let headerBottom = 0;
  let visible = false;
  let readerActing = false;
  let releaseAction = 0;
  const take = () => {
    const port = scroller.getBoundingClientRect();
    const answer = form.getBoundingClientRect();
    top = answer.top - port.top;
    headerBottom = header.getBoundingClientRect().bottom - port.top + scroller.scrollTop;
    visible = answer.bottom > port.top + scroller.clientTop && answer.top < port.bottom;
  };
  const check = () => {
    if (readerActing) {
      take();
      return;
    }
    if (theReaderIsScrolling()) return;
    const port = scroller.getBoundingClientRect();
    // Question changes belong to the reader; do not undo them when a later reply arrives.
    const headerMoved =
      header.getBoundingClientRect().bottom - port.top + scroller.scrollTop - headerBottom;
    const moved = form.getBoundingClientRect().top - port.top - top - headerMoved;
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
  const sizes = new ResizeObserver(check);
  sizes.observe(thread);
  for (const element of turn.children) sizes.observe(element);
  const applyChanges = (records: MutationRecord[]) => {
    for (const record of records) {
      if (record.target !== turn) continue;
      for (const node of record.removedNodes) {
        if (node instanceof Element) sizes.unobserve(node);
      }
      for (const node of record.addedNodes) {
        if (node instanceof Element) sizes.observe(node);
      }
    }
    check();
  };
  const changes = new MutationObserver(applyChanges);
  const options = { attributes: true, childList: true, characterData: true, subtree: true };
  changes.observe(thread, options);
  changes.observe(turn, options);
  // Changes elsewhere in the card belong to the reader. Refresh after thread/turn corrections,
  // and ignore the answer form: typing there changes nothing above it.
  const baseline = new MutationObserver((records) => {
    if (
      records.some(
        ({ target }) => !form.contains(target) && !thread.contains(target) && !turn.contains(target)
      )
    ) {
      // Observers can be queued in mutation order, so drain a pending reply before rebasing.
      const pending = changes.takeRecords();
      if (pending.length !== 0) applyChanges(pending);
      take();
    }
  });
  baseline.observe(card, options);
  scroller.addEventListener("scroll", take, { passive: true });
  const releaseScroll = watchTheReadersScroll((scrolled) => {
    if (scrolled) take();
    else check();
  });
  return () => {
    baseline.disconnect();
    changes.disconnect();
    sizes.disconnect();
    thread.removeEventListener("click", readerAction, true);
    thread.removeEventListener("keydown", readerAction, true);
    cancelAnimationFrame(releaseAction);
    scroller.removeEventListener("scroll", take);
    releaseScroll();
  };
}
