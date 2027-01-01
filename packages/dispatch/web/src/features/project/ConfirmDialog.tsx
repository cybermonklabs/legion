import { Button } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { armHeldClick } from "../../components/held-press";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { AppDialog } from "../shell/AppDialog";

export function ConfirmDialog({
  title,
  body,
  busyLabel,
  changes,
  confirmLabel,
  focusFirst = "confirm",
  onCancel,
  onConfirm,
  problem,
}: {
  title: string;
  body: ReactNode;
  busyLabel?: string;
  changes?: readonly string[];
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
      </div>
    </AppDialog>
  );
}
