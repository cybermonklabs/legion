import { nearestClip } from "@legion/design/ui";
import { type FocusEvent, type RefObject, useLayoutEffect, useRef, useState } from "react";

import { WINDOW_OVERSCAN } from "./list/overscan";
import { placeOf, type RowPlace, type RowsVirtualizer, useWindowedRows } from "./windowed-rows";

export const MOST_CHOICES_DRAWN_WHOLE = 100;

const FIRST_LOOK = { height: 288, width: 294 };
const MOUSE_ROWS = { gap: 0, height: 28, inset: 0 };

export interface DrawnChoice {
  readonly place: Partial<RowPlace>;
  readonly value: string;
}

function keepInSight(virtualizer: RowsVirtualizer, marked: number): void {
  const row = virtualizer.measurementsCache[marked];
  const top = virtualizer.scrollOffset ?? 0;
  const inSight =
    row !== undefined && row.end > top && row.start < top + (virtualizer.scrollRect?.height ?? 0);
  virtualizer.shouldAdjustScrollPositionOnItemSizeChange = inSight
    ? ({ index }: { readonly index: number }) => index < marked
    : undefined;
}

export function useDrawnChoices({
  active,
  choices,
  list,
}: {
  readonly active: string | undefined;
  readonly choices: readonly string[];
  readonly list: RefObject<HTMLElement | null>;
}): {
  readonly className: string;
  readonly drawn: readonly DrawnChoice[];
  readonly onBlur: () => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
} {
  const long = choices.length > MOST_CHOICES_DRAWN_WHOLE;
  const [look, setLook] = useState(MOUSE_ROWS);
  const focused = useRef<string | undefined>(undefined);
  const { mounted, virtualizer } = useWindowedRows({
    enabled: long,
    estimate: () => look.height,
    firstLook: FIRST_LOOK,
    gap: look.gap,
    inset: look.inset,
    kept: [active, focused.current].filter((value) => value !== undefined),
    keys: choices,
    list,
    overscan: WINDOW_OVERSCAN,
    scroller: () => (list.current === null ? null : nearestClip(list.current)),
    spaceInRows: true,
  });
  keepInSight(virtualizer, active === undefined ? -1 : choices.indexOf(active));

  useLayoutEffect(() => {
    const row = list.current?.querySelector("[data-index]");
    if (row == null || list.current === null) return;
    const { height } = row.getBoundingClientRect();
    if (height === 0) return;
    const { paddingTop, rowGap } = getComputedStyle(list.current);
    const gap = Number.parseFloat(rowGap) || 0;
    const inset = Number.parseFloat(paddingTop) || 0;
    const measured = look !== MOUSE_ROWS;
    const same = look.gap === gap && look.inset === inset && (measured || look.height === height);
    if (same && (measured || !long)) return;
    setLook({ gap, height: measured ? look.height : height, inset });
  });

  return {
    className: "flow-root",
    drawn: long
      ? mounted.map((row) => ({
          place: placeOf(row, choices.length, virtualizer.measureElement),
          value: row.key,
        }))
      : choices.map((value, index) => ({ place: { "data-index": index }, value })),
    onBlur: () => {
      focused.current = undefined;
    },
    onFocus: ({ target }) => {
      const at = target.closest("[data-index]")?.getAttribute("data-index");
      focused.current = at == null ? undefined : choices[Number(at)];
    },
  };
}
