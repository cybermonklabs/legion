import { Button } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { armHeldClick } from "../../components/held-press";
import { dangerText, textSecondaryOnSurface } from "../../theme/shell-classes";
import {
  AppDialog,
  AppDialogActions,
  type AppDialogProps,
  AppDialogTitle,
} from "../shell/AppDialog";

export function ConfirmDialog({
  title,
  children,
  busyLabel,
  confirmLabel,
  focusFirst = "confirm",
  onCancel,
  onConfirm,
  pressOutside,
  problem,
}: {
  title: string;
  children: string;
  busyLabel?: string;
  confirmLabel: string;
  focusFirst?: "cancel" | "confirm";
  onCancel: () => void;
  onConfirm: (control: HTMLButtonElement) => void;
  pressOutside?: AppDialogProps["pressOutside"];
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
      pressOutside={pressOutside}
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
