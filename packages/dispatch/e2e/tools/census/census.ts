/** Job: bun test and Playwright run tests and cannot audit the whole dispatch tree against the
 *  ratcheting test-census baselines, so this command runs every census rule and checks its base.
 *
 *  `bun run census:tests` in packages/dispatch runs each rule of `censusRules` over the working
 *  tree. It prints each rule's listing and its items, and it fails on an item the tree's baseline
 *  (`e2e/census-baselines/<rule id>.txt`) does not hold, and on a baseline line the head adds
 *  against the base, so a baseline only shrinks. `--update` drops the lines the tree no longer
 *  holds. `packages/dispatch/README.md`, "Test census", says how a person runs it.
 */

import { parseArgs } from "node:util";

import { findRepoRoot, readFilesAtRevision, resolveBase, resolveHead } from "./base";
import {
  allPopulations,
  filesForRule,
  type PopulationFiles,
  readRevisionPopulations,
  readWorkingTreePopulations,
} from "./files";
import {
  baselineRelPath,
  baselinesRelDir,
  compareRule,
  readOptionalDiskFile,
  updateRuleBaseline,
  writeBaselineFile,
} from "./items";
import type { Population, Rule } from "./rule";
import { rule as specChoices } from "./rules/spec-choices";

/** The rules the census runs, each a module of `rules/`. */
export const censusRules: readonly Rule[] = [specChoices];

function readArguments(argv: readonly string[]): {
  readonly ruleIds: readonly string[];
  readonly base?: string;
  readonly head?: string;
  readonly update: boolean;
} {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      rule: { type: "string", multiple: true },
      base: { type: "string" },
      head: { type: "string" },
      update: { type: "boolean" },
    },
    strict: true,
  });
  return {
    ruleIds: values.rule ?? [],
    base: values.base,
    head: values.head,
    update: values.update ?? false,
  };
}

/** The rules `--rule` names, or every rule where it names none. */
function selectRules(ruleIds: readonly string[]): readonly Rule[] {
  if (ruleIds.length === 0) return censusRules;
  const selected: Rule[] = [];
  for (const id of ruleIds) {
    const rule = censusRules.find((each) => each.id === id);
    if (rule === undefined) {
      throw new Error(
        `unknown rule "${id}" (known rules: ${censusRules.map((each) => each.id).join(", ")})`
      );
    }
    if (!selected.includes(rule)) selected.push(rule);
  }
  return selected;
}

function populationsNeededBy(rules: readonly Rule[]): Set<Population> {
  const needed = new Set<Population>();
  for (const rule of rules) {
    for (const pop of rule.reads) needed.add(pop);
  }
  return needed;
}

/** Prints how many files each needed population holds; a population with none is UNKNOWN, since
 *  a read that found no file and a tree with no item print the same count of items. */
function printAndCheckPopulations(
  populations: PopulationFiles,
  needed: ReadonlySet<Population>
): boolean {
  console.log("populations:");
  let known = true;
  for (const pop of allPopulations) {
    if (!needed.has(pop)) continue;
    const count = populations.get(pop)?.length ?? 0;
    console.log(`  ${pop}: ${count}`);
    if (count === 0) {
      console.error(`UNKNOWN: population ${pop} has 0 files`);
      known = false;
    }
  }
  return known;
}

function runUpdate(repoRoot: string, rules: readonly Rule[]): number {
  const needed = populationsNeededBy(rules);
  const working = readWorkingTreePopulations(repoRoot, needed);
  if (!printAndCheckPopulations(working, needed)) return 1;
  for (const rule of rules) {
    const rel = baselineRelPath(rule.id);
    const items = rule.find(filesForRule(working, rule.reads));
    const next = updateRuleBaseline(rule, items, readOptionalDiskFile(repoRoot, rel));
    writeBaselineFile(repoRoot, rel, next);
  }
  return 0;
}

function runCheck(
  repoRoot: string,
  rules: readonly Rule[],
  cliBase: string | undefined,
  cliHead: string | undefined
): number {
  const needed = populationsNeededBy(rules);
  const working = readWorkingTreePopulations(repoRoot, needed);
  if (!printAndCheckPopulations(working, needed)) return 1;

  const base = resolveBase(repoRoot, { cliBase });
  const head = resolveHead(repoRoot, { cliHead });
  console.log(`base: ${base.sha} (${base.label})`);
  console.log(`head: ${head.sha ?? "the checked tree"} (${head.label})`);

  const baseBaselines = readFilesAtRevision(repoRoot, base.sha, baselinesRelDir);
  const headBaselines =
    head.sha === undefined ? undefined : readFilesAtRevision(repoRoot, head.sha, baselinesRelDir);

  // The base's tree is read only where a rule's baseline is absent from the base and present at
  // the head: then the head's lines are held to the items the base already had.
  let basePopulations: PopulationFiles | undefined;
  const itemsAtBase = (rule: Rule) => () => {
    basePopulations ??= readRevisionPopulations(repoRoot, base.sha, needed);
    return rule.find(filesForRule(basePopulations, rule.reads));
  };

  let errorCount = 0;
  let unknown = false;
  for (const rule of rules) {
    const files = filesForRule(working, rule.reads);
    const items = rule.find(files);
    const listing = rule.listing?.(files);
    console.log(`${rule.id}: ${rule.summary} (${items.length} items)`);
    if (listing !== undefined) {
      for (const line of listing) console.log(`  ${line}`);
      if (listing.length === 0) {
        console.error(`UNKNOWN: ${rule.id} read no file, so its listing says nothing`);
        unknown = true;
      }
    }
    for (const item of items) console.log(`  item: ${item.file}: ${item.content}`);

    const rel = baselineRelPath(rule.id);
    const treeBaselineText = readOptionalDiskFile(repoRoot, rel);
    const comparison = compareRule({
      rule,
      treeItems: items,
      treeBaselineText,
      headBaselineText: headBaselines === undefined ? treeBaselineText : headBaselines.get(rel),
      baseBaselineText: baseBaselines.get(rel),
      itemsAtBase: itemsAtBase(rule),
    });
    for (const warning of comparison.warnings) console.warn(`  warning: ${warning}`);
    for (const error of comparison.errors) {
      console.error(`  error: ${error}`);
      errorCount += 1;
    }
  }

  return errorCount > 0 || unknown ? 1 : 0;
}

function main(argv: readonly string[]): number {
  const args = readArguments(argv);
  const rules = selectRules(args.ruleIds);
  const repoRoot = findRepoRoot(process.cwd());
  return args.update ? runUpdate(repoRoot, rules) : runCheck(repoRoot, rules, args.base, args.head);
}

if (import.meta.main) {
  try {
    process.exit(main(process.argv.slice(2)));
  } catch (error) {
    console.error(`error: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
