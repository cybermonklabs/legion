import type { ActivityPhase, Span } from "../shared/timeline";

export function observedSpans(raw: Span[], windowStart: number, windowEnd: number): Span[] {
  const spans: Span[] = [];
  const last = new Map<ActivityPhase, Span>();
  raw.sort((a, b) => a[0] - b[0] || a[1] - b[1]);
  for (const [from, to, phase] of raw) {
    if (to < windowStart || from >= windowEnd || to < from) continue;
    const start = Math.max(windowStart, from);
    const end = Math.min(windowEnd, to);
    const previous = last.get(phase);
    if (previous && previous[1] >= start) previous[1] = Math.max(previous[1], end);
    else {
      const span: Span = [start, end, phase];
      spans.push(span);
      last.set(phase, span);
    }
  }
  return spans;
}
