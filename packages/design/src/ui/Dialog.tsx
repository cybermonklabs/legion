import { AlertDialog as BaseAlertDialog } from "@base-ui/react/alert-dialog";
import { Dialog as BaseDialog } from "@base-ui/react/dialog";
import { createContext, type RefObject, useCallback, useContext, useState } from "react";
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

export type DialogPlacement = "center" | "top" | "top-card" | "left" | "right" | "bottom" | "full";
const PLACEMENTS: Record<DialogPlacement, string> = {
  center:
    "max-h-dvh border left-1/2 top-1/2 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 -translate-y-1/2 rounded-lg shadow-lg",
  top: "max-h-dvh border inset-x-0 top-0 w-full shadow-2xl xl:right-auto xl:left-1/2 xl:top-20 xl:max-h-[calc(100dvh_-_var(--spacing)*24)] xl:w-[calc(100%_-_var(--spacing)*8)] xl:-translate-x-1/2 xl:rounded-lg",
  "top-card":
    "max-h-[calc(100dvh_-_var(--spacing)*24)] border left-1/2 top-20 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 rounded-lg shadow-xl",
  left: "max-h-dvh border-r inset-y-0 left-0 w-full shadow-2xl",
  right: "max-h-dvh border-l inset-y-0 right-0 w-full shadow-2xl",
  bottom: "max-h-dvh border inset-x-0 bottom-0 rounded-t-lg shadow-lg",
  full: "inset-0",
};

export type DialogWidth = "xs" | "sm" | "md" | "lg" | "2xl";
const WIDTHS: Record<DialogWidth, string> = {
  xs: "max-w-xs",
  sm: "max-w-sm",
  md: "max-w-md",
  lg: "max-w-lg",
  "2xl": "max-w-2xl",
};
const WIDE_WIDTHS: Record<DialogWidth, string> = {
  xs: "xl:max-w-xs",
  sm: "xl:max-w-sm",
  md: "xl:max-w-md",
  lg: "xl:max-w-lg",
  "2xl": "xl:max-w-2xl",
};
const SIDE_WIDTHS: Record<DialogWidth, string> = {
  xs: "max-w-[min(var(--spacing)*80,100%_-_var(--spacing)*8)]",
  sm: "md:max-w-sm",
  md: "md:max-w-md",
  lg: "md:max-w-lg",
  "2xl": "md:max-w-2xl",
};

function widthOf(placement: DialogPlacement, width: DialogWidth) {
  if (placement === "bottom" || placement === "full") return "";
  if (placement === "left" || placement === "right") return SIDE_WIDTHS[width];
  return (placement === "top" ? WIDE_WIDTHS : WIDTHS)[width];
}

export type DialogBackdrop = 40 | 50;
const BACKDROPS: Record<DialogBackdrop | "default", string> = {
  default: "bg-text/25 dark:bg-bg/50",
  40: "bg-backdrop/40",
  50: "bg-backdrop/50",
};

export type DialogPopupProps = Omit<BaseDialog.Popup.Props, "className" | "finalFocus"> & {
  backdrop?: DialogBackdrop;
  className?: string;
  container?: PortalContainer;
  keepMounted?: boolean;
  placement?: DialogPlacement;
  surface?: boolean;
  width?: DialogWidth;
};

export function DialogPopup({
  backdrop,
  className,
  container,
  keepMounted,
  placement = "center",
  surface = true,
  width = "md",
  children,
  onKeyDown,
  ref,
  ...props
}: DialogPopupProps) {
  const { modal, open, finalFocus } = useContext(DialogContext);
  const modalElement = useModalElement(modal && open);
  const popupRef = useCallback(
    (node: HTMLDivElement | null) => {
      modalElement(node);
      if (typeof ref === "function") return ref(node);
      if (ref != null) ref.current = node;
    },
    [modalElement, ref]
  );
  return (
    <BaseDialog.Portal container={container} keepMounted={keepMounted}>
      {modal && (
        <BaseDialog.Backdrop
          forceRender
          className={`fixed inset-0 ${MODAL_LAYER} ${BACKDROPS[backdrop ?? "default"]}`}
        />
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
        ref={popupRef}
        className={`fixed ${MODAL_LAYER} ${PLACEMENTS[placement]} ${widthOf(placement, width)} overflow-y-auto p-4 ${surface ? "border-border bg-surface text-text" : ""} ${className ?? ""}`}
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
