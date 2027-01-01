import { Popover as BasePopover } from "@base-ui/react/popover";
import { createContext, type FocusEvent, useContext, useRef, useState } from "react";
import { buttonLook } from "./Button";
import { CONTROL_TARGET } from "./control-size";
import {
  goOnPastStuckGuard,
  isInputMethodKey,
  isOwnFocusGuard,
  PANEL_MARKER,
  type PortalContainer,
  panelWithin,
  type RestoreFocus,
  stopPopupKey,
  usePopupFinalFocus,
  usePopupLayer,
} from "./layers";
import { POPUP_SURFACE } from "./list-row";
import { usePaletteMark } from "./PaletteScope";
import { useAnchorWatch, useFocusShown } from "./popup-rules";

const PopoverState = createContext<{
  close: (why?: "anchor gone") => void;
  finalFocus?: BasePopover.Popup.Props["finalFocus"];
  open: boolean;
  tabLeavesTo: "next" | "trigger";
}>({ close: () => {}, open: false, tabLeavesTo: "next" });

export type PopoverChangeEventDetails = BasePopover.Root.ChangeEventDetails & {
  readonly anchorGone: boolean;
};
export type PopoverProps<Payload = unknown> = Omit<
  BasePopover.Root.Props<Payload>,
  "onOpenChange"
> & {
  onOpenChange?: (open: boolean, details: PopoverChangeEventDetails) => void;
  restoreFocusTo?: RestoreFocus;
  tabLeavesTo?: "next" | "trigger";
};

export function Popover<Payload = unknown>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  restoreFocusTo,
  tabLeavesTo = "next",
  actionsRef,
  ...props
}: PopoverProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  const ownActions = useRef<BasePopover.Root.Actions | null>(null);
  const actions = actionsRef ?? ownActions;
  const anchorGone = useRef(false);
  const close = (why?: "anchor gone") => {
    anchorGone.current = why !== undefined;
    actions.current?.close();
    anchorGone.current = false;
  };
  return (
    <PopoverState.Provider value={{ close, finalFocus, open, tabLeavesTo }}>
      <BasePopover.Root
        {...props}
        actionsRef={actions}
        open={open}
        onOpenChange={(next, details) => {
          if (details.event instanceof KeyboardEvent && isInputMethodKey(details.event)) {
            details.cancel();
            details.allowPropagation();
            return;
          }
          onOpenChange?.(next, Object.assign(details, { anchorGone: anchorGone.current }));
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      />
    </PopoverState.Provider>
  );
}

export type PopoverTriggerProps<Payload = unknown> = Omit<
  BasePopover.Trigger.Props<Payload>,
  "className"
> & { className?: string; shape?: "button" | "pill" };

const PILL_LOOK = `${CONTROL_TARGET} inline-flex h-9 max-w-full min-w-0 cursor-pointer select-none items-center gap-2 rounded-full border border-border bg-surface px-2 text-xs whitespace-nowrap text-text hover:bg-surface-hover data-[popup-open]:border-accent data-[popup-open]:bg-accent/10 md:h-8 md:px-3 md:text-sm`;

export function PopoverTrigger<Payload = unknown>({
  className,
  render,
  shape = "button",
  ...props
}: PopoverTriggerProps<Payload>) {
  const palette = usePaletteMark();
  return (
    <BasePopover.Trigger
      {...props}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={
        render
          ? className
          : `${shape === "pill" ? PILL_LOOK : buttonLook("secondary", false)} ${className ?? ""}`
      }
    />
  );
}

export type PopoverPopupProps = Omit<BasePopover.Popup.Props, "className" | "finalFocus"> &
  Pick<
    BasePopover.Positioner.Props,
    "side" | "align" | "sideOffset" | "alignOffset" | "anchor" | "collisionAvoidance"
  > & {
    className?: string;
    container?: PortalContainer | null;
    keepFocus?: boolean;
    lettersReachPage?: boolean;
    staysInWindow?: boolean;
  };

export function PopoverPopup({
  className,
  container,
  keepFocus = false,
  lettersReachPage = false,
  initialFocus,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  collisionAvoidance,
  staysInWindow = false,
  onKeyDown,
  ...props
}: PopoverPopupProps) {
  const placement = usePopupLayer(container);
  const { close, finalFocus, open, tabLeavesTo } = useContext(PopoverState);
  const [positioner, setPositioner] = useState<HTMLDivElement | null>(null);
  const button = useAnchorWatch(positioner, open, anchor, () => close("anchor gone"));
  useFocusShown(positioner);
  const leaveByTab = (event: FocusEvent<HTMLElement>) => {
    const { currentTarget, relatedTarget } = event;
    if (!isOwnFocusGuard(event)) return;
    if (!(relatedTarget instanceof Node) || !currentTarget.contains(relatedTarget)) return;
    event.stopPropagation();
    panelWithin(currentTarget)?.focus({ preventScroll: true });
    close();
  };
  const palette = usePaletteMark();
  if (button.waits) return null;
  return (
    <BasePopover.Portal container={placement.container}>
      <BasePopover.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        collisionPadding={8}
        collisionAvoidance={collisionAvoidance}
        positionMethod={staysInWindow ? "fixed" : "absolute"}
        ref={setPositioner}
        sticky={staysInWindow && button.out}
        className={placement.layer}
        onFocus={goOnPastStuckGuard}
        onFocusCapture={tabLeavesTo === "trigger" ? leaveByTab : undefined}
      >
        <BasePopover.Popup
          {...props}
          {...PANEL_MARKER}
          {...palette}
          onKeyDown={(event) => {
            onKeyDown?.(event);
            if (!lettersReachPage) stopPopupKey(event);
          }}
          initialFocus={keepFocus ? false : initialFocus}
          finalFocus={finalFocus}
          className={`${POPUP_SURFACE} ${placement.layer} max-h-(--available-height) overflow-y-auto ${className ?? ""}`}
        />
      </BasePopover.Positioner>
    </BasePopover.Portal>
  );
}

export type PopoverCloseProps = Omit<BasePopover.Close.Props, "className"> & { className?: string };
export function PopoverClose({ className, render, ...props }: PopoverCloseProps) {
  const palette = usePaletteMark();
  return (
    <BasePopover.Close
      {...props}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={render ? className : `${buttonLook("ghost", false)} ${className ?? ""}`}
    />
  );
}
