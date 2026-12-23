import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

import { compareCodeUnit, type Item, type Rule } from "./rule";

type ComparisonResult = {
  readonly warnings: readonly string[];
  readonly errors: readonly string[];
};

export const baselinesRelDir = "packages/dispatch/e2e/census-baselines";

export function baselineRelPath(ruleId: string): string {
  return `${baselinesRelDir}/${ruleId}.txt`;
}

function formatEntry(entry: Item): string {
  if (entry.file === "" || /[\t\r\n]/.test(`${entry.file}${entry.content}`)) {
    throw new Error(
      `invalid census item for ${JSON.stringify(entry.file)}: a file and its content hold no tab and no line break, and the file is not empty`
    );
  }
  return `${entry.file}\t${entry.content}`;
}

function splitNonEmptyLines(text: string): string[] {
  if (text === "") return [];
  return (text.endsWith("\n") ? text.slice(0, -1) : text).split("\n");
}

function parseBaseline(text: string, source: string): Item[] {
  return splitNonEmptyLines(text).map((line, index) => {
    const parts = line.split("\t");
    const [file, content] = parts;
    if (parts.length !== 2 || file === undefined || content === undefined || file === "") {
      throw new Error(
        `${source}:${index + 1}: expected a file and its content, separated by one tab`
      );
    }
    return { file, content };
  });
}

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
  const sorted = [...lines].sort(compareCodeUnit);
  writeFileSync(full, sorted.length === 0 ? "" : `${sorted.join("\n")}\n`, "utf8");
}

function countBy<T>(values: readonly T[], keyOf: (value: T) => string): Map<string, number> {
  const counts = new Map<string, number>();
  for (const value of values) {
    const key = keyOf(value);
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return counts;
}

function splitLine(line: string): Item {
  const tab = line.indexOf("\t");
  return { file: line.slice(0, tab), content: line.slice(tab + 1) };
}

export function compareRule(options: {
  readonly rule: Rule;
  readonly treeItems: readonly Item[];
  readonly treeBaselineText: string | undefined;
  readonly headBaselineText: string | undefined;
  readonly baseBaselineText: string | undefined;
  readonly itemsAtBase: () => readonly Item[];
}): ComparisonResult {
  const { rule, treeItems, treeBaselineText, headBaselineText, baseBaselineText, itemsAtBase } =
    options;
  const warnings: string[] = [];
  const errors: string[] = [];
  const treeSource = baselineRelPath(rule.id);

  const treeMultiset = countBy(treeItems, formatEntry);
  const treeBaseline = countBy(
    treeBaselineText === undefined ? [] : parseBaseline(treeBaselineText, treeSource),
    formatEntry
  );
  for (const key of [...new Set([...treeMultiset.keys(), ...treeBaseline.keys()])].sort(
    compareCodeUnit
  )) {
    const found = treeMultiset.get(key) ?? 0;
    const allowed = treeBaseline.get(key) ?? 0;
    const { file, content } = splitLine(key);
    for (let i = allowed; i < found; i += 1) {
      errors.push(`${rule.id}: new item: ${file}: ${content}`);
    }
    for (let i = found; i < allowed; i += 1) {
      warnings.push(`${rule.id}: stale: ${key}`);
    }
  }

  const landed = countBy(
    headBaselineText === undefined ? [] : parseBaseline(headBaselineText, `head:${treeSource}`),
    formatEntry
  );
  for (const [key, count] of treeBaseline) {
    landed.set(key, Math.max(count, landed.get(key) ?? 0));
  }
  if (landed.size === 0) return { warnings, errors };

  if (baseBaselineText !== undefined) {
    const baseBaseline = countBy(
      parseBaseline(baseBaselineText, `base:${treeSource}`),
      formatEntry
    );
    for (const key of [...landed.keys()].sort(compareCodeUnit)) {
      const added = (landed.get(key) ?? 0) - (baseBaseline.get(key) ?? 0);
      for (let i = 0; i < added; i += 1) errors.push(`${rule.id}: added entry: ${key}`);
    }
    return { warnings, errors };
  }

  const baseItems = countBy(itemsAtBase(), formatEntry);
  for (const key of [...landed.keys()].sort(compareCodeUnit)) {
    const added = (landed.get(key) ?? 0) - (baseItems.get(key) ?? 0);
    for (let i = 0; i < added; i += 1) {
      errors.push(`${rule.id}: added entry: ${key} (not at base)`);
    }
  }
  return { warnings, errors };
}

export function updateRuleBaseline(
  rule: Rule,
  treeItems: readonly Item[],
  existingText: string | undefined
): string[] {
  if (existingText === undefined) return [];
  const remaining = countBy(treeItems, formatEntry);
  const next: string[] = [];
  for (const entry of parseBaseline(existingText, baselineRelPath(rule.id))) {
    const key = formatEntry(entry);
    const left = remaining.get(key) ?? 0;
    if (left === 0) continue;
    remaining.set(key, left - 1);
    next.push(key);
  }
  return next;
}

export function itemsAbove(treeItems: readonly Item[], lines: readonly string[]): Item[] {
  const allowed = countBy(lines, (line) => line);
  const above: Item[] = [];
  for (const item of treeItems) {
    const key = formatEntry(item);
    const left = allowed.get(key) ?? 0;
    if (left > 0) allowed.set(key, left - 1);
    else above.push(item);
  }
  return above;
}
