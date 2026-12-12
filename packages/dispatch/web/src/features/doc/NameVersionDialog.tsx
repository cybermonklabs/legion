import { Button, Dialog, DialogPopup, DialogTitle, Field } from "@legion/design";
import { inputMethodKey } from "@legion/design/hooks/inputMethodKey";
import { type KeyboardEvent, type ReactNode, useRef, useState } from "react";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";

export interface NameVersionDialogProps {
  /** What the last Save was answered with, or null while none failed. */
  error: Error | null;
  onClose: () => void;
  onSave: (summary: string) => void;
  open: boolean;
  saving: boolean;
}

/** The "Name version" toolbar action's dialog. The foundation owns focus, Escape, the backdrop
 *  and scroll locking; the summary stays here across closes until this document unmounts. */
export function NameVersionDialog({
  error,
  onClose,
  onSave,
  open,
  saving,
}: NameVersionDialogProps): ReactNode {
  const [summary, setSummary] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);

  if (!open) {
    return null;
  }

  const trimmed = summary.trim();

  const commit = (): void => {
    if (trimmed === "" || saving) {
      return;
    }
    onSave(trimmed);
  };

  const handleInputKeyDown = (event: KeyboardEvent<HTMLInputElement>): void => {
    if (event.key !== "Enter" || inputMethodKey(event)) {
      return;
    }
    event.preventDefault();
    commit();
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
    >
      <DialogPopup
        aria-label="Name this version"
        className="w-full max-w-sm"
        initialFocus={inputRef}
      >
        <DialogTitle>Name this version</DialogTitle>
        <Field
          label="What changed?"
          disabled={saving}
          onChange={(event) => setSummary(event.target.value)}
          onKeyDown={handleInputKeyDown}
          ref={inputRef}
          type="text"
          value={summary}
        />
        {error === null ? null : (
          <p className="type-body text-danger" role="alert">
            {/* A version the reader stopped may have been named, and Save is a press of its
                own, under a key of its own. */}
            {error instanceof SendStoppedError
              ? stoppedWriteNote("the new version", "made", {
                  anew: "Saving it again names a new version.",
                })
              : "Could not name this version. Try again."}
          </p>
        )}
        <div className="flex items-center justify-end gap-2">
          <Button onPress={onClose}>Cancel</Button>
          <Button disabled={trimmed === "" || saving} onPress={commit} variant="primary">
            {saving ? "Saving…" : "Save"}
          </Button>
        </div>
      </DialogPopup>
    </Dialog>
  );
}
