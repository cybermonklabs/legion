/** Job: bun test cannot read, write, or ratchet the census baselines against a base commit, so
 *  this module implements baseline formats, comparisons, updates, drops, and seeding.
 */

import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

import { compareCodeUnit, type Item, type Rule } from "./rule";

type ItemEntry = {
  readonly file: string;
  readonly content: string;
  readonly pr?: string;
};

type CountEntry = {
  readonly file: string;
  readonly count: number;
  readonly pr?: string;
};

export type HeadPin = {
  readonly pr: string;
  readonly head: string;
  readonly mergeBase: string;
};

type ComparisonResult = {
  readonly accepted: readonly string[];
  readonly warnings: readonly string[];
  readonly errors: readonly string[];
};

const prPattern = /^#\d+$/;
const digits = /^\d+$/;

/** The directory of the baselines, from the repository root; the census reads the base's
 *  baselines by it. It is outside `tools`, because `census:structure`'s `scripts` group takes each
 *  file under a `tools` directory for a script that needs a CI place. */
export const baselinesRelDir = "packages/dispatch/e2e/census-baselines";

export function baselineRelPath(ruleId: string): string {
  return `${baselinesRelDir}/${ruleId}.txt`;
}

export function headsRelPath(): string {
  return `${baselinesRelDir}/heads.txt`;
}

export function normalizePrNumber(input: string): string {
  const trimmed = input.trim().replace(/^#/, "");
  if (!digits.test(trimmed)) {
    throw new Error(`invalid pull request number "${input}": expected digits (for example 6606)`);
  }
  return `#${trimmed}`;
}

function formatItemEntry(entry: ItemEntry): string {
  return entry.pr === undefined
    ? `${entry.file}\t${entry.content}`
    : `${entry.file}\t${entry.content}\t${entry.pr}`;
}

function formatCountEntry(entry: CountEntry): string {
  return entry.pr === undefined
    ? `${entry.file}\t${entry.count}`
    : `${entry.file}\t${entry.count}\t${entry.pr}`;
}

export function formatHeadPin(pin: HeadPin): string {
  return `${pin.pr}\t${pin.head}\t${pin.mergeBase}`;
}

function serializeLines(lines: readonly string[]): string {
  if (lines.length === 0) return "";
  return `${[...lines].sort(compareCodeUnit).join("\n")}\n`;
}

function splitNonEmptyLines(text: string): string[] {
  const trimmed = text.endsWith("\n") ? text.slice(0, -1) : text;
  if (trimmed === "") return [];
  return trimmed.split("\n");
}

/** Each line of a baseline file split at its tabs and handed to `read` with where it stands
 *  (`<source>:<line>`), for an error; throws where a line holds a number of fields that `fields`
 *  does not list. */
function parseLines<T>(
  text: string,
  source: string,
  fields: readonly number[],
  read: (parts: readonly string[], at: string) => T
): T[] {
  return splitNonEmptyLines(text).map((line, index) => {
    const at = `${source}:${index + 1}`;
    const parts = line.split("\t");
    if (!fields.includes(parts.length)) {
      throw new Error(
        `${at}: expected ${fields.join(" or ")} tab-separated fields, got ${parts.length}`
      );
    }
    return read(parts, at);
  });
}

function parseItemBaseline(text: string, source: string): ItemEntry[] {
  return parseLines(text, source, [2, 3], ([file, content, pr], at) => {
    if (file === undefined || content === undefined || file === "") {
      throw new Error(`${at}: empty file field`);
    }
    if (pr !== undefined && !prPattern.test(pr)) {
      throw new Error(`${at}: invalid pull request tag "${pr}"`);
    }
    return pr === undefined ? { file, content } : { file, content, pr };
  });
}

function parseCountBaseline(text: string, source: string): CountEntry[] {
  return parseLines(text, source, [2, 3], ([file, rawCount, pr], at) => {
    if (file === undefined || rawCount === undefined || file === "") {
      throw new Error(`${at}: empty file field`);
    }
    if (!digits.test(rawCount)) {
      throw new Error(`${at}: invalid count "${rawCount}"`);
    }
    if (pr !== undefined && !prPattern.test(pr)) {
      throw new Error(`${at}: invalid pull request tag "${pr}"`);
    }
    const count = Number(rawCount);
    return pr === undefined ? { file, count } : { file, count, pr };
  });
}

export function parseHeadsFile(text: string, source: string): HeadPin[] {
  return parseLines(text, source, [3], ([pr, head, mergeBase], at) => {
    if (pr === undefined || !prPattern.test(pr) || !head || !mergeBase) {
      throw new Error(`${at}: malformed heads.txt line`);
    }
    return { pr, head, mergeBase };
  });
}

/** A file's text, or `undefined` where it does not exist; any other failure to read it throws. */
export function readOptionalDiskFile(repoRoot: string, relPath: string): string | undefined {
  try {
    return readFileSync(join(repoRoot, relPath), "utf8");
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined;
    throw error;
  }
}

export function writeBaselineFile(
  repoRoot: string,
  relPath: string,
  lines: readonly string[]
): void {
  const full = join(repoRoot, relPath);
  mkdirSync(dirname(full), { recursive: true });
  writeFileSync(full, serializeLines(lines), "utf8");
}

/** How many of `values` stand for each key `keyOf` gives. */
function countBy<T>(values: readonly T[], keyOf: (value: T) => string): Map<string, number> {
  const counts = new Map<string, number>();
  for (const value of values) {
    const key = keyOf(value);
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return counts;
}

export function countByFile(items: readonly Item[]): Map<string, number> {
  return countBy(items, (item) => item.file);
}

/** The key an item or a baseline line is compared by: its file and its content. */
function itemPairKey(item: { readonly file: string; readonly content: string }): string {
  return `${item.file}\t${item.content}`;
}

/** The file and the content an `itemPairKey` joins. */
function splitPairKey(key: string): { readonly file: string; readonly content: string } {
  const tab = key.indexOf("\t");
  return { file: key.slice(0, tab), content: key.slice(tab + 1) };
}

/** The numbers the lines of a baseline carry, each once, in code-unit order. */
function numbersOf(entries: readonly { readonly pr?: string }[]): string[] {
  const numbers = entries.flatMap((entry) => (entry.pr === undefined ? [] : [entry.pr]));
  return [...new Set(numbers)].sort(compareCodeUnit);
}

/** The lines of the items of each file and content, in order, for items whose rule gives one. */
function linesOfItems(items: readonly Item[]): Map<string, number[]> {
  const lines = new Map<string, number[]>();
  for (const item of items) {
    if (item.line === undefined) continue;
    const key = itemPairKey(item);
    const list = lines.get(key) ?? [];
    list.push(item.line);
    lines.set(key, list);
  }
  for (const list of lines.values()) list.sort((a, b) => a - b);
  return lines;
}

/** ` (line 12)` or ` (lines 12, 40)`, or nothing for no line. */
function linesSuffix(lines: readonly number[] | undefined): string {
  if (lines === undefined || lines.length === 0) return "";
  return ` (${lines.length === 1 ? "line" : "lines"} ${lines.join(", ")})`;
}

/** The commits `heads.txt` pins for a number, or why they could not be read. */
export type PinnedCommits =
  | { readonly head: string; readonly mergeBase: string }
  | { readonly error: string };

/** What `compareRule` reads where the base holds no baseline of the rule. */
type FallbackRuleInputs = {
  /** The base's commit. */
  readonly base: string;
  /** The commits `heads.txt` pins for a number. */
  readonly pinned: (pr: string) => PinnedCommits;
  /** The rule's items over the tree of a commit `fallbackCommits` names. */
  readonly itemsAt: (sha: string) => readonly Item[];
};

/** The commits whose items `compareRule` reads for a rule where the base holds no baseline of it:
 *  none where the head's baseline holds no line; else the base, and for each number a line
 *  carries, the head `heads.txt` pins for it and, for a rule of items, the merge base pinned
 *  beside it. A count is held to the pinned head's count alone, so a count rule reads no merge
 *  base. A number whose commits could not be read names none. */
export function fallbackCommits(
  rule: Rule,
  headBaselineText: string | undefined,
  fallback: Pick<FallbackRuleInputs, "base" | "pinned">
): string[] {
  if (headBaselineText === undefined) return [];
  const source = baselineRelPath(rule.id);
  const entries = rule.counts
    ? parseCountBaseline(headBaselineText, source)
    : parseItemBaseline(headBaselineText, source);
  if (entries.length === 0) return [];
  const commits = [fallback.base];
  for (const pr of numbersOf(entries)) {
    const pin = fallback.pinned(pr);
    if ("error" in pin) continue;
    commits.push(pin.head);
    if (!rule.counts) commits.push(pin.mergeBase);
  }
  return commits;
}

/** The single comparison function every rule uses. */
export function compareRule(options: {
  readonly rule: Rule;
  readonly treeItems: readonly Item[];
  readonly treeBaselineText: string | undefined;
  readonly headBaselineText: string | undefined;
  readonly baseBaselineText: string | undefined;
  readonly fallback: FallbackRuleInputs;
}): ComparisonResult {
  const { rule, treeItems, treeBaselineText, headBaselineText, baseBaselineText, fallback } =
    options;
  const accepted: string[] = [];
  const warnings: string[] = [];
  const errors: string[] = [];
  const treeSource = baselineRelPath(rule.id);
  const headSource = `head:${treeSource}`;
  const baseSource = `base:${treeSource}`;

  if (rule.counts) {
    const treeCounts = countByFile(treeItems);
    const treeEntries =
      treeBaselineText === undefined ? [] : parseCountBaseline(treeBaselineText, treeSource);

    // 1. Checked-tree items vs checked-tree baseline
    const byFile = new Map<string, CountEntry[]>();
    for (const entry of treeEntries) {
      const list = byFile.get(entry.file) ?? [];
      list.push(entry);
      byFile.set(entry.file, list);
    }
    const allFiles = [...new Set([...treeCounts.keys(), ...byFile.keys()])].sort(compareCodeUnit);
    for (const file of allFiles) {
      const actual = treeCounts.get(file) ?? 0;
      const entries = byFile.get(file) ?? [];
      const allowance = entries.length === 0 ? 0 : Math.max(...entries.map((e) => e.count));
      if (actual > allowance) {
        errors.push(
          `${rule.id}: new item: ${file}: count ${actual} exceeds baseline allowance ${allowance}`
        );
      } else if (entries.length > 0 && actual < allowance) {
        const stalePrs = entries
          .flatMap((e) => (e.count > actual && e.pr !== undefined ? [e.pr] : []))
          .sort(compareCodeUnit);
        const prSuffix = stalePrs.length > 0 ? ` (${stalePrs.join(", ")})` : "";
        warnings.push(
          `${rule.id}: stale: ${file}: count ${actual} is below baseline allowance ${allowance}${prSuffix}`
        );
      }
    }

    // 2. Head baseline vs base baseline (or landing rule over base tree + pinned PRs)
    const headEntries =
      headBaselineText === undefined ? [] : parseCountBaseline(headBaselineText, headSource);
    if (baseBaselineText !== undefined) {
      const baseEntries = parseCountBaseline(baseBaselineText, baseSource);
      const baseByKey = new Map<string, number>();
      for (const entry of baseEntries) {
        const key = `${entry.file}\t${entry.pr ?? ""}`;
        const prev = baseByKey.get(key);
        if (prev === undefined || entry.count > prev) baseByKey.set(key, entry.count);
      }
      for (const entry of headEntries) {
        const key = `${entry.file}\t${entry.pr ?? ""}`;
        const baseCount = baseByKey.get(key);
        const line = formatCountEntry(entry);
        if (baseCount === undefined) {
          errors.push(`${rule.id}: added entry: ${line} (not in base)`);
        } else if (entry.count > baseCount) {
          errors.push(`${rule.id}: raised count: ${line} (base ${baseCount})`);
        }
      }
    } else if (headEntries.length > 0) {
      const countsAt = new Map<string, Map<string, number>>();
      const countAt = (sha: string, file: string): number => {
        let counts = countsAt.get(sha);
        if (counts === undefined) {
          counts = countByFile(fallback.itemsAt(sha));
          countsAt.set(sha, counts);
        }
        return counts.get(file) ?? 0;
      };

      for (const entry of headEntries) {
        const line = formatCountEntry(entry);
        if (entry.pr === undefined) {
          const baseCount = countAt(fallback.base, entry.file);
          const treeCount = treeCounts.get(entry.file) ?? 0;
          if (Math.min(entry.count, treeCount) > baseCount) {
            errors.push(`${rule.id}: raised count: ${line} (base count ${baseCount})`);
          }
          continue;
        }
        const pin = fallback.pinned(entry.pr);
        if ("error" in pin) {
          errors.push(`${rule.id}: added entry: ${line} (${pin.error})`);
          continue;
        }
        const prHeadCount = countAt(pin.head, entry.file);
        if (entry.count > prHeadCount) {
          errors.push(`${rule.id}: raised count: ${line} (${entry.pr} count ${prHeadCount})`);
        } else {
          accepted.push(`${rule.id}: accepted by ${entry.pr}: ${line}`);
        }
      }
    }

    return { accepted, warnings, errors };
  }

  const treeEntries =
    treeBaselineText === undefined ? [] : parseItemBaseline(treeBaselineText, treeSource);

  // 1. Checked-tree items vs checked-tree baseline (unnumbered lines match first, so stale reports numbered ones)
  const treeMultiset = countBy(treeItems, itemPairKey);
  const treeLines = linesOfItems(treeItems);
  const baselineGroups = new Map<string, { unnumbered: number; numbered: string[] }>();
  for (const entry of treeEntries) {
    const key = itemPairKey(entry);
    let group = baselineGroups.get(key);
    if (group === undefined) {
      group = { unnumbered: 0, numbered: [] };
      baselineGroups.set(key, group);
    }
    if (entry.pr === undefined) group.unnumbered += 1;
    else group.numbered.push(entry.pr);
  }

  const allPairs = [...new Set([...treeMultiset.keys(), ...baselineGroups.keys()])].sort(
    compareCodeUnit
  );
  for (const pair of allPairs) {
    const actual = treeMultiset.get(pair) ?? 0;
    const group = baselineGroups.get(pair);
    const unnumbered = group?.unnumbered ?? 0;
    const numbered = group === undefined ? [] : [...group.numbered].sort(compareCodeUnit);
    const totalAllowed = unnumbered + numbered.length;
    const { file, content } = splitPairKey(pair);

    if (actual > totalAllowed) {
      const where = linesSuffix(treeLines.get(pair));
      for (let i = 0; i < actual - totalAllowed; i += 1) {
        errors.push(`${rule.id}: new item: ${file}: ${content}${where}`);
      }
    } else if (totalAllowed > actual) {
      const matchedUnnumbered = Math.min(actual, unnumbered);
      for (let i = 0; i < unnumbered - matchedUnnumbered; i += 1) {
        warnings.push(`${rule.id}: stale: ${file}\t${content}`);
      }
      const matchedNumbered = actual - matchedUnnumbered;
      for (const pr of numbered.slice(matchedNumbered)) {
        warnings.push(`${rule.id}: stale: ${file}\t${content}\t${pr}`);
      }
    }
  }

  // 2. Head baseline vs base baseline (or landing rule over base tree + pinned PRs)
  const headEntries =
    headBaselineText === undefined ? [] : parseItemBaseline(headBaselineText, headSource);
  if (baseBaselineText !== undefined) {
    const baseMulti = countBy(parseItemBaseline(baseBaselineText, baseSource), formatItemEntry);
    const headMulti = countBy(headEntries, formatItemEntry);
    for (const key of [...headMulti.keys()].sort(compareCodeUnit)) {
      const headCount = headMulti.get(key) ?? 0;
      const baseCount = baseMulti.get(key) ?? 0;
      for (let i = 0; i < headCount - baseCount; i += 1) {
        errors.push(`${rule.id}: added entry: ${key}`);
      }
    }
  } else if (headEntries.length > 0) {
    const baseMulti = countBy(fallback.itemsAt(fallback.base), itemPairKey);
    const unnumbered = countBy(
      headEntries.filter((entry) => entry.pr === undefined),
      itemPairKey
    );
    for (const pair of [...unnumbered.keys()].sort(compareCodeUnit)) {
      const want = unnumbered.get(pair) ?? 0;
      const atTree = treeMultiset.get(pair) ?? 0;
      const atBase = baseMulti.get(pair) ?? 0;
      for (let i = 0; i < Math.min(want, atTree) - atBase; i += 1) {
        errors.push(`${rule.id}: added entry: ${pair} (not at base)`);
      }
    }

    for (const pr of numbersOf(headEntries)) {
      const byPair = countBy(
        headEntries.filter((entry) => entry.pr === pr),
        itemPairKey
      );
      const pairs = [...byPair.keys()].sort(compareCodeUnit);
      const pin = fallback.pinned(pr);
      if ("error" in pin) {
        for (const pair of pairs) {
          const want = byPair.get(pair) ?? 0;
          for (let i = 0; i < want; i += 1) {
            errors.push(`${rule.id}: added entry: ${pair}\t${pr} (${pin.error})`);
          }
        }
        continue;
      }

      const prHeadMulti = countBy(fallback.itemsAt(pin.head), itemPairKey);
      const prBaseMulti = countBy(fallback.itemsAt(pin.mergeBase), itemPairKey);
      for (const pair of pairs) {
        const want = byPair.get(pair) ?? 0;
        const added = Math.max(0, (prHeadMulti.get(pair) ?? 0) - (prBaseMulti.get(pair) ?? 0));
        const okCount = Math.min(want, added);
        for (let i = 0; i < okCount; i += 1) {
          accepted.push(`${rule.id}: accepted by ${pr}: ${pair}\t${pr}`);
        }
        for (let i = okCount; i < want; i += 1) {
          errors.push(
            `${rule.id}: added entry: ${pair}\t${pr} (${pr} adds ${added}, baseline lists ${want})`
          );
        }
      }
    }
  }

  return { accepted, warnings, errors };
}

/** Rewrite one rule's baseline for `--update`: drop stale unnumbered lines, lower unnumbered
 *  counts, keep numbered lines, add nothing. */
export function updateRuleBaseline(
  rule: Rule,
  headItems: readonly Item[],
  existingText: string | undefined
): string[] {
  const source = baselineRelPath(rule.id);
  if (existingText === undefined) return [];

  if (rule.counts) {
    const actualByFile = countByFile(headItems);
    const next: string[] = [];
    for (const entry of parseCountBaseline(existingText, source)) {
      if (entry.pr !== undefined) {
        next.push(formatCountEntry(entry));
        continue;
      }
      const actual = actualByFile.get(entry.file) ?? 0;
      if (actual === 0) continue;
      next.push(formatCountEntry({ file: entry.file, count: Math.min(entry.count, actual) }));
    }
    return next;
  }

  const remaining = countBy(headItems, itemPairKey);
  const next: string[] = [];
  for (const entry of parseItemBaseline(existingText, source)) {
    if (entry.pr !== undefined) {
      next.push(formatItemEntry(entry));
      continue;
    }
    const pair = itemPairKey(entry);
    const left = remaining.get(pair) ?? 0;
    if (left > 0) {
      remaining.set(pair, left - 1);
      next.push(formatItemEntry(entry));
    }
  }
  return next;
}

/** Remove every line tagged with one of `prs` (e.g. `#6606`) from a baseline file. */
export function dropPrFromBaseline(
  rule: Rule,
  existingText: string,
  prs: ReadonlySet<string>
): string[] {
  const source = baselineRelPath(rule.id);
  const kept = (entry: { readonly pr?: string }) => entry.pr === undefined || !prs.has(entry.pr);
  if (rule.counts) {
    return parseCountBaseline(existingText, source).filter(kept).map(formatCountEntry);
  }
  return parseItemBaseline(existingText, source).filter(kept).map(formatItemEntry);
}

/** Remove each of `prs` from `heads.txt`. */
export function dropPrFromHeads(existingText: string, prs: ReadonlySet<string>): string[] {
  return parseHeadsFile(existingText, headsRelPath())
    .filter((pin) => !prs.has(pin.pr))
    .map(formatHeadPin);
}

type SeededPrItems = {
  readonly pr: string;
  readonly headItems: readonly Item[];
  readonly mergeBaseItems: readonly Item[];
};

/** Build a rule's seeded baseline lines from working-tree items and each PR's head & merge base. */
export function seedRuleBaseline(
  rule: Rule,
  workingItems: readonly Item[],
  prs: readonly SeededPrItems[]
): string[] {
  const lines: string[] = [];
  if (rule.counts) {
    const workingCounts = countByFile(workingItems);
    for (const [file, count] of workingCounts) {
      lines.push(formatCountEntry({ file, count }));
    }
    for (const pr of prs) {
      for (const [file, count] of countByFile(pr.headItems)) {
        const baseCount = workingCounts.get(file) ?? 0;
        if (count > baseCount) {
          lines.push(formatCountEntry({ file, count, pr: pr.pr }));
        }
      }
    }
    return lines;
  }

  for (const item of workingItems) {
    lines.push(formatItemEntry({ file: item.file, content: item.content }));
  }
  for (const pr of prs) {
    const prBaseMulti = countBy(pr.mergeBaseItems, itemPairKey);
    for (const [pair, headCount] of countBy(pr.headItems, itemPairKey)) {
      const added = headCount - (prBaseMulti.get(pair) ?? 0);
      if (added <= 0) continue;
      const { file, content } = splitPairKey(pair);
      for (let i = 0; i < added; i += 1) {
        lines.push(formatItemEntry({ file, content, pr: pr.pr }));
      }
    }
  }
  return lines;
}
