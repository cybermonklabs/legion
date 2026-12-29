import {
  type CSSProperties,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { moveTheBox, whereTheReaderIs } from "../features/doc/readers-place";
import { hearPresses } from "../features/issue-page/focus-keeper";
import { appKeymap, PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { dialogOpenWithin } from "../features/shell/useDialog";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { CLIPPING_OVERFLOW, firstFocusableIn, focusableIn } from "./focus-place";
import { closeUnderDialogs, EnclosingPanel, type HoldPanel } from "./panel-nesting";

const PANEL_WIDTH = 256;

const PANEL_LAYER = 300;

const EDGE: CSSProperties = {
  opacity: 0,
  outline: "none",
  pointerEvents: "none",
  position: "fixed",
};

const PANEL_MARK = { [PANEL_ATTRIBUTE]: "" };

interface Placement {
  readonly left: number;
  readonly maxHeight?: number;
  readonly top: number;
}

interface Span {
  readonly bottom: number;
  readonly top: number;
}

export function shownSpan(box: Element): Span {
  const top = box.getBoundingClientRect().top + box.clientTop;
  return { bottom: top + box.clientHeight, top };
}

export function scrollToShow(box: Element, span: Span, shown: Span): void {
  let by = 0;
  if (span.top < shown.top) by = span.top - shown.top;
  else if (span.bottom > shown.bottom) by = span.bottom - shown.bottom;
  // place-keeping watches.
  if (by !== 0) box.scrollTop += by;
}

function stuckSide(child: Element): "bottom" | "top" | null {
  const { bottom, position, top } = getComputedStyle(child);
  if (position !== "sticky") return null;
  if (top !== "auto" && top !== "") return "top";
  return bottom !== "auto" && bottom !== "" ? "bottom" : null;
}

function uncoveredSpan(panel: Element, control: Element): Span {
  let { bottom, top } = shownSpan(panel);
  for (const child of panel.children) {
    if (child.contains(control)) continue;
    const side = stuckSide(child);
    if (side === null) continue;
    const box = child.getBoundingClientRect();
    if (side === "top") top = Math.max(top, box.bottom);
    else bottom = Math.min(bottom, box.top);
  }
  return { bottom, top };
}

function scrollPanelToShow(panel: HTMLElement, control: Element): void {
  let { bottom, top } = control.getBoundingClientRect();
  for (let box = control.parentElement; box !== null && box !== panel; box = box.parentElement) {
    if (CLIPPING_OVERFLOW[getComputedStyle(box).overflowY] !== true) continue;
    const cut = shownSpan(box);
    top = Math.max(top, cut.top);
    bottom = Math.min(bottom, cut.bottom);
  }
  if (top > bottom) return;
  scrollToShow(panel, { bottom, top }, uncoveredSpan(panel, control));
}

function leastHeight(panel: HTMLElement): number {
  const { paddingBottom, paddingTop } = getComputedStyle(panel);
  let least =
    panel.offsetHeight -
    panel.clientHeight +
    (Number.parseFloat(paddingTop) || 0) +
    (Number.parseFloat(paddingBottom) || 0);
  const stuck: Element[] = [];
  for (const child of panel.children) {
    if (stuckSide(child) === null) continue;
    stuck.push(child);
    least += child.getBoundingClientRect().height;
  }
  const row = firstFocusableIn(panel, (control) => !stuck.some((child) => child.contains(control)));
  return least + (row?.getBoundingClientRect().height ?? 0);
}

function moveAnchor(anchor: HTMLElement, by: number): void {
  let left = by;
  for (let box: HTMLElement | null = anchor; box !== null && left !== 0; box = box.parentElement) {
    const { overflowY, position } = getComputedStyle(box);
    const page = box === document.documentElement;
    if (box !== anchor && (page || overflowY === "auto" || overflowY === "scroll")) {
      const scroller = page ? null : box;
      const shown = page ? { bottom: window.innerHeight, top: 0 } : uncoveredSpan(box, anchor);
      const at = anchor.getBoundingClientRect();
      const scrolled = whereTheReaderIs(scroller);
      const step =
        left > 0
          ? Math.min(left, box.scrollHeight - box.clientHeight - scrolled, at.top - shown.top)
          : Math.max(left, -scrolled, at.bottom - shown.bottom);
      if (Math.sign(step) === Math.sign(left)) {
        moveTheBox(scroller, step);
        left -= at.top - anchor.getBoundingClientRect().top;
      }
    }
    if (position === "fixed" || position === "sticky") return;
  }
}

export type PanelDismissal = "dialog" | "escape" | "gone" | "press" | "tab";

export function returnPanelFocus(
  returnFocusRef: RefObject<HTMLElement | null> | undefined,
  anchorRef?: RefObject<HTMLElement | null>
): void {
  (returnFocusRef?.current ?? anchorRef?.current)?.focus();
}

export function AnchoredPanel({
  align = "left",
  anchorRef,
  children,
  className,
  focusOnOpen = true,
  id,
  label,
  onDismiss,
  onScrollEnd,
  overflowAnchor,
  returnFocusRef,
  role,
  staysPut = false,
}: {
  align?: "left" | "right";
  anchorRef: RefObject<HTMLElement | null>;
  children: ReactNode;
  className: string;
  focusOnOpen?: boolean;
  id?: string;
  label?: string;
  onDismiss: (how: PanelDismissal) => void;
  onScrollEnd?: (() => void) | undefined;
  overflowAnchor?: CSSProperties["overflowAnchor"];
  returnFocusRef?: RefObject<HTMLElement | null>;
  role?: "dialog" | "menu";
  staysPut?: boolean;
}): ReactNode {
  const panelRef = useRef<HTMLDivElement>(null);
  const [position, setPosition] = useState<Placement>({ left: 0, top: 0 });
  const dismiss = useRef(onDismiss);
  dismiss.current = onDismiss;
  const takesFocus = useRef(focusOnOpen);
  const inside = useRef(false);
  const startEdge = useRef<HTMLSpanElement>(null);
  const endEdge = useRef<HTMLSpanElement>(null);
  const [inner] = useState(() => new Set<HTMLElement>());
  const classMax = useRef(Number.POSITIVE_INFINITY);
  const scrolled = useRef(false);
  const placedBy = useRef<DOMRect | null>(null);
  const placeNow = useRef(() => {});
  const enclosing = useContext(EnclosingPanel);
  const hold = useCallback<HoldPanel>(
    (panel) => {
      inner.add(panel);
      const release = enclosing?.(panel);
      return () => {
        inner.delete(panel);
        release?.();
      };
    },
    [enclosing, inner]
  );
  useLayoutEffect(() => {
    const panel = panelRef.current;
    if (panel === null || enclosing === null) return;
    return enclosing(panel);
  }, [enclosing]);

  useLayoutEffect(() => {
    const panel = panelRef.current;
    if (panel === null) return;
    return closeUnderDialogs(panel, anchorRef, inner, () => dismiss.current("dialog"));
  }, [anchorRef, inner]);

  useLayoutEffect(() => {
    const place = () => {
      const anchor = anchorRef.current;
      const drawnAt = anchor?.getBoundingClientRect();
      if (anchor === null || anchor === undefined || !anchor.isConnected) {
        dismiss.current("gone");
        return;
      }
      if (drawnAt === undefined) return;
      const drawn = panelRef.current?.getBoundingClientRect();
      if (drawnAt.width === 0 && drawnAt.height === 0 && drawn !== undefined && drawn.height > 0) {
        dismiss.current("gone");
        return;
      }
      const box = (staysPut ? placedBy.current : null) ?? drawnAt;
      placedBy.current = box;
      const panel = panelRef.current;
      const width = Math.min(panel?.offsetWidth || PANEL_WIDTH, window.innerWidth - 16);
      const left = Math.max(
        8,
        Math.min(align === "right" ? box.right - width : box.left, window.innerWidth - width - 8)
      );
      if (panel && panel.style.maxHeight === "") {
        const cap = Number.parseFloat(getComputedStyle(panel).maxHeight);
        classMax.current = Number.isNaN(cap) ? Number.POSITIVE_INFINITY : cap;
      }
      const height = panel
        ? Math.min(panel.scrollHeight + panel.offsetHeight - panel.clientHeight, classMax.current)
        : 200;
      const placed = (at: DOMRect, floor: number): { short: number; spot: Placement } => {
        const start = Math.max(8, at.bottom + 4);
        const end = Math.min(at.top - 4, window.innerHeight - 8);
        const below = window.innerHeight - 8 - start;
        const above = end - 8;
        if (height <= below) return { short: 0, spot: { left, top: start } };
        if (below >= above) {
          const room = Math.max(below, 0);
          const maxHeight = Math.max(room, floor);
          return { short: maxHeight - room, spot: { left, maxHeight, top: start } };
        }
        if (height <= above) return { short: 0, spot: { left, top: end - height } };
        const maxHeight = Math.max(above, floor);
        return { short: above - maxHeight, spot: { left, maxHeight, top: end - maxHeight } };
      };
      let next = placed(box, Number.NEGATIVE_INFINITY).spot;
      if (panel && next.maxHeight !== undefined && !scrolled.current) {
        const least = Math.min(leastHeight(panel), height);
        let short: number;
        ({ short, spot: next } = placed(box, least));
        if (short !== 0) {
          moveAnchor(anchor, short);
          const moved = anchor.getBoundingClientRect();
          placedBy.current = moved;
          ({ short, spot: next } = placed(moved, least));
          if (short !== 0) next = placed(moved, Number.NEGATIVE_INFINITY).spot;
        }
      }
      setPosition((current) =>
        current.left === next.left &&
        current.top === next.top &&
        current.maxHeight === next.maxHeight
          ? current
          : next
      );
    };
    const placeAnew = () => {
      placedBy.current = null;
      place();
    };
    const placeOnScroll = (event: Event) => {
      const target = event.target;
      if (target instanceof Node) {
        if (panelRef.current?.contains(target)) return;
        for (const held of inner) if (held.contains(target)) return;
      }
      scrolled.current = true;
      placeAnew();
    };
    placeNow.current = place;
    place();
    window.addEventListener("resize", placeAnew);
    window.addEventListener("scroll", placeOnScroll, true);
    return () => {
      window.removeEventListener("resize", placeAnew);
      window.removeEventListener("scroll", placeOnScroll, true);
    };
  });

  useLayoutEffect(() => {
    const panel = panelRef.current;
    if (panel === null) return;
    const contents = new ResizeObserver(() => placeNow.current());
    contents.observe(panel);
    return () => contents.disconnect();
  }, []);

  useEffect(() => {
    const panel = panelRef.current;
    if (takesFocus.current && panel !== null && !panel.contains(document.activeElement))
      (firstFocusableIn(panel, () => true) ?? panel).focus();
    inside.current = panel?.contains(document.activeElement) === true;
    let pressing = false;
    const followFocus = (event: FocusEvent) => {
      const target = event.target;
      const edge =
        target === startEdge.current ? "start" : target === endEdge.current ? "end" : undefined;
      const open = panelRef.current;
      if (edge === undefined) {
        const own = open !== null && target instanceof Element && open.contains(target);
        inside.current = own;
        if (own && target !== open && !pressing) scrollPanelToShow(open, target);
        return;
      }
      if (open === null) return;
      if (inside.current) {
        returnPanelFocus(returnFocusRef, anchorRef);
        dismiss.current("tab");
        return;
      }
      const controls = focusableIn(open);
      ((edge === "start" ? controls[0] : controls.at(-1)) ?? open).focus();
    };
    const outside = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (panelRef.current?.contains(target)) {
        if (
          !(document.activeElement instanceof HTMLElement) ||
          !panelRef.current.contains(document.activeElement)
        )
          panelRef.current.focus();
        return;
      }
      if (anchorRef.current?.contains(target)) return;
      for (const held of inner) if (held.contains(target)) return;
      dismiss.current("press");
    };
    const dismissOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      const target = event.target;
      const mine =
        target instanceof Node &&
        (panelRef.current?.contains(target) === true ||
          anchorRef.current?.contains(target) === true ||
          returnFocusRef?.current?.contains(target) === true);
      if (!mine) return;
      if (dialogOpenWithin([panelRef.current])) return;
      event.preventDefault();
      event.stopPropagation();
      if (event.repeat) return;
      appKeymap.suppressRepeatsFor(event);
      returnPanelFocus(returnFocusRef, anchorRef);
      dismiss.current("escape");
    };
    document.addEventListener("focusin", followFocus, true);
    document.addEventListener("pointerdown", outside, true);
    const stopPresses = hearPresses(
      document,
      (event) => {
        pressing =
          event.target instanceof Node && panelRef.current?.contains(event.target) === true;
      },
      () => {
        pressing = false;
      }
    );
    document.addEventListener("keydown", dismissOnEscape, true);
    return () => {
      document.removeEventListener("focusin", followFocus, true);
      document.removeEventListener("pointerdown", outside, true);
      stopPresses();
      document.removeEventListener("keydown", dismissOnEscape, true);
    };
  }, [anchorRef, inner, returnFocusRef]);

  const named = role === undefined ? {} : { role, "aria-label": label };
  return createPortal(
    <>
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the panel's own Tab stop before it, which no reader rests on: its focus is answered at once (`followFocus`). */}
      <span ref={startEdge} style={EDGE} tabIndex={0} />
      <div
        className={className}
        id={id}
        onScroll={
          onScrollEnd === undefined
            ? undefined
            : ({ currentTarget }) => {
                const { clientHeight, scrollHeight, scrollTop } = currentTarget;
                if (scrollHeight - clientHeight - scrollTop <= 1) onScrollEnd();
              }
        }
        ref={panelRef}
        style={{ overflowAnchor, position: "fixed", zIndex: PANEL_LAYER, ...position }}
        tabIndex={-1}
        {...named}
        {...PANEL_MARK}
      >
        <EnclosingPanel.Provider value={hold}>{children}</EnclosingPanel.Provider>
      </div>
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: the panel's own Tab stop after it, which no reader rests on: its focus is answered at once (`followFocus`). */}
      <span ref={endEdge} style={EDGE} tabIndex={0} />
    </>,
    document.body
  );
}
