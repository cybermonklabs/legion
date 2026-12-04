/** Job: bun test and Playwright cannot audit the dispatch and proof-editor trees against the
 *  ratcheting test-census baselines, so this command runs every census rule and checks its base,
 *  and prints the listing of each rule that lists (`fakes`) beside them.
 */

import { parseArgs } from "node:util";

import {
  ensureCommit,
  findRepoRoot,
  mergeBaseWithMain,
  readFilesAtRevision,
  resolveBase,
  resolveHead,
} from "./base";
import {
  allPopulations,
  filesForRule,
  optionalPopulations,
  type PopulationFiles,
  readRevisionPopulations,
  readWorkingTreePopulations,
} from "./files";
import {
  baselineRelPath,
  baselinesRelDir,
  compareRule,
  countByFile,
  dropPrFromBaseline,
  dropPrFromHeads,
  fallbackCommits,
  formatHeadPin,
  type HeadPin,
  headsRelPath,
  normalizePrNumber,
  type PinnedCommits,
  parseHeadsFile,
  readOptionalDiskFile,
  seedRuleBaseline,
  updateRuleBaseline,
  writeBaselineFile,
} from "./items";
import { compareCodeUnit, type Item, type Population, parsingOnce, type Rule } from "./rule";
import { rule as classString } from "./rules/class-string";
import { rule as fakes } from "./rules/fakes";
import { rule as fixedWaits } from "./rules/fixed-waits";
import { rule as handSql } from "./rules/hand-sql";
import { rule as headCommentJob } from "./rules/head-comment-job";
import { rule as junitReader } from "./rules/junit-reader";
import { rule as mockOnly } from "./rules/mock-only";
import { rule as psqlChild } from "./rules/psql-child";
import { rule as rowGuard } from "./rules/row-guard";
import { rule as shellSleep } from "./rules/shell-sleep";
import { rule as sourceSkip } from "./rules/source-skip";
import { rule as sourceTextRead } from "./rules/source-text-read";
import { rule as spyonApi } from "./rules/spyon-api";
import { rule as stoppedWriteNote } from "./rules/stopped-write-note";

/** The rules the check runs with no `--rule`, as `bun run census:tests` runs it. */
export const censusRules: readonly Rule[] = [
  spyonApi,
  mockOnly,
  stoppedWriteNote,
  sourceTextRead,
  classString,
  sourceSkip,
  handSql,
  psqlChild,
  shellSleep,
  rowGuard,
  junitReader,
  headCommentJob,
  fakes,
];

/** The rules the check runs only when `--rule <id>` names them: `fixed-waits`, which `bun run
 *  lint` runs and `bun run census:tests` does not. `--update`, `--drop` and `--seed` with no
 *  `--rule` act on every rule, these among them, so a rewrite of the baselines leaves none of
 *  them behind. */
const lintRules: readonly Rule[] = [fixedWaits];

const allRules: readonly Rule[] = [...censusRules, ...lintRules];

/** A `--seed <n>=<rev>`: a pull request's number and the revision of its head. */
type Seed = { readonly pr: string; readonly rev: string };

type ParsedArgs = {
  readonly ruleIds: readonly string[];
  readonly base?: string;
  readonly head?: string;
  readonly update: boolean;
  readonly drop: readonly string[];
  readonly seed: readonly Seed[];
};

function readArguments(argv: readonly string[]): ParsedArgs {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      rule: { type: "string", multiple: true },
      base: { type: "string" },
      head: { type: "string" },
      update: { type: "boolean" },
      drop: { type: "string", multiple: true },
      seed: { type: "string", multiple: true },
    },
    strict: true,
  });
  const update = values.update ?? false;
  const drop = (values.drop ?? []).map(normalizePrNumber);
  const seed = (values.seed ?? []).map((value): Seed => {
    const sep = value.indexOf("=");
    if (sep <= 0 || sep === value.length - 1) {
      throw new Error(`invalid --seed "${value}": expected <n>=<rev>`);
    }
    return { pr: normalizePrNumber(value.slice(0, sep)), rev: value.slice(sep + 1) };
  });

  const modes = Number(update) + Number(drop.length > 0) + Number(seed.length > 0);
  if (modes > 1) {
    throw new Error("--update, --drop, and --seed cannot be combined");
  }

  return { ruleIds: values.rule ?? [], base: values.base, head: values.head, update, drop, seed };
}

/** The rules `--rule` names, or `whenNone` where it names none. */
function selectRules(ruleIds: readonly string[], whenNone: readonly Rule[]): readonly Rule[] {
  if (ruleIds.length === 0) return whenNone;
  const byId = new Map(allRules.map((rule) => [rule.id, rule]));
  const selected: Rule[] = [];
  const seen = new Set<string>();
  for (const id of ruleIds) {
    const rule = byId.get(id);
    if (rule === undefined) {
      const known = allRules.map((r) => r.id).join(", ");
      throw new Error(`unknown rule "${id}" (known rules: ${known})`);
    }
    if (!seen.has(id)) {
      seen.add(id);
      selected.push(rule);
    }
  }
  return selected;
}

function populationsNeededBy(rules: Iterable<Rule>): Set<Population> {
  const needed = new Set<Population>();
  for (const rule of rules) {
    for (const pop of rule.reads) needed.add(pop);
  }
  return needed;
}

function printAndCheckPopulations(
  populations: PopulationFiles,
  needed: ReadonlySet<Population>
): boolean {
  console.log("populations:");
  let unknown = false;
  for (const pop of allPopulations) {
    if (!needed.has(pop)) continue;
    const count = populations.get(pop)?.length ?? 0;
    console.log(`  ${pop}: ${count}`);
    if (count === 0 && !optionalPopulations.has(pop)) {
      console.error(`UNKNOWN: population ${pop} has 0 files`);
      unknown = true;
    }
  }
  return !unknown;
}

/** Each rule's items over one tree, each code file of the tree parsed once for all of them and
 *  its syntax tree dropped once they are done. */
function itemsOver(
  populations: PopulationFiles,
  rules: Iterable<Rule>
): Promise<Map<Rule, readonly Item[]>> {
  return parsingOnce(async () => {
    const items = new Map<Rule, readonly Item[]>();
    for (const rule of rules) {
      items.set(rule, await rule.find(filesForRule(populations, rule.reads)));
    }
    return items;
  });
}

/** Each rule's items over the tree of each revision `rulesAt` names, by revision: a revision's
 *  populations are read, and its code parsed, once for all the rules it names, and dropped before
 *  the next revision's are read. */
async function itemsAtRevisions(
  repoRoot: string,
  rulesAt: ReadonlyMap<string, ReadonlySet<Rule>>
): Promise<Map<string, Map<Rule, readonly Item[]>>> {
  const items = new Map<string, Map<Rule, readonly Item[]>>();
  for (const [sha, rules] of rulesAt) {
    const populations = readRevisionPopulations(repoRoot, sha, populationsNeededBy(rules));
    items.set(sha, await itemsOver(populations, rules));
  }
  return items;
}

/** A rule's items among those the census read over `tree`; throws where it read none for it. */
function itemsFor(
  items: ReadonlyMap<Rule, readonly Item[]> | undefined,
  rule: Rule,
  tree: string
): readonly Item[] {
  const found = items?.get(rule);
  if (found === undefined) throw new Error(`the census read no items of ${rule.id} over ${tree}`);
  return found;
}

const workingTree = "the working tree";

/** The commits `heads.txt` pins for a number, each fetched where it is missing, or why they could
 *  not be read; `heads.txt` is read at the first number asked for, and each number once. */
function pinnedCommits(
  repoRoot: string,
  readHeadsText: () => string | undefined
): (pr: string) => PinnedCommits {
  let pins: ReadonlyMap<string, HeadPin> | undefined;
  const resolved = new Map<string, PinnedCommits>();
  const resolve = (pr: string): PinnedCommits => {
    pins ??= new Map(
      parseHeadsFile(readHeadsText() ?? "", headsRelPath()).map((pin) => [pin.pr, pin])
    );
    const pin = pins.get(pr);
    if (pin === undefined) return { error: `${pr} is not pinned in ${headsRelPath()}` };
    try {
      const head = ensureCommit(repoRoot, pin.head, {
        prNumber: pr,
        label: `pinned head ${pin.head} for ${pr}`,
      });
      const mergeBase = ensureCommit(repoRoot, pin.mergeBase, {
        label: `pinned merge-base ${pin.mergeBase} for ${pr}`,
      });
      return { head, mergeBase };
    } catch (error) {
      return { error: error instanceof Error ? error.message : String(error) };
    }
  };
  return (pr) => {
    let commits = resolved.get(pr);
    if (commits === undefined) {
      commits = resolve(pr);
      resolved.set(pr, commits);
    }
    return commits;
  };
}

function runDrop(repoRoot: string, rules: readonly Rule[], prs: ReadonlySet<string>): number {
  for (const rule of rules) {
    const rel = baselineRelPath(rule.id);
    const existing = readOptionalDiskFile(repoRoot, rel);
    if (existing === undefined) continue;
    writeBaselineFile(repoRoot, rel, dropPrFromBaseline(rule, existing, prs));
  }

  const existingHeads = readOptionalDiskFile(repoRoot, headsRelPath());
  if (existingHeads !== undefined) {
    writeBaselineFile(repoRoot, headsRelPath(), dropPrFromHeads(existingHeads, prs));
  }
  return 0;
}

async function runUpdate(
  repoRoot: string,
  rules: readonly Rule[],
  needed: ReadonlySet<Population>
): Promise<number> {
  const working = readWorkingTreePopulations(repoRoot, needed);
  if (!printAndCheckPopulations(working, needed)) return 1;
  const items = await itemsOver(working, rules);
  for (const rule of rules) {
    const rel = baselineRelPath(rule.id);
    const existing = readOptionalDiskFile(repoRoot, rel);
    const next = updateRuleBaseline(rule, itemsFor(items, rule, workingTree), existing);
    writeBaselineFile(repoRoot, rel, next);
  }
  return 0;
}

async function runSeed(
  repoRoot: string,
  rules: readonly Rule[],
  needed: ReadonlySet<Population>,
  seeds: readonly Seed[]
): Promise<number> {
  const working = readWorkingTreePopulations(repoRoot, needed);
  if (!printAndCheckPopulations(working, needed)) return 1;

  const pins = seeds.map((entry): HeadPin => {
    const head = ensureCommit(repoRoot, entry.rev, {
      prNumber: entry.pr,
      label: `${entry.pr} (${entry.rev})`,
    });
    return { pr: entry.pr, head, mergeBase: mergeBaseWithMain(repoRoot, head) };
  });

  const workingItems = await itemsOver(working, rules);
  const everyRule: ReadonlySet<Rule> = new Set(rules);
  const rulesAt = new Map<string, ReadonlySet<Rule>>();
  for (const pin of pins) {
    rulesAt.set(pin.head, everyRule);
    rulesAt.set(pin.mergeBase, everyRule);
  }
  const revisionItems = await itemsAtRevisions(repoRoot, rulesAt);

  for (const rule of rules) {
    const prInputs = pins.map((pin) => ({
      pr: pin.pr,
      headItems: itemsFor(revisionItems.get(pin.head), rule, pin.head),
      mergeBaseItems: itemsFor(revisionItems.get(pin.mergeBase), rule, pin.mergeBase),
    }));
    const lines = seedRuleBaseline(rule, itemsFor(workingItems, rule, workingTree), prInputs);
    writeBaselineFile(repoRoot, baselineRelPath(rule.id), lines);
  }

  writeBaselineFile(repoRoot, headsRelPath(), pins.map(formatHeadPin));
  return 0;
}

async function runCheck(
  repoRoot: string,
  rules: readonly Rule[],
  needed: ReadonlySet<Population>,
  cliBase: string | undefined,
  cliHead: string | undefined
): Promise<number> {
  const working = readWorkingTreePopulations(repoRoot, needed);
  if (!printAndCheckPopulations(working, needed)) return 1;

  const base = resolveBase(repoRoot, { cliBase });
  const head = resolveHead(repoRoot, { cliHead });
  console.log(`base: ${base.sha} (${base.label})`);
  console.log(`head: ${head.sha ?? "the checked tree"} (${head.label})`);

  const treeItems = await itemsOver(working, rules);
  const baseBaselines = readFilesAtRevision(repoRoot, base.sha, baselinesRelDir);
  const headBaselines =
    head.sha === undefined ? undefined : readFilesAtRevision(repoRoot, head.sha, baselinesRelDir);
  const pinned = pinnedCommits(repoRoot, () =>
    headBaselines === undefined
      ? readOptionalDiskFile(repoRoot, headsRelPath())
      : headBaselines.get(headsRelPath())
  );
  const checks = rules.map((rule) => {
    const rel = baselineRelPath(rule.id);
    const treeBaselineText = readOptionalDiskFile(repoRoot, rel);
    return {
      rule,
      treeBaselineText,
      headBaselineText: headBaselines === undefined ? treeBaselineText : headBaselines.get(rel),
      baseBaselineText: baseBaselines.get(rel),
    };
  });

  // Where the base holds no baseline of a rule and the head adds one, its comparison reads its
  // items over the base's tree and the commits heads.txt pins: each such tree is read once, for
  // every rule that reads it.
  const rulesAt = new Map<string, Set<Rule>>();
  for (const { rule, headBaselineText, baseBaselineText } of checks) {
    if (baseBaselineText !== undefined || rule.lists) continue;
    for (const sha of fallbackCommits(rule, headBaselineText, { base: base.sha, pinned })) {
      const reading = rulesAt.get(sha) ?? new Set<Rule>();
      reading.add(rule);
      rulesAt.set(sha, reading);
    }
  }
  const revisionItems = await itemsAtRevisions(repoRoot, rulesAt);

  let errorCount = 0;
  for (const { rule, treeBaselineText, headBaselineText, baseBaselineText } of checks) {
    const items = itemsFor(treeItems, rule, workingTree);
    console.log(`${rule.id}: ${rule.summary} (${items.length} items)`);
    if (rule.counts) {
      const counts = countByFile(items);
      for (const file of [...counts.keys()].sort(compareCodeUnit)) {
        console.log(`  ${file}: ${counts.get(file)}`);
      }
    } else {
      for (const item of items) {
        const at = item.line === undefined ? "" : `:${item.line}`;
        console.log(`  ${item.file}${at}: ${item.content}`);
      }
    }
    // A listing has no baseline to compare its items with: its rule's `find` threw where they
    // could not be listed.
    if (rule.lists) continue;

    const comparison = compareRule({
      rule,
      treeItems: items,
      treeBaselineText,
      headBaselineText,
      baseBaselineText,
      fallback: {
        base: base.sha,
        pinned,
        itemsAt: (sha) => itemsFor(revisionItems.get(sha), rule, sha),
      },
    });

    for (const note of comparison.accepted) console.log(`  ${note}`);
    for (const warning of comparison.warnings) console.warn(`  warning: ${warning}`);
    for (const error of comparison.errors) {
      console.error(`  error: ${error}`);
      errorCount += 1;
    }
  }

  return errorCount > 0 ? 1 : 0;
}

export async function main(argv: readonly string[]): Promise<number> {
  const args = readArguments(argv);
  // With no --rule, a rewrite of the baselines takes every rule and the check (`bun run
  // census:tests`) takes `censusRules` alone. A rule that lists has no baseline, so no rewrite
  // takes it.
  const rewrites = args.update || args.drop.length > 0 || args.seed.length > 0;
  const selected = selectRules(args.ruleIds, rewrites ? allRules : censusRules);
  const rules = rewrites ? selected.filter((rule) => !rule.lists) : selected;
  const repoRoot = findRepoRoot(process.cwd());
  const needed = populationsNeededBy(rules);

  if (args.drop.length > 0) {
    return runDrop(repoRoot, rules, new Set(args.drop));
  }
  if (args.update) {
    return runUpdate(repoRoot, rules, needed);
  }
  if (args.seed.length > 0) {
    return runSeed(repoRoot, rules, needed, args.seed);
  }
  return runCheck(repoRoot, rules, needed, args.base, args.head);
}

if (import.meta.main) {
  try {
    const code = await main(process.argv.slice(2));
    process.exit(code);
  } catch (error) {
    console.error(`error: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
