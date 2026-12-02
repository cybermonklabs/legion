import { type ReactNode, useRef } from "react";

import { heldPress } from "../../components/held-press";
import { primaryButtonDisabled, textPrimaryOnSurface } from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  dangerText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useDialog } from "../shell/useDialog";

/**
 * The page's own "are you sure", for a table action that closes an issue or that first moves an
 * epic into work, and for a document's delete: the same small modal `EpicNameDialog` uses, so it
 * traps focus, closes on Escape and gives focus back to the control the reader came from. Never
 * `window.confirm`, which a browser may suppress and which cannot name what is about to happen in
 * the page's own words. A caller whose action is out while the dialog stays open names it
 * (`busyLabel`), which holds the confirm button, and shows what Dispatch refused in it
 * (`problem`), as the document's delete does (`RemoveDocument`).
 */
export function ConfirmDialog({
  title,
  body,
  busyLabel,
  changes,
  confirmLabel,
  details,
  onCancel,
  onConfirm,
  problem,
}: {
  /** The dialog's heading and accessible name. */
  title: string;
  /** What the action will do, in full: what it touches and what it closes. */
  body: ReactNode;
  /** The confirm button's label while the action it started is out, which holds the button by
   *  `heldPress`'s rule: `aria-disabled`, never `disabled`, so it keeps the focus, and a press of
   *  it does nothing. */
  busyLabel?: string;
  /** Each change the action makes before the one the reader asked for, one line each. */
  changes?: readonly string[];
  confirmLabel: string;
  /** Additional content between the body and any refusal alert, such as the list of items
   *  linking to a file being deleted. */
  details?: ReactNode;
  onCancel: () => void;
  /** Runs on the reader's yes, given the confirm button they pressed: a caller can arm a hand-off
   *  with it before the action runs (`IssuesTable`). */
  onConfirm: (control: HTMLButtonElement) => void;
  /** What became of the action the confirm button started, in the server's own words where it
   *  refused it, shown above the buttons. */
  problem?: string;
}): ReactNode {
  const confirmRef = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: confirmRef,
    onClose: onCancel,
    open: true,
  });
  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onCancel} />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        <div
          aria-label={title}
          aria-modal="true"
          className={`pointer-events-auto max-h-[100dvh] w-full space-y-3 overflow-y-auto border p-4 shadow-2xl xl:max-h-[calc(100dvh-6rem)] xl:max-w-lg xl:rounded-lg ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
          <p className={`text-sm ${textSecondaryOnSurface}`}>{body}</p>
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
          {details ?? null}
          {problem === undefined ? null : (
            <p className={`text-sm ${dangerText}`} role="alert">
              {problem}
            </p>
          )}
          <div className="flex items-center justify-end gap-2">
            <button
              className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
              onClick={onCancel}
              type="button"
            >
              Cancel
            </button>
            <button
              className={`min-h-11 rounded-lg px-3 py-2 text-sm font-semibold ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
              {...heldPress(busyLabel !== undefined, () => {
                if (confirmRef.current !== null) onConfirm(confirmRef.current);
              })}
              ref={confirmRef}
              type="button"
            >
              {busyLabel ?? confirmLabel}
            </button>
          </div>
        </div>
      </div>
    </>
  );
}
