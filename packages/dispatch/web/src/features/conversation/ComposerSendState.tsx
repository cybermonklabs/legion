import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { DISCARD_DRAFT_LABEL } from "./composer-words";
import { keptAwayLine } from "./KeptReply";
import { type AwayDraft, awayKey } from "./unsent-drafts";
import type { DraftHomes } from "./useDraftHomes";

export function ComposerRefusalRow({
  children,
  discards,
  onDiscard,
}: {
  readonly children: ReactNode;
  readonly discards: boolean;
  readonly onDiscard: () => void;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-center gap-3">
      {children}
      {discards ? (
        <div className="flex items-center any-pointer-coarse:min-h-11">
          <Button onClick={onDiscard} variant="link-danger" wrap>
            {DISCARD_DRAFT_LABEL}
          </Button>
        </div>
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
