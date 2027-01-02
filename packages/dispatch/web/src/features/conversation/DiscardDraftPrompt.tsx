import { Button, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
} from "../../theme/shell-classes";
import type { TONES } from "./composer-look";

export function DiscardDraftPrompt({
  onDiscard,
  onKeep,
}: {
  onDiscard: () => void;
  onKeep: () => void;
}): ReactNode {
  return (
    <div
      className={`flex items-center gap-3 rounded-lg border p-2 text-sm ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      role="alert"
    >
      <span>Discard draft?</span>
      <Button onClick={onDiscard} variant="link-danger">
        Discard
      </Button>
      <Button onClick={onKeep} variant="link">
        Keep
      </Button>
    </div>
  );
}

export function ComposerDiscardQuestion({
  confirming,
  onDiscard,
  onKeep,
  palette,
}: {
  readonly confirming: boolean;
  readonly onDiscard: () => void;
  readonly onKeep: () => void;
  readonly palette: keyof typeof TONES;
}): ReactNode {
  return confirming ? (
    <PaletteScope name={palette === "page" ? "page" : null}>
      <DiscardDraftPrompt onDiscard={onDiscard} onKeep={onKeep} />
    </PaletteScope>
  ) : null;
}
