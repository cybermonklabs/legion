import { type ReactNode, useRef } from "react";
import { Button } from "./Button";
import { Dialog, DialogDescription, DialogPopup, DialogTitle } from "./Dialog";

/**
 * The page's own "are you sure", for a table action that closes an issue or that first moves an
 * epic into work: the shared modal `Dialog`, so it traps focus, closes on Escape or a press
 * outside it (`onCancel`) and gives focus back to the control the reader came from. It opens on
 * its confirm button, or on Cancel where the action cannot be undone (`irreversible`). Never
 * `window.confirm`, which a browser may suppress and which cannot name what is about to happen in
 * the page's own words.
 */
export function ConfirmDialog({
  title,
  body,
  changes,
  confirmLabel,
  irreversible = false,
  onCancel,
  onConfirm,
}: {
  /** The dialog's heading and accessible name. */
  title: string;
  /** What the action will do, in full: what it touches and what it closes. */
  body: ReactNode;
  /** Each change the action makes before the one the reader asked for, one line each. */
  changes?: readonly string[];
  confirmLabel: string;
  /** The action cannot be undone: the dialog opens on Cancel rather than on its confirm button. */
  irreversible?: boolean;
  onCancel: () => void;
  /** Runs on the reader's yes, given the confirm button they pressed: a caller can arm a hand-off
   *  with it before the action runs (`IssuesTable`). */
  onConfirm: (control: HTMLButtonElement) => void;
}): ReactNode {
  const confirmRef = useRef<HTMLButtonElement>(null);
  const cancelRef = useRef<HTMLButtonElement>(null);
  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (!next) onCancel();
      }}
    >
      <DialogPopup
        aria-label={title}
        cancelRef={cancelRef}
        className="max-h-dvh w-full max-w-lg overflow-y-auto"
        initialFocus={confirmRef}
        irreversible={irreversible}
      >
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>{body}</DialogDescription>
        {changes === undefined ? null : (
          <ul aria-label="Changes" className="list-disc space-y-1 ps-4 type-body text-text">
            {changes.map((change) => (
              <li key={change}>{change}</li>
            ))}
          </ul>
        )}
        <div className="flex items-center justify-end gap-2">
          <Button onPress={onCancel} ref={cancelRef} variant="secondary">
            Cancel
          </Button>
          <Button
            onClick={(event) => onConfirm(event.currentTarget)}
            ref={confirmRef}
            variant="primary"
          >
            {confirmLabel}
          </Button>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
