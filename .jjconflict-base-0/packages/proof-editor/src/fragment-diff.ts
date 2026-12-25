import type { Fragment } from "@milkdown/kit/prose/model";

export function fragmentDiff(
  a: Fragment,
  b: Fragment
): { start: number; endA: number; endB: number } | null {
  const start = a.findDiffStart(b);
  const end = start === null ? null : a.findDiffEnd(b);
  if (start === null || end === null) return null;
  const overlap = Math.max(0, start - Math.min(end.a, end.b));
  return { start, endA: end.a + overlap, endB: end.b + overlap };
}
