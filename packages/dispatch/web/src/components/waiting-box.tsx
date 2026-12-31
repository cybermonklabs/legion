import {
  hearPresses,
  POPUP_SURFACE,
  useAnchorWatch,
  useFocusShown,
  usePaletteMark,
  usePopupLayer,
} from "@legion/design/ui";
import {
  type ComponentPropsWithRef,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  type PointerEvent as ReactPointerEvent,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { focusableIn, focusPanelOnPress } from "./focus-place";
import type { PanelDismissal, PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelNesting } from "./panel-nesting";
import { useRoomToOpen } from "./panel-room";
import { placeWaiting } from "./waiting-place";

const GAP = 4;

export function WaitingBox({
  className,
  layer,
  waits = false,
  ...props
}: ComponentPropsWithRef<"div"> & {
  readonly layer?: string;
  readonly waits?: boolean;
}): ReactNode {
  const own = usePopupLayer();
  const palette = usePaletteMark();
  const { container } = own;
  const parent = container != null && "current" in container ? container.current : container;
  if (waits) return null;
  return createPortal(
    <div
      {...props}
      {...palette}
      className={`fixed max-h-(--available-height) overflow-y-auto ${POPUP_SURFACE} ${layer ?? own.layer} ${className}`}
    />,
    parent ?? document.body
  );
}

function leavesByTab({ key, shiftKey }: ReactKeyboardEvent, box: HTMLElement): boolean {
  if (key !== "Tab") return false;
  const stops = focusableIn(box);
  const at = document.activeElement;
  return shiftKey ? at === box || at === stops[0] : at === (stops.at(-1) ?? box);
}

export type WaitingPlace = Pick<PanelPopoverProps, "anchorRef" | "onOpenChange"> &
  Partial<Pick<PanelPopoverProps, "align" | "giveBack" | "returnFocusRef" | "staysPut">>;

export function useWaitingPanel(
  {
    align,
    anchorRef,
    giveBack,
    onOpenChange,
    returnFocusRef = anchorRef,
    staysPut = false,
  }: WaitingPlace,
  { loading }: { readonly loading: boolean }
) {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const goBack = giveBack ?? (() => returnFocusRef.current?.focus());
  const close = useRef<(how: PanelDismissal) => void>(() => {});
  close.current = (how) => {
    if (how === "escape" || box?.contains(document.activeElement)) goBack();
    onOpenChange(false, how);
  };
  const putAt = useRef<DOMRect | null>(null);
  usePanelNesting(box, anchorRef, () => close.current("dialog"));
  useRoomToOpen(loading ? null : box, anchorRef, putAt);
  const { waits } = useAnchorWatch(box, true, anchorRef, () => close.current("gone"));
  useFocusShown(box);

  const place = useRef(() => {});
  place.current = () => {
    const anchor = anchorRef.current;
    if (box === null || anchor === null) return;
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
    const held = (target: EventTarget | null, ...parts: (HTMLElement | null)[]) =>
      target instanceof Node && parts.some((part) => part?.contains(target));
    const own = (target: EventTarget | null) =>
      held(target, box, anchorRef.current, returnFocusRef.current);
    let pressing = false;
    let began: "box" | "button" | "outside" | undefined;
    const stopPresses = hearPresses(
      document,
      ({ target }) => {
        pressing = true;
        began = held(target, box) ? "box" : held(target, anchorRef.current) ? "button" : "outside";
        if (loading && began === "outside") close.current("press");
      },
      () => {
        pressing = false;
      }
    );
    const hearClick = ({ detail, target }: MouseEvent) => {
      const from = began;
      began = undefined;
      if (detail !== 0 && (from === undefined || from === "box")) return;
      if (!held(target, box, anchorRef.current)) close.current("press");
    };
    const hearFinger = ({ pointerType, type }: PointerEvent) => {
      if (pointerType === "touch" && began === "outside") close.current("press");
      if (type === "pointercancel") began = undefined;
    };
    const hearMove = ({ target }: Event) => {
      if (own(target) || (pressing && began === "box")) return;
      close.current(pressing ? "press" : "tab");
    };
    const hearEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      if (!loading && !own(event.target)) return;
      event.preventDefault();
      event.stopPropagation();
      close.current("escape");
    };
    document.addEventListener("click", hearClick, true);
    document.addEventListener("pointercancel", hearFinger, true);
    document.addEventListener("pointerup", hearFinger, true);
    if (loading) {
      document.addEventListener("focusin", hearMove, true);
      document.addEventListener("input", hearMove, true);
    }
    window.addEventListener("keydown", hearEscape, true);
    return () => {
      stopPresses();
      document.removeEventListener("click", hearClick, true);
      document.removeEventListener("pointercancel", hearFinger, true);
      document.removeEventListener("pointerup", hearFinger, true);
      document.removeEventListener("focusin", hearMove, true);
      document.removeEventListener("input", hearMove, true);
      window.removeEventListener("keydown", hearEscape, true);
    };
  }, [anchorRef, box, loading, returnFocusRef]);

  const onKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    if (event.defaultPrevented || inputMethodKey(event)) return;
    if (!leavesByTab(event, event.currentTarget)) return;
    event.preventDefault();
    close.current("tab");
  };
  const onPointerDown = ({ target }: ReactPointerEvent) => focusPanelOnPress(box, target);
  return {
    box,
    props: { [PANEL_ATTRIBUTE]: "", onKeyDown, onPointerDown, ref: setBox, tabIndex: -1 },
    waits,
  };
}
