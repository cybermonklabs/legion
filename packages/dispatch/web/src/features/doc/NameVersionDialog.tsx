import { Button, Field, Input } from "@legion/design/ui";
import { type KeyboardEvent, type ReactNode, useRef, useState } from "react";

import { armHeldClick, heldField, useHeldThroughAnswer } from "../../components/held-press";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { backdrop40 } from "../../theme/classes";
import { card, dangerText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { useDialog } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";

const BLANK_REFUSAL = "The new version needs a summary of what changed.";

export interface NameVersionDialogProps {
  error: Error | null;
  onClose: () => void;
  onSave: (summary: string) => void;
  open: boolean;
  saving: boolean;
}

export function NameVersionDialog({
  error,
  onClose,
  onSave,
  open,
  saving,
}: NameVersionDialogProps): ReactNode {
  const [summary, setSummary] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);
  const held = useHeldThroughAnswer(saving);
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: inputRef, onClose, open });

  if (!open) {
    return null;
  }

  const trimmed = summary.trim();
  const refusal = trimmed === "" ? BLANK_REFUSAL : undefined;

  const commit = (): void => {
    if (trimmed === "" || held) {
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
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop40}`} onClick={onClose} />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        <div
          aria-label="Name this version"
          aria-modal="true"
          className={`pointer-events-auto w-full max-w-sm space-y-3 rounded-lg border p-4 shadow-xl xl:any-pointer-coarse:space-y-4 ${card}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2 className={`text-sm font-semibold ${textSecondaryOnSurface}`}>Name this version</h2>
          <Field label="What changed?">
            <Input
              {...heldField(held)}
              onChange={(event) => setSummary(event.target.value)}
              onKeyDown={handleInputKeyDown}
              ref={inputRef}
              value={summary}
            />
          </Field>
          {error === null ? null : (
            <p className={`text-sm ${dangerText}`} role="alert">
              {}
              {error instanceof SendStoppedError
                ? stoppedWriteNote("the new version", "made", {
                    anew: "Saving it again names a new version.",
                  })
                : "Could not name this version. Try again."}
            </p>
          )}
          <div className="flex items-center justify-end gap-2">
            <Button onClick={onClose}>Cancel</Button>
            <Button
              onClick={(event) => {
                armHeldClick(event);
                commit();
              }}
              pending={held}
              refused={refusal}
              tabIndex={refusal === undefined ? undefined : -1}
              variant="primary"
            >
              {held ? "Saving…" : "Save"}
            </Button>
          </div>
        </div>
      </div>
    </>
  );
}
