import { READER_ACTS } from "../../lib/reader-acts";
import { moveTheBox, scrollportHeight, scrollportTop, whatScrolls } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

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
  queueMicrotask(check);
  return release;
}
