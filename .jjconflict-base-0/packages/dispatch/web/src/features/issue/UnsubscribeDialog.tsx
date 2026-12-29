import type { ReactNode } from "react";

import { heldPress } from "../../components/held-press";
import {
  backdrop40,
  dangerHoverBorder,
  hoverToDangerText,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  card,
  secondaryButtonBorder,
  secondaryButtonText,
  textMutedHoverToSecondary,
} from "../../theme/shell-classes";
import { useDialog } from "../shell/useDialog";
import { UNSUBSCRIBE } from "./unsubscribe-words";

export interface UnsubscribeDialogProps {
  label?: string;
  message: string;
  onCancel: () => void;
  onConfirm: () => void;
}

export function UnsubscribeDialog({
  label = UNSUBSCRIBE,
  message,
  onCancel,
  onConfirm,
}: UnsubscribeDialogProps): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: onCancel, open: true });

  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop40}`} onClick={onCancel} />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-center justify-center p-4">
        <div
          aria-label={label}
          aria-modal="true"
          className={`pointer-events-auto w-full max-w-sm space-y-4 rounded-lg border p-4 shadow-xl ${card}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <p className={`text-sm ${textPrimaryOnSurface}`}>{message}</p>
          <div className="flex justify-end gap-2">
            <button
              className={`rounded border px-3 py-1.5 text-sm font-medium ${secondaryButtonBorder} ${textMutedHoverToSecondary}`}
              onClick={onCancel}
              type="button"
            >
              Cancel
            </button>
            <button
              className={`rounded border px-3 py-1.5 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${hoverToDangerText} ${dangerHoverBorder}`}
              {...heldPress(false, onConfirm)}
              type="button"
            >
              Confirm
            </button>
          </div>
        </div>
      </div>
    </>
  );
}
