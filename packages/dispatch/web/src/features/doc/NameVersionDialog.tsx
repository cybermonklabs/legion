import { type KeyboardEvent, type ReactNode, useRef, useState } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { backdrop40, primaryButtonDisabled } from "../../theme/classes";
import {
  card,
  dangerText,
  inputClasses,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useDialog } from "../shell/useDialog";
import { SendStoppedError } from "../writes/keyed-write";
import { NAME_VERSION_FAILED, NAME_VERSION_STOPPED } from "./doc-words";

export interface NameVersionDialogProps {
  /** What the last Save was answered with, or null while none failed. */
  error: Error | null;
  onClose: () => void;
  onSave: (summary: string) => void;
  open: boolean;
  saving: boolean;
}

/**
 * The "Name version" toolbar action's confirmation dialog — an in-app dialog rather than
 * `window.prompt`, matching the app's own focus-trap/Escape/backdrop dialog convention
 * (`useDialog`). Unmounts entirely while closed so `useDialog`'s `open` effect (focus trap,
 * Escape, scroll lock) only ever runs while a caller actually wants it showing.
 */
export function NameVersionDialog({
  error,
  onClose,
  onSave,
  open,
  saving,
}: NameVersionDialogProps): ReactNode {
  const [summary, setSummary] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: inputRef, onClose, open });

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
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop40}`} onClick={onClose} />
      <div className="pointer-events-none fixed inset-0 z-40 flex items-start justify-center p-4 pt-20">
        <div
          aria-label="Name this version"
          aria-modal="true"
          className={`pointer-events-auto w-full max-w-sm space-y-3 rounded-lg border p-4 shadow-xl ${card}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2 className={`text-sm font-semibold ${textSecondaryOnSurface}`}>Name this version</h2>
          <label className={`block text-sm font-medium ${textSecondaryOnSurface}`}>
            What changed?
            <input
              className={`mt-1 block w-full rounded-lg border px-2 py-1.5 text-sm font-normal outline-none ${inputClasses(false)}`}
              disabled={saving}
              onChange={(event) => setSummary(event.target.value)}
              onKeyDown={handleInputKeyDown}
              ref={inputRef}
              type="text"
              value={summary}
            />
          </label>
          {error === null ? null : (
            <p
              className={`text-sm ${dangerText}`}
              data-sr="sr-spec-name-version-refused"
              role="alert"
            >
              {/* A version the reader stopped may have been named, and Save is a press of its
                  own, under a key of its own. */}
              {error instanceof SendStoppedError ? NAME_VERSION_STOPPED : NAME_VERSION_FAILED}
            </p>
          )}
          <div className="flex items-center justify-end gap-2">
            <button
              className={`rounded-lg border px-3 py-1.5 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
              onClick={onClose}
              type="button"
            >
              Cancel
            </button>
            <button
              className={`rounded-lg px-3 py-1.5 text-sm font-medium ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
              disabled={trimmed === "" || saving}
              onClick={commit}
              type="button"
            >
              {saving ? "Saving…" : "Save"}
            </button>
          </div>
        </div>
      </div>
    </>
  );
}
