import { Popover as BasePopover } from "@base-ui/react/popover";
import { createContext, useContext, useState } from "react";
import { buttonLook } from "./Button";
import {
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

const PopoverFocus = createContext<BasePopover.Popup.Props["finalFocus"]>(undefined);

export type PopoverChangeEventDetails = BasePopover.Root.ChangeEventDetails;
export type PopoverProps<Payload = unknown> = BasePopover.Root.Props<Payload> & {
  restoreFocusTo?: RestoreFocus;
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
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  return (
    <PopoverFocus.Provider value={finalFocus}>
      <BasePopover.Root
        {...props}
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
> & { className?: string };

export function PopoverTrigger<Payload = unknown>({
  className,
  render,
  ...props
}: PopoverTriggerProps<Payload>) {
  const palette = usePaletteMark();
  return (
    <BasePopover.Trigger
      {...props}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={render ? className : `${buttonLook("secondary", false)} ${className ?? ""}`}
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
  onKeyDown,
  ...props
}: PopoverPopupProps) {
  const placement = usePopupLayer(container);
  const finalFocus = useContext(PopoverFocus);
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
        className={placement.layer}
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
