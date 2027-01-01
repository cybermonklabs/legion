export type LegRows = {
  readonly leg: string;
  readonly selection: readonly string[];
  readonly ran: readonly string[];
};

const shownAtMost = 10;

export function rowId(titlePath: readonly string[]): string {
  return JSON.stringify(titlePath.slice(1));
}

export function shownRow(row: string): string {
  try {
    const [project, ...rest] = JSON.parse(row) as string[];
    return [`[${project}]`, ...rest].join(" › ");
  } catch {
    return row;
  }
}

export function named(entries: readonly string[]): string {
  const shown = entries.slice(0, shownAtMost).join("; ");
  return entries.length > shownAtMost
    ? `${shown}; and ${entries.length - shownAtMost} more`
    : shown;
}

function rowGroups(legs: readonly LegRows[]): LegRows[][] {
  const parent = legs.map((_, index) => index);
  const root = (index: number): number => {
    while (parent[index] !== index) index = parent[index] as number;
    return index;
  };
  const firstLegOf = new Map<string, number>();
  legs.forEach((leg, index) => {
    for (const row of leg.selection) {
      const earlier = firstLegOf.get(row);
      if (earlier === undefined) firstLegOf.set(row, index);
      else parent[root(index)] = root(earlier);
    }
  });
  const groups = new Map<number, LegRows[]>();
  legs.forEach((leg, index) => {
    const key = root(index);
    groups.set(key, [...(groups.get(key) ?? []), leg]);
  });
  return [...groups.values()];
}

export function legRowFaults(
  legs: readonly LegRows[],
  show: (row: string) => string = (row) => row
): string[] {
  if (legs.length === 0)
    return ["no shard leg's row lists were read, so no row can be said to have run"];
  return rowGroups(legs).flatMap((group) => groupFaults(group, show));
}

function groupFaults(legs: readonly LegRows[], show: (row: string) => string): string[] {
  const faults: string[] = [];
  const [first] = legs as [LegRows, ...LegRows[]];
  const selection = new Set(first.selection);
  for (const leg of legs.slice(1)) {
    const theirs = new Set(leg.selection);
    const onlyTheirs = [...theirs].filter((row) => !selection.has(row)).sort();
    const onlyFirst = [...selection].filter((row) => !theirs.has(row)).sort();
    if (onlyTheirs.length > 0 || onlyFirst.length > 0) {
      faults.push(
        `${leg.leg} read a selection of ${theirs.size} rows and ${first.leg} one of ${selection.size}, ` +
          `so the legs placed different selections: only ${leg.leg}'s holds ` +
          `${onlyTheirs.length > 0 ? named(onlyTheirs.map(show)) : "nothing"}, only ${first.leg}'s holds ` +
          `${onlyFirst.length > 0 ? named(onlyFirst.map(show)) : "nothing"}`
      );
    }
  }
  const ranOn = new Map<string, string[]>();
  for (const leg of legs) {
    for (const row of leg.ran) ranOn.set(row, [...(ranOn.get(row) ?? []), leg.leg]);
  }
  const onNoLeg = [...selection].filter((row) => !ranOn.has(row)).sort();
  if (onNoLeg.length > 0) {
    faults.push(
      `${onNoLeg.length} rows of the selection ran on no leg: ${named(onNoLeg.map(show))}`
    );
  }
  const repeated = [...ranOn]
    .filter(([, on]) => on.length > 1)
    .sort(([a], [b]) => (a < b ? -1 : 1));
  const acrossLegs = repeated.filter(([, on]) => new Set(on).size > 1);
  const withinLeg = repeated.filter(([, on]) => new Set(on).size === 1);
  if (acrossLegs.length > 0) {
    faults.push(
      `${acrossLegs.length} rows ran on more than one leg: ` +
        named(acrossLegs.map(([row, on]) => `${show(row)} (on ${on.join(", ")})`))
    );
  }
  if (withinLeg.length > 0) {
    faults.push(
      `${withinLeg.length} rows ran more than once: ` +
        named(withinLeg.map(([row, on]) => `${show(row)} (on ${on.join(", ")})`))
    );
  }
  const outside = [...ranOn.keys()].filter((row) => !selection.has(row)).sort();
  if (outside.length > 0) {
    faults.push(
      `${outside.length} rows ran that the selection does not hold: ${named(outside.map(show))}`
    );
  }
  return faults;
}
