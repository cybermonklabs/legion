import type { DialogPopupProps } from "@legion/design/ui";
import type { ReactNode, RefObject } from "react";

import type { PanelParts } from "../../components/panel-parts-loader";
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
  parts: { Dialog, DialogPopup },
  restoreFocusTo,
  ...popup
}: AppDialogProps & { readonly parts: PanelParts }): ReactNode {
  const dialog = usePackageDialog({ initialFocusRef, onClose, restoreFocusTo });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup {...popup} {...dialog.popup} aria-label={label} />
    </Dialog>
  );
}
