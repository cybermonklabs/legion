import {
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";

export const PaneHoldsFoot = createContext(false);

export function usePaneHoldsFoot(): boolean {
  return useContext(PaneHoldsFoot);
}

const InHeldFoot = createContext(false);

export function useInHeldFoot(): boolean {
  return useContext(InHeldFoot);
}

export function useReplySent(text: string, landedAt: number, held: boolean): boolean {
  const [state, setState] = useState({ at: landedAt, sent: false });
  let next = state;
  if (landedAt !== state.at) next = { at: landedAt, sent: landedAt > 0 };
  if (next.sent && text !== "") next = { ...next, sent: false };
  if (next !== state) setState(next);
  return held && next.sent;
}

export function ReplySent({ className }: { className: string }): ReactNode {
  return (
    <span className={`min-w-0 flex-1 basis-0 truncate text-sm ${className}`} role="status">
      Reply sent
    </span>
  );
}

export function HeldFoot({ children, held }: { children: ReactNode; held: boolean }): ReactNode {
  const foot = useRef<HTMLDivElement>(null);
  useHeldFoot(foot, held);
  return (
    <div
      className={
        held
          ? "sticky bottom-0 z-10 mt-3 py-3 before:absolute before:inset-y-0 before:right-[calc(var(--ask-card-pad,16px)*-1)] before:left-[calc(var(--ask-card-pad,16px)*-1)] before:-z-10 before:border-page-hair before:border-t before:bg-page-pane before:content-[''] [&_textarea]:max-h-24 touch-floor:[&_textarea]:max-h-[calc(2lh+1rem+2px)]"
          : undefined
      }
      data-held-foot={held ? "" : undefined}
      ref={foot}
    >
      <InHeldFoot value={held}>{children}</InHeldFoot>
    </div>
  );
}

function useHeldFoot(foot: RefObject<HTMLElement | null>, held: boolean): void {
  useLayoutEffect(() => {
    const node = foot.current;
    const scroller = node?.closest<HTMLElement>("[data-inbox-pane-scroller]");
    const content = scroller?.firstElementChild;
    if (!held || node == null || scroller == null || !(content instanceof HTMLElement)) return;
    let reach = 0;
    const fit = () => {
      const style = getComputedStyle(scroller);
      const room =
        scroller.getBoundingClientRect().height -
        Number.parseFloat(style.paddingTop) -
        Number.parseFloat(style.paddingBottom) -
        Number.parseFloat(style.borderTopWidth) -
        Number.parseFloat(style.borderBottomWidth);
      const next = Math.max(0, reach + room - content.getBoundingClientRect().height);
      if (Math.abs(next - reach) >= 0.25) {
        reach = next;
        node.style.marginTop = next === 0 ? "" : `calc(0.75rem + ${next}px)`;
      }
      scroller.style.scrollPaddingBottom = `${node.offsetHeight}px`;
    };
    let place = scroller.scrollTop;
    let editing = 0;
    const takePlace = () => {
      if (editing === 0) place = scroller.scrollTop;
    };
    const keepPlace = (event: Event) => {
      if (event instanceof KeyboardEvent && event.key === "Tab") return;
      cancelAnimationFrame(editing);
      editing = requestAnimationFrame(() => {
        editing = requestAnimationFrame(() => {
          editing = 0;
        });
      });
      queueMicrotask(() => {
        if (!theReaderIsScrolling() && scroller.scrollTop !== place) scroller.scrollTop = place;
      });
    };
    const scrolled = () => {
      if (editing !== 0 && !theReaderIsScrolling() && scroller.scrollTop !== place) {
        scroller.scrollTop = place;
        return;
      }
      place = scroller.scrollTop;
    };
    const edits = ["focusin", "keydown", "beforeinput", "input", "paste", "cut"] as const;
    for (const type of edits) node.addEventListener(type, keepPlace);
    window.addEventListener("keydown", takePlace, true);
    scroller.addEventListener("scroll", scrolled, { passive: true });
    const releaseReader = watchTheReadersScroll(() => {});
    fit();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(fit);
    observer?.observe(scroller);
    observer?.observe(content);
    observer?.observe(node);
    return () => {
      for (const type of edits) node.removeEventListener(type, keepPlace);
      window.removeEventListener("keydown", takePlace, true);
      scroller.removeEventListener("scroll", scrolled);
      releaseReader();
      cancelAnimationFrame(editing);
      observer?.disconnect();
      node.style.marginTop = "";
      scroller.style.scrollPaddingBottom = "";
    };
  }, [foot, held]);
}
