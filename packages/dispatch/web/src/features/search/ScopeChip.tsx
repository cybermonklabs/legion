import { Chip } from "@legion/design/ui";
import type { ReactNode } from "react";

import { CONTROL } from "../../components/control-names";
import { bgTransparent, focusWithinBorder, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  surfaceBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { scopeWords } from "./bar-scope";
import type { BarScopeChip } from "./useBarScope";

export const BAR_DIALOG_LOOK =
  "flex h-[calc(100dvh_-_var(--spacing)*12_-_var(--dialog-foot,0px))] flex-col md:h-auto md:has-[[data-run-open]]:h-[80dvh]";

export const BOX_FRAME = `flex min-w-0 items-start gap-1 rounded-lg border p-1 ${borderStrong} ${surfaceBg} ${focusWithinBorder}`;

export const BOX_SIDE =
  "flex min-h-[30px] shrink-0 items-center gap-1 self-start touch-floor:min-h-11";

export const BOX_FIELD = `max-h-[calc(6lh+8px)] min-h-[30px] min-w-0 flex-1 resize-none overflow-y-auto px-2 py-1 text-sm leading-prose outline-none field-sizing-content touch-floor:py-3 ${bgTransparent} ${textPrimaryOnSurface}`;

export function ScopeChip({
  chip,
  describes,
  onWiden,
}: {
  readonly chip: BarScopeChip;
  readonly describes: string;
  readonly onWiden: () => void;
}): ReactNode {
  const words = (
    <span data-testid="search-scope" id={describes}>
      <span className="sr-only">Acting on </span>
      {scopeWords(chip.scope)}
    </span>
  );
  if (chip.widen === undefined) {
    return (
      <span
        className={`inline-flex h-7 max-w-60 min-w-0 items-center rounded-md border px-2 text-xs font-medium ${borderDefault} ${textSecondaryOnSurface}`}
        title={scopeWords(chip.scope)}
      >
        <span className="truncate">{words}</span>
      </span>
    );
  }
  const widen = chip.widen;
  return (
    <span className="inline-flex min-w-0 items-center">
      <span className="sr-only" data-testid="search-scope" id={describes}>
        Acting on {scopeWords(chip.scope)}
      </span>
      <Chip
        aria-label={`Act on the whole project, not ${scopeWords(chip.scope)}`}
        data-control={CONTROL.chip}
        label={scopeWords(chip.scope)}
        onClick={() => {
          widen();
          onWiden();
        }}
        removable
        size="compact"
        title={scopeWords(chip.scope)}
      />
    </span>
  );
}
