export interface StripBucket {
  readonly bucket: number;
  readonly compactions: number;
  readonly units: number;
}

export interface StripAxis {
  readonly bucketMs: number;
  readonly end: number;
  readonly start: number;
}

export interface StripSpan {
  readonly from: number;
  readonly left: number;
  readonly to: number;
  readonly units: number;
  readonly width: number;
}

export interface StripMark {
  readonly at: number;
  readonly count: number;
  readonly left: number;
}

export interface StripTick {
  readonly at: number;
  readonly left: number;
}

export const QUIET_AFTER_MS = 30 * 60_000;

export function stripAxis(
  window: { readonly from: string; readonly to: string },
  bucketMs: number,
  observedAt: string
): StripAxis {
  const start = Date.parse(window.from);
  const to = Date.parse(window.to);
  const seen = Date.parse(observedAt);
  const end = Number.isNaN(seen) ? to : Math.min(to, seen);
  return { bucketMs: Math.max(1, bucketMs), end: Math.max(end, start + 1), start };
}

export function leftOf(axis: StripAxis, at: number): number {
  const clamped = Math.min(axis.end, Math.max(axis.start, at));
  return (axis.end - clamped) / (axis.end - axis.start);
}

function bucketStart(axis: StripAxis, bucket: number): number {
  return axis.start + bucket * axis.bucketMs;
}

function bucketEnd(axis: StripAxis, bucket: number): number {
  return Math.min(axis.end, bucketStart(axis, bucket + 1));
}

export function stripSpans(axis: StripAxis, buckets: readonly StripBucket[]): StripSpan[] {
  const ordered = buckets
    .filter((one) => one.units > 0 && bucketStart(axis, one.bucket) < axis.end)
    .sort((a, b) => a.bucket - b.bucket);
  const spans: { first: number; last: number; units: number }[] = [];
  for (const one of ordered) {
    const units = one.units;
    const open = spans.at(-1);
    if (open !== undefined && open.last === one.bucket - 1 && open.units === units) {
      open.last = one.bucket;
    } else {
      spans.push({ first: one.bucket, last: one.bucket, units });
    }
  }
  return spans.map(({ first, last, units }) => {
    const from = bucketStart(axis, first);
    const to = bucketEnd(axis, last);
    const left = leftOf(axis, to);
    return { from, left, to, units, width: leftOf(axis, from) - left };
  });
}

export function stripMarks(axis: StripAxis, buckets: readonly StripBucket[]): StripMark[] {
  return buckets
    .filter((one) => one.compactions > 0 && bucketStart(axis, one.bucket) < axis.end)
    .sort((a, b) => a.bucket - b.bucket)
    .map((one) => {
      const at = (bucketStart(axis, one.bucket) + bucketEnd(axis, one.bucket)) / 2;
      return { at, count: one.compactions, left: leftOf(axis, at) };
    });
}

export function lastActiveAt(axis: StripAxis, buckets: readonly StripBucket[]): number | null {
  let last: number | null = null;
  for (const one of buckets) {
    if (one.units <= 0 || bucketStart(axis, one.bucket) >= axis.end) continue;
    const end = bucketEnd(axis, one.bucket);
    if (last === null || end > last) last = end;
  }
  return last;
}

export function quietSince(
  axis: StripAxis,
  buckets: readonly StripBucket[],
  lastEventAt: string | null = null
): number | null {
  const stepped = lastEventAt === null ? Number.NaN : Date.parse(lastEventAt);
  const active = lastActiveAt(axis, buckets);
  const since =
    Number.isNaN(stepped) || active === null
      ? Number.isNaN(stepped)
        ? active
        : stepped
      : stepped >= active - axis.bucketMs
        ? stepped
        : active;
  if (since === null) return axis.start;
  return axis.end - since >= QUIET_AFTER_MS ? since : null;
}

const TICK_STEPS_H = [1, 2, 3, 6, 12, 24, 48] as const;

const NOW_LABEL_SHARE = 0.14;

export function stripTicks(axis: StripAxis, most = 5): StripTick[] {
  const span = axis.end - axis.start;
  const hour = 3_600_000;
  const step = (TICK_STEPS_H.find((hours) => span / (hours * hour) <= most) ?? 48) * hour;
  const offset = new Date(axis.end).getTimezoneOffset() * 60_000;
  const ticks: StripTick[] = [];
  let at = Math.floor((axis.end - offset) / step) * step + offset;
  if (axis.end - at < span * NOW_LABEL_SHARE) at -= step;
  for (; at > axis.start; at -= step) ticks.push({ at, left: leftOf(axis, at) });
  return ticks;
}
