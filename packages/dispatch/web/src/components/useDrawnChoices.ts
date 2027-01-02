import { nearestClip } from "@legion/design/ui";
import {
  defaultRangeExtractor,
  measureElement,
  useVirtualizer,
  type VirtualItem,
} from "@tanstack/react-virtual";
import {
  type CSSProperties,
  type FocusEvent,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { WINDOW_OVERSCAN } from "./list/overscan";

export const MOST_CHOICES_DRAWN_WHOLE = 100;

const FIRST_LOOK = { height: 288, width: 294 };
const MOUSE_ROW = { gap: 0, height: 28, start: 0 };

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
  after,
  before,
  list,
  show,
  values,
}: {
  readonly active: string | undefined;
  readonly after: number;
  readonly before: number;
  readonly list: RefObject<HTMLElement | null>;
  readonly show: (value: string) => void;
  readonly values: readonly string[];
}): {
  readonly choices: readonly DrawnChoice[];
  readonly onBlur: () => void;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
} {
  const long = values.length > MOST_CHOICES_DRAWN_WHOLE;
  const [row, setRow] = useState(MOUSE_ROW);
  const measured = row !== MOUSE_ROW;
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const kept = [active, focused].flatMap((value) => {
    const at = value === undefined ? -1 : values.indexOf(value);
    return at === -1 ? [] : [at];
  });
  const getItemKey = useCallback((index: number) => values[index] ?? index, [values]);
  const view = useVirtualizer<HTMLElement, HTMLElement>({
    count: long ? values.length : 0,
    enabled: long,
    estimateSize: () => row.height,
    gap: row.gap,
    getItemKey,
    getScrollElement: () => (list.current === null ? null : nearestClip(list.current)),
    initialRect: FIRST_LOOK,
    measureElement: (element, entry, virtualizer) =>
      measureElement(element, entry, virtualizer) || row.height,
    overscan: WINDOW_OVERSCAN,
    rangeExtractor: (range) =>
      [...new Set([...defaultRangeExtractor(range), ...kept])].sort((left, right) => left - right),
    scrollMargin: row.start,
  });
  const items = long ? view.getVirtualItems() : [];
  const [first] = items;
  const last = items.at(-1);

  useLayoutEffect(() => {
    if (first === undefined || list.current === null) return;
    const drawn = list.current.querySelector(`[data-index="${first.index}"]`);
    const box = nearestClip(list.current);
    if (drawn === null || box === null) return;
    const { height, top } = drawn.getBoundingClientRect();
    if (height === 0) return;
    const boxTop = box.getBoundingClientRect().top + box.clientTop;
    const next = {
      gap: Number.parseFloat(getComputedStyle(list.current).rowGap) || 0,
      height: measured ? row.height : height,
      start: top - boxTop + box.scrollTop - (first.start - row.start),
    };
    if (!measured || Math.abs(next.start - row.start) >= 1 || Math.abs(next.gap - row.gap) >= 1)
      setRow(next);
  });

  const seen = useRef<{
    active: string | undefined;
    drawn: ReadonlySet<string>;
    measured: boolean;
  } | null>(null);
  useLayoutEffect(() => {
    const was = seen.current;
    const drawn = new Set(items.map(({ index }) => values[index] ?? ""));
    seen.current = { active, drawn, measured };
    if (!long || was === null || active === undefined) return;
    const moved = was.active !== active && !was.drawn.has(active);
    if (moved || (measured && !was.measured)) show(active);
  });

  const spaceBefore = (item: VirtualItem, at: number) => {
    const prior = items[at - 1];
    return prior === undefined ? item.start - row.start : item.start - prior.end - row.gap;
  };
  return {
    choices: long
      ? items.map((item, at) => ({
          place: {
            "aria-posinset": before + item.index + 1,
            "aria-setsize": before + values.length + after,
            "data-index": item.index,
            ref: view.measureElement,
            style: {
              marginBottom:
                item === last ? view.getTotalSize() - (item.end - row.start) : undefined,
              marginTop: spaceBefore(item, at) || undefined,
            },
          },
          value: values[item.index] ?? "",
        }))
      : values.map((value) => ({ value })),
    onBlur: () => setFocused(undefined),
    onFocus: ({ target }) => {
      const at = target.closest("[data-index]")?.getAttribute("data-index");
      setFocused(at == null ? undefined : values[Number(at)]);
    },
  };
}
