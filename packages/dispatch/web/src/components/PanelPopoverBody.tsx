import {
  Popover,
  PopoverPopup,
  type PopoverPopupProps,
  type PopoverProps,
} from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useMemo, useRef, useState } from "react";

import { appKeymap } from "../hooks/keymap";
import { dialogOpenWithin } from "../hooks/useDialog";
import { firstFocusableIn, focusPanelOnPress } from "./focus-place";
import { EnclosingPanel, usePanelNesting } from "./panel-nesting";
import { useRoomToOpen } from "./panel-room";

const COLLISION = { align: "shift", fallbackAxisSide: "none", side: "flip" } as const;

export type PanelDismissal = "dialog" | "escape" | "gone" | "press" | "tab";

export interface PanelPopoverProps
  extends Pick<PopoverPopupProps, "id" | "onScroll" | "side" | "sideOffset">,
    Pick<PopoverProps, "tabLeavesTo"> {
  readonly align?: "left" | "right";
  readonly anchorRef: RefObject<HTMLElement | null>;
  readonly children: ReactNode;
  readonly className: string;
  readonly "data-testid"?: string;
  readonly dialog?: boolean;
  readonly escapeAnywhere?: boolean;
  readonly focusOnOpen?: boolean;
  readonly giveBack?: () => void;
  readonly heldFocus?: RefObject<boolean>;
  readonly label: string | undefined;
  readonly makesRoom?: boolean;
  readonly onOpenChange: (open: boolean, how: PanelDismissal) => void;
  readonly open: boolean;
  readonly returnFocusRef?: RefObject<HTMLElement | null>;
  readonly staysPut?: boolean;
}

export function PanelPopoverBody({
  align = "left",
  anchorRef,
  children,
  className,
  dialog = true,
  escapeAnywhere = false,
  focusOnOpen = true,
  giveBack,
  heldFocus,
  label,
  makesRoom = true,
  onOpenChange,
  open,
  returnFocusRef = anchorRef,
  staysPut = false,
  tabLeavesTo = "trigger",
  ...placed
}: PanelPopoverProps): ReactNode {
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const { hold, inner } = usePanelNesting(popup, anchorRef, () => onOpenChange(false, "dialog"));
  const putAt = useRef<DOMRect | null>(null);
  const place = useMemo(() => {
    const kept = {
      get contextElement() {
        return anchorRef.current ?? undefined;
      },
      getBoundingClientRect: () => {
        putAt.current ??= anchorRef.current?.getBoundingClientRect() ?? new DOMRect();
        return putAt.current;
      },
    };
    return () => (anchorRef.current === null ? null : kept);
  }, [anchorRef]);
  useLayoutEffect(() => {
    if (popup === null || !staysPut) return;
    const letGo = ({ target }: Event) => {
      if (target instanceof Node && [popup, ...inner].some((panel) => panel.contains(target)))
        return;
      putAt.current = null;
    };
    window.addEventListener("scroll", letGo, true);
    window.addEventListener("resize", letGo, true);
    return () => {
      window.removeEventListener("scroll", letGo, true);
      window.removeEventListener("resize", letGo, true);
      putAt.current = null;
    };
  }, [inner, popup, staysPut]);
  useRoomToOpen(makesRoom ? popup : null, anchorRef, putAt);
  const takesFocus = useRef(focusOnOpen);
  takesFocus.current = focusOnOpen;
  useLayoutEffect(() => {
    if (popup === null || popup.contains(document.activeElement)) return;
    if (!takesFocus.current && heldFocus?.current !== true) return;
    const first = firstFocusableIn(popup, () => true) ?? popup;
    const chosen = first
      .closest("[role='radiogroup']")
      ?.querySelector<HTMLElement>("[role='radio'][aria-checked='true']");
    (chosen ?? first).focus({ preventScroll: true });
  }, [heldFocus, popup]);
  const change: PopoverProps["onOpenChange"] = (next, details) => {
    const { anchorGone, event, reason } = details;
    const { target } = event;
    const holds = (box: RefObject<HTMLElement | null>) =>
      target instanceof Node && box.current?.contains(target) === true;
    const onAnchor = holds(anchorRef);
    const pressedIn =
      onAnchor || holds(returnFocusRef) || !(target instanceof Element)
        ? popup
        : (target.closest("[data-anchored-panel]") ?? (escapeAnywhere ? popup : null));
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
    if (popup?.contains(document.activeElement) || (escaped && escapeAnywhere)) {
      if (giveBack === undefined) returnFocusRef.current?.focus();
      else giveBack();
    }
    onOpenChange(
      next,
      escaped ? "escape" : reason === "outside-press" ? "press" : anchorGone ? "gone" : "tab"
    );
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
          {...(dialog ? undefined : { role: undefined })}
          align={align === "right" ? "end" : "start"}
          anchor={staysPut ? place : anchorRef}
          aria-label={label}
          className={className}
          collisionAvoidance={COLLISION}
          keepFocus
          lettersReachPage
          onPointerDown={({ target }) => focusPanelOnPress(popup, target)}
          ref={setPopup}
          staysInWindow
        >
          <EnclosingPanel.Provider value={hold}>{children}</EnclosingPanel.Provider>
        </PopoverPopup>
      ) : null}
    </Popover>
  );
}
