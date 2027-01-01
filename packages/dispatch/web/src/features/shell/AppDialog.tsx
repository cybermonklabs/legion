import { EarlyDialogPopup, type EarlyDialogPopupProps } from "@legion/design/ui";
import { type ReactNode, type RefObject, useEffect, useState } from "react";

import { loadPanelParts, usePanelParts } from "../../components/panel-parts-store";
import { usePackageDialog } from "./useDialog";

export interface AppDialogProps
  extends Pick<
    EarlyDialogPopupProps,
    | "backdrop"
    | "children"
    | "className"
    | "onChangeCapture"
    | "onClickCapture"
    | "onFocus"
    | "onKeyDownCapture"
    | "placement"
    | "render"
    | "width"
  > {
  readonly "data-testid"?: string;
  readonly initialFocusRef?: RefObject<HTMLElement | null>;
  readonly label: string;
  readonly onClose: () => void;
  readonly restoreFocusTo?: () => HTMLElement | null | undefined;
}

export function AppDialog({
  initialFocusRef,
  label,
  onClose,
  restoreFocusTo,
  ...popup
}: AppDialogProps): ReactNode {
  const parts = usePanelParts();
  const [openedWith] = useState(parts);
  useEffect(() => {
    if (openedWith === undefined) loadPanelParts().catch(() => {});
  }, [openedWith]);
  const dialog = usePackageDialog({ initialFocusRef, onClose, restoreFocusTo });
  if (openedWith === undefined) {
    const { hidden, ref } = dialog.popup;
    return (
      <EarlyDialogPopup
        {...popup}
        aria-label={label}
        hidden={hidden}
        onPressBackdrop={onClose}
        ref={ref}
      />
    );
  }
  const { Dialog, DialogPopup } = openedWith;
  return (
    <Dialog {...dialog.root}>
      <DialogPopup {...popup} {...dialog.popup} aria-label={label} />
    </Dialog>
  );
}
