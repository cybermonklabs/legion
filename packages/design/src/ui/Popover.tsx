import { Popover as BasePopover } from "@base-ui/react/popover";
import { createContext, type FocusEvent, useContext, useRef, useState } from "react";
import { buttonLook } from "./Button";
import { CONTROL_TARGET } from "./control-size";
import {
  focusPanelWithin,
  isInputMethodKey,
  PANEL_MARKER,
  type PortalContainer,
  type RestoreFocus,
  stopPopupKey,
  usePopupFinalFocus,
  usePopupLayer,
} from "./layers";
import { POPUP_SURFACE } from "./list-row";
import { usePaletteMark } from "./PaletteScope";

const PopoverFocus = createContext<{
  finalFocus?: BasePopover.Popup.Props["finalFocus"];
  leave?: (() => void) | undefined;
}>({});

export type PopoverChangeEventDetails = BasePopover.Root.ChangeEventDetails;
export type PopoverProps<Payload = unknown> = BasePopover.Root.Props<Payload> & {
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
  const leave = tabLeavesTo === "trigger" ? () => actions.current?.close() : undefined;
  return (
    <PopoverFocus.Provider value={{ finalFocus, leave }}>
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
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      />
    </PopoverFocus.Provider>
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
    "side" | "align" | "sideOffset" | "alignOffset" | "anchor" | "collisionAvoidance" | "sticky"
  > & {
    className?: string;
    container?: PortalContainer | null;
    keepFocus?: boolean;
    keepMounted?: boolean;
  };

export function PopoverPopup({
  className,
  container,
  keepFocus = false,
  keepMounted,
  initialFocus,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  collisionAvoidance,
  sticky,
  onKeyDown,
  ...props
}: PopoverPopupProps) {
  const placement = usePopupLayer(container);
  const { finalFocus, leave } = useContext(PopoverFocus);
  const leaveByTab = (event: FocusEvent<HTMLElement>) => {
    const { currentTarget, relatedTarget, target } = event;
    if (!target.hasAttribute("data-base-ui-focus-guard")) return;
    if (!(relatedTarget instanceof Node) || !currentTarget.contains(relatedTarget)) return;
    event.stopPropagation();
    focusPanelWithin(currentTarget);
    leave?.();
  };
  return (
    <BasePopover.Portal container={placement.container} keepMounted={keepMounted}>
      <BasePopover.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        collisionPadding={8}
        collisionAvoidance={collisionAvoidance}
        sticky={sticky}
        className={placement.layer}
        onFocusCapture={leave && leaveByTab}
      >
        <BasePopover.Popup
          {...props}
          {...PANEL_MARKER}
          {...usePaletteMark()}
          onKeyDown={(event) => {
            onKeyDown?.(event);
            stopPopupKey(event);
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
