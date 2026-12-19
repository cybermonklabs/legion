import {
  onUnsavedInput,
  type UnsavedEntry,
  unsavedInputOf,
} from "@legion/proof-editor/editing-session";
import { type ReactNode, useCallback, useSyncExternalStore } from "react";

import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  dangerText,
  secondaryButtonCompact,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { exactTimeLabel } from "../refs/Timestamp";

/** One entry: when it was typed, its text, and Copy text where it inserted any. A copy the
 *  browser refuses says so and leaves the text on the page to select by hand: this panel is the
 *  one that asks a person to copy their input before they reload, so a press that copied nothing
 *  must not read as one that did. */
function UnsavedInputEntry({ entry }: { readonly entry: UnsavedEntry }): ReactNode {
  const { text } = entry;
  const { copy, status } = useCopyFeedback();
  const from = exactTimeLabel(new Date(entry.from));
  const typed = entry.to === entry.from ? from : `${from}–${exactTimeLabel(new Date(entry.to))}`;
  const said =
    typeof status === "object"
      ? "This text could not be copied: select it above and copy it yourself."
      : status === "copied"
        ? "Copied"
        : "";
  return (
    <li className="space-y-1">
      <p className={`text-xs ${textSecondaryOnSurface}`}>Typed {typed}</p>
      {text === undefined ? (
        <p className={textSecondaryOnSurface}>
          This entry holds no text to copy: a deletion, a formatting change, or content of another
          kind, an image among them.
        </p>
      ) : (
        <p className={`whitespace-pre-wrap break-words ${textPrimaryOnSurface}`}>{text}</p>
      )}
      {text === undefined ? null : (
        <div className="flex items-center justify-end gap-2">
          {said === "" ? null : (
            <p
              className={`text-xs ${typeof status === "object" ? dangerText : textSecondaryOnSurface}`}
              role="status"
            >
              {said}
            </p>
          )}
          <button className={secondaryButtonCompact} onClick={() => copy(text)} type="button">
            Copy text
          </button>
        </div>
      )}
    </li>
  );
}

/**
 * The input of document `artifactId` that this page holds and no store holds: edits whose write
 * this browser refused, or that a browser with no store kept only in the page, and that Dispatch
 * has not acknowledged (`@legion/proof-editor/editing-session`). It stays after the editor and its
 * connection close, until the page itself goes, and is never shown as saved. Nothing while there
 * is none.
 */
export function UnsavedInput({ artifactId }: { readonly artifactId: string }): ReactNode {
  const entries = useSyncExternalStore(
    onUnsavedInput,
    useCallback(() => unsavedInputOf(artifactId), [artifactId])
  );
  if (entries.length === 0) {
    return null;
  }
  return (
    <section aria-label="Edits not saved" className="space-y-2 text-sm">
      <p className={dangerText} role="alert">
        Not saved: this browser could not keep these edits, and Dispatch has not confirmed them.
        Copy the text before you leave or reload this page.
      </p>
      <ul className="space-y-3">
        {entries.map((entry, index) => (
          <UnsavedInputEntry entry={entry} key={`${entry.from}-${index}`} />
        ))}
      </ul>
    </section>
  );
}
