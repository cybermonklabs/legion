/** Job: bun test and Playwright cannot audit the dispatch and proof-editor trees against the
 *  ratcheting test-census baselines, so this command runs every census rule and checks its base.
 */

import {
  ensureCommit,
  findRepoRoot,
  mergeBaseWithMain,
  readFileAtRevision,
  resolveBase,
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
  compareCodeUnit,
  compareRule,
  countByFile,
  dropPrFromBaseline,
  dropPrFromHeads,
  type FallbackRuleInputs,
  formatHeadPin,
  type HeadPin,
  headsRelPath,
  normalizePrNumber,
  parseHeadsFile,
  readOptionalDiskFile,
  type SeededPrItems,
  seedRuleBaseline,
  updateRuleBaseline,
  writeBaselineFile,
} from "./items";
import type { Population, Rule } from "./rule";
import { rule as classString } from "./rules/class-string";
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

/** Every R1 rule run by default (`bun run census:tests`). */
export const r1Rules: readonly Rule[] = [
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
];

/** Rules the check runs only when `--rule <id>` names them: `fixed-waits`, R2's, which
 *  `bun run lint` runs and `bun run census:tests` does not. `--update`, `--drop` and `--seed`
 *  with no `--rule` act on every rule, these among them, so a rewrite of the baselines leaves
 *  none of them behind. */
export const extraRules: readonly Rule[] = [fixedWaits];

export const allRules: readonly Rule[] = [...r1Rules, ...extraRules];

type ParsedArgs = {
  readonly ruleIds: readonly string[];
  readonly base?: string;
  readonly update: boolean;
  readonly drop: readonly string[];
  readonly seed: readonly { readonly pr: string; readonly rev: string }[];
};

function parseArgs(argv: readonly string[]): ParsedArgs {
  const ruleIds: string[] = [];
  let base: string | undefined;
  let update = false;
  const drop: string[] = [];
  const seed: { pr: string; rev: string }[] = [];

  const takeValue = (flag: string, inline: string | undefined, index: number): [string, number] => {
    if (inline !== undefined) return [inline, index];
    const next = argv[index + 1];
    if (next === undefined || next.startsWith("--")) {
      throw new Error(`missing value for ${flag}`);
    }
    return [next, index + 1];
  };

  for (let i = 0; i < argv.length; i += 1) {
    const token = argv[i];
    if (token === undefined) continue;
    const eq = token.indexOf("=");
    const flag = eq === -1 ? token : token.slice(0, eq);
    const inline = eq === -1 ? undefined : token.slice(eq + 1);

    if (flag === "--rule") {
      const [val, nextIdx] = takeValue(flag, inline, i);
      ruleIds.push(val);
      i = nextIdx;
    } else if (flag === "--base") {
      const [val, nextIdx] = takeValue(flag, inline, i);
      base = val;
      i = nextIdx;
    } else if (flag === "--update") {
      if (inline !== undefined) throw new Error("--update takes no value");
      update = true;
    } else if (flag === "--drop") {
      const [val, nextIdx] = takeValue(flag, inline, i);
      drop.push(normalizePrNumber(val));
      i = nextIdx;
    } else if (flag === "--seed") {
      const [val, nextIdx] = takeValue(flag, inline, i);
      const sep = val.indexOf("=");
      if (sep <= 0 || sep === val.length - 1) {
        throw new Error(`invalid --seed "${val}": expected <n>=<rev>`);
      }
      const pr = normalizePrNumber(val.slice(0, sep));
      const rev = val.slice(sep + 1);
      seed.push({ pr, rev });
      i = nextIdx;
    } else {
      throw new Error(`unknown option "${token}"`);
    }
  }

  const modes = Number(update) + Number(drop.length > 0) + Number(seed.length > 0);
  if (modes > 1) {
    throw new Error("--update, --drop, and --seed cannot be combined");
  }

  return { ruleIds, base, update, drop, seed };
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

function populationsNeededBy(rules: readonly Rule[]): Set<Population> {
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

async function runDrop(
  repoRoot: string,
  rules: readonly Rule[],
  prs: readonly string[]
): Promise<number> {
  for (const rule of rules) {
    const rel = baselineRelPath(rule.id);
    const existing = readOptionalDiskFile(repoRoot, rel);
    if (existing === undefined) continue;
    let text = existing;
    let lines: string[] = [];
    for (const pr of prs) {
      lines = dropPrFromBaseline(rule, text, pr);
      text = lines.length === 0 ? "" : `${lines.join("\n")}\n`;
    }
    writeBaselineFile(repoRoot, rel, lines);
  }

  const headsFile = headsRelPath();
  const existingHeads = readOptionalDiskFile(repoRoot, headsFile);
  if (existingHeads !== undefined) {
    let text = existingHeads;
    let lines: string[] = [];
    for (const pr of prs) {
      lines = dropPrFromHeads(text, pr);
      text = lines.length === 0 ? "" : `${lines.join("\n")}\n`;
    }
    writeBaselineFile(repoRoot, headsFile, lines);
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
  for (const rule of rules) {
    const items = await rule.find(filesForRule(working, rule.reads));
    const rel = baselineRelPath(rule.id);
    const existing = readOptionalDiskFile(repoRoot, rel);
    const next = updateRuleBaseline(rule, items, existing);
    writeBaselineFile(repoRoot, rel, next);
  }
  return 0;
}

async function runSeed(
  repoRoot: string,
  rules: readonly Rule[],
  needed: ReadonlySet<Population>,
  seeds: readonly { readonly pr: string; readonly rev: string }[]
): Promise<number> {
  const working = readWorkingTreePopulations(repoRoot, needed);
  if (!printAndCheckPopulations(working, needed)) return 1;

  const revPopCache = new Map<string, PopulationFiles>();
  const getRevPops = (sha: string): PopulationFiles => {
    let cached = revPopCache.get(sha);
    if (cached === undefined) {
      cached = readRevisionPopulations(repoRoot, sha, needed);
      revPopCache.set(sha, cached);
    }
    return cached;
  };

  const pins: HeadPin[] = [];
  for (const entry of seeds) {
    const head = ensureCommit(repoRoot, entry.rev, {
      prNumber: entry.pr,
      label: `${entry.pr} (${entry.rev})`,
    });
    const mergeBase = mergeBaseWithMain(repoRoot, head);
    pins.push({ pr: entry.pr, head, mergeBase });
  }

  for (const rule of rules) {
    const workingItems = await rule.find(filesForRule(working, rule.reads));
    const prInputs: SeededPrItems[] = [];
    for (const pin of pins) {
      const headPops = getRevPops(pin.head);
      const basePops = getRevPops(pin.mergeBase);
      const headItems = await rule.find(filesForRule(headPops, rule.reads));
      const mergeBaseItems = await rule.find(filesForRule(basePops, rule.reads));
      prInputs.push({ pr: pin.pr, headItems, mergeBaseItems });
    }
    const lines = seedRuleBaseline(rule, workingItems, prInputs);
    writeBaselineFile(repoRoot, baselineRelPath(rule.id), lines);
  }

  writeBaselineFile(repoRoot, headsRelPath(), pins.map(formatHeadPin));
  return 0;
}

async function runCheck(
  repoRoot: string,
  rules: readonly Rule[],
  needed: ReadonlySet<Population>,
  cliBase: string | undefined
): Promise<number> {
  const working = readWorkingTreePopulations(repoRoot, needed);
  if (!printAndCheckPopulations(working, needed)) return 1;

  const base = resolveBase(repoRoot, { cliBase });

  const revPopCache = new Map<string, PopulationFiles>();
  const getRevPops = (sha: string): PopulationFiles => {
    let cached = revPopCache.get(sha);
    if (cached === undefined) {
      cached = readRevisionPopulations(repoRoot, sha, needed);
      revPopCache.set(sha, cached);
    }
    return cached;
  };

  let headsByPr: Map<string, HeadPin> | undefined;
  const getHeadPin = (pr: string): HeadPin | undefined => {
    if (headsByPr === undefined) {
      headsByPr = new Map<string, HeadPin>();
      const raw = readOptionalDiskFile(repoRoot, headsRelPath());
      if (raw !== undefined) {
        for (const pin of parseHeadsFile(raw, headsRelPath())) {
          headsByPr.set(pin.pr, pin);
        }
      }
    }
    return headsByPr.get(pr);
  };

  const ensuredPrCommits = new Map<
    string,
    { readonly head: string; readonly mergeBase: string } | { readonly error: string }
  >();
  const resolvePinnedPr = (
    pr: string
  ): { readonly head: string; readonly mergeBase: string } | { readonly error: string } => {
    const cached = ensuredPrCommits.get(pr);
    if (cached !== undefined) return cached;
    const pin = getHeadPin(pr);
    if (pin === undefined) {
      const missing = { error: `${pr} is not pinned in ${headsRelPath()}` };
      ensuredPrCommits.set(pr, missing);
      return missing;
    }
    try {
      const head = ensureCommit(repoRoot, pin.head, {
        prNumber: pr,
        label: `pinned head ${pin.head} for ${pr}`,
      });
      const mergeBase = ensureCommit(repoRoot, pin.mergeBase, {
        label: `pinned merge-base ${pin.mergeBase} for ${pr}`,
      });
      const resolved = { head, mergeBase };
      ensuredPrCommits.set(pr, resolved);
      return resolved;
    } catch (error) {
      const failed = { error: error instanceof Error ? error.message : String(error) };
      ensuredPrCommits.set(pr, failed);
      return failed;
    }
  };

  let errorCount = 0;

  for (const rule of rules) {
    const headItems = await rule.find(filesForRule(working, rule.reads));
    console.log(`${rule.id}: ${rule.summary} (${headItems.length} items)`);
    if (rule.counts) {
      const counts = countByFile(headItems);
      for (const file of [...counts.keys()].sort(compareCodeUnit)) {
        console.log(`  ${file}: ${counts.get(file)}`);
      }
    } else {
      for (const item of headItems) {
        const at = item.line === undefined ? "" : `:${item.line}`;
        console.log(`  ${item.file}${at}: ${item.content}`);
      }
    }

    const rel = baselineRelPath(rule.id);
    const headBaselineText = readOptionalDiskFile(repoRoot, rel);
    const baseBaselineText = readFileAtRevision(repoRoot, base.sha, rel);

    const comparison = await compareRule({
      rule,
      headItems,
      headBaselineText,
      baseBaselineText,
      loadFallback: async (): Promise<FallbackRuleInputs> => {
        const basePops = getRevPops(base.sha);
        const baseItems = await rule.find(filesForRule(basePops, rule.reads));
        return {
          baseItems,
          prItems: async (pr: string) => {
            const resolved = resolvePinnedPr(pr);
            if ("error" in resolved) return resolved;
            const headPops = getRevPops(resolved.head);
            const mergeBasePops = getRevPops(resolved.mergeBase);
            const prHeadItems = await rule.find(filesForRule(headPops, rule.reads));
            const prMergeBaseItems = await rule.find(filesForRule(mergeBasePops, rule.reads));
            return { headItems: prHeadItems, mergeBaseItems: prMergeBaseItems };
          },
        };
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
  const args = parseArgs(argv);
  // With no --rule, a rewrite of the baselines takes every rule and the check (`bun run
  // census:tests`) takes R1's alone.
  const rewrites = args.update || args.drop.length > 0 || args.seed.length > 0;
  const rules = selectRules(args.ruleIds, rewrites ? allRules : r1Rules);
  const repoRoot = findRepoRoot(process.cwd());
  const needed = populationsNeededBy(rules);

  if (args.drop.length > 0) {
    return runDrop(repoRoot, rules, args.drop);
  }
  if (args.update) {
    return runUpdate(repoRoot, rules, needed);
  }
  if (args.seed.length > 0) {
    return runSeed(repoRoot, rules, needed, args.seed);
  }
  return runCheck(repoRoot, rules, needed, args.base);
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
