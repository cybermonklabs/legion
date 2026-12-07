/** Whether the full-lane shard targets of a run ran each row of their selection exactly once: the
 *  check each `shard (<entry>)` job of .github/workflows/ci.yaml makes at its step "Compare the
 *  full-lane shard targets' row ids" (`.github/scripts/shard-owed.sh rows`, which runs
 *  `e2e/tools/leg-rows.ts` as //packages/dispatch:e2e_leg_rows) over the row lists each target's
 *  leg writes (`e2e/shard-reporter.ts`), and the one `e2e/__tests__/shard-split.test.ts` makes
 *  over its listings.
 *
 * Why it is needed beside the row counts. Each target's own check compares the rows its leg
 * printed with the rows its blob report holds (`.github/scripts/dispatch-browser-own-check.sh`),
 * and both count only what that leg ran: a file that no leg kept is in no leg's report and no
 * leg's count, and a file two legs kept is in both legs' reports and both counts, so every count
 * agrees and the run is green. On 2026-11-22 a planted reporter that put the selection's last
 * file on no leg ran 1,616 of the full lane's 1,617 rows, and the count of the report job of that
 * time read 1,616 against 1,616. What can see it is the selection itself, which every leg reads
 * whole before it keeps its own part (`preprocess`), against the rows each leg was given to run
 * (`onBegin`).
 *
 * A row is any string that names it the same way in both lists: the reporter writes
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
 *  spelling for both lists, which the reporter writes and the comparison step reads. */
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

/** Every fault of the legs' lists, each a sentence naming the rows and legs it is about; none
 *  when every leg read the same selection and each of its rows ran on exactly one leg, once.
 *  `show` turns a row into what a reader reads. No legs at all is a fault: a check that read
 *  nothing has not passed. */
export function legRowFaults(
  legs: readonly LegRows[],
  show: (row: string) => string = (row) => row
): string[] {
  if (legs.length === 0)
    return ["no shard leg's row lists were read, so no row can be said to have run"];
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
  // The legs that ran each row, and each row a leg ran more than once, with that leg.
  const ranOn = new Map<string, string[]>();
  const repeatedOnOne: [string, string][] = [];
  for (const leg of legs) {
    const seen = new Set<string>();
    const repeated = new Set<string>();
    for (const row of leg.ran) (seen.has(row) ? repeated : seen).add(row);
    for (const row of seen) ranOn.set(row, [...(ranOn.get(row) ?? []), leg.leg]);
    for (const row of repeated) repeatedOnOne.push([row, leg.leg]);
  }
  const onNoLeg = [...selection].filter((row) => !ranOn.has(row)).sort();
  if (onNoLeg.length > 0) {
    faults.push(
      `${onNoLeg.length} rows of the selection ran on no leg: ${named(onNoLeg.map(show))}`
    );
  }
  const onTwo = [...ranOn].filter(([, on]) => on.length > 1).sort(([a], [b]) => (a < b ? -1 : 1));
  if (onTwo.length > 0) {
    faults.push(
      `${onTwo.length} rows ran on more than one leg: ` +
        named(onTwo.map(([row, on]) => `${show(row)} (on ${on.join(", ")})`))
    );
  }
  // The checks above read each leg's list as a set, so a row one leg lists twice, and no other
  // leg lists, passes them: this one names it with that leg.
  repeatedOnOne.sort(([rowA, legA], [rowB, legB]) =>
    rowA === rowB ? (legA < legB ? -1 : 1) : rowA < rowB ? -1 : 1
  );
  if (repeatedOnOne.length > 0) {
    faults.push(
      `${repeatedOnOne.length} rows ran more than once on one leg: ` +
        named(repeatedOnOne.map(([row, on]) => `${show(row)} (on ${on})`))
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
