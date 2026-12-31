import { EarlyDialogPopup, type EarlyDialogPopupProps } from "@legion/design/ui";
import { type ReactNode, type RefObject, useCallback, useEffect, useState } from "react";

import { loadPanelParts, usePanelParts } from "../../components/panel-parts-store";
import { usePackageDialog } from "./useDialog";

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
    | "onKeyDown"
    | "onKeyDownCapture"
    | "placement"
    | "render"
    | "surface"
    | "width"
  > {
  readonly "data-testid"?: string;
  readonly initialFocusRef?: RefObject<HTMLElement | null>;
  readonly keepMounted?: boolean;
  readonly label: string;
  readonly onClose: () => void;
  readonly open?: boolean;
  readonly popupRef?: (popup: HTMLElement | null) => void;
  readonly restoreFocusTo?: () => HTMLElement | null | undefined;
}

export function AppDialog({
  initialFocusRef,
  keepMounted,
  label,
  onClose,
  onKeyDown,
  open = true,
  popupRef,
  restoreFocusTo,
  ...popup
}: AppDialogProps): ReactNode {
  const parts = usePanelParts();
  const [openedWith] = useState(parts);
  useEffect(() => {
    if (openedWith === undefined) loadPanelParts().catch(() => {});
  }, [openedWith]);
  const dialog = usePackageDialog({ initialFocusRef, onClose, open, restoreFocusTo });
  const hold = dialog.popup.ref;
  const ref = useCallback(
    (node: HTMLElement | null) => {
      hold(node);
      popupRef?.(node);
    },
    [hold, popupRef]
  );
  if (openedWith === undefined) {
    if (!open && !keepMounted) return null;
    return (
      <EarlyDialogPopup
        {...popup}
        aria-label={label}
        hidden={dialog.popup.hidden}
        onKeyDown={onKeyDown}
        onPressBackdrop={onClose}
        ref={ref}
      />
    );
  }
  const { Dialog, DialogPopup } = openedWith;
  return (
    <Dialog {...dialog.root}>
      <DialogPopup
        keepMounted={keepMounted}
        {...popup}
        {...dialog.popup}
        aria-label={label}
        onKeyDown={(event) => {
          onKeyDown?.(event);
          event.preventBaseUIHandler();
        }}
        ref={ref}
      />
    </Dialog>
  );
}
