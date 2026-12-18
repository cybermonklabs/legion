/** Whether the legs of a sharded run ran each row of their selection exactly once: the check the
 *  merge job of .github/workflows/dispatch-browser.yaml and ci-ok's browser row accounting
 *  (`e2e/tools/dispatch-browser-target-rows.ts`) make over the row lists each browser target
 *  writes (`e2e/shard-reporter.ts`, and `e2e/leg-rows-reporter.ts` for a sharded alone leg), and
 *  the one `e2e/__tests__/shard-split.test.ts` makes over its listings.
 *
 * Why it is needed beside the merge job's count. That job compares the rows the legs printed with
 * the rows the merged report holds, and both count only what the legs ran: a file that no leg
 * kept is missing from both, and a file two legs kept is in both twice, so the counts agree and
 * the run is green. On 2026-11-22 a planted reporter that put the selection's last file on no leg
 * ran 1,616 of the full lane's 1,617 rows, and that count read 1,616 against 1,616. What can see
 * it is the selection itself, which every leg reads whole before it keeps its own part
 * (`preprocess`), against the rows each leg was given to run (`onBegin`).
 *
 * A row is any string that names it the same way in both lists: both reporters write
 * `JSON.stringify([project, file, ...titles])`, one a line. Nothing here imports Playwright.
 */

/** One leg's two lists: every row of the selection as the leg read it, and the rows it ran. */
export type LegRows = {
  readonly leg: string;
  readonly selection: readonly string[];
  readonly ran: readonly string[];
};

/** How many rows a fault names before it says how many more there are. */
const shownAtMost = 10;

/** A row's name in a leg's lists: its project, its file and its titles, from a Playwright
 *  `TestCase.titlePath()` (whose first entry is the root's empty title), as one JSON line. One
 *  spelling for both lists, which both reporters write and the merge job reads. */
export function rowId(titlePath: readonly string[]): string {
  return JSON.stringify(titlePath.slice(1));
}

/** A row as Playwright's list reporter prints it, `[project] › file › titles`, for a fault. */
export function shownRow(row: string): string {
  try {
    const [project, ...rest] = JSON.parse(row) as string[];
    return [`[${project}]`, ...rest].join(" › ");
  } catch {
    return row;
  }
}

/** `entries`, at most `shownAtMost` of them, then how many are left. */
function named(entries: readonly string[]): string {
  const shown = entries.slice(0, shownAtMost).join("; ");
  return entries.length > shownAtMost
    ? `${shown}; and ${entries.length - shownAtMost} more`
    : shown;
}

/** The legs in groups: legs whose selections share a row are one group, through any chain of
 *  such legs, and a leg that shares no row with another (an empty selection among them) is a
 *  group of its own. The browser spec groups of packages/dispatch/BUILD.bazel each read their own
 *  specs' rows, so each is its own group, but for a group whose rows several targets split with
 *  Playwright's `--shard`: those targets read one selection and are one group. Groups come in the
 *  order of their first leg. */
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

/** Every fault of the legs' lists, each a sentence naming the rows and legs it is about; none
 *  when the legs of each group (`rowGroups`) read the same selection and each of its rows ran on
 *  exactly one leg of the group. `show` turns a row into what a reader reads. No legs at all is a
 *  fault, and so are legs none of whose selections holds a row: a check that read nothing has not
 *  passed. */
export function legRowFaults(
  legs: readonly LegRows[],
  show: (row: string) => string = (row) => row
): string[] {
  if (legs.length === 0)
    return ["no shard leg's row lists were read, so no row can be said to have run"];
  if (legs.every((leg) => leg.selection.length === 0))
    return ["the legs' selection holds no row, so no row can be said to have run"];
  return rowGroups(legs).flatMap((group) => groupFaults(group, show));
}

/** The faults of one group of legs that must read one selection between them. */
function groupFaults(legs: readonly LegRows[], show: (row: string) => string): string[] {
  const faults: string[] = [];
  if (legs.every((leg) => leg.selection.length === 0)) {
    faults.push("the legs' selection holds no row, so no row can be said to have run");
  }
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
