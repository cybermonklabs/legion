/**
 * The windows the window control offers, in its order. Each page reads all of them ahead
 * (`useReadAhead` in window-change.tsx), so a change from one to another shows its data from the
 * cache. A file of its own, with no React, because perf/speed-verdict.ts reads it too.
 */
export const offeredWindows = [
  { hours: 24, label: "Last 24 hours", name: "24-hour window" },
  { hours: 168, label: "Last 7 days", name: "7-day window" },
] as const;
