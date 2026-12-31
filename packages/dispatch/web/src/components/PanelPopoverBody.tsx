import {
  Popover,
  PopoverPopup,
  type PopoverPopupProps,
  type PopoverProps,
} from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";

import { appKeymap } from "../features/shell/keymap";
import { dialogOpenWithin } from "../features/shell/useDialog";
import { firstFocusableIn } from "./focus-place";
import { EnclosingPanel, usePanelNesting } from "./panel-nesting";
import { useRoomToOpen } from "./panel-room";

const COLLISION = { align: "shift", fallbackAxisSide: "none", side: "flip" } as const;

export interface PanelPopoverProps
  extends Pick<PopoverPopupProps, "id" | "side" | "sideOffset">,
    Pick<PopoverProps, "tabLeavesTo"> {
  readonly align?: "left" | "right";
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  readonly children: ReactNode;
  readonly className: string;
  readonly "data-testid"?: string;
  readonly escapeAnywhere?: boolean;
  readonly focusOnOpen?: boolean;
  readonly label: string | undefined;
  readonly makesRoom?: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly returnFocusRef?: RefObject<HTMLElement | null>;
}

export function PanelPopoverBody({
  align = "left",
  anchorRef,
  children,
  className,
  escapeAnywhere = false,
  focusOnOpen = true,
  label,
  makesRoom = true,
  onOpenChange,
  open,
  returnFocusRef,
  tabLeavesTo = "trigger",
  ...placed
}: PanelPopoverProps): ReactNode {
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const { hold, inner } = usePanelNesting(popup, anchorRef, () => onOpenChange(false));
  useRoomToOpen(makesRoom ? popup : null, anchorRef);
  const takesFocus = useRef(focusOnOpen);
  takesFocus.current = focusOnOpen;
  useLayoutEffect(() => {
    if (popup === null || !takesFocus.current || popup.contains(document.activeElement)) return;
    const first = firstFocusableIn(popup, () => true) ?? popup;
    const chosen = first
      .closest("[role='radiogroup']")
      ?.querySelector<HTMLElement>("[role='radio'][aria-checked='true']");
    (chosen ?? first).focus({ preventScroll: true });
  }, [popup]);
  const change: PopoverProps["onOpenChange"] = (next, details) => {
    const { event, reason } = details;
    const onAnchor = event.target instanceof Node && anchorRef.current?.contains(event.target);
    const onReturn =
      event.target instanceof Node && returnFocusRef?.current?.contains(event.target) === true;
    const pressedIn =
      onAnchor || onReturn || !(event.target instanceof Element)
        ? popup
        : (event.target.closest("[data-anchored-panel]") ?? (escapeAnywhere ? popup : null));
    const escaped = reason === "escape-key";
    if (escaped && (pressedIn === null || dialogOpenWithin([pressedIn, ...inner]))) {
      details.cancel();
      details.allowPropagation();
      return;
    }
    const repeated = event instanceof KeyboardEvent && event.repeat;
    if (
      (escaped && repeated) ||
      reason === "focus-out" ||
      (reason === "outside-press" && onAnchor)
    ) {
      details.cancel();
      return;
    }
    if (escaped && event instanceof KeyboardEvent) appKeymap.suppressRepeatsFor(event);
    if (popup?.contains(document.activeElement) || (escaped && escapeAnywhere))
      (returnFocusRef?.current ?? anchorRef.current)?.focus();
    onOpenChange(next);
  };
  return (
    <Popover
      onOpenChange={change}
      open={open}
      restoreFocusTo={() => false}
      tabLeavesTo={tabLeavesTo}
    >
      {open ? (
        <PopoverPopup
          {...placed}
          align={align === "right" ? "end" : "start"}
          anchor={anchorRef}
          aria-label={label}
          className={className}
          collisionAvoidance={COLLISION}
          keepFocus
          lettersReachPage
          ref={setPopup}
          staysInWindow
        >
          <EnclosingPanel.Provider value={hold}>{children}</EnclosingPanel.Provider>
        </PopoverPopup>
      ) : null}
    </Popover>
  );
}
