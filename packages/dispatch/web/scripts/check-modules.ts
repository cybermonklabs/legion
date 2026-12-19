import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import {
  CONFIG,
  collectBreaches,
  cruiseArguments,
  cruiseRoots,
  DEPENDENCY_CRUISER,
  isCheckedModule,
  parseCruiseResult,
  RootRefusal,
  readModuleRules,
} from "./check-modules/cruise";
import {
  type Count,
  checkKnown,
  countOf,
  edgeLabel,
  featureBreachKey,
  featureProblems,
  knownEntries,
  moduleBreachKey,
  type Print,
  reportOwners,
} from "./check-modules/known";
import { FEATURE_CYCLE, FEATURE_CYCLES_FILE, MODULE_VIOLATIONS_FILE } from "./known-files";
import { movesOf, resolveMoveBase } from "./moves";

export {
  type Breach,
  type CruiseResult,
  collectBreaches,
  cruiseArguments,
  cruiseRoots,
  DEPENDENCY_CRUISER,
  readModuleRules,
} from "./check-modules/cruise";

export const BIOME = fileURLToPath(
  new URL("bin/biome", import.meta.resolve("@biomejs/biome/package.json"))
);

const USAGE = "bun run check:modules [--base <ref>] [--report owners] [--prune]";

export interface CheckModulesFlags {
  base?: string;
  prune?: boolean;
  report?: "owners";
}

interface ChildResult {
  code: number;
  stdout: string;
  stderr: string;
}

interface CheckModulesTools {
  print?: Print;
  cruise?: (root: string, args: string[]) => Promise<ChildResult>;
  format?: (root: string, files: string[]) => Promise<void>;
}

async function run(root: string, argv: string[]): Promise<ChildResult> {
  const child = Bun.spawn(argv, { cwd: root, stdout: "pipe", stderr: "pipe" });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, stdout, stderr };
}

async function runCruiser(root: string, args: string[]): Promise<ChildResult> {
  return run(root, [process.execPath, DEPENDENCY_CRUISER, ...args]);
}

async function formatKnown(root: string, files: string[]) {
  const result = await run(root, [process.execPath, BIOME, "format", "--write", ...files]);
  if (result.code !== 0)
    throw new Error(
      `Biome exited ${result.code}: ${result.stderr.trim()}; fix the formatter error and run --prune again`
    );
}

export async function checkModules(
  root: string,
  flags: CheckModulesFlags,
  { print = console.log, cruise = runCruiser, format = formatKnown }: CheckModulesTools = {}
): Promise<number> {
  try {
    const roots = await cruiseRoots(root);
    const base = await resolveMoveBase(root, flags.base);
    if (flags.base !== undefined && base === undefined) {
      print(`check:modules: --base ${flags.base} names no commit; fetch it or name another commit`);
      return 2;
    }
    if (roots.length === 0) {
      print("0 files cruised");
      print(
        "UNKNOWN: no tracked script roots in packages/dispatch or packages/proof-editor; stage a TypeScript file and rerun check:modules"
      );
      return 2;
    }
    const cruised = await cruise(root, cruiseArguments(roots));
    if (cruised.code !== 0) {
      print(
        `dependency-cruiser exited ${cruised.code}: ${cruised.stderr.trim()}; fix the tool error and rerun check:modules`
      );
      return 2;
    }
    const result = parseCruiseResult(cruised.stdout);
    const files = result.modules.filter(({ source }) => isCheckedModule(source));
    print(
      `${files.length} files cruised; dependency-cruiser totalCruised: ${result.summary.totalCruised}`
    );
    if (!files.some(({ source }) => source.endsWith(".ts") || source.endsWith(".tsx"))) {
      print(
        "UNKNOWN: no .ts or .tsx module in packages/dispatch or packages/proof-editor; stage a TypeScript file and rerun check:modules"
      );
      return 2;
    }
    const rules = readModuleRules(root);
    const breaches = collectBreaches(result, rules);
    print(`${breaches.featureCycles.length} feature-directory edges inside a cycle`);
    const moves = base ? await movesOf(root, base) : [];
    const move = moves.length > 0;
    if (move)
      print(
        `move exception: the head adds ${moves.join(", ")}; stale entries and stale public files pass`
      );
    else if (base)
      print(
        `no move exception: the head adds no tracked directory under tools/moves/registry/ against ${base}`
      );
    else
      print(
        "no move exception: HEAD and origin/main have no merge base; supply --base <commit> to compare a move"
      );

    const modules = knownEntries(root, MODULE_VIOLATIONS_FILE, print);
    const features = knownEntries(root, FEATURE_CYCLES_FILE, print);
    const counts = new Map<string, Count>();
    const comments = new Map<string, string | undefined>();
    for (const rule of rules) {
      if (rule.severity !== "error") continue;
      countOf(counts, rule.name);
      comments.set(rule.name, rule.comment);
    }
    countOf(counts, FEATURE_CYCLE);
    const staleModules = checkKnown(
      modules,
      breaches.modules,
      moduleBreachKey,
      (breach) => ({
        rule: breach.rule.name,
        label:
          edgeLabel(breach) +
          (breach.cycle ? ` (cycle: ${breach.cycle.map(({ name }) => name).join(" -> ")})` : ""),
        remedy:
          comments.get(breach.rule.name) ??
          `fix the import that breaks ${breach.rule.name} in ${CONFIG}`,
      }),
      counts,
      print
    );
    const staleFeatures = checkKnown(
      features,
      breaches.featureCycles,
      featureBreachKey,
      (edge) => ({
        rule: FEATURE_CYCLE,
        label: edgeLabel(edge),
        remedy: "move shared code out of the component or remove an import that closes the cycle",
      }),
      counts,
      print
    );
    const publicEntries = await featureProblems(root, rules, print);
    for (const [rule, count] of counts) {
      print(`${rule}: ${count.entries} entries, ${count.added} new, ${count.stale} stale`);
    }
    if (flags.report === "owners") reportOwners([...modules, ...features], print);
    if (flags.prune) {
      for (const [file, entries, stale] of [
        [MODULE_VIOLATIONS_FILE, modules, staleModules],
        [FEATURE_CYCLES_FILE, features, staleFeatures],
      ] as const) {
        const kept = entries.filter((entry) => !stale.has(entry)).map(({ raw }) => raw);
        writeFileSync(join(root, file), `${JSON.stringify(kept, null, 2)}\n`);
      }
      await format(root, [MODULE_VIOLATIONS_FILE, FEATURE_CYCLES_FILE]);
    }
    return modules.some((entry) => !entry.valid) ||
      features.some((entry) => !entry.valid) ||
      publicEntries.invalid ||
      (!move && publicEntries.stale) ||
      (!move && !flags.prune && (staleModules.size > 0 || staleFeatures.size > 0)) ||
      [...counts.values()].some(({ added }) => added > 0)
      ? 1
      : 0;
  } catch (error) {
    if (error instanceof RootRefusal) {
      for (const line of error.message.split("\n")) print(`refused root: ${line}`);
    } else {
      print(
        `check:modules: ${error instanceof Error ? error.message : error}; fix the input or tool error and rerun check:modules`
      );
    }
    return 2;
  }
}

function cliFlags(args: string[]): CheckModulesFlags | undefined {
  const { values } = parseArgs({
    args: args[0] === "--" ? args.slice(1) : args,
    options: { base: { type: "string" }, report: { type: "string" }, prune: { type: "boolean" } },
  });
  const { base, report, prune } = values;
  if (base === "" || base?.startsWith("-") || (report !== undefined && report !== "owners")) {
    return undefined;
  }
  return { base, report, prune };
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  let flags: CheckModulesFlags | undefined;
  try {
    flags = cliFlags(args);
  } catch (error) {
    console.error(error instanceof Error ? error.message : error);
  }
  if (flags) {
    process.exitCode = await checkModules(
      fileURLToPath(new URL("../../../..", import.meta.url)),
      flags
    );
  } else {
    console.error(`usage: ${USAGE}`);
    process.exitCode = 2;
  }
}
