import { Button, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

import type { TONES } from "./composer-look";
import { DISCARD_DRAFT_LABEL } from "./composer-words";
import { keptAwayLine } from "./KeptReply";
import { type AwayDraft, awayKey } from "./unsent-drafts";
import type { DraftHomes } from "./useDraftHomes";

export function ComposerRefusalRow({
  children,
  discards,
  onDiscard,
  palette,
}: {
  readonly children: ReactNode;
  readonly discards: boolean;
  readonly onDiscard: () => void;
  readonly palette: keyof typeof TONES;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-center gap-3">
      {children}
      {discards ? (
        <PaletteScope name={palette === "page" ? "page" : null}>
          <div className="flex items-center any-pointer-coarse:min-h-11">
            <Button onClick={onDiscard} variant="link-danger" wrap>
              {DISCARD_DRAFT_LABEL}
            </Button>
          </div>
        </PaletteScope>
      ) : null}
    </div>
  );
}

export function ComposerSendState({
  children,
  keptAway,
  landedElsewhere,
  quietTone,
}: {
  readonly children: ReactNode;
  readonly keptAway: readonly AwayDraft[];
  readonly landedElsewhere: DraftHomes["landedElsewhere"];
  readonly quietTone: string;
}): ReactNode {
  return (
    <>
      {landedElsewhere.map(({ key, text }) => (
        <p className={`text-sm ${quietTone}`} key={key} role="status">
          {text}
        </p>
      ))}
      {children}
      {keptAway.map((away) => (
        <p className={`text-sm ${quietTone}`} key={awayKey(away)} role="status">
          {keptAwayLine(away)}
        </p>
      ))}
    </>
  );
}
