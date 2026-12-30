import { usePopupLayer } from "@legion/design/ui";
import {
  type CSSProperties,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { ErrorBoundary } from "../features/shell/ErrorBoundary";
import { appKeymap, PANEL_ATTRIBUTE, WAITING_PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { card } from "../theme/shell-classes";
import type { PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelNesting } from "./panel-nesting";
import { loadPanelParts } from "./panel-parts-store";

const WIDTH = 288;
const EDGE = 8;
const GAP = 4;
const WORDS_AFTER_MS = 300;

const PANEL_MARK = { [PANEL_ATTRIBUTE]: "" };
const WAITING_MARK = { [WAITING_PANEL_ATTRIBUTE]: "" };

interface Failure {
  readonly error: unknown;
}

function beside(anchor: HTMLElement, align: PanelPopoverProps["align"]): CSSProperties {
  const at = anchor.getBoundingClientRect();
  const wanted = align === "right" ? at.right - WIDTH : at.left;
  const left = Math.max(EDGE, Math.min(wanted, window.innerWidth - WIDTH - EDGE));
  return at.top + at.bottom < window.innerHeight
    ? { left, top: at.bottom + GAP }
    : { bottom: window.innerHeight - at.top + GAP, left };
}

function Words({ failure, late }: { failure: Failure | undefined; late: boolean }): ReactNode {
  if (failure !== undefined) throw failure.error;
  return <p role="status">{late ? "Loading…" : null}</p>;
}

export function WaitingPanel({
  align,
  anchorRef,
  focusOnOpen = true,
  label,
  onOpenChange,
  returnFocusRef,
}: Pick<
  PanelPopoverProps,
  "align" | "anchorRef" | "focusOnOpen" | "label" | "onOpenChange" | "returnFocusRef"
>): ReactNode {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const [place, setPlace] = useState<CSSProperties>();
  const [late, setLate] = useState(false);
  const [failure, setFailure] = useState<Failure>();
  const { container, layer } = usePopupLayer();
  const parent = container != null && "current" in container ? container.current : container;
  const close = useRef(() => onOpenChange(false));
  close.current = () => onOpenChange(false);
  usePanelNesting(box, anchorRef, () => close.current());

  useEffect(() => {
    let waiting = true;
    const timer = setTimeout(() => setLate(true), WORDS_AFTER_MS);
    loadPanelParts().catch((error: unknown) => {
      if (waiting) setFailure({ error });
    });
    return () => {
      waiting = false;
      clearTimeout(timer);
    };
  }, []);

  useLayoutEffect(() => {
    const follow = () => {
      if (anchorRef.current !== null) setPlace(beside(anchorRef.current, align));
    };
    follow();
    window.addEventListener("resize", follow);
    window.addEventListener("scroll", follow, true);
    return () => {
      window.removeEventListener("resize", follow);
      window.removeEventListener("scroll", follow, true);
    };
  }, [align, anchorRef]);

  useLayoutEffect(() => {
    const moveOn = ({ target }: Event) => {
      if (!(target instanceof Node)) return;
      if (box?.contains(target) || anchorRef.current?.contains(target)) return;
      close.current();
    };
    const cancelOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      event.preventDefault();
      event.stopPropagation();
      appKeymap.suppressRepeatsFor(event);
      (returnFocusRef?.current ?? anchorRef.current)?.focus();
      close.current();
    };
    document.addEventListener("click", moveOn, true);
    document.addEventListener("focusin", moveOn, true);
    document.addEventListener("input", moveOn, true);
    window.addEventListener("keydown", cancelOnEscape, true);
    return () => {
      document.removeEventListener("click", moveOn, true);
      document.removeEventListener("focusin", moveOn, true);
      document.removeEventListener("input", moveOn, true);
      window.removeEventListener("keydown", cancelOnEscape, true);
    };
  }, [anchorRef, box, returnFocusRef]);

  useLayoutEffect(() => {
    if (failure === undefined) return;
    if (focusOnOpen || document.activeElement === anchorRef.current)
      box?.focus({ preventScroll: true });
  }, [anchorRef, box, failure, focusOnOpen]);

  const words = failure === undefined ? "rounded-lg border p-3 text-sm" : "rounded-xl";
  return createPortal(
    <div
      className={`fixed max-h-[45dvh] w-72 overflow-y-auto ${layer} ${
        late || failure !== undefined ? `shadow-lg ${words} ${card}` : ""
      }`}
      ref={setBox}
      style={place}
      tabIndex={-1}
      {...PANEL_MARK}
      {...(focusOnOpen ? WAITING_MARK : undefined)}
    >
      <ErrorBoundary region={label === undefined ? "this panel" : `the ${label} panel`}>
        <Words failure={failure} late={late} />
      </ErrorBoundary>
    </div>,
    parent ?? document.body
  );
}
