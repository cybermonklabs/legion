import type { DialogPopupProps } from "@legion/design/ui";
import { type ReactNode, type RefObject, useCallback } from "react";

import type { PanelParts } from "../../components/panel-parts-loader";
import { usePackageDialog } from "./useDialog";

export interface AppDialogProps
  extends Omit<DialogPopupProps, "aria-label" | "container" | "initialFocus" | "ref"> {
  readonly initialFocusRef?: RefObject<HTMLElement | null>;
  readonly label: string;
  readonly onClose: () => void;
  readonly open?: boolean;
  readonly popupRef?: (popup: HTMLElement | null) => void;
  readonly restoreFocusTo?: () => HTMLElement | null | undefined;
}

export function AppDialogBody({
  initialFocusRef,
  label,
  onClose,
  onKeyDown,
  open,
  parts: { Dialog, DialogPopup },
  popupRef,
  restoreFocusTo,
  ...popup
}: AppDialogProps & { readonly parts: PanelParts }): ReactNode {
  const dialog = usePackageDialog({ initialFocusRef, onClose, open, restoreFocusTo });
  const hold = dialog.popup.ref;
  const ref = useCallback(
    (node: HTMLElement | null) => {
      hold(node);
      popupRef?.(node);
    },
    [hold, popupRef]
  );
  return (
    <Dialog {...dialog.root}>
      <DialogPopup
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
