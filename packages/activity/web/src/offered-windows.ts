/**
 * The windows the window control offers, in its order. Each page reads all of them ahead
 * after drawing its first answer, so a window change can show the cached answer immediately.
 */
export const offeredWindows = [
  { hours: 24, label: "Last 24 hours", name: "24-hour window" },
  { hours: 168, label: "Last 7 days", name: "7-day window" },
] as const;
