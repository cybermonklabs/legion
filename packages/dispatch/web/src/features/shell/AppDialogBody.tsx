import { Dialog, DialogPopup, type DialogPopupProps } from "@legion/design/ui";
import type { ReactNode, RefObject } from "react";

import { usePackageDialog } from "./useDialog";

export interface AppDialogProps
  extends Omit<
    DialogPopupProps,
    "aria-label" | "container" | "initialFocus" | "keepMounted" | "ref"
  > {
  readonly initialFocusRef?: RefObject<HTMLElement | null>;
  readonly label: string;
  readonly onClose: () => void;
  readonly restoreFocusTo?: () => HTMLElement | null | undefined;
}

export function AppDialogBody({
  initialFocusRef,
  label,
  onClose,
  restoreFocusTo,
  ...popup
}: AppDialogProps): ReactNode {
  const dialog = usePackageDialog({ initialFocusRef, onClose, restoreFocusTo });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup {...popup} {...dialog.popup} aria-label={label} />
    </Dialog>
  );
}
