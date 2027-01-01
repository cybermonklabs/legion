import { EarlyDialogPopup, type EarlyDialogPopupProps } from "@legion/design/ui";
import {
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useState,
} from "react";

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
    | "onKeyDown"
    | "onKeyDownCapture"
    | "placement"
    | "render"
    | "width"
  > {
  readonly "data-testid"?: string;
  readonly initialFocusRef?: RefObject<HTMLElement | null>;
  readonly label: string;
  readonly onClose: () => void;
  readonly popupRef?: (popup: HTMLElement | null) => void;
  readonly restoreFocusTo?: () => HTMLElement | null | undefined;
}

export function AppDialog({
  initialFocusRef,
  label,
  onClose,
  onKeyDown,
  popupRef,
  restoreFocusTo,
  ...popup
}: AppDialogProps): ReactNode {
  const parts = usePanelParts();
  const [openedWith] = useState(parts);
  useEffect(() => {
    if (openedWith === undefined) loadPanelParts().catch(() => {});
  }, [openedWith]);
  const dialog = usePackageDialog({ initialFocusRef, onClose, restoreFocusTo });
  const hold = dialog.popup.ref;
  const ref = useCallback(
    (node: HTMLElement | null) => {
      hold(node);
      popupRef?.(node);
    },
    [hold, popupRef]
  );
  if (openedWith === undefined) {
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

export function AppDialogTitle(title: Omit<ComponentProps<"h2">, "className">): ReactNode {
  return <h2 {...title} className="text-xl font-semibold [overflow-wrap:anywhere]" />;
}

export function AppDialogActions({ children }: { children: ReactNode }): ReactNode {
  return <div className="flex flex-wrap items-center justify-end gap-2">{children}</div>;
}
