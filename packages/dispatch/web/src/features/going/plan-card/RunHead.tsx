import { Button, IconButton, Tooltip } from "@legion/design/ui";
import type { ReactNode } from "react";
import { MOD_KEY_LABEL } from "../../../hooks/keymap";
import { textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault } from "../../../theme/shell-classes";
import { HISTORY_LABEL } from "../history/history-route";

const SIDE_LABEL = "Keep at the side";

export function RunHead({
  onClose,
  onHistory,
  onNew,
  onSide,
  title,
}: {
  readonly onClose: () => void;
  readonly onHistory?: () => void;
  readonly onNew?: () => void;
  readonly onSide?: () => void;
  readonly title: string;
}): ReactNode {
  return (
    <div
      className={`flex min-w-0 shrink-0 flex-wrap items-center gap-2 border-b px-3 py-2 ${borderDefault}`}
      data-plan-head=""
    >
      <h2
        className={`min-w-0 flex-1 truncate text-sm font-semibold max-md:basis-full ${textPrimaryOnSurface}`}
        title={title}
      >
        {title}
      </h2>
      {onHistory === undefined ? null : (
        <Button data-plan-history="" onClick={onHistory} variant="secondary-compact">
          {HISTORY_LABEL}
        </Button>
      )}
      {onNew === undefined ? null : (
        <Button aria-label="New conversation" onClick={onNew} variant="secondary-compact">
          New
        </Button>
      )}
      {onSide === undefined ? null : (
        <Tooltip label={SIDE_LABEL} shortcut={`${MOD_KEY_LABEL} Shift K`}>
          <IconButton icon="pin" label={SIDE_LABEL} onClick={onSide} />
        </Tooltip>
      )}
      <IconButton icon="close" label="Close" onClick={onClose} />
    </div>
  );
}
