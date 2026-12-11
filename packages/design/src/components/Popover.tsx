import { Popover as BasePopover } from "@base-ui/react/popover";
import { createContext, useContext, useState } from "react";
import { PANEL_ATTRIBUTE } from "../shell/keymap";
import { type OverlayFinalFocus, useOverlayFinalFocus, usePopupLayerClass } from "./overlay-layer";
import { buttonClassName, POPUP_SURFACE_CLASS } from "./recipes";

const PopoverFocusContext = createContext<OverlayFinalFocus>(() => true);

export type PopoverProps<Payload = unknown> = BasePopover.Root.Props<Payload> & {
  restoreFocusTo?: () => HTMLElement | null | undefined;
};

export function Popover<Payload = unknown>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  restoreFocusTo,
  ...props
}: PopoverProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = useOverlayFinalFocus(open, restoreFocusTo);
  return (
    <PopoverFocusContext.Provider value={finalFocus}>
      <BasePopover.Root
        {...props}
        open={open}
        onOpenChange={(next, details) => {
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      />
    </PopoverFocusContext.Provider>
  );
}

export type PopoverTriggerProps<Payload = unknown> = Omit<
  BasePopover.Trigger.Props<Payload>,
  "className"
> & { className?: string };
export function PopoverTrigger<Payload = unknown>({
  className,
  render,
  ...props
}: PopoverTriggerProps<Payload>) {
  return (
    <BasePopover.Trigger
      {...props}
      render={render}
      className={render ? className : buttonClassName({ className })}
    />
  );
}

export type PopoverPopupProps = Omit<BasePopover.Popup.Props, "className" | "finalFocus"> &
  Pick<BasePopover.Positioner.Props, "side" | "align" | "sideOffset" | "alignOffset" | "anchor"> & {
    className?: string;
    keepFocus?: boolean;
  };

/** Define-style popovers opt out of initial focus without adding another focus manager. */
export function PopoverPopup({
  className,
  keepFocus = false,
  initialFocus,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  ...props
}: PopoverPopupProps) {
  const layer = usePopupLayerClass();
  const finalFocus = useContext(PopoverFocusContext);
  return (
    <BasePopover.Portal>
      <BasePopover.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        className={layer}
      >
        <BasePopover.Popup
          {...props}
          {...{ [PANEL_ATTRIBUTE]: "" }}
          initialFocus={keepFocus ? false : initialFocus}
          finalFocus={finalFocus}
          className={[POPUP_SURFACE_CLASS, layer, className].filter(Boolean).join(" ")}
        />
      </BasePopover.Positioner>
    </BasePopover.Portal>
  );
}

export type PopoverCloseProps = Omit<BasePopover.Close.Props, "className"> & { className?: string };
export function PopoverClose({ className, render, ...props }: PopoverCloseProps) {
  return (
    <BasePopover.Close
      {...props}
      render={render}
      className={render ? className : buttonClassName({ className })}
    />
  );
}
