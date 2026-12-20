/** Job: bun test cannot read, write or ratchet the census baselines against a base commit, so
 *  this module holds the baseline format, the comparison and the update.
 *
 *  A baseline file (`e2e/census-baselines/<rule id>.txt`) holds one line for each item the rule
 *  may find: the item's file and its content, separated by one tab, in code-unit order. An empty
 *  file allows no item. The census refuses an item of the checked tree that no line holds, and a
 *  line the checked tree's or the head's baseline adds against the same file at the base, so a
 *  baseline only shrinks.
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

/** A line of the baseline: the item's file and its content, separated by one tab. A tab or a line
 *  break in either would write a line the reader cannot split back, so an item holding one is
 *  refused by name rather than written. */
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

/** The one comparison every rule takes.
 *
 *  First the checked tree's items against the checked tree's baseline: an item no line holds is a
 *  new item, and a line no item matches is stale.
 *
 *  Then the baseline the change lands, which is the head's where `--head` or a `pull_request` run
 *  names a commit and the checked tree's otherwise, each line counted at the larger of the two, so
 *  a line that only the checked tree holds is read as landed too. Where the base holds the rule's
 *  baseline, a line the landed baseline holds more often than the base's is an added entry. Where
 *  the base holds none, each line is held to the rule's items over the base's tree instead: a line
 *  for an item the base already held lands, and a line for one the base did not hold, which is a
 *  line for an item this change added or a line that allows nothing, does not. */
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

/** The items of the checked tree that `lines`, the baseline `updateRuleBaseline` wrote, does not
 *  hold: what `--update` cannot take away, since a baseline gains no line. */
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
