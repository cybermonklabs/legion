import { AlertDialog as BaseAlertDialog } from "@base-ui/react/alert-dialog";
import { Dialog as BaseDialog } from "@base-ui/react/dialog";
import { createContext, type RefObject, useContext, useState } from "react";
import { buttonLook } from "./Button";
import {
  type DialogBackdrop,
  type DialogLook,
  dialogBackdropLook,
  dialogLook,
  dialogTitleLook,
} from "./dialog-look";
import {
  isInputMethodKey,
  ModalPortal,
  PANEL_MARKER,
  type PortalContainer,
  type RestoreFocus,
  stopPopupKey,
  usePopupFinalFocus,
} from "./layers";
import { useModalElement } from "./modals";
import { usePaletteMark } from "./PaletteScope";
import { holdPageModal } from "./page-modal";

const DialogContext = createContext<{
  modal: boolean;
  open: boolean;
  pressOutsideStays?: boolean;
  finalFocus?: BaseDialog.Popup.Props["finalFocus"];
}>({ modal: true, open: false });

export type DialogProps<Payload = unknown> = BaseDialog.Root.Props<Payload> & {
  restoreFocusTo?: RestoreFocus;
};

export function Dialog<Payload = unknown>({
  open: controlledOpen,
  defaultOpen = false,
  disablePointerDismissal = false,
  onOpenChange,
  modal = true,
  restoreFocusTo,
  ...props
}: DialogProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  return (
    <DialogContext.Provider
      value={{
        modal: modal === true,
        open,
        finalFocus,
        pressOutsideStays: disablePointerDismissal,
      }}
    >
      <BaseDialog.Root
        {...props}
        disablePointerDismissal={disablePointerDismissal}
        modal={modal}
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
    </DialogContext.Provider>
  );
}

export type AlertDialogProps<Payload = unknown> = BaseAlertDialog.Root.Props<Payload> & {
  restoreFocusTo?: RestoreFocus;
};

export function AlertDialog<Payload = unknown>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  restoreFocusTo,
  ...props
}: AlertDialogProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  return (
    <DialogContext.Provider value={{ modal: true, open, finalFocus, pressOutsideStays: true }}>
      <BaseAlertDialog.Root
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
    </DialogContext.Provider>
  );
}

export type DialogTriggerProps<Payload = unknown> = Omit<
  BaseDialog.Trigger.Props<Payload>,
  "className"
> & { className?: string };

export function DialogTrigger<Payload = unknown>({
  className,
  render,
  ...props
}: DialogTriggerProps<Payload>) {
  const palette = usePaletteMark();
  return (
    <BaseDialog.Trigger
      {...props}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={render ? className : `${buttonLook("secondary", false)} ${className ?? ""}`}
    />
  );
}

export type AlertDialogTriggerProps<Payload = unknown> = Omit<
  BaseAlertDialog.Trigger.Props<Payload>,
  "className"
> & { className?: string };

export function AlertDialogTrigger<Payload = unknown>({
  className,
  render,
  ...props
}: AlertDialogTriggerProps<Payload>) {
  const palette = usePaletteMark();
  return (
    <BaseAlertDialog.Trigger
      {...props}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={render ? className : `${buttonLook("secondary", false)} ${className ?? ""}`}
    />
  );
}

export type DialogPopupProps = Omit<BaseDialog.Popup.Props, "className" | "finalFocus"> &
  DialogLook & {
    backdrop?: DialogBackdrop;
    className?: string;
    container?: PortalContainer;
    keepMounted?: boolean;
  };

export function DialogPopup({
  backdrop,
  className,
  container,
  keepMounted,
  padded,
  placement,
  width,
  children,
  onKeyDown,
  ref,
  ...props
}: DialogPopupProps) {
  const { modal, open, finalFocus, pressOutsideStays } = useContext(DialogContext);
  const popupRef = useModalElement(modal && open, ref, holdPageModal);
  const palette = usePaletteMark();
  return (
    <BaseDialog.Portal container={container} keepMounted={keepMounted}>
      {modal && (
        <BaseDialog.Backdrop
          {...palette}
          className={dialogBackdropLook(backdrop)}
          forceRender
          onMouseDown={pressOutsideStays ? (event) => event.preventDefault() : undefined}
        />
      )}
      <BaseDialog.Popup
        {...props}
        {...palette}
        {...PANEL_MARKER}
        aria-modal={modal || undefined}
        finalFocus={finalFocus}
        onKeyDown={(event) => {
          onKeyDown?.(event);
          if (!modal) stopPopupKey(event);
        }}
        ref={popupRef}
        className={`${dialogLook({ padded, placement, width })} ${className ?? ""}`}
      >
        <ModalPortal.Provider value={{ container }}>{children}</ModalPortal.Provider>
      </BaseDialog.Popup>
    </BaseDialog.Portal>
  );
}

export type AlertDialogPopupProps = Omit<DialogPopupProps, "initialFocus"> & {
  cancelRef: RefObject<HTMLElement | null>;
};

export function AlertDialogPopup({ cancelRef, ...props }: AlertDialogPopupProps) {
  return <DialogPopup {...props} initialFocus={cancelRef} />;
}

export type DialogTitleProps = Omit<BaseDialog.Title.Props, "className"> & { className?: string };
export function DialogTitle({ className, ...props }: DialogTitleProps) {
  return <BaseDialog.Title {...props} className={`${dialogTitleLook} ${className ?? ""}`} />;
}

export type DialogDescriptionProps = Omit<BaseDialog.Description.Props, "className"> & {
  className?: string;
};
export function DialogDescription({ className, ...props }: DialogDescriptionProps) {
  return (
    <BaseDialog.Description
      {...props}
      {...usePaletteMark()}
      className={`text-sm text-text-muted ${className ?? ""}`}
    />
  );
}

export type DialogCloseProps = Omit<BaseDialog.Close.Props, "className"> & { className?: string };
export function DialogClose({ className, render, ...props }: DialogCloseProps) {
  const palette = usePaletteMark();
  return (
    <BaseDialog.Close
      {...props}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={render ? className : `${buttonLook("secondary", false)} ${className ?? ""}`}
    />
  );
}
