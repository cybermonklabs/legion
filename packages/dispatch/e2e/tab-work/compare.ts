/**
 * Summarizes one tab-work `verdict.json` or compares two runs' `verdict.json` files.
 *
 * The comparison pairs two runs' breaches by identity (`breachIdentity`), which leaves out what
 * differs between two runs of one shape: a busy settle's readings, a renderer crash's Chromium
 * words, and each UUID and `after=<digits>` in any other breach's read; the named breach keeps its
 * real reason and read.
 */

import {
  type Breach,
  type GroupUnknown,
  isTabWorkGroup,
  TAB_WORK_GROUPS,
  type TabWorkGroup,
} from "./bounds";
import {
  LINE_PREFIX,
  type PageTotalsInput,
  pageTotalsLine,
  unknownLines,
  unknownSizesPart,
} from "./line";
import { isTabWorkPage } from "./pages";
import { plainObject } from "./reads";
import { exitOf, type TabWorkRun, type TabWorkVerdict } from "./report";

export const COMPARE_USAGE =
  "usage: bun run measure:tab-work:compare -- <run>/verdict.json [--against <other run>/verdict.json]";

export const COMPARE_IDENTITY_RULE =
  "identity: a busy settle by group, page, class, call, step or class window, and stalled pages in any order; a renderer crash by group, page, class, and step or class window; any other breach by group, page, window kind, class, reason, and read with each UUID replaced by <uuid> and each after=<digits> by after=<n>";

const UUID_PATTERN =
  /(?<![0-9a-f])[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(?![0-9a-f])/giu;
const AFTER_PATTERN = /\bafter=\d+\b/gu;

export interface CompareArgs {
  readonly file: string;
  readonly against: string | null;
}

export type ParseCompareArgsResult =
  | { readonly parsed: true; readonly args: CompareArgs }
  | { readonly parsed: false; readonly why: string };

/** Reads `<run>/verdict.json [--against <other run>/verdict.json]`. */
export function parseCompareArgs(argv: readonly string[]): ParseCompareArgsResult {
  let file: string | null = null;
  let against: string | null = null;
  for (let at = 0; at < argv.length; at += 1) {
    const token = argv[at];
    if (token === undefined) continue;
    if (token === "--against") {
      if (against !== null) return { parsed: false, why: "--against was given more than once" };
      const value = argv[at + 1];
      if (value === undefined || value === "") {
        return { parsed: false, why: "--against takes a value" };
      }
      against = value;
      at += 1;
      continue;
    }
    if (token.startsWith("--against=")) {
      if (against !== null) return { parsed: false, why: "--against was given more than once" };
      const value = token.slice("--against=".length);
      if (value === "") return { parsed: false, why: "--against takes a value" };
      against = value;
      continue;
    }
    if (token.startsWith("-")) {
      return { parsed: false, why: `unknown flag ${token}` };
    }
    if (file !== null) {
      return { parsed: false, why: `unexpected positional argument ${token}` };
    }
    file = token;
  }
  if (file === null) return { parsed: false, why: "missing <run>/verdict.json" };
  return { args: { against, file }, parsed: true };
}

/** The fields of one `tab-work` page line that the compare tool prints. */
export interface ParsedPageLine extends PageTotalsInput {
  readonly entryChunk: string | null;
  readonly entryChunkHash: string | null;
}

function numberField(obj: Record<string, unknown>, key: string, what: string): number {
  const value = obj[key];
  if (typeof value !== "number" || !Number.isFinite(value)) {
    throw new Error(`${what}.${key} is no number`);
  }
  return value;
}

/** The byte counts of a line's read or load: its bytes, its requests and, where the line names
 *  any, how many requests' bytes are UNKNOWN, which a line written before that count never
 *  names. */
function byteCounts(obj: Record<string, unknown>, what: string): PageTotalsInput["load"] {
  return {
    bytes: numberField(obj, "bytes", what),
    requests: numberField(obj, "requests", what),
    ...unknownSizesPart(
      obj.unknownSizes === undefined ? undefined : numberField(obj, "unknownSizes", what)
    ),
  };
}

function nullableStringField(
  obj: Record<string, unknown>,
  key: string,
  what: string
): string | null {
  const value = obj[key];
  if (value === null || value === undefined) return null;
  if (typeof value === "string") return value;
  throw new Error(`${what}.${key} is neither a string nor null`);
}

/** Parses and validates every `tab-work` page line in `verdict.lines`; throws when there is none
 *  or when any line is malformed. */
export function parseVerdictPages(verdict: TabWorkVerdict): ParsedPageLine[] {
  if (verdict.lines.length === 0) {
    throw new Error("verdict.json holds no page line");
  }
  return verdict.lines.map((raw, at): ParsedPageLine => {
    const what = `verdict.json's lines[${at}]`;
    if (!raw.startsWith(LINE_PREFIX)) {
      throw new Error(`${what} does not start with "${LINE_PREFIX}"`);
    }
    const parsed = plainObject(JSON.parse(raw.slice(LINE_PREFIX.length)));
    if (parsed === undefined) throw new Error(`${what} is no JSON object`);
    if (typeof parsed.page !== "string" || !isTabWorkPage(parsed.page)) {
      throw new Error(`${what} names no page: ${JSON.stringify(parsed.page)}`);
    }
    const load = plainObject(parsed.load);
    if (load === undefined) throw new Error(`${what}.load is no object`);
    if (!Array.isArray(parsed.classes)) throw new Error(`${what}.classes is no list`);
    const classes = parsed.classes.map((entry, classAt) => {
      const classObj = plainObject(entry);
      if (classObj === undefined || !Array.isArray(classObj.reads)) {
        throw new Error(`${what}.classes[${classAt}].reads is no list`);
      }
      const reads = classObj.reads.map((readEntry, readAt) => {
        const readObj = plainObject(readEntry);
        const readWhat = `${what}.classes[${classAt}].reads[${readAt}]`;
        if (readObj === undefined) throw new Error(`${readWhat} is no object`);
        return byteCounts(readObj, readWhat);
      });
      return { reads };
    });
    return {
      classes,
      docSockets: numberField(parsed, "docSockets", what),
      entryChunk: nullableStringField(parsed, "entryChunk", what),
      entryChunkHash: nullableStringField(parsed, "entryChunkHash", what),
      liveSockets: numberField(parsed, "liveSockets", what),
      load: byteCounts(load, `${what}.load`),
      page: parsed.page,
    };
  });
}

/** Normalizes a read key for cross-run identity: replaces each UUID with `<uuid>` and each
 *  `after=<digits>` with `after=<n>`, since ids and event positions differ between runs of one
 *  shape. */
export function normalizeRead(read: string | null): string | null {
  if (read === null) return null;
  return read.replace(UUID_PATTERN, "<uuid>").replace(AFTER_PATTERN, "after=<n>");
}

/** Cross-run identity of a breach. A busy settle's is its group, page, class, call, step or class
 *  window, and stalled pages in any order; a renderer crash's is its group, page, class, and step
 *  or class window. Neither holds the reason, which holds what differs between runs of one shape:
 *  the settle's readings (wall time waited, task times, page clocks) and Chromium's words. Any
 *  other breach's is its group, page, window kind, class, reason and normalized read. */
export function breachIdentity(breach: Breach): string {
  const { busy, crash } = breach;
  if (busy !== undefined) {
    return JSON.stringify([
      "busy settle",
      breach.group,
      breach.page,
      breach.classType,
      busy.what,
      busy.where,
      [...busy.pages].sort(),
    ]);
  }
  if (crash !== undefined) {
    return JSON.stringify(["crash", breach.group, breach.page, breach.classType, crash.where]);
  }
  return JSON.stringify([
    breach.group,
    breach.page,
    breach.hookWindow,
    breach.classType,
    breach.why,
    normalizeRead(breach.read),
  ]);
}

/** Formats `breaches` grouped by group, page, window kind, read and reason, with each class and
 *  its count on one line, keeping each breach's real read. */
export function groupedBreachLines(breaches: readonly Breach[]): string[] {
  const byGroup = new Map<TabWorkGroup, Breach[]>();
  for (const breach of breaches) {
    const list = byGroup.get(breach.group);
    if (list === undefined) byGroup.set(breach.group, [breach]);
    else list.push(breach);
  }
  const lines: string[] = [];
  for (const group of TAB_WORK_GROUPS) {
    const items = byGroup.get(group);
    if (items === undefined) continue;
    const buckets = new Map<string, { readonly sample: Breach; readonly entries: string[] }>();
    for (const item of items) {
      const key = JSON.stringify([item.page, item.hookWindow, item.read, item.why]);
      const entry =
        item.classType === null ? String(item.count) : `${item.classType}=${item.count}`;
      const existing = buckets.get(key);
      if (existing === undefined) buckets.set(key, { entries: [entry], sample: item });
      else existing.entries.push(entry);
    }
    for (const { sample, entries } of buckets.values()) {
      const hook = sample.hookWindow ? " (hook window)" : "";
      const page = sample.page === null ? "" : ` ${sample.page}`;
      const read = sample.read === null ? "" : ` ${sample.read}`;
      lines.push(
        `breach ${sample.group}${hook}${page}${read}: ${sample.why}: ${entries.join(", ")}`
      );
    }
  }
  return lines;
}

export interface CountDiff {
  readonly first: Breach;
  readonly other: Breach;
}

export interface GroupBothCount {
  readonly group: TabWorkGroup;
  readonly total: number;
  readonly equal: number;
  readonly countDiffers: number;
}

export interface BreachComparison {
  readonly onlyInFirst: readonly Breach[];
  readonly onlyInOther: readonly Breach[];
  readonly countDiffers: readonly CountDiff[];
  readonly bothEqual: readonly Breach[];
  readonly bothByGroup: readonly GroupBothCount[];
}

/** Compares two breach lists by `breachIdentity`: exact-count pairs match first, remaining pairs
 *  of the same identity are reported as count differences, and leftovers are only-in-one-run. */
export function compareBreaches(
  first: readonly Breach[],
  other: readonly Breach[]
): BreachComparison {
  const groupByIdentity = (list: readonly Breach[]): Map<string, Breach[]> => {
    const map = new Map<string, Breach[]>();
    for (const item of list) {
      const id = breachIdentity(item);
      const bucket = map.get(id);
      if (bucket === undefined) map.set(id, [item]);
      else bucket.push(item);
    }
    return map;
  };

  const firstMap = groupByIdentity(first);
  const otherMap = groupByIdentity(other);
  const keys = [...firstMap.keys()];
  for (const key of otherMap.keys()) {
    if (!firstMap.has(key)) keys.push(key);
  }

  const onlyInFirst: Breach[] = [];
  const onlyInOther: Breach[] = [];
  const countDiffers: CountDiff[] = [];
  const bothEqual: Breach[] = [];
  const equalCounts = new Map<TabWorkGroup, number>();
  const diffCounts = new Map<TabWorkGroup, number>();

  for (const key of keys) {
    const left = firstMap.get(key) ?? [];
    const right = otherMap.get(key) ?? [];
    const rightUsed = new Array<boolean>(right.length).fill(false);
    const leftUnmatched: Breach[] = [];

    for (const a of left) {
      const matchAt = right.findIndex((b, idx) => !rightUsed[idx] && b.count === a.count);
      if (matchAt !== -1) {
        rightUsed[matchAt] = true;
        bothEqual.push(a);
        equalCounts.set(a.group, (equalCounts.get(a.group) ?? 0) + 1);
      } else {
        leftUnmatched.push(a);
      }
    }

    const rightUnmatched = right.filter((_, idx) => !rightUsed[idx]);
    const pairs = Math.min(leftUnmatched.length, rightUnmatched.length);
    for (let i = 0; i < pairs; i += 1) {
      const a = leftUnmatched[i];
      const b = rightUnmatched[i];
      if (a === undefined || b === undefined) continue;
      countDiffers.push({ first: a, other: b });
      diffCounts.set(a.group, (diffCounts.get(a.group) ?? 0) + 1);
    }
    for (let i = pairs; i < leftUnmatched.length; i += 1) {
      const a = leftUnmatched[i];
      if (a !== undefined) onlyInFirst.push(a);
    }
    for (let i = pairs; i < rightUnmatched.length; i += 1) {
      const b = rightUnmatched[i];
      if (b !== undefined) onlyInOther.push(b);
    }
  }

  const bothByGroup: GroupBothCount[] = TAB_WORK_GROUPS.map((group) => {
    const equal = equalCounts.get(group) ?? 0;
    const diff = diffCounts.get(group) ?? 0;
    return { countDiffers: diff, equal, group, total: equal + diff };
  });

  return { bothByGroup, bothEqual, countDiffers, onlyInFirst, onlyInOther };
}

function formatCommit(run: TabWorkRun | undefined): string {
  if (run === undefined) return "unknown";
  if (run.commit === "unknown") {
    return run.dirty === "unknown" ? "unknown" : `unknown (${run.dirty ? "dirty" : "clean"})`;
  }
  if (run.dirty === "unknown") return `${run.commit} (dirty unknown)`;
  return `${run.commit} (${run.dirty ? "dirty" : "clean"})`;
}

function formatChunk(page: ParsedPageLine): string {
  return `${page.entryChunk ?? "none"} (${page.entryChunkHash ?? "none"})`;
}

function pagesAgreeOnWeb(pages: readonly ParsedPageLine[]): boolean {
  const first = pages[0];
  if (first === undefined) return true;
  return pages.every(
    (page) => page.entryChunk === first.entryChunk && page.entryChunkHash === first.entryChunkHash
  );
}

function formatWebLines(run: TabWorkRun | undefined, pages: readonly ParsedPageLine[]): string[] {
  const webLabel = run?.web ?? "unknown";
  const first = pages[0];
  if (first !== undefined && pagesAgreeOnWeb(pages)) {
    return [`web: ${webLabel}; entry ${formatChunk(first)}`];
  }
  return [`web: ${webLabel}`, ...pages.map((page) => `  ${page.page}: entry ${formatChunk(page)}`)];
}

function formatWebOneLine(run: TabWorkRun | undefined, pages: readonly ParsedPageLine[]): string {
  const webLabel = run?.web ?? "unknown";
  const first = pages[0];
  if (first !== undefined && pagesAgreeOnWeb(pages)) {
    return `web ${webLabel}; entry ${formatChunk(first)}`;
  }
  return `web ${webLabel}; entries ${pages.map((page) => `${page.page}=${formatChunk(page)}`).join(", ")}`;
}

function ranGroupsOf(verdict: TabWorkVerdict): TabWorkGroup[] {
  const found = new Set<TabWorkGroup>(verdict.checked);
  for (const item of verdict.breaches) found.add(item.group);
  for (const item of verdict.unknowns) {
    if (item.group !== "run") found.add(item.group);
  }
  for (const line of verdict.summary) {
    const match = /^([a-z-]+) \(/u.exec(line);
    if (match?.[1] !== undefined && isTabWorkGroup(match[1])) {
      found.add(match[1]);
    }
  }
  return TAB_WORK_GROUPS.filter((group) => found.has(group));
}

function primaryPreamble(
  label: string,
  verdict: TabWorkVerdict,
  pages: readonly ParsedPageLine[]
): string[] {
  const out: string[] = [
    `run: ${label}`,
    `commit: ${formatCommit(verdict.run)}`,
    ...formatWebLines(verdict.run, pages),
    `shape: ${verdict.shape}; check: ${verdict.checked.join(",") || "none"}; exit: ${exitOf(verdict)}`,
  ];
  for (const page of pages) {
    out.push(pageTotalsLine(page));
  }
  const groups = ranGroupsOf(verdict);
  for (const group of groups) {
    const breachCount = verdict.breaches.filter((item) => item.group === group).length;
    const unknownCount = verdict.unknowns.filter((item) => item.group === group).length;
    const judged = verdict.checked.includes(group) ? "checked" : "printed, not checked";
    out.push(`${group} (${judged}): ${breachCount} breaches, ${unknownCount} UNKNOWN`);
  }
  const runUnknowns = verdict.unknowns.filter((item) => item.group === "run").length;
  if (runUnknowns > 0) {
    out.push(`run: ${runUnknowns} UNKNOWN`);
  }
  if (verdict.unknowns.length === 0) {
    out.push("unknowns: 0");
  } else {
    out.push(`unknowns (${verdict.unknowns.length}), grouped:`);
    for (const line of groupedUnknownLines(verdict.unknowns)) {
      out.push(`  ${line}`);
    }
  }
  return out;
}

/** Every UNKNOWN by name, one line for each group, page and cause, with the classes it holds on
 *  that line: a crashed tab's UNKNOWNs share one cause across every class it could not measure. */
export function groupedUnknownLines(unknowns: readonly GroupUnknown[]): string[] {
  const groups = new Map<string, { item: GroupUnknown; classes: string[] }>();
  for (const item of unknowns) {
    const key = JSON.stringify([item.group, item.page, item.why]);
    const entry = groups.get(key) ?? { classes: [], item };
    if (item.classType !== null) entry.classes.push(item.classType);
    groups.set(key, entry);
  }
  return [...groups.values()].map(({ classes, item }) => {
    const head = unknownLines([{ ...item, classType: null }])[0] ?? "";
    return classes.length === 0 ? head : `${head}: ${classes.join(", ")}`;
  });
}

function formatCountDiffLine(diff: CountDiff): string {
  const item = diff.first;
  const hook = item.hookWindow ? " (hook window)" : "";
  const where = [item.page, item.classType, item.read].filter((part) => part !== null).join(" ");
  const target = where === "" ? "" : ` ${where}`;
  return `breach ${item.group}${hook}${target}: ${item.why}: this=${diff.first.count}, against=${diff.other.count}`;
}

/** Formats one run's summary: header, per-page totals, per-group counts, UNKNOWNs and grouped
 *  breaches. */
export function singleRunLines(label: string, verdict: TabWorkVerdict): string[] {
  const pages = parseVerdictPages(verdict);
  const out = primaryPreamble(label, verdict, pages);
  if (verdict.breaches.length === 0) {
    out.push("breaches: 0");
  } else {
    out.push(`breaches (${verdict.breaches.length}), grouped:`);
    for (const line of groupedBreachLines(verdict.breaches)) {
      out.push(`  ${line}`);
    }
  }
  return out;
}

/** Formats a breach-by-breach comparison of `first` against `other`. */
export function compareRunsLines(
  firstLabel: string,
  first: TabWorkVerdict,
  otherLabel: string,
  other: TabWorkVerdict
): string[] {
  const firstPages = parseVerdictPages(first);
  const otherPages = parseVerdictPages(other);
  const comparison = compareBreaches(first.breaches, other.breaches);

  const out: string[] = [
    COMPARE_IDENTITY_RULE,
    ...primaryPreamble(firstLabel, first, firstPages),
    `against: ${otherLabel}; commit ${formatCommit(other.run)}; ${formatWebOneLine(other.run, otherPages)}; shape ${other.shape}; check ${other.checked.join(",") || "none"}; exit ${exitOf(other)}`,
  ];

  if (comparison.onlyInFirst.length === 0) {
    out.push("breaches only in this run: 0");
  } else {
    out.push(`breaches only in this run (${comparison.onlyInFirst.length}):`);
    for (const line of groupedBreachLines(comparison.onlyInFirst)) {
      out.push(`  ${line}`);
    }
  }

  if (comparison.onlyInOther.length === 0) {
    out.push(`breaches only in ${otherLabel}: 0`);
  } else {
    out.push(`breaches only in ${otherLabel} (${comparison.onlyInOther.length}):`);
    for (const line of groupedBreachLines(comparison.onlyInOther)) {
      out.push(`  ${line}`);
    }
  }

  if (comparison.countDiffers.length === 0) {
    out.push("breaches in both runs whose count differs: 0");
  } else {
    out.push(`breaches in both runs whose count differs (${comparison.countDiffers.length}):`);
    for (const diff of comparison.countDiffers) {
      out.push(`  ${formatCountDiffLine(diff)}`);
    }
  }

  const groupsInEither = new Set<TabWorkGroup>([...ranGroupsOf(first), ...ranGroupsOf(other)]);
  const totalBoth = comparison.bothEqual.length + comparison.countDiffers.length;
  out.push(`breaches in both runs (${totalBoth}):`);
  for (const count of comparison.bothByGroup) {
    if (!groupsInEither.has(count.group) && count.total === 0) continue;
    const detail =
      count.countDiffers === 0
        ? ""
        : ` (${count.equal} equal, ${count.countDiffers} count differs)`;
    out.push(`  ${count.group}: ${count.total}${detail}`);
  }

  return out;
}
