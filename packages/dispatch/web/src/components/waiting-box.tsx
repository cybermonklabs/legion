import { hearPresses, usePaletteMark, usePopupLayer } from "@legion/design/ui";
import {
  type ComponentPropsWithRef,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { focusableIn } from "./focus-place";
import type { PanelDismissal, PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelNesting } from "./panel-nesting";
import { useRoomToOpen } from "./panel-room";
import { placeWaiting } from "./waiting-place";

const GAP = 4;

export function WaitingBox({
  className,
  layer,
  ...props
}: ComponentPropsWithRef<"div"> & { readonly layer?: string }): ReactNode {
  const own = usePopupLayer();
  const palette = usePaletteMark();
  const { container } = own;
  const parent = container != null && "current" in container ? container.current : container;
  return createPortal(
    <div
      {...props}
      {...palette}
      className={`fixed max-h-(--available-height) overflow-y-auto rounded-lg shadow-lg ${layer ?? own.layer} ${className}`}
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
  Partial<Pick<PanelPopoverProps, "align" | "returnFocusRef" | "staysPut">>;

export interface WaitingRules {
  readonly escapes: (fromOwn: boolean) => boolean;
  readonly makesRoom: boolean;
  readonly movesOn: (event: Event, box: HTMLElement) => boolean;
}

export function useWaitingPanel(
  { align, anchorRef, onOpenChange, returnFocusRef = anchorRef, staysPut = false }: WaitingPlace,
  rules: WaitingRules
) {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const close = useRef((how: PanelDismissal) => onOpenChange(false, how));
  close.current = (how) => onOpenChange(false, how);
  const putAt = useRef<DOMRect | null>(null);
  usePanelNesting(box, anchorRef, () => close.current("dialog"));
  useRoomToOpen(rules.makesRoom ? box : null, anchorRef, putAt);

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
    const own = (target: EventTarget | null) =>
      target instanceof Node &&
      [box, anchorRef.current, returnFocusRef.current].some((part) => part?.contains(target));
    let pressing = false;
    let beganInOwn: boolean | undefined;
    const stopPresses = hearPresses(
      document,
      ({ target }) => {
        pressing = true;
        beganInOwn = own(target);
      },
      () => {
        pressing = false;
      }
    );
    const hearClick = ({ detail, target }: MouseEvent) => {
      const inOwn = detail === 0 ? undefined : beganInOwn;
      beganInOwn = undefined;
      if (!(inOwn ?? own(target))) close.current("press");
    };
    const hearMove = (event: Event) => {
      if (own(event.target) || (pressing && event.type === "focusin")) return;
      if (rules.movesOn(event, box)) close.current("tab");
    };
    const hearEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event) || !rules.escapes(own(event.target)))
        return;
      event.preventDefault();
      event.stopPropagation();
      returnFocusRef.current?.focus();
      close.current("escape");
    };
    document.addEventListener("click", hearClick, true);
    document.addEventListener("focusin", hearMove, true);
    document.addEventListener("input", hearMove, true);
    window.addEventListener("keydown", hearEscape, true);
    return () => {
      stopPresses();
      document.removeEventListener("click", hearClick, true);
      document.removeEventListener("focusin", hearMove, true);
      document.removeEventListener("input", hearMove, true);
      window.removeEventListener("keydown", hearEscape, true);
    };
  }, [anchorRef, box, returnFocusRef, rules]);

  const onKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    if (event.defaultPrevented || inputMethodKey(event)) return;
    if (!leavesByTab(event, event.currentTarget)) return;
    event.preventDefault();
    returnFocusRef.current?.focus();
    onOpenChange(false, "tab");
  };
  return { box, props: { onKeyDown, ref: setBox, tabIndex: -1 } };
}
