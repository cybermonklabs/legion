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
import { useModalElement } from "./modals";

const DialogContext = createContext<{
  modal: boolean;
  open: boolean;
  finalFocus?: BaseDialog.Popup.Props["finalFocus"];
}>({ modal: true, open: false });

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
    <DialogContext.Provider value={{ modal: modal === true, open, finalFocus }}>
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
    <DialogContext.Provider value={{ modal: true, open, finalFocus }}>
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
const PLACEMENTS: Record<DialogPlacement, string> = {
  center:
    "left-1/2 top-1/2 w-[calc(100%_-_var(--spacing)*8)] max-w-md -translate-x-1/2 -translate-y-1/2",
  left: "inset-y-0 left-0 w-full max-w-md rounded-none",
  right: "inset-y-0 right-0 w-full max-w-md rounded-none",
  bottom: "inset-x-0 bottom-0 rounded-b-none",
};

export type DialogPopupProps = Omit<BaseDialog.Popup.Props, "className" | "finalFocus"> & {
  className?: string;
  container?: PortalContainer;
  keepMounted?: boolean;
  placement?: DialogPlacement;
};

export function DialogPopup({
  className,
  container,
  keepMounted,
  placement = "center",
  children,
  onKeyDown,
  ref,
  ...props
}: DialogPopupProps) {
  const { modal, open, finalFocus } = useContext(DialogContext);
  const modalElement = useModalElement(modal && open);
  return (
    <BaseDialog.Portal container={container} keepMounted={keepMounted}>
      {modal && (
        <BaseDialog.Backdrop className={`fixed inset-0 ${MODAL_LAYER} bg-text/25 dark:bg-bg/50`} />
      )}
      <BaseDialog.Popup
        {...props}
        {...PANEL_MARKER}
        aria-modal={modal || undefined}
        finalFocus={finalFocus}
        onKeyDown={(event) => {
          onKeyDown?.(event);
          if (!modal) stopPopupKey(event);
        }}
        ref={(node) => {
          modalElement(node);
          if (typeof ref === "function") return ref(node);
          if (ref != null) ref.current = node;
        }}
        className={`fixed ${MODAL_LAYER} ${PLACEMENTS[placement]} max-h-dvh overflow-y-auto rounded-lg border border-border bg-surface p-4 text-text shadow-lg ${className ?? ""}`}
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
