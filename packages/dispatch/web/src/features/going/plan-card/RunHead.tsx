import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault, textMutedOnSurface } from "../../../theme/shell-classes";
import { HISTORY_LABEL } from "../history/history-route";

export function RunHead({
  issue,
  onClose,
  onHistory,
  onSide,
  title,
}: {
  readonly issue: string | undefined;
  readonly onClose: () => void;
  readonly onHistory?: () => void;
  readonly onSide?: () => void;
  readonly title: string;
}): ReactNode {
  return (
    <div
      className={`flex min-w-0 shrink-0 flex-wrap items-start gap-x-3 gap-y-2 border-b px-3 py-2 md:items-center ${borderDefault}`}
      data-plan-head=""
    >
      <h2
        className={`min-w-0 flex-1 text-sm font-semibold max-md:basis-full md:flex md:items-baseline md:gap-2 ${textPrimaryOnSurface}`}
      >
        <span className="line-clamp-2 md:block md:min-w-0 md:truncate">{title}</span>
        {issue === undefined ? null : (
          <span className={`block font-normal md:shrink-0 ${textMutedOnSurface}`}>
            on the issue {issue}
          </span>
        )}
      </h2>
      {onSide === undefined ? null : (
        <Button onClick={onSide} variant="secondary-compact">
          Keep at the side
        </Button>
      )}
      {onHistory === undefined ? null : (
        <Button data-plan-history="" onClick={onHistory} variant="secondary-compact">
          {HISTORY_LABEL}
        </Button>
      )}
      <Button onClick={onClose} variant="secondary-compact">
        Close
      </Button>
    </div>
  );
}
