import { Dialog as BaseDialog } from "@base-ui/react/dialog";
import {
  createContext,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { designConfig } from "../config";
import { inputMethodKey } from "../hooks/inputMethodKey";
import {
  DIALOG_SCOPE,
  type KeyBinding,
  PANEL_ATTRIBUTE,
  useKeymap,
  useKeymapScope,
} from "../shell/keymap";
import { isInnermostDialog, registerOpenDialog } from "./dialog-stack";
import {
  type OverlayFinalFocus,
  OverlayModalProvider,
  registerOverlayReturn,
  setOverlayReturnTarget,
  useOverlayFinalFocus,
} from "./overlay-layer";
import { dialogOwnsFocus, EnclosingPanel } from "./panel-nesting";
import { buttonClassName, DIALOG_BACKDROP_CLASS, DIALOG_FRAME_CLASS } from "./recipes";

const DialogContext = createContext<{
  modal: boolean;
  open: boolean;
  maskPageKeys: boolean;
  finalFocus: OverlayFinalFocus;
  popup: RefObject<HTMLDivElement | null>;
  parent: RefObject<HTMLDivElement | null> | null;
}>({
  modal: true,
  open: false,
  maskPageKeys: true,
  finalFocus: () => true,
  popup: { current: null },
  parent: null,
});

export type DialogProps<Payload = unknown> = Omit<BaseDialog.Root.Props<Payload>, "modal"> & {
  modal?: boolean;
  /** Interactive drawers own their keymap scope instead of masking it with another dialog scope. */
  maskPageKeys?: boolean;
  restoreFocusTo?: () => HTMLElement | false | null | undefined;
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
  const popup = useRef<HTMLDivElement | null>(null);
  const parent = useContext(DialogContext).popup;
  const finalFocus = useOverlayFinalFocus(open, restoreFocusTo, parent);
  useKeymapScope(open && maskPageKeys ? DIALOG_SCOPE : null);
  return (
    <DialogContext.Provider value={{ modal, open, maskPageKeys, finalFocus, popup, parent }}>
      <BaseDialog.Root
        {...props}
        open={open}
        modal={modal}
        onOpenChange={(next, details) => {
          if (details.event instanceof KeyboardEvent && inputMethodKey(details.event)) {
            details.cancel();
            details.allowPropagation();
            return;
          }
          if (!next && details.reason === "escape-key" && details.event?.defaultPrevented) {
            details.cancel();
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
  keepMounted?: boolean;
  /** False for an interactive drawer whose own page bindings must work inside the popup. */
  panelMarker?: boolean;
  backdrop?: {
    readonly tone?: "default" | "light";
    readonly className?: string;
    readonly testId?: string;
  };
};

type InitialFocusFunction = Extract<
  NonNullable<BaseDialog.Popup.Props["initialFocus"]>,
  (openType: never) => unknown
>;

/** An irreversible action starts at Cancel; explicit initial-focus targets remain supported.
 *  Guarded selection keys remain eligible inside the popup's panel marker. */
export function DialogPopup({
  children,
  className,
  irreversible = false,
  cancelRef,
  initialFocus,
  placement = "center",
  keepMounted = false,
  panelMarker = true,
  backdrop,
  ref: forwardedRef,
  ...props
}: DialogPopupProps) {
  const { modal, open, maskPageKeys, finalFocus, popup, parent } = useContext(DialogContext);
  const enclosingPanel = useContext(EnclosingPanel);
  const [element, setElement] = useState<HTMLDivElement | null>(null);
  const attach = useCallback(
    (node: HTMLDivElement | null) => {
      popup.current = node;
      setElement(node);
      if (typeof forwardedRef === "function") {
        const cleanup = forwardedRef(node);
        if (typeof cleanup === "function") {
          return () => {
            popup.current = null;
            setElement(null);
            cleanup();
          };
        }
      } else if (forwardedRef !== undefined && forwardedRef !== null) {
        forwardedRef.current = node;
      }
    },
    [forwardedRef, popup]
  );
  // Base UI places the initial focus (`initialFocus`), and the shell records the open dialog, so
  // `dialogOpen()` and a panel's Escape see it as they see every other dialog. A focus already in
  // a list of the dialog's own, portalled outside its element and opened with it, stays there.
  const target = irreversible ? (cancelRef ?? initialFocus) : initialFocus;
  const placeInitialFocus: InitialFocusFunction = (openType) => {
    const element = popup.current;
    const active = document.activeElement;
    if (element !== null && !element.contains(active) && dialogOwnsFocus(element, active))
      return false;
    if (typeof target === "function") return target(openType);
    if (target === undefined || typeof target === "boolean") return target ?? true;
    return target.current ?? null;
  };
  useLayoutEffect(() => {
    if (!open || element === null) return;
    const stopReturning = registerOverlayReturn(element, finalFocus);
    const stopCounting = registerOpenDialog(element, {
      parent: () => parent?.current ?? null,
      panel: () => enclosingPanel?.element?.() ?? null,
      returnTo: (target) => setOverlayReturnTarget(finalFocus, target),
    });
    return () => {
      stopCounting();
      stopReturning();
    };
  }, [element, enclosingPanel, finalFocus, open, parent]);
  useKeymap(
    DIALOG_SCOPE,
    open && maskPageKeys
      ? (designConfig().selectionKeys?.() ?? []).map(
          (binding): KeyBinding => ({
            ...binding,
            inEditable: true,
            fallback: true,
            when: () => {
              const selection = window.getSelection();
              return (
                isInnermostDialog(popup.current) &&
                selection !== null &&
                selection.rangeCount > 0 &&
                popup.current?.contains(selection.getRangeAt(0).commonAncestorContainer) === true &&
                binding.when?.() !== false
              );
            },
          })
        )
      : []
  );
  return (
    <BaseDialog.Portal keepMounted={keepMounted}>
      {modal && open && (
        <BaseDialog.Backdrop
          className={[
            backdrop?.tone === "light"
              ? "fixed inset-0 z-modal bg-backdrop/25"
              : DIALOG_BACKDROP_CLASS,
            backdrop?.className,
          ]
            .filter(Boolean)
            .join(" ")}
          data-testid={backdrop?.testId}
        />
      )}
      <BaseDialog.Popup
        aria-modal={modal ? "true" : undefined}
        {...props}
        {...(panelMarker ? { [PANEL_ATTRIBUTE]: "" } : {})}
        ref={attach}
        initialFocus={placeInitialFocus}
        finalFocus={finalFocus}
        className={[DIALOG_FRAME_CLASS, DIALOG_PLACEMENT_CLASS[placement], className]
          .filter(Boolean)
          .join(" ")}
      >
        <OverlayModalProvider modal={open}>{children}</OverlayModalProvider>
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
