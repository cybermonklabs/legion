import type { ReactNode } from "react";

import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
} from "../../theme/shell-classes";

export function ComposerDiscardPrompt({
  onDiscard,
  onKeep,
}: {
  readonly onDiscard: () => void;
  readonly onKeep: () => void;
}): ReactNode {
  return (
    <div
      className={`flex items-center gap-3 rounded-lg border p-2 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      role="alert"
    >
      <span>Discard draft?</span>
      <button className="font-semibold underline" onClick={onDiscard} type="button">
        Discard
      </button>
      <button className="underline" onClick={onKeep} type="button">
        Keep
      </button>
    </div>
  );
}
