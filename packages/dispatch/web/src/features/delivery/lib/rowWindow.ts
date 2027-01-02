export const OVERSCAN_ROWS = 12;

export type MeasuredHeights = ReadonlyMap<string, number>;

export interface RowWindow {
  readonly tops: readonly number[];
  readonly height: number;
  readonly first: number;
  readonly last: number;
  readonly drawn: readonly number[];
}

function rowCovering(tops: readonly number[], rowCount: number, offset: number): number {
  let low = 0;
  let high = rowCount - 1;
  while (low < high) {
    const middle = Math.ceil((low + high) / 2);
    if ((tops[middle] ?? 0) <= offset) low = middle;
    else high = middle - 1;
  }
  return Math.max(0, low);
}

function rowFrom(tops: readonly number[], rowCount: number, offset: number): number {
  let low = 0;
  let high = rowCount;
  while (low < high) {
    const middle = (low + high) >> 1;
    if ((tops[middle] ?? 0) < offset) low = middle + 1;
    else high = middle;
  }
  return low;
}

export function rowWindow({
  estimate,
  kept,
  keys,
  measured,
  scrollTop,
  viewportHeight,
}: {
  keys: readonly string[];
  measured: MeasuredHeights;
  estimate: number;
  scrollTop: number;
  viewportHeight: number;
  kept?: ReadonlySet<string>;
}): RowWindow {
  const rowCount = keys.length;
  const tops: number[] = new Array<number>(rowCount + 1);
  let top = 0;
  for (let index = 0; index < rowCount; index += 1) {
    tops[index] = top;
    top += measured.get(keys[index] ?? "") ?? estimate;
  }
  tops[rowCount] = top;
  const first = Math.max(0, rowCovering(tops, rowCount, scrollTop) - OVERSCAN_ROWS);
  const last = Math.min(
    rowCount,
    rowFrom(tops, rowCount, scrollTop + viewportHeight) + OVERSCAN_ROWS
  );
  const drawn: number[] = [];
  for (let index = 0; index < rowCount; index += 1) {
    const inRange = index >= first && index < last;
    if (inRange || kept?.has(keys[index] ?? "") === true) drawn.push(index);
  }
  return { drawn, first, height: top, last, tops };
}

export function withMeasuredHeights(
  measured: MeasuredHeights,
  heights: Iterable<readonly [string, number]>
): MeasuredHeights {
  let next: Map<string, number> | null = null;
  for (const [key, height] of heights) {
    if (height <= 0 || measured.get(key) === height) continue;
    next ??= new Map(measured);
    next.set(key, height);
  }
  return next ?? measured;
}
