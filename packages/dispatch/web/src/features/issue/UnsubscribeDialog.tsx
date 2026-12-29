import { Dialog, DialogPopup } from "@legion/design/ui";
import type { ReactNode } from "react";

import { heldPress } from "../../components/held-press";
import { dangerHoverBorder, hoverToDangerText, textPrimaryOnSurface } from "../../theme/classes";
import {
  secondaryButtonBorder,
  secondaryButtonText,
  textMutedHoverToSecondary,
} from "../../theme/shell-classes";
import { usePackageDialog } from "../shell/useDialog";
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
  const dialog = usePackageDialog({ onClose: onCancel });

  return (
    <>
      <span {...dialog.origin} />
      <Dialog {...dialog.root}>
        <DialogPopup
          {...dialog.popup}
          aria-label={label}
          backdrop={40}
          className="space-y-4 shadow-xl!"
          width="sm"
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
        </DialogPopup>
      </Dialog>
    </>
  );
}
