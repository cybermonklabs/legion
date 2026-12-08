/**
 * The checks the rows `k-one-row`, `k-bar` and `k-no-growth` of `table-controls.stub.e2e.ts` run,
 * and the comparison that holds each row to the inventory of the code at the base commit.
 *
 * Each of those rows records every check it completes as a tuple: the surface, its size, the state
 * or act it read, and the check. When the row ends it attaches its tuples as one JSON record named
 * `table-controls coverage` (`CoverageRecord`), with the row, the project and the title it ran
 * under. The base inventory, `__tests__/fixtures/table-controls-base-inventory.tsv`, lists the
 * tuples the code at its source commit ran, read from that code row by row and project by project,
 * and `compareCoverage` names each one a record lacks. Where that code read a page in two passes,
 * the row reads it once and makes the checks of both: a base check of the second pass that reads
 * what a check of the first just read is kept with its message and its tuple, and it passes
 * whenever that check passes.
 *
 * Some checks run only where the page draws one way, which the page decides as it draws: those of
 * the narrow layout only where the bar is under 640 px wide, and those of a `+N more`'s panel only
 * where the line draws one. At each such read the row records what it saw, an observation
 * (`OBSERVATIONS`), and the inventory lists that read as a fork of its observations, and each check
 * that follows one of them with the observation it follows. A record holds exactly one observation
 * of each fork it reaches and every check of the way it recorded.
 *
 * The specs take this module's types alone, so a run loads it nowhere but in the Bun test that
 * holds the comparison to its rules (`__tests__/table-controls-coverage.test.ts`) and in the tool
 * that compares the records of a run's Playwright JSON report
 * (`bun e2e/tools/check-table-controls-coverage.ts <report.json>`).
 */
import { readFileSync } from "node:fs";

/** The rows that record their coverage. */
const COVERAGE_ROWS = ["k-one-row", "k-bar", "k-no-growth"] as const;
export type CoverageRow = (typeof COVERAGE_ROWS)[number];

/** The name of the attachment each of those rows writes its record in. */
export type CoverageAttachment = "table-controls coverage";
const COVERAGE_ATTACHMENT: CoverageAttachment = "table-controls coverage";

/** What a row saw at a read where the page decides which checks follow. */
const OBSERVATIONS = [
  "the bar takes the narrow layout",
  "the bar takes the wide layout",
  "the line draws a +N more",
  "the line draws no +N more",
] as const;

/** Every check a row records, and the observations. */
export const CHECKS = [
  ...OBSERVATIONS,
  // The control row, read on each page as it opens.
  "one control row",
  "the control row has a height",
  "one header line",
  "the header line holds a search box",
  "no stray control outside the control row",
  "an open question's card is drawn",
  "the census's probes stand between the header line and the first row",
  "the census's two probes are drawn",
  "the census names the probe outside the card alone",
  "the page fits the phone",
  // One bar of one line.
  "one control bar",
  "no stray control outside the bar",
  "the drawer's bar is narrower than 640 px",
  "the bar is one line",
  "the bar's first control",
  "the bar's search box shows its whole placeholder",
  "the page does not scroll sideways",
  "the narrow line holds no chip",
  "the narrow line holds at most one +N more",
  "the narrow line's controls are named and show no words",
  "the bar stands for the narrowings",
  "the narrow line keeps one +N more for its chips",
  "only the active tab draws a bar",
  "the narrow line holds no action",
  "More holds New document and Upload",
  "Escape shuts More",
  // The Inbox's header line, on the page and in the drawer.
  "the surface draws one header line",
  "the header line holds its parts in order",
  "each part of the header line stands after the one before",
  "the header line's parts stand in one line",
  "the header line is as tall as its tallest part",
  "the header line's search box shows its whole placeholder",
  "the drawer does not scroll sideways",
  "the drawer's bar does not scroll sideways",
  "the first row is drawn",
  // The first row under a narrowing and the acts after it.
  "the narrowing moves the first row at most 1 px, naming the control row and the gap",
  "the first row stays at its narrowed top",
  "the first row stays within 1 px of its first top",
  "Escape shuts the filter panel",
  "the first row is still drawn, naming the bar's layout",
  "the first row stays within 1 px of its first top, naming the bar's layout",
  "Escape shuts the filter panel, naming the bar's layout",
  // The bar's design.
  "the primary pointer is the project's kind",
  "the header line draws a search box",
  "the bar is drawn",
  "the controls are drawn at the pointer's height",
  "the controls hold a 44x44 px touch area",
  "the bar draws its design's controls",
  "no button but the chosen part and the main action is painted at rest",
  "More holds New priority",
  "the chips stand for the narrowings",
  "+N more opens its panel",
  "+N more's panel lists the chips it holds",
  "Escape shuts +N more's panel",
  "each chip stands once",
  "the Filters panel lists the status chip",
  "the bar's chip is the status chip",
  "the Filters panel lists each narrowing",
  "the trigger's fill holds still",
  "the trigger is drawn on a fill",
  "the line draws no Clear filters",
  "Clear filters is the control after the trigger",
  "Clear filters is in the trigger's group",
  "the trigger counts no narrowing",
  "the line holds no chip",
  "the line holds no +N more",
  "Clear filters is gone",
  "the address holds no narrowing's key",
  "a +N more holds the chips that do not fit",
  "no chip stands past the bar's right edge",
  "the trigger's badge counts the narrowings",
  "the narrow line holds no chip or Clear filters",
  "the panel lists every narrowing with its remove control",
  "the panel shuts",
  "the switch's first part is All",
  "Blocked on you names its count",
  "the switch shows its words for the layout",
  "All is the chosen part",
  "the chosen part differs in its fill and its weight",
  "New message is the bar's last control",
  "New message is filled",
  "New message shows no words",
  "More holds its items for the layout",
  "More holds no New message",
  "no item stands outside the bar or over another",
  "the Filter panel lists the agent narrowing",
] as const;
export type Check = (typeof CHECKS)[number];

/** One check a row ran: on which surface, at which size (`<width>x<height>`), in which state or
 *  after which act. */
export interface CoverageTuple {
  readonly surface: string;
  readonly width: string;
  readonly state: string;
  readonly check: Check;
}

/** What one row attaches: the row, the project and the title it ran under, and its tuples. */
export interface CoverageRecord {
  readonly row: CoverageRow;
  readonly project: string;
  readonly title: string;
  readonly tuples: readonly CoverageTuple[];
}

/** Where a row records the checks it completes: one surface at one size, under the states its
 *  caller has entered (`under`). `ran(check, state)` records `check` in `state`, after those;
 *  `ran(check)` in the last state entered. */
export interface CoverageSpot {
  ran(check: Check, state?: string): void;
  under(state: string): CoverageSpot;
}

/** An observation a check follows, at the same row, project, surface and size. */
interface Observation {
  readonly state: string;
  readonly check: Check;
}

/** A place of the inventory: a row in a project, a surface at a size, and a state. */
interface Place {
  readonly row: CoverageRow;
  readonly project: string;
  readonly surface: string;
  readonly width: string;
  readonly state: string;
}

/** A check the base code ran at `place`, or only after the observation `when`. */
interface InventoryCheck extends Place {
  readonly check: Check;
  readonly when?: Observation;
}

/** A read where the base code took one of `ways`, each an observation, or only after `when`. */
interface InventoryFork extends Place {
  readonly ways: readonly Check[];
  readonly when?: Observation;
}

/** The base inventory: each row's title by row and project, its checks and its forks.
 *  The parser skips `#` lines as comments. */
export interface BaseInventory {
  readonly titles: ReadonlyMap<string, string>;
  readonly checks: readonly InventoryCheck[];
  readonly forks: readonly InventoryFork[];
}

const KNOWN_CHECKS: ReadonlySet<string> = new Set(CHECKS);
const KNOWN_OBSERVATIONS: ReadonlySet<string> = new Set(OBSERVATIONS);
const KNOWN_ROWS: ReadonlySet<string> = new Set(COVERAGE_ROWS);

/** A row in a project, as a problem names it. */
export function rowOf(row: string, project: string): string {
  return `${row} in ${project}`;
}

/** `check` at `place`, as the one string a set of checks holds. */
function key(place: Place, check: string): string {
  return JSON.stringify([place.row, place.project, place.surface, place.width, place.state, check]);
}

/** `check` at `place`, as a problem names it. */
function placeOf(place: Place, check: string): string {
  const { project, row, state, surface, width } = place;
  return `${rowOf(row, project)}: ${surface} at ${width}, ${state}: ${check}`;
}

function aCheck(value: string, line: number): Check {
  if (!KNOWN_CHECKS.has(value)) throw new Error(`inventory line ${line}: no such check "${value}"`);
  return value as Check;
}

function aRow(value: string, line: number): CoverageRow {
  if (!KNOWN_ROWS.has(value)) throw new Error(`inventory line ${line}: no such row "${value}"`);
  return value as CoverageRow;
}

/**
 * The inventory `text` holds, one entry a line and its fields split by tabs:
 *
 *   # a comment the parser skips
 *   row    <row> <project> <title>
 *   check  <row> <project> <surface> <size> <state> <check> [<observed state> <observation>]
 *   fork   <row> <project> <surface> <size> <state> <way>|<way> [<observed state> <observation>]
 *
 * It refuses a line of another kind or length, a row or check it does not know, a fork whose ways
 * are not observations, an entry twice, a check that names an observation, an observation no fork
 * declares, and a row or project with no title.
 */
export function parseInventory(text: string): BaseInventory {
  const titles = new Map<string, string>();
  const checks: InventoryCheck[] = [];
  const forks: InventoryFork[] = [];
  const seen = new Set<string>();
  const lines = text.split("\n");
  if (lines.at(-1) === "") lines.pop();
  for (const [index, entry] of lines.entries()) {
    const line = index + 1;
    if (entry.startsWith("#")) {
      continue;
    }
    if (seen.has(entry)) throw new Error(`inventory line ${line}: a second "${entry}"`);
    seen.add(entry);
    const [kind, ...fields] = entry.split("\t");
    if (kind === "row") {
      const [row = "", project = "", title = ""] = fields;
      if (fields.length !== 3 || title === "") {
        throw new Error(`inventory line ${line}: a row line holds a row, a project and a title`);
      }
      titles.set(rowOf(aRow(row, line), project), title);
      continue;
    }
    if (kind !== "check" && kind !== "fork") {
      throw new Error(`inventory line ${line}: no such kind of line "${kind}"`);
    }
    if (fields.length !== 6 && fields.length !== 8) {
      throw new Error(`inventory line ${line}: a ${kind} line has 6 fields, or 8 with its when`);
    }
    const [row = "", project = "", surface = "", width = "", state = "", what = ""] = fields;
    const [whenState, whenCheck] = fields.slice(6);
    const place = { project, row: aRow(row, line), state, surface, width };
    const when =
      whenState === undefined || whenCheck === undefined
        ? undefined
        : { check: aCheck(whenCheck, line), state: whenState };
    if (when !== undefined && !KNOWN_OBSERVATIONS.has(when.check)) {
      throw new Error(`inventory line ${line}: "${when.check}" is no observation`);
    }
    if (kind === "fork") {
      const ways = what.split("|").map((way) => aCheck(way, line));
      if (ways.length < 2 || ways.some((way) => !KNOWN_OBSERVATIONS.has(way))) {
        throw new Error(`inventory line ${line}: a fork's ways are two observations or more`);
      }
      forks.push({ ...place, ways, ...(when === undefined ? {} : { when }) });
    } else {
      const check = aCheck(what, line);
      if (KNOWN_OBSERVATIONS.has(check)) {
        throw new Error(`inventory line ${line}: "${check}" is an observation, which a fork lists`);
      }
      checks.push({ ...place, check, ...(when === undefined ? {} : { when }) });
    }
  }
  const observed = new Set(forks.flatMap((fork) => fork.ways.map((way) => key(fork, way))));
  for (const entry of [...checks, ...forks]) {
    if (!titles.has(rowOf(entry.row, entry.project))) {
      throw new Error(`${rowOf(entry.row, entry.project)}: the inventory names no title`);
    }
    const { when } = entry;
    if (when !== undefined && !observed.has(key({ ...entry, state: when.state }, when.check))) {
      throw new Error(`${placeOf(entry, when.check)}: no fork of the inventory observes it`);
    }
  }
  return { checks, forks, titles };
}

/** The committed base inventory's file. */
export const BASE_INVENTORY_FILE = new URL(
  "./__tests__/fixtures/table-controls-base-inventory.tsv",
  import.meta.url
);

/** The committed base inventory. */
export function readBaseInventory(): BaseInventory {
  return parseInventory(readFileSync(BASE_INVENTORY_FILE, "utf8"));
}

/**
 * Each way `records` fall short of `base`, one line each, or none: a row or project of the
 * inventory with no record, or two, or with another title; a record of a row or project the
 * inventory does not hold; a fork a record reaches with none of its observations, or more than one;
 * and each check the base code ran that a record lacks, a check after an observation only where
 * the record holds that observation.
 */
export function compareCoverage(base: BaseInventory, records: readonly CoverageRecord[]): string[] {
  const problems: string[] = [];
  const counted = new Map<string, number>();
  for (const record of records) {
    const id = rowOf(record.row, record.project);
    counted.set(id, (counted.get(id) ?? 0) + 1);
    const title = base.titles.get(id);
    if (title === undefined) problems.push(`${id}: a record of a row the inventory does not hold`);
    else if (record.title !== title) {
      problems.push(`${id}: the row's title is "${record.title}", not "${title}"`);
    }
  }
  for (const id of base.titles.keys()) {
    const count = counted.get(id) ?? 0;
    if (count === 0) problems.push(`${id}: no coverage record`);
    if (count > 1) problems.push(`${id}: ${count} coverage records`);
  }
  const ran = new Set(
    records.flatMap(({ project, row, tuples }) =>
      tuples.map((tuple) => key({ ...tuple, project, row }, tuple.check))
    )
  );
  const reached = (place: Place, when: Observation | undefined) =>
    when === undefined || ran.has(key({ ...place, state: when.state }, when.check));
  for (const fork of base.forks) {
    if (!reached(fork, fork.when)) continue;
    const taken = fork.ways.filter((way) => ran.has(key(fork, way)));
    if (taken.length === 1) continue;
    const what = taken.length === 0 ? "none" : `${taken.length}`;
    problems.push(`${placeOf(fork, fork.ways.join(" | "))}: records ${what} of these`);
  }
  for (const check of base.checks) {
    if (!reached(check, check.when) || ran.has(key(check, check.check))) continue;
    problems.push(`${placeOf(check, check.check)}: not run`);
  }
  return problems;
}

/** The fields of `T`, each of a type not yet known: a value read from outside, before its check. */
type Unread<T> = Partial<Record<keyof T, unknown>>;

/** `value` as a record, or the reason it is none. */
function parseCoverageRecord(value: unknown): CoverageRecord {
  const record = value as Unread<CoverageRecord> | null;
  if (typeof record !== "object" || record === null) throw new Error("a record is an object");
  const { project, row, title, tuples } = record;
  if (typeof row !== "string" || !KNOWN_ROWS.has(row)) {
    throw new Error(`no such row ${String(row)}`);
  }
  if (typeof project !== "string" || typeof title !== "string" || !Array.isArray(tuples)) {
    throw new Error(`${row}: a record names its project and title and lists its tuples`);
  }
  for (const tuple of tuples as unknown[]) {
    const { check, state, surface, width } = (tuple ?? {}) as Unread<CoverageTuple>;
    const fields = [check, state, surface, width];
    if (fields.some((field) => typeof field !== "string" || field === "")) {
      throw new Error(`${rowOf(row, project)}: a tuple names its surface, size, state and check`);
    }
    if (!KNOWN_CHECKS.has(check as string)) {
      throw new Error(`${rowOf(row, project)}: no such check "${String(check)}"`);
    }
  }
  return { project, row: row as CoverageRow, title, tuples: tuples as CoverageTuple[] };
}

interface ReportAttachment {
  readonly name?: string;
  readonly body?: string;
}

interface ReportSuite {
  readonly specs?: readonly {
    readonly title?: string;
    readonly tests?: readonly {
      readonly projectName?: string;
      readonly results?: readonly {
        readonly status?: string;
        readonly attachments?: readonly ReportAttachment[];
      }[];
    }[];
  }[];
  readonly suites?: readonly ReportSuite[];
}

/** A Playwright JSON report, as far as the reader reads it. */
interface Report {
  readonly suites?: readonly ReportSuite[];
}

/** The records a report holds, and its problems: a row whose last attempt did not pass, and a
 *  record that could not be read. */
interface ReportCoverage {
  readonly records: CoverageRecord[];
  readonly problems: string[];
}

/**
 * The records of a Playwright JSON report (`--reporter=json`), each from the last attempt of its
 * row, which carries its attachments' bodies in base64, and the report's problems: a last attempt
 * that did not pass, whose record is still read and compared; and an attachment with no body, a
 * body that is no record, and a record whose project or title is not the row's own, none of which
 * is read.
 */
export function coverageOfReport(report: Report): ReportCoverage {
  const records: CoverageRecord[] = [];
  const problems: string[] = [];
  const walk = (suite: ReportSuite): void => {
    for (const spec of suite.specs ?? []) {
      for (const test of spec.tests ?? []) {
        const last = test.results?.at(-1);
        const attachment = last?.attachments?.find((one) => one.name === COVERAGE_ATTACHMENT);
        if (last === undefined || attachment === undefined) continue;
        const at = `"${spec.title ?? ""}" in ${test.projectName ?? ""}`;
        if (last.status !== "passed") problems.push(`${at}: its last attempt ${last.status}`);
        if (attachment.body === undefined) {
          problems.push(`${at}: its coverage has no body in the report`);
          continue;
        }
        let record: CoverageRecord;
        try {
          const body = Buffer.from(attachment.body, "base64").toString();
          record = parseCoverageRecord(JSON.parse(body));
        } catch (cause) {
          problems.push(`${at}: ${cause instanceof Error ? cause.message : String(cause)}`);
          continue;
        }
        if (record.project !== test.projectName || record.title !== spec.title) {
          problems.push(`${at}: it attached the record of "${record.title}" in ${record.project}`);
          continue;
        }
        records.push(record);
      }
    }
    for (const child of suite.suites ?? []) walk(child);
  };
  for (const suite of report.suites ?? []) walk(suite);
  return { problems, records };
}
