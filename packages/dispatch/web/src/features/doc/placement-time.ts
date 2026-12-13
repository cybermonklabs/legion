export const PLACEMENT_PARTS = ["observer", "read", "publication", "cards", "sizes"] as const;
export type PlacementPart = (typeof PLACEMENT_PARTS)[number];
export type PlacementToken = { part: PlacementPart; start: number };
export type PlacementInterval = PlacementToken & { end: number };
export type PlacementParts = Record<PlacementPart, number>;
export type PlacementReading = { total: number; parts: PlacementParts; counts: PlacementParts };
export type PlacementSummary = PlacementReading & {
  presses: PlacementReading[];
  outside: PlacementReading;
  unfinished: readonly PlacementToken[];
};

const collector = {
  enabled: false,
  intervals: [] as PlacementInterval[],
  unfinished: new Set<PlacementToken>(),
  /** Each part's callbacks since the page loaded, outside the phases too: a ResizeObserver reports
   *  each box once as it starts to watch it, so the card stacks' size count is above 0 once cards
   *  mount, and a phase count of 0 then means the part did not run in that phase. */
  sinceLoad: emptyParts(),
};

declare global {
  interface Window {
    __dispatchPlacementTimingEnabled?: boolean;
    __dispatchPlacementTiming?: typeof collector;
  }
}

if (typeof window !== "undefined") window.__dispatchPlacementTiming = collector;

export function beginPlacementWork(part: PlacementPart): PlacementToken | undefined {
  if (typeof window !== "undefined" && window.__dispatchPlacementTimingEnabled) {
    collector.sinceLoad[part] += 1;
  }
  if (!collector.enabled) return undefined;
  const token = { part, start: performance.now() };
  collector.unfinished.add(token);
  return token;
}

export function endPlacementWork(token: PlacementToken | undefined): void {
  if (token === undefined) return;
  if (!collector.unfinished.delete(token) || !collector.enabled) return;
  collector.intervals.push({ ...token, end: performance.now() });
}

export function recordPlacementObserver(start: number, end: number): void {
  collector.sinceLoad.observer += 1;
  if (collector.enabled) collector.intervals.push({ part: "observer", start, end });
}

function emptyParts(): PlacementParts {
  return { observer: 0, read: 0, publication: 0, cards: 0, sizes: 0 };
}

function emptyReading(): PlacementReading {
  return { total: 0, parts: emptyParts(), counts: emptyParts() };
}

/** Each interval belongs to the press whose keydown precedes its start, until the next keydown;
 *  the final window ends at phase idle. Peer-driven work follows the same rule. Per-part times
 *  are exclusive: overlapping intervals give their overlap to the innermost open interval, the
 *  last started or, at an equal start, the one that ends first, so nested observer, publication,
 *  render and card-size work contributes only once to a press's sum. */
export function summarizePlacementWork(
  intervals: readonly PlacementInterval[],
  downs: readonly number[],
  phaseStart: number,
  phaseEnd: number,
  unfinished: readonly PlacementToken[] = []
): PlacementSummary {
  const measured = intervals.filter(({ start }) => start >= phaseStart && start < phaseEnd);
  const events = measured.flatMap(({ start, end }, index) => [
    { at: start, index, opening: true },
    { at: end, index, opening: false },
  ]);
  // An interval is recorded as it ends, so at an equal start, which a coarse clock gives a nested
  // span, the one that ends later opens first, as the outer one.
  events.sort(
    (a, b) =>
      a.at - b.at ||
      Number(b.opening) - Number(a.opening) ||
      (a.opening ? measured[b.index].end - measured[a.index].end : 0) ||
      a.index - b.index
  );
  const exclusive = measured.map(() => 0);
  const active: number[] = [];
  let previous = phaseStart;
  for (const event of events) {
    const owner = active.at(-1);
    if (owner !== undefined) exclusive[owner] += event.at - previous;
    previous = event.at;
    if (event.opening) active.push(event.index);
    else active.splice(active.indexOf(event.index), 1);
  }
  const summary: PlacementSummary = {
    ...emptyReading(),
    presses: downs.map(emptyReading),
    outside: emptyReading(),
    unfinished: unfinished.filter(({ start }) => start >= phaseStart && start < phaseEnd),
  };
  for (const [index, { part, start }] of measured.entries()) {
    let press = downs.length - 1;
    while (press >= 0 && downs[press] > start) press -= 1;
    const reading = press < 0 ? summary.outside : summary.presses[press];
    const duration = exclusive[index];
    reading.total += duration;
    reading.parts[part] += duration;
    reading.counts[part] += 1;
    summary.total += duration;
    summary.parts[part] += duration;
    summary.counts[part] += 1;
  }
  for (const { part, start } of summary.unfinished) {
    let press = downs.length - 1;
    while (press >= 0 && downs[press] > start) press -= 1;
    const reading = press < 0 ? summary.outside : summary.presses[press];
    reading.counts[part] += 1;
    summary.counts[part] += 1;
  }
  return summary;
}
