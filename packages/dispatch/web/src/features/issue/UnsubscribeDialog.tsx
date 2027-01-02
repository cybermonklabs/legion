import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";
import { AppDialog, AppDialogActions } from "../../components/AppDialog";
import { armHeldClick } from "../../components/held-press";
import { textPrimaryOnSurface } from "../../theme/classes";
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
  return (
    <AppDialog backdrop={40} className="space-y-4" label={label} onClose={onCancel} width="sm">
      <p className={`text-sm ${textPrimaryOnSurface}`}>{message}</p>
      <AppDialogActions>
        <Button onClick={onCancel}>Cancel</Button>
        <Button
          onClick={(event) => {
            armHeldClick(event);
            onConfirm();
          }}
          variant="primary"
        >
          Confirm
        </Button>
      </AppDialogActions>
    </AppDialog>
  );
}
