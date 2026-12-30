import type { DialogPopupProps } from "@legion/design/ui";
import type { ReactNode, RefObject } from "react";

import type { PanelParts } from "../../components/panel-parts-loader";
import { usePackageDialog } from "./useDialog";

export interface AppDialogProps
  extends Pick<
    DialogPopupProps,
    "backdrop" | "children" | "className" | "placement" | "render" | "width"
  > {
  readonly initialFocusRef?: RefObject<HTMLElement | null>;
  readonly label: string;
  readonly onClose: () => void;
}

export function AppDialogBody({
  initialFocusRef,
  label,
  onClose,
  parts: { Dialog, DialogPopup },
  ...popup
}: AppDialogProps & { readonly parts: PanelParts }): ReactNode {
  const dialog = usePackageDialog({ initialFocusRef, onClose });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup {...popup} {...dialog.popup} aria-label={label} />
    </Dialog>
  );
}
