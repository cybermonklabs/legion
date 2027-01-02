import { dialogTitleLook, EarlyDialogPopup, type EarlyDialogPopupProps } from "@legion/design/ui";
import {
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useState,
} from "react";

import { loadPanelParts, usePanelParts } from "../../components/panel-parts-store";
import { usePackageDialog } from "../../hooks/useDialog";

export interface AppDialogProps
  extends Pick<
    EarlyDialogPopupProps,
    | "backdrop"
    | "children"
    | "className"
    | "onChangeCapture"
    | "onClick"
    | "onClickCapture"
    | "onFocus"
    | "onKeyDownCapture"
    | "padded"
    | "placement"
    | "render"
    | "width"
  > {
  readonly "data-testid"?: string;
  readonly initialFocusRef?: RefObject<HTMLElement | null>;
  readonly keepMounted?: boolean;
  readonly label: string;
  readonly onClose: () => void;
  readonly open?: boolean;
  readonly popupRef?: (popup: HTMLElement | null) => void;
  readonly pressOutside?: "closes" | "stays";
  readonly restoreFocusTo?: () => HTMLElement | null | undefined;
}

export function AppDialog({
  initialFocusRef,
  keepMounted,
  label,
  onClose,
  open = true,
  popupRef,
  pressOutside = "closes",
  restoreFocusTo,
  ...popup
}: AppDialogProps): ReactNode {
  const parts = usePanelParts();
  const [openedWith] = useState(parts);
  useEffect(() => {
    if (openedWith === undefined) loadPanelParts().catch(() => {});
  }, [openedWith]);
  const dialog = usePackageDialog({
    initialFocusRef,
    keepMounted,
    onClose,
    open,
    restoreFocusTo,
  });
  const hold = dialog.popup.ref;
  const ref = useCallback(
    (node: HTMLElement | null) => {
      hold(node);
      popupRef?.(node);
    },
    [hold, popupRef]
  );
  if (openedWith === undefined) {
    if (!open && !dialog.popup.keepMounted) return null;
    return (
      <EarlyDialogPopup
        {...popup}
        aria-label={label}
        hidden={dialog.popup.hidden}
        onPressBackdrop={pressOutside === "closes" ? onClose : () => {}}
        ref={ref}
      />
    );
  }
  const { Dialog, DialogPopup } = openedWith;
  return (
    <Dialog {...dialog.root} disablePointerDismissal={pressOutside === "stays"}>
      <DialogPopup {...popup} {...dialog.popup} aria-label={label} ref={ref} />
    </Dialog>
  );
}

export function AppDialogTitle(title: Omit<ComponentProps<"h2">, "className">): ReactNode {
  return <h2 {...title} className={dialogTitleLook} />;
}

export function AppDialogActions({ children }: { children: ReactNode }): ReactNode {
  return <div className="flex flex-wrap items-center justify-end gap-2">{children}</div>;
}
