import { type ReactNode, useEffect, useLayoutEffect, useRef } from "react";

import { PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { card } from "../theme/shell-classes";
import { firstFocusableIn } from "./focus-place";
import type { PanelPopoverProps } from "./PanelPopoverBody";
import { loadPanelParts } from "./panel-parts-store";
import { useWaitingPanel, WaitingBox, type WaitingPlace, type WaitingRules } from "./waiting-box";

const RULES: WaitingRules = {
  escapes: (fromOwn) => fromOwn,
  makesRoom: true,
  movesOn: (event, box) =>
    event instanceof FocusEvent &&
    event.relatedTarget instanceof Node &&
    box.contains(event.relatedTarget),
};

export function WaitingList({
  children,
  className,
  dialog = true,
  focusOnOpen = true,
  id,
  label,
  onScroll,
  ...place
}: WaitingPlace &
  Pick<
    PanelPopoverProps,
    "children" | "className" | "dialog" | "focusOnOpen" | "id" | "label" | "onScroll"
  >): ReactNode {
  const { box, props } = useWaitingPanel(place, RULES);
  const { anchorRef, returnFocusRef = anchorRef } = place;
  useEffect(() => {
    loadPanelParts().catch(() => {});
  }, []);
  const takesFocus = useRef(focusOnOpen);
  useLayoutEffect(() => {
    if (box !== null && takesFocus.current)
      firstFocusableIn(box, () => true)?.focus({ preventScroll: true });
  }, [box]);
  useLayoutEffect(() => {
    const goIn = (event: KeyboardEvent) => {
      if (event.key !== "Tab" || event.shiftKey || box === null) return;
      if (document.activeElement !== returnFocusRef.current) return;
      event.preventDefault();
      firstFocusableIn(box, () => true)?.focus();
    };
    window.addEventListener("keydown", goIn, true);
    return () => window.removeEventListener("keydown", goIn, true);
  }, [box, returnFocusRef]);
  return (
    <WaitingBox
      {...props}
      {...{ [PANEL_ATTRIBUTE]: "" }}
      aria-label={label}
      className={`max-w-[calc(100vw-1rem)] border p-1 text-sm text-text ${card} ${className}`}
      id={id}
      onScroll={onScroll}
      role={dialog ? "dialog" : undefined}
    >
      {children}
    </WaitingBox>
  );
}
