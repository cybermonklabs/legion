import type { ReactNode } from "react";

import { useDialog } from "../../../features/shell/useDialog";
import type { DialogProps } from "../dialog";

/** Today's dialog, as **Decline to answer** drew it in place: a backdrop that closes it, and
 *  the box over it whose focus, Tab cycle and Escape `useDialog` keeps. */
export function DialogToday({
  backdropClassName,
  children,
  initialFocusRef,
  label,
  onClose,
  panelClassName,
  panelMarks,
}: DialogProps): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef, onClose, open: true });
  return (
    <>
      <div
        aria-hidden="true"
        className={`fixed inset-0 z-40 ${backdropClassName}`}
        onClick={onClose}
      />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        <div
          aria-label={label}
          aria-modal="true"
          className={`pointer-events-auto ${panelClassName}`}
          ref={dialog.containerRef}
          role="dialog"
          {...panelMarks}
        >
          {children}
        </div>
      </div>
    </>
  );
}
