import { type ReactNode, useEffect } from "react";
import { Dialog, Modal, ModalOverlay } from "react-aria-components";

import type { DialogProps } from "../dialog";

/** The dialog on React Aria's modal, open while it is drawn: Escape and a press outside close it
 *  through `onClose`. React Aria focuses the dialog as it opens; the next frame moves the focus
 *  on to `initialFocusRef`. */
export function DialogReactAria({
  backdropClassName,
  children,
  initialFocusRef,
  label,
  onClose,
  panelClassName,
  panelMarks,
}: DialogProps): ReactNode {
  useEffect(() => {
    const frame = requestAnimationFrame(() => initialFocusRef.current?.focus());
    return () => cancelAnimationFrame(frame);
  }, [initialFocusRef]);
  return (
    <ModalOverlay
      className={`fixed inset-0 z-40 flex items-start justify-center p-4 pt-20 ${backdropClassName}`}
      isDismissable
      isOpen
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <Modal className="w-full max-w-sm">
        <Dialog aria-label={label} className={`outline-none ${panelClassName}`} {...panelMarks}>
          {children}
        </Dialog>
      </Modal>
    </ModalOverlay>
  );
}
