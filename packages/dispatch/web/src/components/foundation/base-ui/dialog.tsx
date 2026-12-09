import { Dialog } from "@base-ui/react/dialog";
import type { ReactNode } from "react";

import type { DialogProps } from "../dialog";
import { DIALOG_FRAME } from "../parts";

/** The dialog on Base UI's dialog, open while it is drawn: Escape and a press outside close it
 *  through `onClose`, and it opens on `initialFocusRef`. */
export function DialogBaseUi({
  backdropClassName,
  children,
  initialFocusRef,
  label,
  onClose,
  panelClassName,
  panelMarks,
}: DialogProps): ReactNode {
  return (
    <Dialog.Root
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      open
    >
      <Dialog.Portal>
        <Dialog.Backdrop className={`fixed inset-0 z-40 ${backdropClassName}`} />
        <Dialog.Viewport className={DIALOG_FRAME}>
          <Dialog.Popup
            aria-label={label}
            className={`pointer-events-auto ${panelClassName}`}
            initialFocus={initialFocusRef}
            {...panelMarks}
          >
            {children}
          </Dialog.Popup>
        </Dialog.Viewport>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
