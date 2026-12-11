import { Dialog as BaseDialog } from "@base-ui/react/dialog";
import { createContext, type RefObject, useContext, useState } from "react";
import { DIALOG_SCOPE, PANEL_ATTRIBUTE, useKeymapScope } from "../shell/keymap";
import {
  type OverlayFinalFocus,
  OverlayModalProvider,
  useOverlayFinalFocus,
} from "./overlay-layer";
import { buttonClassName, DIALOG_BACKDROP_CLASS, DIALOG_FRAME_CLASS } from "./recipes";

const DialogContext = createContext<{
  modal: boolean;
  finalFocus: OverlayFinalFocus;
}>({ modal: true, finalFocus: () => true });

export type DialogProps<Payload = unknown> = Omit<BaseDialog.Root.Props<Payload>, "modal"> & {
  modal?: boolean;
  /** Interactive drawers own their keymap scope instead of masking it with another dialog scope. */
  maskPageKeys?: boolean;
  restoreFocusTo?: () => HTMLElement | null | undefined;
};

/** The shell masks page bindings; Base UI alone owns Escape and the focus trap. */
export function Dialog<Payload = unknown>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  modal = true,
  maskPageKeys = true,
  restoreFocusTo,
  ...props
}: DialogProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = useOverlayFinalFocus(open, restoreFocusTo);
  useKeymapScope(open && maskPageKeys ? DIALOG_SCOPE : null);
  return (
    <DialogContext.Provider value={{ modal, finalFocus }}>
      <BaseDialog.Root
        {...props}
        open={open}
        modal={modal}
        onOpenChange={(next, details) => {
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
      render={render}
      className={render ? className : buttonClassName({ className })}
    />
  );
}

/** Where the popup stands: centred, or a sheet against the left, right or bottom edge. */
export type DialogPlacement = "center" | "left" | "right" | "bottom";

const DIALOG_PLACEMENT_CLASS: Record<DialogPlacement, string> = {
  center: "fixed left-1/2 top-1/2 z-modal -translate-x-1/2 -translate-y-1/2",
  left: "fixed inset-y-0 left-0 z-modal h-dvh rounded-none",
  right: "fixed inset-y-0 right-0 z-modal h-dvh rounded-none",
  bottom: "fixed inset-x-0 bottom-0 z-modal rounded-b-none",
};

export type DialogPopupProps = Omit<BaseDialog.Popup.Props, "className" | "finalFocus"> & {
  className?: string;
  irreversible?: boolean;
  cancelRef?: RefObject<HTMLElement | null>;
  placement?: DialogPlacement;
  /** False for an interactive drawer whose own page bindings must work inside the popup. */
  panelMarker?: boolean;
};

/** An irreversible action starts at Cancel; explicit initial-focus targets remain supported. */
export function DialogPopup({
  children,
  className,
  irreversible = false,
  cancelRef,
  initialFocus,
  placement = "center",
  panelMarker = true,
  ...props
}: DialogPopupProps) {
  const { modal, finalFocus } = useContext(DialogContext);
  return (
    <BaseDialog.Portal>
      {modal && <BaseDialog.Backdrop className={DIALOG_BACKDROP_CLASS} />}
      <BaseDialog.Popup
        aria-modal={modal ? "true" : undefined}
        {...props}
        {...(panelMarker ? { [PANEL_ATTRIBUTE]: "" } : {})}
        initialFocus={irreversible ? (cancelRef ?? initialFocus) : initialFocus}
        finalFocus={finalFocus}
        className={[DIALOG_FRAME_CLASS, DIALOG_PLACEMENT_CLASS[placement], className]
          .filter(Boolean)
          .join(" ")}
      >
        <OverlayModalProvider>{children}</OverlayModalProvider>
      </BaseDialog.Popup>
    </BaseDialog.Portal>
  );
}

export type DialogTitleProps = Omit<BaseDialog.Title.Props, "className"> & { className?: string };
export function DialogTitle({ className, ...props }: DialogTitleProps) {
  return (
    <BaseDialog.Title
      {...props}
      className={["type-title font-semibold", className].filter(Boolean).join(" ")}
    />
  );
}

export type DialogDescriptionProps = Omit<BaseDialog.Description.Props, "className"> & {
  className?: string;
};
export function DialogDescription({ className, ...props }: DialogDescriptionProps) {
  return (
    <BaseDialog.Description
      {...props}
      className={["type-body text-text-muted", className].filter(Boolean).join(" ")}
    />
  );
}

export type DialogCloseProps = Omit<BaseDialog.Close.Props, "className"> & { className?: string };
export function DialogClose({ className, render, ...props }: DialogCloseProps) {
  return (
    <BaseDialog.Close
      {...props}
      render={render}
      className={render ? className : buttonClassName({ className })}
    />
  );
}
