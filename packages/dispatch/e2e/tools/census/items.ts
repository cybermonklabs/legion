/** Job: bun test cannot read, write, or ratchet the census baselines against a base commit, so
 *  this module implements baseline formats, comparisons, updates, drops, and seeding.
 */

import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

import type { Item, Rule } from "./rule";

export type ItemEntry = {
  readonly file: string;
  readonly content: string;
  readonly pr?: string;
};

export type CountEntry = {
  readonly file: string;
  readonly count: number;
  readonly pr?: string;
};

export type HeadPin = {
  readonly pr: string;
  readonly head: string;
  readonly mergeBase: string;
};

export type ComparisonResult = {
  readonly accepted: readonly string[];
  readonly warnings: readonly string[];
  readonly errors: readonly string[];
};

const prPattern = /^#\d+$/;
const countPattern = /^\d+$/;

export const baselinesRelDir = "packages/dispatch/e2e/tools/census/baselines";

export function compareCodeUnit(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

export function baselineRelPath(ruleId: string): string {
  return `${baselinesRelDir}/${ruleId}.txt`;
}

export function headsRelPath(): string {
  return `${baselinesRelDir}/heads.txt`;
}

export function normalizePrNumber(input: string): string {
  const trimmed = input.trim().replace(/^#/, "");
  if (!/^\d+$/.test(trimmed)) {
    throw new Error(`invalid pull request number "${input}": expected digits (for example 6606)`);
  }
  return `#${trimmed}`;
}

export function formatItemEntry(entry: ItemEntry): string {
  return entry.pr === undefined
    ? `${entry.file}\t${entry.content}`
    : `${entry.file}\t${entry.content}\t${entry.pr}`;
}

export function formatCountEntry(entry: CountEntry): string {
  return entry.pr === undefined
    ? `${entry.file}\t${entry.count}`
    : `${entry.file}\t${entry.count}\t${entry.pr}`;
}

export function formatHeadPin(pin: HeadPin): string {
  return `${pin.pr}\t${pin.head}\t${pin.mergeBase}`;
}

export function serializeLines(lines: readonly string[]): string {
  if (lines.length === 0) return "";
  return `${[...lines].sort(compareCodeUnit).join("\n")}\n`;
}

function splitNonEmptyLines(text: string): string[] {
  if (text === "") return [];
  const trimmed = text.endsWith("\n") ? text.slice(0, -1) : text;
  if (trimmed === "") return [];
  return trimmed.split("\n");
}

export function parseItemBaseline(text: string, source: string): ItemEntry[] {
  const entries: ItemEntry[] = [];
  for (const [index, line] of splitNonEmptyLines(text).entries()) {
    const parts = line.split("\t");
    if (parts.length !== 2 && parts.length !== 3) {
      throw new Error(
        `${source}:${index + 1}: expected 2 or 3 tab-separated fields, got ${parts.length}`
      );
    }
    const [file, content, pr] = parts;
    if (file === undefined || content === undefined || file === "") {
      throw new Error(`${source}:${index + 1}: empty file field`);
    }
    if (pr !== undefined && !prPattern.test(pr)) {
      throw new Error(`${source}:${index + 1}: invalid pull request tag "${pr}"`);
    }
    entries.push(pr === undefined ? { file, content } : { file, content, pr });
  }
  return entries;
}

export function parseCountBaseline(text: string, source: string): CountEntry[] {
  const entries: CountEntry[] = [];
  for (const [index, line] of splitNonEmptyLines(text).entries()) {
    const parts = line.split("\t");
    if (parts.length !== 2 && parts.length !== 3) {
      throw new Error(
        `${source}:${index + 1}: expected 2 or 3 tab-separated fields, got ${parts.length}`
      );
    }
    const [file, rawCount, pr] = parts;
    if (file === undefined || rawCount === undefined || file === "") {
      throw new Error(`${source}:${index + 1}: empty file field`);
    }
    if (!countPattern.test(rawCount)) {
      throw new Error(`${source}:${index + 1}: invalid count "${rawCount}"`);
    }
    if (pr !== undefined && !prPattern.test(pr)) {
      throw new Error(`${source}:${index + 1}: invalid pull request tag "${pr}"`);
    }
    const count = Number(rawCount);
    entries.push(pr === undefined ? { file, count } : { file, count, pr });
  }
  return entries;
}

export function parseHeadsFile(text: string, source: string): HeadPin[] {
  const pins: HeadPin[] = [];
  for (const [index, line] of splitNonEmptyLines(text).entries()) {
    const parts = line.split("\t");
    if (parts.length !== 3) {
      throw new Error(
        `${source}:${index + 1}: expected 3 tab-separated fields, got ${parts.length}`
      );
    }
    const [pr, head, mergeBase] = parts;
    if (pr === undefined || !prPattern.test(pr) || !head || !mergeBase) {
      throw new Error(`${source}:${index + 1}: malformed heads.txt line`);
    }
    pins.push({ pr, head, mergeBase });
  }
  return pins;
}

export function readOptionalDiskFile(repoRoot: string, relPath: string): string | undefined {
  const full = join(repoRoot, relPath);
  if (!existsSync(full)) return undefined;
  return readFileSync(full, "utf8");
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

export function countByFile(items: readonly Item[]): Map<string, number> {
  const counts = new Map<string, number>();
  for (const item of items) {
    counts.set(item.file, (counts.get(item.file) ?? 0) + 1);
  }
  return counts;
}

function itemPairKey(file: string, content: string): string {
  return `${file}\t${content}`;
}

function multisetOfItems(items: readonly Item[]): Map<string, number> {
  const counts = new Map<string, number>();
  for (const item of items) {
    const key = itemPairKey(item.file, item.content);
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return counts;
}

/** The lines of the items of each file and content, in order, for items whose rule gives one. */
function linesOfItems(items: readonly Item[]): Map<string, number[]> {
  const lines = new Map<string, number[]>();
  for (const item of items) {
    if (item.line === undefined) continue;
    const key = itemPairKey(item.file, item.content);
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

function multisetOfItemEntries(entries: readonly ItemEntry[]): Map<string, number> {
  const counts = new Map<string, number>();
  for (const entry of entries) {
    const key = formatItemEntry(entry);
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return counts;
}

export type FallbackRuleInputs = {
  /** Items produced by running the head's rule over the base commit's tree. */
  readonly baseItems: readonly Item[];
  /** Lookup of pinned PR head + merge-base items, loaded lazily on demand. */
  readonly prItems: (pr: string) => Promise<
    | {
        readonly headItems: readonly Item[];
        readonly mergeBaseItems: readonly Item[];
      }
    | { readonly error: string }
  >;
};

/** The single comparison function every rule uses. */
export async function compareRule(options: {
  readonly rule: Rule;
  readonly headItems: readonly Item[];
  readonly headBaselineText: string | undefined;
  readonly baseBaselineText: string | undefined;
  readonly loadFallback: () => Promise<FallbackRuleInputs>;
}): Promise<ComparisonResult> {
  const { rule, headItems, headBaselineText, baseBaselineText, loadFallback } = options;
  const accepted: string[] = [];
  const warnings: string[] = [];
  const errors: string[] = [];
  const headSource = baselineRelPath(rule.id);
  const baseSource = `base:${headSource}`;

  if (rule.counts) {
    const headCounts = countByFile(headItems);
    const headEntries =
      headBaselineText === undefined ? [] : parseCountBaseline(headBaselineText, headSource);

    // 1. Head items vs head baseline
    const byFile = new Map<string, CountEntry[]>();
    for (const entry of headEntries) {
      const list = byFile.get(entry.file) ?? [];
      list.push(entry);
      byFile.set(entry.file, list);
    }
    const allFiles = [...new Set([...headCounts.keys(), ...byFile.keys()])].sort(compareCodeUnit);
    for (const file of allFiles) {
      const actual = headCounts.get(file) ?? 0;
      const entries = byFile.get(file) ?? [];
      const allowance = entries.length === 0 ? 0 : Math.max(...entries.map((e) => e.count));
      if (actual > allowance) {
        errors.push(
          `${rule.id}: new item: ${file}: count ${actual} exceeds baseline allowance ${allowance}`
        );
      } else if (entries.length > 0 && actual < allowance) {
        const stalePrs = entries
          .filter((e) => e.count > actual && e.pr !== undefined)
          .map((e) => e.pr)
          .sort((a, b) => compareCodeUnit(a ?? "", b ?? ""));
        const prSuffix = stalePrs.length > 0 ? ` (${stalePrs.join(", ")})` : "";
        warnings.push(
          `${rule.id}: stale: ${file}: count ${actual} is below baseline allowance ${allowance}${prSuffix}`
        );
      }
    }

    // 2. Head baseline vs base baseline (or fallback over base tree + pinned PRs)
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
          errors.push(`${rule.id}: added entry (raised count): ${line} (not in base)`);
        } else if (entry.count > baseCount) {
          errors.push(`${rule.id}: raised count (added entry): ${line} (base ${baseCount})`);
        }
      }
    } else if (headEntries.length > 0) {
      const fallback = await loadFallback();
      const baseCounts = countByFile(fallback.baseItems);
      const prCountCache = new Map<
        string,
        { readonly headCounts: Map<string, number> } | { readonly error: string }
      >();

      for (const entry of headEntries) {
        const line = formatCountEntry(entry);
        if (entry.pr === undefined) {
          const baseCount = baseCounts.get(entry.file) ?? 0;
          if (entry.count > baseCount) {
            errors.push(
              `${rule.id}: raised count (added entry): ${line} (base count ${baseCount})`
            );
          }
          continue;
        }
        let cached = prCountCache.get(entry.pr);
        if (cached === undefined) {
          const loaded = await fallback.prItems(entry.pr);
          cached =
            "error" in loaded
              ? { error: loaded.error }
              : { headCounts: countByFile(loaded.headItems) };
          prCountCache.set(entry.pr, cached);
        }
        if ("error" in cached) {
          errors.push(`${rule.id}: added entry: ${line} (${cached.error})`);
          continue;
        }
        const prHeadCount = cached.headCounts.get(entry.file) ?? 0;
        if (entry.count > prHeadCount) {
          errors.push(
            `${rule.id}: raised count (added entry): ${line} (${entry.pr} count ${prHeadCount})`
          );
        } else {
          accepted.push(`${rule.id}: accepted by ${entry.pr}: ${line}`);
        }
      }
    }

    return { accepted, warnings, errors };
  }

  // Non-count rule
  const headEntries =
    headBaselineText === undefined ? [] : parseItemBaseline(headBaselineText, headSource);

  // 1. Head items vs head baseline (unnumbered lines match first, so stale reports numbered ones)
  const headMultiset = multisetOfItems(headItems);
  const headLines = linesOfItems(headItems);
  const baselineGroups = new Map<
    string,
    { file: string; content: string; unnumbered: number; numbered: string[] }
  >();
  for (const entry of headEntries) {
    const key = itemPairKey(entry.file, entry.content);
    let group = baselineGroups.get(key);
    if (group === undefined) {
      group = { file: entry.file, content: entry.content, unnumbered: 0, numbered: [] };
      baselineGroups.set(key, group);
    }
    if (entry.pr === undefined) group.unnumbered += 1;
    else group.numbered.push(entry.pr);
  }

  const allPairs = [...new Set([...headMultiset.keys(), ...baselineGroups.keys()])].sort(
    compareCodeUnit
  );
  for (const pair of allPairs) {
    const actual = headMultiset.get(pair) ?? 0;
    const group = baselineGroups.get(pair);
    const unnumbered = group?.unnumbered ?? 0;
    const numbered = group === undefined ? [] : [...group.numbered].sort(compareCodeUnit);
    const totalAllowed = unnumbered + numbered.length;

    const tab = pair.indexOf("\t");
    const file = pair.slice(0, tab);
    const content = pair.slice(tab + 1);

    if (actual > totalAllowed) {
      const where = linesSuffix(headLines.get(pair));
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

  // 2. Head baseline vs base baseline (or fallback over base tree + pinned PRs)
  if (baseBaselineText !== undefined) {
    const baseEntries = parseItemBaseline(baseBaselineText, baseSource);
    const baseMulti = multisetOfItemEntries(baseEntries);
    const headMulti = multisetOfItemEntries(headEntries);
    for (const key of [...headMulti.keys()].sort(compareCodeUnit)) {
      const headCount = headMulti.get(key) ?? 0;
      const baseCount = baseMulti.get(key) ?? 0;
      for (let i = 0; i < headCount - baseCount; i += 1) {
        errors.push(`${rule.id}: added entry: ${key}`);
      }
    }
  } else if (headEntries.length > 0) {
    const fallback = await loadFallback();
    const baseMulti = multisetOfItems(fallback.baseItems);

    // Group head baseline entries by (pr ?? "", file, content)
    const unnumberedCounts = new Map<string, number>();
    const numberedCounts = new Map<string, Map<string, number>>();
    for (const entry of headEntries) {
      const pair = itemPairKey(entry.file, entry.content);
      if (entry.pr === undefined) {
        unnumberedCounts.set(pair, (unnumberedCounts.get(pair) ?? 0) + 1);
      } else {
        let byPair = numberedCounts.get(entry.pr);
        if (byPair === undefined) {
          byPair = new Map<string, number>();
          numberedCounts.set(entry.pr, byPair);
        }
        byPair.set(pair, (byPair.get(pair) ?? 0) + 1);
      }
    }

    for (const pair of [...unnumberedCounts.keys()].sort(compareCodeUnit)) {
      const want = unnumberedCounts.get(pair) ?? 0;
      const atBase = baseMulti.get(pair) ?? 0;
      for (let i = 0; i < want - atBase; i += 1) {
        errors.push(`${rule.id}: added entry: ${pair} (not at base)`);
      }
    }

    for (const pr of [...numberedCounts.keys()].sort(compareCodeUnit)) {
      const byPair = numberedCounts.get(pr);
      if (byPair === undefined) continue;
      const loaded = await fallback.prItems(pr);
      if ("error" in loaded) {
        for (const pair of [...byPair.keys()].sort(compareCodeUnit)) {
          const want = byPair.get(pair) ?? 0;
          for (let i = 0; i < want; i += 1) {
            errors.push(`${rule.id}: added entry: ${pair}\t${pr} (${loaded.error})`);
          }
        }
        continue;
      }

      const prHeadMulti = multisetOfItems(loaded.headItems);
      const prBaseMulti = multisetOfItems(loaded.mergeBaseItems);
      for (const pair of [...byPair.keys()].sort(compareCodeUnit)) {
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
    const existing = parseCountBaseline(existingText, source);
    const next: string[] = [];
    for (const entry of existing) {
      if (entry.pr !== undefined) {
        next.push(formatCountEntry(entry));
        continue;
      }
      const actual = actualByFile.get(entry.file) ?? 0;
      if (actual === 0) continue;
      next.push(formatCountEntry({ file: entry.file, count: Math.min(entry.count, actual) }));
    }
    return next.sort(compareCodeUnit);
  }

  const headMulti = multisetOfItems(headItems);
  const existing = parseItemBaseline(existingText, source);
  const remaining = new Map(headMulti);
  const next: string[] = [];
  for (const entry of existing) {
    if (entry.pr !== undefined) {
      next.push(formatItemEntry(entry));
      continue;
    }
    const pair = itemPairKey(entry.file, entry.content);
    const left = remaining.get(pair) ?? 0;
    if (left > 0) {
      remaining.set(pair, left - 1);
      next.push(formatItemEntry(entry));
    }
  }
  return next.sort(compareCodeUnit);
}

/** Remove every line tagged with `pr` (e.g. `#6606`) from a baseline file. */
export function dropPrFromBaseline(rule: Rule, existingText: string, pr: string): string[] {
  const source = baselineRelPath(rule.id);
  if (rule.counts) {
    return parseCountBaseline(existingText, source)
      .filter((entry) => entry.pr !== pr)
      .map(formatCountEntry)
      .sort(compareCodeUnit);
  }
  return parseItemBaseline(existingText, source)
    .filter((entry) => entry.pr !== pr)
    .map(formatItemEntry)
    .sort(compareCodeUnit);
}

/** Remove `pr` from `heads.txt`. */
export function dropPrFromHeads(existingText: string, pr: string): string[] {
  return parseHeadsFile(existingText, headsRelPath())
    .filter((pin) => pin.pr !== pr)
    .map(formatHeadPin)
    .sort(compareCodeUnit);
}

export type SeededPrItems = {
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
      if (count > 0) lines.push(formatCountEntry({ file, count }));
    }
    for (const pr of prs) {
      const prCounts = countByFile(pr.headItems);
      for (const [file, count] of prCounts) {
        const baseCount = workingCounts.get(file) ?? 0;
        if (count > baseCount) {
          lines.push(formatCountEntry({ file, count, pr: pr.pr }));
        }
      }
    }
    return lines.sort(compareCodeUnit);
  }

  for (const item of workingItems) {
    lines.push(formatItemEntry({ file: item.file, content: item.content }));
  }
  for (const pr of prs) {
    const prHeadMulti = multisetOfItems(pr.headItems);
    const prBaseMulti = multisetOfItems(pr.mergeBaseItems);
    for (const [pair, headCount] of prHeadMulti) {
      const added = headCount - (prBaseMulti.get(pair) ?? 0);
      if (added <= 0) continue;
      const tab = pair.indexOf("\t");
      const file = pair.slice(0, tab);
      const content = pair.slice(tab + 1);
      for (let i = 0; i < added; i += 1) {
        lines.push(formatItemEntry({ file, content, pr: pr.pr }));
      }
    }
  }
  return lines.sort(compareCodeUnit);
}
