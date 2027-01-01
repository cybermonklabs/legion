import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { armHeldClick } from "../../components/held-press";
import { textPrimaryOnSurface } from "../../theme/classes";
import { AppDialog } from "../shell/AppDialog";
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
      <div className="flex justify-end gap-2">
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
      </div>
    </AppDialog>
  );
}
