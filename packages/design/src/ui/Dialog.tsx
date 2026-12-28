import { AlertDialog as BaseAlertDialog } from "@base-ui/react/alert-dialog";
import { Dialog as BaseDialog } from "@base-ui/react/dialog";
import { createContext, type RefObject, useContext, useState } from "react";
import { buttonLook } from "./Button";
import {
  isInputMethodKey,
  MODAL_LAYER,
  ModalPortal,
  PANEL_MARKER,
  type PortalContainer,
  type RestoreFocus,
  stopPopupKey,
  usePopupFinalFocus,
} from "./layers";

const DialogContext = createContext<{
  modal: boolean;
  finalFocus?: BaseDialog.Popup.Props["finalFocus"];
}>({ modal: true });

export type DialogProps<Payload = unknown> = BaseDialog.Root.Props<Payload> & {
  restoreFocusTo?: RestoreFocus;
};

export function Dialog<Payload = unknown>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  modal = true,
  restoreFocusTo,
  ...props
}: DialogProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  return (
    <DialogContext.Provider value={{ modal: modal === true, finalFocus }}>
      <BaseDialog.Root
        {...props}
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
    <DialogContext.Provider value={{ modal: true, finalFocus }}>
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
  return (
    <BaseDialog.Trigger
      {...props}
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
  return (
    <BaseAlertDialog.Trigger
      {...props}
      data-design-focus=""
      render={render}
      className={render ? className : `${buttonLook("secondary", false)} ${className ?? ""}`}
    />
  );
}

export type DialogPlacement = "center" | "left" | "right" | "bottom";
const PLACEMENTS: Record<DialogPlacement, { position: string; panel: string }> = {
  center: {
    position: "left-1/2 top-1/2 -translate-x-1/2 -translate-y-1/2",
    panel: "w-[calc(100%_-_var(--spacing)*8)] max-w-md",
  },
  left: { position: "inset-y-0 left-0", panel: "w-full max-w-md rounded-none" },
  right: { position: "inset-y-0 right-0", panel: "w-full max-w-md rounded-none" },
  bottom: { position: "inset-x-0 bottom-0", panel: "rounded-b-none" },
};

export type DialogPopupProps = Omit<BaseDialog.Popup.Props, "className" | "finalFocus"> & {
  className?: string;
  container?: PortalContainer;
  keepMounted?: boolean;
  placement?: DialogPlacement;
  /** Replaces the default backdrop colors. */
  backdropClassName?: string;
  /** Use "none" when the caller supplies the popup's surface and width. */
  surface?: "panel" | "none";
};

export function DialogPopup({
  className,
  container,
  keepMounted,
  placement = "center",
  backdropClassName = "bg-text/25 dark:bg-bg/50",
  surface = "panel",
  children,
  onKeyDown,
  ...props
}: DialogPopupProps) {
  const { modal, finalFocus } = useContext(DialogContext);
  const { position, panel } = PLACEMENTS[placement];
  const surfaceClasses =
    surface === "panel"
      ? `${panel} rounded-lg border border-border bg-surface p-4 text-text shadow-lg`
      : "";
  return (
    <BaseDialog.Portal container={container} keepMounted={keepMounted}>
      {modal && (
        <BaseDialog.Backdrop className={`fixed inset-0 ${MODAL_LAYER} ${backdropClassName}`} />
      )}
      <BaseDialog.Popup
        {...props}
        {...PANEL_MARKER}
        aria-modal={modal || undefined}
        finalFocus={finalFocus}
        onKeyDown={(event) => {
          onKeyDown?.(event);
          stopPopupKey(event);
        }}
        className={`fixed ${MODAL_LAYER} ${position} max-h-dvh overflow-y-auto ${surfaceClasses} ${className ?? ""}`}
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
  return <BaseDialog.Title {...props} className={`text-xl font-semibold ${className ?? ""}`} />;
}

export type DialogDescriptionProps = Omit<BaseDialog.Description.Props, "className"> & {
  className?: string;
};
export function DialogDescription({ className, ...props }: DialogDescriptionProps) {
  return (
    <BaseDialog.Description {...props} className={`text-sm text-text-muted ${className ?? ""}`} />
  );
}

export type DialogCloseProps = Omit<BaseDialog.Close.Props, "className"> & { className?: string };
export function DialogClose({ className, render, ...props }: DialogCloseProps) {
  return (
    <BaseDialog.Close
      {...props}
      data-design-focus=""
      render={render}
      className={render ? className : `${buttonLook("secondary", false)} ${className ?? ""}`}
    />
  );
}
