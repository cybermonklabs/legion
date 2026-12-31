import { Button, IconButton, Tooltip } from "@legion/design/ui";
import type { ReactNode } from "react";
import { dsGhostControl } from "../../../components/design-controls";
import { textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault } from "../../../theme/shell-classes";
import { MOD_KEY_LABEL } from "../../shell/keymap";
import { HISTORY_LABEL } from "../history/history-route";

const SIDE_LABEL = "Keep at the side";

function PinIcon(): ReactNode {
  return (
    <svg aria-hidden="true" className="size-4" fill="none" viewBox="0 0 16 16">
      <path
        d="M5 2.5h6v3l1.5 2v1H9v4.75L8 14.5l-1-1.25V8.5H3.5v-1L5 5.5z"
        stroke="currentColor"
        strokeLinejoin="round"
        strokeWidth="1.25"
      />
    </svg>
  );
}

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
          <button
            aria-label={SIDE_LABEL}
            className={`${dsGhostControl} w-7 justify-center px-0 pointer-coarse:w-9`}
            onClick={onSide}
            type="button"
          >
            <PinIcon />
          </button>
        </Tooltip>
      )}
      <IconButton icon="close" label="Close" onClick={onClose} />
    </div>
  );
}
