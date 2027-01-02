import { Button } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { armHeldClick } from "../../components/held-press";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import { AppDialog, AppDialogActions, AppDialogTitle } from "./AppDialog";

export function DangerDialog({
  children,
  confirmLabel,
  onCancel,
  onConfirm,
  title,
}: {
  readonly children: string;
  readonly confirmLabel: string;
  readonly onCancel: () => void;
  readonly onConfirm: () => void;
  readonly title: string;
}): ReactNode {
  const cancelRef = useRef<HTMLButtonElement>(null);
  return (
    <AppDialog
      backdrop={50}
      className="space-y-3"
      initialFocusRef={cancelRef}
      label={title}
      onClose={onCancel}
      placement="top"
      width="lg"
    >
      <AppDialogTitle>{title}</AppDialogTitle>
      <p className={`text-sm [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}>{children}</p>
      <AppDialogActions>
        <Button onClick={onCancel} ref={cancelRef}>
          Cancel
        </Button>
        <Button
          onClick={(event) => {
            armHeldClick(event);
            onConfirm();
          }}
          variant="danger-outline"
        >
          {confirmLabel}
        </Button>
      </AppDialogActions>
    </AppDialog>
  );
}
