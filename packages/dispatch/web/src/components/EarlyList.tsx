import { type ReactNode, useEffect, useLayoutEffect, useRef } from "react";

import { PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { firstFocusableIn } from "./focus-place";
import type { PanelPopoverProps } from "./PanelPopoverBody";
import { loadPanelParts } from "./panel-parts-store";
import { useWaitingPanel, WaitingBox, type WaitingPlace } from "./waiting-box";

export type EarlyListProps = WaitingPlace &
  Pick<
    PanelPopoverProps,
    "children" | "className" | "dialog" | "focusOnOpen" | "id" | "label" | "onScroll"
  > & { readonly "data-testid"?: never };

export function EarlyList({
  children,
  className,
  dialog = true,
  focusOnOpen = true,
  id,
  label,
  onScroll,
  ...place
}: EarlyListProps): ReactNode {
  const { box, props } = useWaitingPanel(place, { loading: false });
  const { anchorRef, returnFocusRef = anchorRef } = place;
  useEffect(() => {
    loadPanelParts().catch(() => {});
  }, []);
  const takesFocus = useRef(focusOnOpen);
  useLayoutEffect(() => {
    if (box === null || !takesFocus.current || box.contains(document.activeElement)) return;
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
      className={className}
      id={id}
      onScroll={onScroll}
      role={dialog ? "dialog" : undefined}
    >
      {children}
    </WaitingBox>
  );
}
