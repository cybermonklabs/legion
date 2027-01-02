import { nearestClip } from "@legion/design/ui";
import {
  type CSSProperties,
  type FocusEvent,
  type RefObject,
  useLayoutEffect,
  useState,
} from "react";

import { WINDOW_OVERSCAN } from "./list/overscan";
import { useWindowedRows } from "./windowed-rows";

export const MOST_CHOICES_DRAWN_WHOLE = 100;

const FIRST_LOOK = { height: 288, width: 294 };
const MOUSE_ROWS = { gap: 0, height: 28, inset: 0 };

export interface DrawnChoice {
  readonly place?: {
    readonly "aria-posinset": number;
    readonly "aria-setsize": number;
    readonly "data-index": number;
    readonly ref: (row: HTMLElement | null) => void;
    readonly style: CSSProperties;
  };
  readonly value: string;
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
  readonly drawn: readonly DrawnChoice[];
  readonly onBlur: () => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
} {
  const long = choices.length > MOST_CHOICES_DRAWN_WHOLE;
  const [look, setLook] = useState(MOUSE_ROWS);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const { mounted, virtualizer } = useWindowedRows({
    enabled: long,
    estimate: () => look.height,
    firstLook: FIRST_LOOK,
    gap: look.gap,
    inset: look.inset,
    kept: [active, focused].filter((value) => value !== undefined),
    keys: choices,
    list,
    overscan: WINDOW_OVERSCAN,
    scroller: () => (list.current === null ? null : nearestClip(list.current)),
    spaceInRows: true,
  });

  useLayoutEffect(() => {
    const row = long ? list.current?.querySelector("[data-index]") : null;
    if (row == null || list.current === null) return;
    const { height } = row.getBoundingClientRect();
    if (height === 0) return;
    const { paddingTop, rowGap } = getComputedStyle(list.current);
    const gap = Number.parseFloat(rowGap) || 0;
    const inset = Number.parseFloat(paddingTop) || 0;
    if (look !== MOUSE_ROWS && look.gap === gap && look.inset === inset) return;
    setLook({ gap, height: look === MOUSE_ROWS ? height : look.height, inset });
  });

  return {
    drawn: long
      ? mounted.map(({ index, key, spaceAfter, spaceBefore }) => ({
          place: {
            "aria-posinset": index + 1,
            "aria-setsize": choices.length,
            "data-index": index,
            ref: virtualizer.measureElement,
            style: {
              marginBottom: spaceAfter || undefined,
              marginTop: spaceBefore || undefined,
            },
          },
          value: key,
        }))
      : choices.map((value) => ({ value })),
    onBlur: () => setFocused(undefined),
    onFocus: ({ target }) => {
      const at = target.closest("[data-index]")?.getAttribute("data-index");
      setFocused(at == null ? undefined : choices[Number(at)]);
    },
  };
}
