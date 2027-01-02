import { Button } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";
import { AppDialog, AppDialogActions, AppDialogTitle } from "../../components/AppDialog";
import { armHeldClick } from "../../components/held-press";
import { dangerText, textSecondaryOnSurface } from "../../theme/shell-classes";

export function ConfirmDialog({
  title,
  children,
  busyLabel,
  confirmLabel,
  focusFirst = "confirm",
  onCancel,
  onConfirm,
  problem,
}: {
  title: string;
  children: string;
  busyLabel?: string;
  confirmLabel: string;
  focusFirst?: "cancel" | "confirm";
  onCancel: () => void;
  onConfirm: (control: HTMLButtonElement) => void;
  problem?: string;
}): ReactNode {
  const firstRef = useRef<HTMLButtonElement>(null);
  return (
    <AppDialog
      backdrop={50}
      className="space-y-3"
      initialFocusRef={firstRef}
      label={title}
      onClose={onCancel}
      placement="top"
      width="lg"
    >
      <AppDialogTitle>{title}</AppDialogTitle>
      <p className={`text-sm [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}>{children}</p>
      {problem === undefined ? null : (
        <p className={`text-sm ${dangerText}`} role="alert">
          {problem}
        </p>
      )}
      <AppDialogActions>
        <Button onClick={onCancel} ref={focusFirst === "cancel" ? firstRef : undefined}>
          Cancel
        </Button>
        <Button
          onClick={(event) => {
            armHeldClick(event);
            onConfirm(event.currentTarget);
          }}
          pending={busyLabel !== undefined}
          ref={focusFirst === "confirm" ? firstRef : undefined}
          variant="primary"
        >
          {busyLabel ?? confirmLabel}
        </Button>
      </AppDialogActions>
    </AppDialog>
  );
}
