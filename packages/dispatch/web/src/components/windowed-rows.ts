import {
  defaultRangeExtractor,
  measureElement,
  observeElementOffset,
  type Range,
  useVirtualizer,
  useWindowVirtualizer,
  type Virtualizer,
} from "@tanstack/react-virtual";
import { type CSSProperties, type RefObject, useCallback, useLayoutEffect, useState } from "react";

import { scrollportTop, whereTheReaderIs } from "../lib/readers-place";

export type RowsVirtualizer = Virtualizer<Window, Element> | Virtualizer<HTMLElement, Element>;

export interface MountedRow {
  readonly index: number;
  readonly key: string;
  readonly spaceBefore: number;
  readonly spaceAfter: number;
}

export interface RowPlace {
  readonly "aria-posinset": number;
  readonly "aria-setsize": number;
  readonly "data-index": number;
  readonly ref: (row: Element | null) => void;
  readonly style: CSSProperties;
}

export function placeOf(
  { index, spaceAfter, spaceBefore }: MountedRow,
  setSize: number,
  measure: (row: Element | null) => void
): RowPlace {
  return {
    "aria-posinset": index + 1,
    "aria-setsize": setSize,
    "data-index": index,
    ref: measure,
    style: { marginBottom: spaceAfter || undefined, marginTop: spaceBefore || undefined },
  };
}

export function drawnOrKnownHeight(
  row: Element,
  entry: ResizeObserverEntry | undefined,
  virtualizer: RowsVirtualizer
): number {
  const drawn = measureElement(row, entry, virtualizer);
  if (drawn > 0) return drawn;
  const index = virtualizer.indexFromElement(row);
  const { estimateSize, getItemKey } = virtualizer.options;
  return virtualizer.itemSizeCache.get(getItemKey(index)) ?? estimateSize(index);
}

const observeFromWhereItStands: typeof observeElementOffset<HTMLElement> = (box, report) => {
  report(whereTheReaderIs(box.scrollElement), false);
  return observeElementOffset(box, report);
};

export interface WindowedRowsOptions {
  readonly alsoAbove?: (index: number) => boolean;
  readonly enabled?: boolean;
  readonly estimate: (index: number) => number;
  readonly firstLook?: { readonly height: number; readonly width: number } | undefined;
  readonly gap?: number;
  readonly heightOf?: typeof drawnOrKnownHeight;
  readonly inset?: number;
  readonly kept?: readonly string[];
  readonly keys: readonly string[];
  readonly list: RefObject<HTMLElement | null>;
  readonly mounts?: boolean;
  readonly overscan: number;
  readonly scroller?: () => HTMLElement | null;
  readonly spaceInRows?: boolean;
}

export interface WindowedRows {
  readonly margin: number;
  readonly mounted: readonly MountedRow[];
  readonly paddingBottom: number;
  readonly paddingTop: number;
  readonly virtualizer: RowsVirtualizer;
}

export function useWindowedRows({
  alsoAbove,
  enabled = true,
  estimate,
  firstLook,
  gap = 0,
  heightOf = drawnOrKnownHeight,
  inset = 0,
  kept = [],
  keys,
  list,
  mounts = true,
  overscan,
  scroller,
  spaceInRows = false,
}: WindowedRowsOptions): WindowedRows {
  const [margin, setMargin] = useState(0);
  const getItemKey = useCallback((index: number) => keys[index] ?? index, [keys]);
  const keptRows = kept.map((key) => keys.indexOf(key)).filter((index) => index !== -1);
  const shared = {
    count: keys.length,
    estimateSize: estimate,
    gap,
    getItemKey,
    initialRect: firstLook,
    measureElement: heightOf,
    overscan,
    rangeExtractor: (range: Range) => {
      const drawn = [...(mounts ? defaultRangeExtractor(range) : []), ...keptRows];
      const above =
        alsoAbove === undefined
          ? []
          : [...keys.keys()].slice(0, Math.max(0, ...drawn)).filter(alsoAbove);
      return [...new Set([...above, ...drawn])].sort((left, right) => left - right);
    },
    scrollMargin: margin,
  };
  const page = useWindowVirtualizer({ ...shared, enabled: enabled && scroller === undefined });
  const box = useVirtualizer<HTMLElement, Element>({
    ...shared,
    enabled: enabled && scroller !== undefined,
    getScrollElement: () => scroller?.() ?? null,
    observeElementOffset: observeFromWhereItStands,
  });
  const virtualizer = scroller === undefined ? page : box;

  useLayoutEffect(() => {
    const node = list.current;
    if (!enabled || node === null) return;
    const scrollBox = scroller?.() ?? null;
    const start =
      node.getBoundingClientRect().top +
      inset -
      scrollportTop(scrollBox) +
      whereTheReaderIs(scrollBox);
    if (Math.abs(start - margin) >= 1) setMargin(start);
  });

  const items = virtualizer.getVirtualItems();
  const first = items[0];
  const last = items.at(-1);
  const above = first === undefined ? virtualizer.getTotalSize() : first.start - margin;
  const below = last === undefined ? 0 : virtualizer.getTotalSize() - (last.end - margin);
  const inRows = spaceInRows && first !== undefined;
  return {
    margin,
    mounted: items.map((item, at) => {
      const before = items[at - 1];
      return {
        index: item.index,
        key: keys[item.index] ?? "",
        spaceAfter: inRows && item === last ? below : 0,
        spaceBefore:
          before !== undefined ? Math.max(0, item.start - before.end - gap) : inRows ? above : 0,
      };
    }),
    paddingBottom: inRows ? 0 : below,
    paddingTop: inRows ? 0 : above,
    virtualizer,
  };
}
