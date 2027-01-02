import { Button } from "@legion/design/ui";
import {
  onUnsavedInput,
  type UnsavedEntry,
  unsavedInputOf,
} from "@legion/proof-editor/editing-session";
import { type ReactNode, useCallback, useSyncExternalStore } from "react";
import { exactTimeLabel } from "../../components/list/age";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { occurrenceKeys } from "../../lib/occurrence-keys";
import { textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, pressClearanceAbove, textSecondaryOnSurface } from "../../theme/shell-classes";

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
        <div className={`flex items-center justify-end gap-2 pr-1 ${pressClearanceAbove}`}>
          <p
            className={`text-xs ${typeof status === "object" ? dangerText : textSecondaryOnSurface}`}
            role="status"
          >
            {said}
          </p>
          <Button onClick={() => copy(text)} variant="secondary-compact">
            Copy text
          </Button>
        </div>
      )}
    </li>
  );
}

export function UnsavedInput({ artifactId }: { readonly artifactId: string }): ReactNode {
  const entries = useSyncExternalStore(
    onUnsavedInput,
    useCallback(() => unsavedInputOf(artifactId), [artifactId])
  );
  if (entries.length === 0) {
    return null;
  }
  const keys = occurrenceKeys(entries, ({ from }) => String(from));
  return (
    <section aria-label="Edits not saved" className="space-y-2 text-sm">
      <p className={dangerText} role="alert">
        Not saved: this browser could not keep these edits, and Dispatch has not confirmed them.
        Copy the text before you leave or reload this page.
      </p>
      <ul className="space-y-3">
        {entries.map((entry, index) => (
          <UnsavedInputEntry entry={entry} key={keys[index]} />
        ))}
      </ul>
    </section>
  );
}
