import { type ListboxSearchProps, usePopupLayer } from "@legion/design/ui";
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
import { PANEL_ATTRIBUTE, WAITING_PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { card } from "../theme/shell-classes";
import { FieldSearch } from "./field-list";
import { firstFocusableIn, focusableIn } from "./focus-place";
import type { PanelDismissal, PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelNesting } from "./panel-nesting";
import { loadPanelParts } from "./panel-parts-store";
import { waitingPlace } from "./waiting-place";

const WIDTH = 294;
const GAP = 4;
const WORDS_AFTER_MS = 300;

const PANEL_MARK = { [PANEL_ATTRIBUTE]: "" };
const WAITING_MARK = { [WAITING_PANEL_ATTRIBUTE]: "" };
const PRESS_LOST = ["contextmenu", "dragend", "pointercancel"] as const;

interface Failure {
  readonly error: unknown;
}

function leavesByTab({ key, shiftKey }: KeyboardEvent, box: HTMLElement | null): boolean {
  if (key !== "Tab" || box === null) return false;
  const stops = focusableIn(box);
  const at = document.activeElement;
  return shiftKey ? at === box || at === stops[0] : at === (stops.at(-1) ?? box);
}

function Words({
  className,
  failure,
  late,
}: {
  className: string | undefined;
  failure: Failure | undefined;
  late: boolean;
}): ReactNode {
  if (failure !== undefined) throw failure.error;
  return (
    <p className={className} role="status">
      {late ? "Loading…" : null}
    </p>
  );
}

export function WaitingPanel({
  align,
  anchorRef,
  children,
  childrenAtOnce,
  className,
  "data-palette": palette,
  focusOnOpen = true,
  id,
  label,
  onComposing,
  onOpenChange,
  onPressOutside,
  returnFocusRef = anchorRef,
  search,
}: PanelPopoverProps & {
  readonly childrenAtOnce: boolean;
  readonly onComposing: (composing: boolean) => void;
  readonly onPressOutside: (pressed: boolean) => void;
  readonly search: ListboxSearchProps | undefined;
}): ReactNode {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const [place, setPlace] = useState<CSSProperties>();
  const [late, setLate] = useState(false);
  const [failure, setFailure] = useState<Failure>();
  const { container, layer } = usePopupLayer();
  const parent = container != null && "current" in container ? container.current : container;
  const close = useRef((how: PanelDismissal) => onOpenChange(false, how));
  close.current = (how) => onOpenChange(false, how);
  usePanelNesting(box, anchorRef, () => close.current("dialog"));

  useEffect(() => {
    let waiting = true;
    const timer = setTimeout(() => setLate(true), WORDS_AFTER_MS);
    loadPanelParts().catch((error: unknown) => {
      if (waiting && !childrenAtOnce) setFailure({ error });
    });
    return () => {
      waiting = false;
      clearTimeout(timer);
    };
  }, [childrenAtOnce]);

  useLayoutEffect(() => {
    const follow = () => {
      const at = anchorRef.current?.getBoundingClientRect();
      const width = box?.offsetWidth || WIDTH;
      if (at !== undefined) setPlace(waitingPlace(at, { align, gap: GAP, width }));
    };
    follow();
    window.addEventListener("resize", follow);
    window.addEventListener("scroll", follow, true);
    return () => {
      window.removeEventListener("resize", follow);
      window.removeEventListener("scroll", follow, true);
    };
  }, [align, anchorRef, box]);

  useLayoutEffect(() => {
    const isOutside = (target: EventTarget | null) =>
      target instanceof Node &&
      ![box, anchorRef.current, returnFocusRef.current].some((own) => own?.contains(target));
    const moveOn = ({ target, type }: Event) => {
      if (isOutside(target)) close.current(type === "click" ? "press" : "tab");
    };
    const beginPress = ({ button, target }: PointerEvent) =>
      onPressOutside(button === 0 && isOutside(target));
    const losePress = () => onPressOutside(false);
    const leaveByKey = (event: KeyboardEvent) => {
      if (inputMethodKey(event)) return;
      const escaped = event.key === "Escape";
      if (!escaped && !leavesByTab(event, box)) return;
      event.preventDefault();
      event.stopPropagation();
      returnFocusRef.current?.focus();
      close.current(escaped ? "escape" : "tab");
    };
    document.addEventListener("click", moveOn, true);
    document.addEventListener("focusin", moveOn, true);
    document.addEventListener("input", moveOn, true);
    window.addEventListener("keydown", leaveByKey, true);
    document.addEventListener("pointerdown", beginPress, true);
    for (const lost of PRESS_LOST) document.addEventListener(lost, losePress, true);
    return () => {
      document.removeEventListener("click", moveOn, true);
      document.removeEventListener("focusin", moveOn, true);
      document.removeEventListener("input", moveOn, true);
      window.removeEventListener("keydown", leaveByKey, true);
      document.removeEventListener("pointerdown", beginPress, true);
      for (const lost of PRESS_LOST) document.removeEventListener(lost, losePress, true);
      losePress();
    };
  }, [anchorRef, box, onPressOutside, returnFocusRef]);

  useEffect(() => () => onComposing(false), [onComposing]);

  useLayoutEffect(() => {
    if (box === null) return;
    if (failure === undefined) {
      if (focusOnOpen) firstFocusableIn(box, () => true)?.focus({ preventScroll: true });
      return;
    }
    if (focusOnOpen || document.activeElement === anchorRef.current)
      box.focus({ preventScroll: true });
  }, [anchorRef, box, failure, focusOnOpen]);

  const searchBox = failure === undefined ? search : undefined;
  const drawn = childrenAtOnce || searchBox !== undefined;
  const look =
    failure !== undefined ? "rounded-xl" : `rounded-lg border text-sm ${drawn ? "p-1" : "p-3"}`;
  return createPortal(
    <div
      className={`fixed overflow-y-auto shadow-lg ${look} ${card} ${layer} ${
        drawn ? className : "w-[294px]"
      } ${drawn || late || failure !== undefined ? "" : "opacity-0"}`}
      data-palette={drawn ? palette : undefined}
      id={id}
      onCompositionEnd={() => setTimeout(onComposing, 0, false)}
      onCompositionStart={() => onComposing(true)}
      ref={setBox}
      style={place}
      tabIndex={-1}
      {...PANEL_MARK}
      {...(focusOnOpen ? WAITING_MARK : undefined)}
    >
      <ErrorBoundary region={label === undefined ? "this panel" : `the ${label} panel`}>
        {searchBox === undefined ? null : <FieldSearch headRef={null} input={searchBox} />}
        {childrenAtOnce ? (
          children
        ) : (
          <Words
            className={searchBox === undefined ? undefined : "px-3 py-1"}
            failure={failure}
            late={late}
          />
        )}
      </ErrorBoundary>
    </div>,
    parent ?? document.body
  );
}
