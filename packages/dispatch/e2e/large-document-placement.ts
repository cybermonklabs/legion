import type {
  PlacementInterval,
  PlacementParts,
  PlacementToken,
} from "../web/src/features/doc/placement-time";

export type PlacementReading = { total: number; parts: PlacementParts; counts: PlacementParts };
export type PlacementSummary = PlacementReading & {
  presses: PlacementReading[];
  outside: PlacementReading;
  unfinished: readonly PlacementToken[];
};

export function emptyParts(): PlacementParts {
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
