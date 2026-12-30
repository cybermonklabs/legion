import { usePaletteMark, usePopupLayer } from "@legion/design/ui";
import {
  type KeyboardEvent as ReactKeyboardEvent,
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
import { firstFocusableIn, focusableIn } from "./focus-place";
import type { PanelDismissal, PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelNesting } from "./panel-nesting";
import { loadPanelParts } from "./panel-parts-store";
import { useRoomToOpen } from "./panel-room";
import { placeWaiting } from "./waiting-place";

const GAP = 4;
const WORDS_AFTER_MS = 300;

const PANEL_MARK = { [PANEL_ATTRIBUTE]: "" };
const WAITING_MARK = { [WAITING_PANEL_ATTRIBUTE]: "" };

interface Failure {
  readonly error: unknown;
}

function Words({ failure, late }: { failure: Failure | undefined; late: boolean }): ReactNode {
  if (failure !== undefined) throw failure.error;
  return <p role="status">{late ? "Loading…" : null}</p>;
}

function leavesByTab({ key, shiftKey }: ReactKeyboardEvent, box: HTMLElement): boolean {
  if (key !== "Tab") return false;
  const stops = focusableIn(box);
  const at = document.activeElement;
  return shiftKey ? at === box || at === stops[0] : at === (stops.at(-1) ?? box);
}

export type WaitingPanelProps = Pick<PanelPopoverProps, "anchorRef" | "label" | "onOpenChange"> &
  Partial<
    Pick<
      PanelPopoverProps,
      | "align"
      | "children"
      | "className"
      | "data-testid"
      | "dialog"
      | "focusOnOpen"
      | "heldFocus"
      | "id"
      | "makesRoom"
      | "onScroll"
      | "returnFocusRef"
      | "staysPut"
    >
  > & { readonly childrenAtOnce?: boolean };

export function WaitingPanel({
  align,
  anchorRef,
  children,
  childrenAtOnce = false,
  className = "",
  "data-testid": testId,
  dialog = true,
  focusOnOpen = true,
  heldFocus,
  id,
  label,
  makesRoom = true,
  onOpenChange,
  onScroll,
  returnFocusRef = anchorRef,
  staysPut = false,
}: WaitingPanelProps): ReactNode {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const [late, setLate] = useState(false);
  const [failure, setFailure] = useState<Failure>();
  const { container, layer } = usePopupLayer();
  const palette = usePaletteMark();
  const parent = container != null && "current" in container ? container.current : container;
  const close = useRef((how: PanelDismissal) => onOpenChange(false, how));
  close.current = (how) => onOpenChange(false, how);
  const putAt = useRef<DOMRect | null>(null);
  usePanelNesting(box, anchorRef, () => close.current("dialog"));
  useRoomToOpen(childrenAtOnce && makesRoom ? box : null, anchorRef, putAt);

  useEffect(() => {
    let waiting = !childrenAtOnce;
    const timer = setTimeout(() => setLate(waiting), WORDS_AFTER_MS);
    loadPanelParts().catch((error: unknown) => {
      if (waiting) setFailure({ error });
    });
    return () => {
      waiting = false;
      clearTimeout(timer);
    };
  }, [childrenAtOnce]);

  const place = useRef(() => {});
  place.current = () => {
    const anchor = anchorRef.current;
    if (box === null || anchor === null) return;
    if (!anchor.isConnected) {
      close.current("gone");
      return;
    }
    const at = putAt.current ?? anchor.getBoundingClientRect();
    if (staysPut) putAt.current = at;
    placeWaiting(box, at, { align, gap: GAP });
  };
  useLayoutEffect(() => place.current());
  useLayoutEffect(() => {
    const follow = ({ target }: Event) => {
      if (target instanceof Node && box?.contains(target)) return;
      putAt.current = null;
      place.current();
    };
    window.addEventListener("resize", follow);
    window.addEventListener("scroll", follow, true);
    return () => {
      window.removeEventListener("resize", follow);
      window.removeEventListener("scroll", follow, true);
    };
  }, [box]);

  useLayoutEffect(() => {
    if (box === null) return;
    let pressing = false;
    const press = () => {
      pressing = true;
    };
    const letGo = () => {
      pressing = false;
    };
    const moveOn = (event: Event) => {
      const { target, type } = event;
      if (!(target instanceof Node) || (pressing && type === "focusin")) return;
      const own = [box, anchorRef.current, returnFocusRef.current];
      if (own.some((element) => element?.contains(target))) return;
      const left = event instanceof FocusEvent && box.contains(event.relatedTarget as Node | null);
      if (type !== "click" && childrenAtOnce && !left) return;
      close.current(type === "click" ? "press" : "tab");
    };
    const hearKey = (event: KeyboardEvent) => {
      if (inputMethodKey(event)) return;
      const opener = returnFocusRef.current;
      const goesIn = childrenAtOnce && event.key === "Tab" && !event.shiftKey;
      if (goesIn && document.activeElement === opener) {
        event.preventDefault();
        firstFocusableIn(box, () => true)?.focus();
        return;
      }
      if (event.key !== "Escape") return;
      event.preventDefault();
      event.stopPropagation();
      opener?.focus();
      close.current("escape");
    };
    document.addEventListener("mousedown", press, true);
    document.addEventListener("mouseup", letGo, true);
    document.addEventListener("click", moveOn, true);
    document.addEventListener("focusin", moveOn, true);
    document.addEventListener("input", moveOn, true);
    window.addEventListener("keydown", hearKey, true);
    return () => {
      document.removeEventListener("mousedown", press, true);
      document.removeEventListener("mouseup", letGo, true);
      document.removeEventListener("click", moveOn, true);
      document.removeEventListener("focusin", moveOn, true);
      document.removeEventListener("input", moveOn, true);
      window.removeEventListener("keydown", hearKey, true);
    };
  }, [anchorRef, box, childrenAtOnce, returnFocusRef]);

  const takesFocus = useRef(focusOnOpen);
  useLayoutEffect(() => {
    if (box === null) return;
    if (takesFocus.current) firstFocusableIn(box, () => true)?.focus({ preventScroll: true });
    return () => {
      if (heldFocus !== undefined) heldFocus.current = box.contains(document.activeElement);
    };
  }, [box, heldFocus]);
  useLayoutEffect(() => {
    if (box === null || failure === undefined) return;
    if (takesFocus.current || document.activeElement === anchorRef.current)
      box.focus({ preventScroll: true });
  }, [anchorRef, box, failure]);

  const look = childrenAtOnce
    ? `p-1 text-sm text-text ${className}`
    : `w-[294px] ${failure === undefined ? "p-3 text-sm" : ""}`;
  const seen = childrenAtOnce || late || failure !== undefined;
  return createPortal(
    // biome-ignore lint/a11y/noStaticElementInteractions: Tab from its last control goes back to the button that opened it, as it does from the shared popover
    <div
      {...palette}
      {...(childrenAtOnce
        ? { "aria-label": label, "data-testid": testId, role: dialog ? "dialog" : undefined }
        : undefined)}
      className={`fixed max-h-(--available-height) max-w-[calc(100vw-1rem)] overflow-y-auto rounded-lg ${layer} ${
        seen ? `shadow-lg ${failure === undefined ? "border" : ""} ${card}` : "opacity-0"
      } ${look}`}
      id={id}
      onKeyDown={(event) => {
        if (event.defaultPrevented || inputMethodKey(event)) return;
        if (!leavesByTab(event, event.currentTarget)) return;
        event.preventDefault();
        returnFocusRef.current?.focus();
        onOpenChange(false, "tab");
      }}
      onScroll={onScroll}
      ref={setBox}
      tabIndex={-1}
      {...PANEL_MARK}
      {...(focusOnOpen && !childrenAtOnce ? WAITING_MARK : undefined)}
    >
      {childrenAtOnce ? (
        children
      ) : (
        <ErrorBoundary region={label === undefined ? "this panel" : `the ${label} panel`}>
          <Words failure={failure} late={late} />
        </ErrorBoundary>
      )}
    </div>,
    parent ?? document.body
  );
}
