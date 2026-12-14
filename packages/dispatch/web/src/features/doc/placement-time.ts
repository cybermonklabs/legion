export type PlacementPart = "observer" | "read" | "publication" | "cards" | "sizes";
export type PlacementToken = { part: PlacementPart; start: number };
export type PlacementInterval = PlacementToken & { end: number };
export type PlacementParts = Record<PlacementPart, number>;

const collector = {
  enabled: false,
  intervals: [] as PlacementInterval[],
  unfinished: new Set<PlacementToken>(),
  /** Each part's callbacks since the page loaded, outside the phases too: a ResizeObserver reports
   *  each box once as it starts to watch it, so the card stacks' size count is above 0 once cards
   *  mount, and a phase count of 0 then means the part did not run in that phase. */
  sinceLoad: { observer: 0, read: 0, publication: 0, cards: 0, sizes: 0 } satisfies PlacementParts,
};

declare global {
  interface Window {
    __dispatchPlacementTimingEnabled?: boolean;
    __dispatchPlacementTiming?: typeof collector;
  }
}

function timingEnabled(): boolean {
  return typeof window !== "undefined" && window.__dispatchPlacementTimingEnabled === true;
}

// Only a page that turned timing on before this module loaded, as the large-document cost row's
// init script does, carries the collector where the row reads it.
if (timingEnabled()) window.__dispatchPlacementTiming = collector;

export function beginPlacementWork(part: PlacementPart): PlacementToken | undefined {
  if (timingEnabled()) collector.sinceLoad[part] += 1;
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

/** The observer that times the editor's placement callbacks, or none while timing is off. */
export function placementObserver(): ((start: number, end: number) => void) | undefined {
  return timingEnabled() ? recordPlacementObserver : undefined;
}

function recordPlacementObserver(start: number, end: number): void {
  collector.sinceLoad.observer += 1;
  if (collector.enabled) collector.intervals.push({ part: "observer", start, end });
}
