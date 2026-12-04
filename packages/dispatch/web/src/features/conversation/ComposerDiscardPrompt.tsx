import type { ReactNode, RefObject } from "react";

import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
} from "../../theme/shell-classes";

export function ComposerDiscardPrompt({
  confirming,
  lastFocusedField,
  onDiscard,
  onDismiss,
}: {
  readonly confirming: boolean;
  readonly lastFocusedField: RefObject<HTMLElement | null>;
  readonly onDiscard: () => void;
  readonly onDismiss: () => void;
}): ReactNode {
  if (!confirming) return null;
  return (
    <div
      className={`flex items-center gap-3 rounded-lg border p-2 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      role="alert"
    >
      <span>Discard draft?</span>
      <button className="font-semibold underline" onClick={onDiscard} type="button">
        Discard
      </button>
      <button
        className="underline"
        onClick={() => {
          onDismiss();
          lastFocusedField.current?.focus();
        }}
        type="button"
      >
        Keep
      </button>
    </div>
  );
}
