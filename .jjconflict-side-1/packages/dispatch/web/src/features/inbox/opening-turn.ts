import { READER_ACTS } from "../../lib/reader-acts";
import { moveTheBox, scrollportHeight, scrollportTop, whatScrolls } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

/**
 * Whether something before `turn` in `thread` still draws on its own, and so can move it: a body
 * still parsing or attaching its slices, or a picture still loading. What stands after the turn
 * cannot move it. A lazy picture out of the column's view is left out: the browser starts one only
 * near the view, so one it never reaches stays incomplete for good, and before the turn and out
 * of view it stands above the reader, where the browser's own scroll anchoring keeps the place.
 */
function drawsBefore(
  turn: HTMLElement,
  thread: HTMLElement,
  scroller: HTMLElement | null
): boolean {
  const before = (element: Element) =>
    (turn.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_PRECEDING) !== 0;
  for (const body of thread.querySelectorAll("[data-markdown-pending]")) {
    if (before(body)) return true;
  }
  const edge = scrollportTop(scroller);
  for (const picture of thread.querySelectorAll("img")) {
    if (picture.complete || !before(picture)) continue;
    if (picture.loading !== "lazy") return true;
    const { bottom, top } = picture.getBoundingClientRect();
    if (bottom > edge && top < edge + scrollportHeight(scroller)) return true;
  }
  return false;
}

/**
 * Holds `turn`, the turn a thread opened at, on the line of the column where its opening scroll
 * put it while what stands above it still draws: a long body attaching its slices, a picture
 * loading. The browser's own scroll anchoring cannot be left to it: where the column cannot
 * scroll the turn to its top, the words above the turn are in view, and the place it and the
 * body's own painter keep (`keepTheReadersPlace`) is those words, which the slices attached
 * after them do not move, so the turn would be pushed out of view. Each growth is answered
 * where it is seen - a `MutationObserver`'s microtask, a `ResizeObserver`'s callback, a picture's
 * load - before the browser paints it, through the recorded write (`moveTheBox`), so the other
 * keepers read it as the page's own. The hold ends once nothing before the turn still draws
 * (`drawsBefore`): a live edit after that keeps the reader's place as any growth above it does.
 * It ends sooner at the reader's first press, wheel, touch or key in the column, as the column's
 * placement ends (`pane-placement.ts`), and once they scroll: from then the column is theirs,
 * and an order they pick reorders the thread where it stands. Returns the dispose.
 */
export function holdTheOpeningTurn(turn: HTMLElement): () => void {
  const around = turn.closest<HTMLElement>("[data-inbox-thread]") ?? turn;
  const scroller = whatScrolls(turn);
  const at = () => turn.getBoundingClientRect().top - scrollportTop(scroller);
  const top = at();
  let released = false;
  const check = () => {
    if (released || !turn.isConnected || theReaderIsScrolling()) return;
    moveTheBox(scroller, at() - top);
    if (!drawsBefore(turn, around, scroller)) release();
  };
  const mutations = new MutationObserver(check);
  mutations.observe(around, {
    attributeFilter: ["data-markdown-pending"],
    characterData: true,
    childList: true,
    subtree: true,
  });
  const sizes = new ResizeObserver(check);
  sizes.observe(around);
  const target: HTMLElement | Window = scroller ?? window;
  const release = () => {
    if (released) return;
    released = true;
    mutations.disconnect();
    sizes.disconnect();
    around.removeEventListener("load", check, true);
    around.removeEventListener("error", check, true);
    for (const type of READER_ACTS) target.removeEventListener(type, release, true);
    stopWatching();
  };
  around.addEventListener("load", check, true);
  around.addEventListener("error", check, true);
  for (const type of READER_ACTS) {
    target.addEventListener(type, release, { capture: true, passive: true });
  }
  const stopWatching = watchTheReadersScroll((scrolled) => {
    if (scrolled) release();
    else check();
  });
  // A body marks itself pending in a render after the commit that drew it, asked for in its own
  // layout effect, before this one: only once that render is in does the thread say whether it
  // still draws.
  queueMicrotask(check);
  return release;
}
