import { Button } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { armHeldClick } from "../../components/held-press";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  dangerText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useDialog } from "../shell/useDialog";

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
  body?: ReactNode;
  busyLabel?: string;
  changes?: readonly string[];
  confirmLabel: string;
  onCancel: () => void;
  onConfirm: (control: HTMLButtonElement) => void;
  problem?: string;
}): ReactNode {
  const confirmRef = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: confirmRef,
    onClose: onCancel,
    open: true,
  });
  // Without `m-0` a parent's `space-y-*` ends the backdrop above the screen's lower edge.
  return (
    <>
      <div
        aria-hidden="true"
        className={`fixed inset-0 z-40 m-0 ${backdrop50}`}
        onClick={onCancel}
      />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        <div
          aria-label={title}
          aria-modal="true"
          className={`pointer-events-auto max-h-[100dvh] w-full space-y-3 overflow-y-auto border p-4 shadow-2xl xl:max-h-[calc(100dvh-6rem)] xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
          {body === undefined ? null : (
            <p className={`text-sm ${textSecondaryOnSurface}`}>{body}</p>
          )}
          {changes === undefined ? null : (
            <ul
              aria-label="Changes"
              className={`list-disc space-y-1 pl-5 text-sm ${textPrimaryOnSurface}`}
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
        </div>
      </div>
    </>
  );
}
