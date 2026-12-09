import * as Dialog from "@radix-ui/react-dialog";
import { type ReactNode, useState } from "react";

import type { DialogProps } from "../dialog";
import { DIALOG_FRAME } from "../parts";

/** The dialog on Radix's dialog, open while it is drawn: Escape and a press outside close it
 *  through `onClose`, and it opens on `initialFocusRef`. */
export function DialogRadix({
  backdropClassName,
  children,
  initialFocusRef,
  label,
  onClose,
  panelClassName,
  panelMarks,
}: DialogProps): ReactNode {
  // The caller mounts an already-open dialog, with no Dialog.Trigger inside this root.
  const [opener] = useState(() => document.activeElement instanceof HTMLElement ? document.activeElement : null);
  return (
    <Dialog.Root
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      open
    >
      <Dialog.Portal>
        <Dialog.Overlay className={`fixed inset-0 z-40 ${backdropClassName}`} />
        <div className={DIALOG_FRAME}>
          <Dialog.Content
            aria-describedby={undefined}
            aria-label={label}
            className={`pointer-events-auto ${panelClassName}`}
            onCloseAutoFocus={(event) => {
              event.preventDefault();
              if (opener?.isConnected) opener.focus();
            }}
            onOpenAutoFocus={(event) => {
              const target = initialFocusRef.current;
              if (target === null) return;
              event.preventDefault();
              target.focus();
            }}
            {...panelMarks}
          >
            {children}
          </Dialog.Content>
        </div>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
