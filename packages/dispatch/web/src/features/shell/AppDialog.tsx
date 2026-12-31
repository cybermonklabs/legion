import { type DialogPopupProps, EarlyDialogPopup } from "@legion/design/ui";
import {
  type ComponentPropsWithoutRef,
  type ReactElement,
  type ReactNode,
  type RefObject,
  useEffect,
  useState,
} from "react";

import { loadPanelParts, usePanelParts } from "../../components/panel-parts-store";
import { usePackageDialog } from "./useDialog";

export interface AppDialogProps
  extends Omit<ComponentPropsWithoutRef<"div">, "aria-label" | "hidden">,
    Pick<DialogPopupProps, "backdrop" | "placement" | "width"> {
  readonly initialFocusRef?: RefObject<HTMLElement | null>;
  readonly label: string;
  readonly onClose: () => void;
  readonly render?: ReactElement<ComponentPropsWithoutRef<"div">>;
}

export function AppDialog({
  initialFocusRef,
  label,
  onClose,
  ...popup
}: AppDialogProps): ReactNode {
  const parts = usePanelParts();
  const [openedWith] = useState(parts);
  useEffect(() => {
    if (openedWith === undefined) loadPanelParts().catch(() => {});
  }, [openedWith]);
  const dialog = usePackageDialog({ initialFocusRef, onClose });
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
