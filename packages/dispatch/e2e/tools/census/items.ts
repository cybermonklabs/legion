/** Job: bun test cannot read, write or ratchet the census baselines against a base commit, so
 *  this module holds the baseline format, the comparison and the update.
 *
 *  A baseline file (`e2e/census-baselines/<rule id>.txt`) holds one line for each item the rule
 *  may find: the item's file and its content, separated by a tab, in code-unit order. The census
 *  refuses an item of the checked tree that no line holds, and a line the head adds against the
 *  same file at the base, so a baseline only shrinks.
 */

import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

import { compareCodeUnit, type Item, type Rule } from "./rule";

type ComparisonResult = {
  readonly warnings: readonly string[];
  readonly errors: readonly string[];
};

/** The directory of the baselines, from the repository root; the census reads the base's
 *  baselines by it. It is outside `tools`, because `census:structure`'s `scripts` group takes each
 *  file under a `tools` directory for a script that needs a CI place. */
export const baselinesRelDir = "packages/dispatch/e2e/census-baselines";

export function baselineRelPath(ruleId: string): string {
  return `${baselinesRelDir}/${ruleId}.txt`;
}

function formatEntry(entry: Item): string {
  return `${entry.file}\t${entry.content}`;
}

function splitNonEmptyLines(text: string): string[] {
  const trimmed = text.endsWith("\n") ? text.slice(0, -1) : text;
  return trimmed === "" ? [] : trimmed.split("\n");
}

/** Each line of a baseline file as its item; throws, naming where the line stands, on a line that
 *  is not a file and a content separated by one tab. */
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
  const sorted = [...lines].sort(compareCodeUnit);
  writeFileSync(full, sorted.length === 0 ? "" : `${sorted.join("\n")}\n`, "utf8");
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

/** The file and the content a baseline line joins. */
function splitLine(line: string): Item {
  const tab = line.indexOf("\t");
  return { file: line.slice(0, tab), content: line.slice(tab + 1) };
}

/** The one comparison every rule takes: the checked tree's items against the tree's baseline, and
 *  the head's baseline against the base's. Where the base holds no baseline of the rule, the
 *  head's lines are compared with the rule's items over the base's tree, so a line for an item the
 *  base already holds lands and a line for an item the change adds does not. */
export function compareRule(options: {
  readonly rule: Rule;
  readonly treeItems: readonly Item[];
  readonly treeBaselineText: string | undefined;
  readonly headBaselineText: string | undefined;
  readonly baseBaselineText: string | undefined;
  /** The rule's items over the base's tree, read only where the base holds no baseline. */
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

  const headBaseline = countBy(
    headBaselineText === undefined ? [] : parseBaseline(headBaselineText, `head:${treeSource}`),
    formatEntry
  );
  if (headBaseline.size === 0) return { warnings, errors };

  if (baseBaselineText !== undefined) {
    const baseBaseline = countBy(
      parseBaseline(baseBaselineText, `base:${treeSource}`),
      formatEntry
    );
    for (const key of [...headBaseline.keys()].sort(compareCodeUnit)) {
      const added = (headBaseline.get(key) ?? 0) - (baseBaseline.get(key) ?? 0);
      for (let i = 0; i < added; i += 1) errors.push(`${rule.id}: added entry: ${key}`);
    }
    return { warnings, errors };
  }

  // The base holds no baseline of this rule, so the head's lines are held to the base's items: a
  // line the checked tree holds above the base is an entry the change added.
  const baseItems = countBy(itemsAtBase(), formatEntry);
  for (const key of [...headBaseline.keys()].sort(compareCodeUnit)) {
    const wanted = headBaseline.get(key) ?? 0;
    const atTree = treeMultiset.get(key) ?? 0;
    const atBase = baseItems.get(key) ?? 0;
    for (let i = 0; i < Math.min(wanted, atTree) - atBase; i += 1) {
      errors.push(`${rule.id}: added entry: ${key} (not at base)`);
    }
  }
  return { warnings, errors };
}

/** The lines of a rule's baseline after `--update`: each line the checked tree still holds, and
 *  no line it does not, so the baseline only shrinks. */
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
