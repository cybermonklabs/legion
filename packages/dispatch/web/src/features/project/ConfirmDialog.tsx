import { Button, Dialog, DialogPopup } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { armHeldClick } from "../../components/held-press";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { usePackageDialog } from "../shell/useDialog";

export function ConfirmDialog({
  title,
  body,
  busyLabel,
  changes,
  confirmLabel,
  onCancel,
  onConfirm,
  problem,
}: {
  title: string;
  body: ReactNode;
  busyLabel?: string;
  changes?: readonly string[];
  confirmLabel: string;
  onCancel: () => void;
  onConfirm: (control: HTMLButtonElement) => void;
  problem?: string;
}): ReactNode {
  const confirmRef = useRef<HTMLButtonElement>(null);
  const dialog = usePackageDialog({ initialFocusRef: confirmRef, onClose: onCancel });
  return (
    <Dialog {...dialog.root}>
      <DialogPopup
        {...dialog.popup}
        aria-label={title}
        backdrop={50}
        className="space-y-3"
        placement="top"
        width="lg"
      >
        {/* biome-ignore lint/plugin: the titles of the app's dialogs are 16 px, a step the scale does not have */}
        <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
        <p className={`text-sm ${textSecondaryOnSurface}`}>{body}</p>
        {changes === undefined ? null : (
          <ul
            aria-label="Changes"
            className={`list-disc space-y-1 pl-6 text-sm ${textPrimaryOnSurface}`}
          >
            {changes.map((change) => (
              <li key={change}>{change}</li>
            ))}
          </ul>
        )}
        {problem === undefined ? null : (
          <p className={`text-sm ${dangerText}`} role="alert">
            {problem}
          </p>
        )}
        <div className="flex items-center justify-end gap-2">
          <Button onClick={onCancel}>Cancel</Button>
          <Button
            onClick={(event) => {
              armHeldClick(event);
              onConfirm(event.currentTarget);
            }}
            pending={busyLabel !== undefined}
            ref={confirmRef}
            variant="primary"
          >
            {busyLabel ?? confirmLabel}
          </Button>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
