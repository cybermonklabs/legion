import { Button } from "@legion/design/components/Button";
import { Dialog, DialogPopup } from "@legion/design/components/Dialog";
import { textPrimaryOnSurface } from "@legion/design/theme/classes";
import type { ReactNode } from "react";

export interface UnsubscribeDialogProps {
  /** The dialog's accessible name; the action it confirms. */
  label?: string;
  message: string;
  onCancel: () => void;
  onConfirm: () => void;
}

/**
 * Confirms removing a subscriber from an issue's or project document's "Subscribed
 * agents" list (IssueHeader, DocumentPage) or a follower or subscriber from an ask card's
 * "Reaches" list (AskRecipients). Escape, a backdrop click, and Cancel all dismiss without
 * action; Confirm is the only path that removes.
 */
export function UnsubscribeDialog({
  label = "Unsubscribe",
  message,
  onCancel,
  onConfirm,
}: UnsubscribeDialogProps): ReactNode {
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onCancel();
      }}
    >
      <DialogPopup aria-label={label} className="w-full max-w-sm space-y-4 p-4">
        <p className={`type-body ${textPrimaryOnSurface}`}>{message}</p>
        <div className="flex justify-end gap-2">
          <Button onClick={onCancel}>Cancel</Button>
          <Button variant="primary" onClick={onConfirm}>
            Confirm
          </Button>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
