import { type KeyboardEvent, type ReactNode, useRef, useState } from "react";

import { useTooltips } from "../../components/tooltips";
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
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";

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
  // Inside the new issue page's `NoTooltips`, a name being saved leaves Save and the text box
  // focusable, marked busy and refused, and `commit` ignores their press: a disabled control
  // drops the focus to the page's body. The caller keeps `saving` until the versions' re-read is
  // drawn, and the dialog's close then gives the focus back once, to its opener (`useDialog`).
  const tooltips = useTooltips();
  const held = saving && !tooltips;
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
              aria-busy={held || undefined}
              aria-disabled={held || undefined}
              className={`mt-1 block w-full rounded-lg border px-2 py-1.5 text-sm font-normal outline-none ${inputClasses(false)}`}
              disabled={saving && !held}
              onChange={(event) => setSummary(event.target.value)}
              onKeyDown={handleInputKeyDown}
              readOnly={held}
              ref={inputRef}
              type="text"
              value={summary}
            />
          </label>
          {error === null ? null : (
            <p className={`text-sm ${dangerText}`} role="alert">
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
            <button
              className={`rounded-lg border px-3 py-1.5 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
              onClick={onClose}
              type="button"
            >
              Cancel
            </button>
            <button
              aria-busy={held || undefined}
              aria-disabled={held || undefined}
              className={`rounded-lg px-3 py-1.5 text-sm font-medium ${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`}
              disabled={trimmed === "" || (saving && !held)}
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
