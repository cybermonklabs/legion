import { IconButton } from "@legion/design/ui";
import type { ReactNode } from "react";

import {
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";

export interface QueuedFollowUp {
  readonly cancel: () => void;
  readonly words: string;
}

export const QUEUED_WORDS = "Sends when this run ends";

export function QueuedWords({
  queued,
}: {
  readonly queued: QueuedFollowUp | undefined;
}): ReactNode {
  if (queued === undefined) return null;
  return (
    <div className="flex shrink-0 px-3 pb-2" data-queued-words="">
      <div
        className={`flex max-w-full min-w-0 items-start gap-2 rounded-lg py-2 pr-1 pl-3 ${surfaceMutedBg}`}
      >
        <div className="min-w-0">
          <p className={`whitespace-pre-line break-words text-sm ${textSecondaryOnSurface}`}>
            {queued.words}
          </p>
          <p className={`text-xs ${textMutedOnSurfaceMuted}`}>{QUEUED_WORDS}</p>
        </div>
        <IconButton icon="close" label="Do not send these words" onClick={queued.cancel} />
      </div>
    </div>
  );
}
