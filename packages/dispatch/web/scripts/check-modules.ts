import { lstatSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { extname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { movesOf, resolveMoveBase } from "./moves";
import { indexEntries, trackedFiles } from "./tree-files";

export const SCRIPT_EXTENSIONS: Readonly<Record<string, true>> = {
  ".ts": true,
  ".tsx": true,
  ".mts": true,
  ".cts": true,
  ".js": true,
  ".jsx": true,
  ".mjs": true,
  ".cjs": true,
};

export const DEPENDENCY_CRUISER = fileURLToPath(
  new URL("../../bin/dependency-cruiser.mjs", import.meta.resolve("dependency-cruiser"))
);

export const BIOME = fileURLToPath(
  new URL("bin/biome", import.meta.resolve("@biomejs/biome/package.json"))
);
export const MODULE_VIOLATIONS_FILE = ".dependency-cruiser-known-violations.json";
export const FEATURE_CYCLES_FILE = ".dependency-cruiser-known-feature-cycles.json";

const CONFIG = ".dependency-cruiser.json";
const PACKAGES = ["packages/dispatch", "packages/proof-editor"];
const FEATURES = "packages/dispatch/web/src/features/";
const PRIVATE = "feature-private";
const FEATURE_CYCLE = "no-feature-cycle";
const FEATURE_NAME = /^[A-Za-z0-9_-]+$/;
const OWNER = /^[A-Z][A-Z0-9]*-[0-9]+$/;
const TEST_FILE =
  /(\.test\.|\.spec\.|\.e2e\.|fixture|\.coverage\.)[^/]*$|\/(__tests__|fixtures|__fixtures__|testdata)\//;
const USAGE = "bun run check:modules [--base <ref>] [--report owners] [--prune]";

// Resolve both from the same dependency-cruiser installation that the command runs.
const cruiseRequire = createRequire(DEPENDENCY_CRUISER);
const picomatch: { scan(path: string): { isGlob: boolean } } = cruiseRequire("picomatch");

function missing(error: unknown): boolean {
  return (error as NodeJS.ErrnoException).code === "ENOENT";
}

function isCheckedModule(path: string): boolean {
  return PACKAGES.some((pkg) => path.startsWith(`${pkg}/`));
}

class RootRefusal extends Error {}

export async function cruiseRoots(root: string): Promise<string[]> {
  const roots = new Set<string>();
  const refused = new Set<string>();
  for (const { mode, path } of await indexEntries(root, PACKAGES)) {
    if (!Object.hasOwn(SCRIPT_EXTENSIONS, extname(path))) continue;
    let stat: ReturnType<typeof lstatSync>;
    try {
      stat = lstatSync(join(root, path));
    } catch (error) {
      if (missing(error) || (error as NodeJS.ErrnoException).code === "ENOTDIR") continue;
      throw error;
    }
    if (mode !== "100644" && mode !== "100755") {
      refused.add(`${path} (index mode ${mode}); stage a regular file or remove the index entry`);
    } else if (!stat.isFile()) {
      refused.add(
        `${path} (not a regular file on disk); restore a regular file or remove the path`
      );
    } else if (picomatch.scan(path).isGlob) {
      refused.add(`${path} (glob root); rename the script to a path without glob syntax`);
    } else {
      roots.add(path);
    }
  }
  if (refused.size > 0) throw new RootRefusal([...refused].join("\n"));
  return [...roots].sort();
}

export function cruiseArguments(roots: readonly string[]): string[] {
  return [
    "--config",
    CONFIG,
    "--exclude",
    "^$", // Replaces the configuration's exclude with one that matches no path.
    "--output-type",
    "json",
    ...roots, // A generated file no source imports is not a node of the graph.
  ];
}

type Pattern = string | string[];

interface PathFilter {
  path?: Pattern;
  pathNot?: Pattern;
}

export interface ModuleRule {
  name: string;
  severity: string;
  comment?: string;
  from?: PathFilter;
  to?: PathFilter & { circular?: boolean };
}

interface RuleResult {
  name: string;
  severity: string;
}

interface CycleStep {
  name: string;
  dependencyTypes: string[];
}

interface CruiseDependency {
  module: string;
  resolved: string;
  dependencyTypes: string[];
  couldNotResolve?: boolean;
  valid?: boolean;
  rules?: RuleResult[];
  cycle?: CycleStep[];
}

interface CruiseModule {
  source: string;
  dependencies: CruiseDependency[];
}

interface Edge {
  from: string;
  to: string;
}

/** The dependency-cruiser baseline shape for an edge or a file cycle. */
export interface Breach extends Edge {
  type?: "dependency" | "cycle";
  unresolvedTo?: string;
  dependencyTypes?: string[];
  rule: RuleResult;
  cycle?: CycleStep[];
}

export interface CruiseResult {
  modules: CruiseModule[];
  summary: { totalCruised: number; violations?: Breach[] };
}

export function readModuleRules(root: string): ModuleRule[] {
  const rules = JSON.parse(readFileSync(join(root, CONFIG), "utf8")).forbidden;
  if (!Array.isArray(rules)) throw new Error(`${CONFIG} must have a forbidden rule list`);
  return rules;
}

function patterns(pattern: Pattern | undefined): string[] {
  return typeof pattern === "string" ? [pattern] : (pattern ?? []);
}

function joinedPattern(pattern: Pattern | undefined): RegExp | undefined {
  const list = patterns(pattern);
  return list.length ? new RegExp(list.join("|")) : undefined;
}

function writtenNameRules(rules: readonly ModuleRule[]) {
  return rules.flatMap((rule) => {
    if (rule.severity !== "error") return [];
    const names = joinedPattern(
      patterns(rule.to?.path).filter(
        (path) => path.startsWith("^") && !path.startsWith("^packages/")
      )
    );
    if (!names) return [];
    return [
      {
        rule,
        names,
        from: joinedPattern(rule.from?.path),
        fromNot: joinedPattern(rule.from?.pathNot),
        toNot: patterns(rule.to?.pathNot).join("|"),
      },
    ];
  });
}

function forImporter(source: string, candidates: ReturnType<typeof writtenNameRules>) {
  return candidates.flatMap(({ rule, names, from, fromNot, toNot }) => {
    const match = from?.exec(source);
    if ((from && !match) || fromNot?.test(source)) return [];
    // dependency-cruiser normalizes pattern lists with `|` and replaces $<digit> with
    // captures from `from.path`. On this pass the whole target filter reads the written name.
    const groups = match && match.length > 1 ? match.filter((group) => group !== undefined) : [];
    const substitute = (pattern: string) =>
      groups.reduce((text, group, index) => text.replaceAll(`$${index}`, () => group), pattern);
    return [
      {
        rule,
        names: groups.length ? new RegExp(substitute(names.source)) : names,
        toNot: toNot ? new RegExp(substitute(toNot)) : undefined,
      },
    ];
  });
}

function asBreach(
  from: string,
  dependency: CruiseDependency,
  rule: RuleResult,
  circular: boolean
): Breach {
  const cycle = circular ? dependency.cycle : undefined;
  return {
    type: cycle ? "cycle" : "dependency",
    from,
    to: dependency.resolved,
    unresolvedTo: dependency.module,
    dependencyTypes: dependency.dependencyTypes,
    rule: { name: rule.name, severity: rule.severity },
    ...(cycle && { cycle }),
  };
}

function featureDirectory(path: string): string | undefined {
  if (!path.startsWith(FEATURES)) return undefined;
  const slash = path.indexOf("/", FEATURES.length);
  return slash < 0 ? undefined : path.slice(FEATURES.length, slash);
}

/** Tarjan's algorithm: an edge is in a cycle iff both endpoints have the same component.
 * There are no self-edges in this graph, so a singleton component contributes no edges. */
function featureCycleEdges(graph: ReadonlyMap<string, Set<string>>): Edge[] {
  interface Node {
    index: number;
    low: number;
    component?: number;
  }
  const nodes = new Map<string, Node>();
  const stack: Node[] = [];
  let nextComponent = 0;
  function visit(name: string): Node {
    const state: Node = { index: nodes.size, low: nodes.size };
    nodes.set(name, state);
    stack.push(state);
    for (const target of graph.get(name) ?? []) {
      const seen = nodes.get(target);
      if (!seen) {
        state.low = Math.min(state.low, visit(target).low);
      } else if (seen.component === undefined) {
        state.low = Math.min(state.low, seen.index);
      }
    }
    if (state.low !== state.index) return state;
    for (let node = stack.pop(); node; node = stack.pop()) {
      node.component = nextComponent;
      if (node === state) break;
    }
    nextComponent += 1;
    return state;
  }
  for (const name of graph.keys()) if (!nodes.has(name)) visit(name);
  const edges: Edge[] = [];
  for (const [from, targets] of graph) {
    for (const to of targets) {
      if (nodes.get(from)?.component === nodes.get(to)?.component) edges.push({ from, to });
    }
  }
  return edges;
}

/** Shared by the gate and the seed. Keep each broken rule on each dependency; unlike the
 * summary, this preserves new rings among files that already had a different cycle. */
export function collectBreaches(result: CruiseResult, rules: readonly ModuleRule[]) {
  const modules: Breach[] = [];
  const graph = new Map<string, Set<string>>();
  const writtenRules = writtenNameRules(rules);
  const circular = new Set(rules.filter((rule) => rule.to?.circular).map((rule) => rule.name));
  for (const { source, dependencies } of result.modules) {
    if (!isCheckedModule(source)) continue;
    const from = TEST_FILE.test(source) ? undefined : featureDirectory(source);
    const candidates = forImporter(source, writtenRules);
    for (const dependency of dependencies) {
      const broken = dependency.valid === false ? dependency.rules : undefined;
      for (const rule of broken ?? []) {
        if (rule.severity === "error") {
          modules.push(asBreach(source, dependency, rule, circular.has(rule.name)));
        }
      }
      for (const { rule, names, toNot } of candidates) {
        if (
          names.test(dependency.module) &&
          !toNot?.test(dependency.module) &&
          !broken?.some((hit) => hit.name === rule.name && hit.severity === "error")
        ) {
          modules.push(asBreach(source, dependency, rule, false));
        }
      }
      if (!from || dependency.couldNotResolve || TEST_FILE.test(dependency.resolved)) continue;
      const to = featureDirectory(dependency.resolved);
      if (!to || from === to) continue;
      let targets = graph.get(from);
      if (!targets) {
        targets = new Set();
        graph.set(from, targets);
      }
      targets.add(to);
    }
  }
  return { modules, featureCycles: featureCycleEdges(graph) };
}

function ringKey(cycle: readonly CycleStep[]): string[] {
  let first = 0;
  for (let i = 1; i < cycle.length; i += 1) {
    for (let offset = 0; offset < cycle.length; offset += 1) {
      const candidate = cycle[(i + offset) % cycle.length].name;
      const current = cycle[(first + offset) % cycle.length].name;
      if (candidate === current) continue;
      if (candidate < current) first = i;
      break;
    }
  }
  return cycle.map((_, i) => cycle[(first + i) % cycle.length].name);
}

export function moduleBreachKey(breach: Breach): string {
  return JSON.stringify(
    breach.cycle
      ? [breach.rule.name, ringKey(breach.cycle)]
      : [breach.rule.name, breach.from, breach.to]
  );
}

function featureBreachKey(edge: Edge): string {
  return JSON.stringify([edge.from, edge.to]);
}

type Print = (line: string) => void;

interface KnownEntry {
  raw: unknown;
  key?: string;
  name: string;
  label: string;
  owner?: string;
  valid: boolean;
}

interface SchemaValidator {
  (configuration: unknown): boolean;
  errors?: { instancePath: string; message: string }[] | null;
}

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function readKnown(root: string, file: string): unknown[] {
  try {
    const entries: unknown = JSON.parse(readFileSync(join(root, file), "utf8"));
    if (!Array.isArray(entries)) throw new Error("expected an array of entries");
    return entries;
  } catch (error) {
    if (missing(error)) return [];
    throw new Error(
      `${file}: ${error instanceof Error ? error.message : error}; restore a JSON array of known entries`
    );
  }
}

function edgeLabel(edge: Edge): string {
  return `${edge.from} -> ${edge.to}`;
}

function entryShape(entry: Record<string, unknown>, file: string): string | undefined {
  if (file === FEATURE_CYCLES_FILE) {
    if (
      typeof entry.from !== "string" ||
      typeof entry.to !== "string" ||
      !FEATURE_NAME.test(entry.from) ||
      !FEATURE_NAME.test(entry.to) ||
      Object.keys(entry).some((key) => key !== "from" && key !== "to")
    ) {
      return "expected from and to feature directory names";
    }
    return undefined;
  }
  const validate: SchemaValidator = cruiseRequire(
    "../src/schema/configuration.validate.mjs"
  ).default;
  if (!validate({ options: { knownViolations: [entry] } })) {
    const error = validate.errors?.[0];
    return error
      ? `${error.instancePath.slice("/options/knownViolations/0".length).replace(/^\//, "")} ${error.message}`.trim()
      : "invalid dependency-cruiser baseline entry";
  }
  if (entry.type !== undefined && entry.type !== "dependency" && entry.type !== "cycle") {
    return "expected a dependency or cycle entry";
  }
  if (
    (entry.type === "cycle" && !entry.cycle) ||
    (entry.cycle !== undefined &&
      (entry.type !== "cycle" || (entry.cycle as CycleStep[]).length === 0))
  ) {
    return "a cycle entry needs a nonempty cycle and an edge entry cannot have one";
  }
  return undefined;
}

function knownEntries(root: string, file: string, print: Print): KnownEntry[] {
  return readKnown(root, file).map((raw, index) => {
    const where = `${file} entry ${index + 1}`;
    const { owner, ...entry } = record(raw) ? raw : {};
    const error = entryShape(entry, file);
    const hasOwner = typeof owner === "string" && OWNER.test(owner);
    const name =
      file === FEATURE_CYCLES_FILE
        ? FEATURE_CYCLE
        : record(entry.rule) && typeof entry.rule.name === "string"
          ? entry.rule.name
          : "(invalid rule)";
    const label =
      !error && Array.isArray(entry.cycle)
        ? (entry.cycle as CycleStep[]).map(({ name }) => name).join(" -> ")
        : typeof entry.from === "string" && typeof entry.to === "string"
          ? edgeLabel(entry as unknown as Edge)
          : where;
    if (error)
      print(
        `${where}: ${error}; restore the baseline entry's ${file === FEATURE_CYCLES_FILE ? "feature edge" : "dependency-cruiser"} format`
      );
    if (!hasOwner)
      print(
        `${where}: invalid owner (${name}: ${label}); set owner to the Dispatch issue key that removes it`
      );
    return {
      raw,
      name,
      label,
      owner: hasOwner ? owner : undefined,
      valid: !error && hasOwner,
      key: error
        ? undefined
        : file === FEATURE_CYCLES_FILE
          ? featureBreachKey(entry as unknown as Edge)
          : moduleBreachKey(entry as unknown as Breach),
    };
  });
}

interface Count {
  entries: number;
  added: number;
  stale: number;
}

function checkKnown<T>(
  entries: readonly KnownEntry[],
  actual: readonly T[],
  keyOf: (edge: T) => string,
  describe: (edge: T) => { rule: string; label: string; remedy: string },
  counts: Map<string, Count>,
  print: Print
) {
  const held = new Set(entries.map(({ key }) => key));
  const seen = new Set<string>();
  for (const edge of actual) {
    const key = keyOf(edge);
    seen.add(key);
    if (held.has(key)) continue;
    const { rule, label, remedy } = describe(edge);
    print(`new ${rule}: ${label}; ${remedy}`);
    countOf(counts, rule).added += 1;
  }
  const stale = new Set<KnownEntry>();
  for (const entry of entries) {
    const count = countOf(counts, entry.name);
    count.entries += 1;
    if (entry.key === undefined || seen.has(entry.key)) continue;
    print(`stale ${entry.name}: ${entry.label}; run bun run check:modules --prune`);
    count.stale += 1;
    if (entry.valid) stale.add(entry);
  }
  return stale;
}

function countOf(counts: Map<string, Count>, rule: string): Count {
  let count = counts.get(rule);
  if (!count) {
    count = { entries: 0, added: 0, stale: 0 };
    counts.set(rule, count);
  }
  return count;
}

const PUBLIC_META = /[\\^.|?*+()[\]{}$]/g;

function publicFilePath(expression: string): string | undefined {
  if (!expression.startsWith(`^${FEATURES}`) || !expression.endsWith("$")) return undefined;
  const path = expression
    .slice(1, -1)
    .replace(/\\(x24|[\\^.|?*+()[\]{}])/g, (_, char) => (char === "x24" ? "$" : char));
  const encoded = path.replace(PUBLIC_META, (char) => (char === "$" ? "\\x24" : `\\${char}`));
  if (
    `^${encoded}$` === expression &&
    featureDirectory(path) &&
    path
      .slice(FEATURES.length)
      .split("/")
      .every((part) => part !== "" && part !== "." && part !== "..")
  )
    return path;
  return undefined;
}

async function featureProblems(root: string, rules: readonly ModuleRule[], print: Print) {
  const tracked = new Set(await trackedFiles(root, [FEATURES]));
  const names = new Set<string>();
  for (const path of tracked) {
    const name = featureDirectory(path);
    if (name !== undefined) names.add(name);
  }
  try {
    for (const entry of readdirSync(join(root, FEATURES), { withFileTypes: true })) {
      if (entry.isDirectory()) names.add(entry.name);
    }
  } catch (error) {
    if (!missing(error)) throw error;
  }
  let invalid = false;
  for (const name of [...names].sort()) {
    if (FEATURE_NAME.test(name)) continue;
    print(`invalid feature directory: ${name}; rename it using letters, digits, - and _`);
    invalid = true;
  }
  let stale = false;
  const publicEntries = rules.find(({ name }) => name === PRIVATE)?.to?.pathNot;
  if (!Array.isArray(publicEntries) || publicEntries[0] !== `^${FEATURES}$1/`) {
    print(
      `${PRIVATE}: missing the same-feature path exception; restore ^${FEATURES}$1/ as the first to.pathNot entry in ${CONFIG}`
    );
    return { invalid: true, stale };
  }
  for (const expression of publicEntries.slice(1)) {
    const path = publicFilePath(expression);
    if (!path) {
      print(
        `${PRIVATE}: ${JSON.stringify(expression)} is not an encoded public file; put one escaped, anchored file path on its to.pathNot line in ${CONFIG}`
      );
      invalid = true;
    } else if (!tracked.has(path)) {
      print(
        `stale public file: ${path}; remove or update its ${PRIVATE} to.pathNot line in ${CONFIG}`
      );
      stale = true;
    }
  }
  return { invalid, stale };
}

function reportOwners(entries: readonly KnownEntry[], print: Print) {
  const totals = new Map<string, number>();
  for (const { owner, name, label } of entries) {
    const key = owner ?? "(invalid owner)";
    print(`${key} ${name}: ${label}`);
    totals.set(key, (totals.get(key) ?? 0) + 1);
  }
  for (const [owner, count] of [...totals].sort(([a], [b]) => a.localeCompare(b))) {
    print(`${owner}: ${count} entries`);
  }
}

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

function parseCruiseResult(text: string): CruiseResult {
  let result: unknown;
  try {
    result = JSON.parse(text);
  } catch {
    throw new Error(
      "unparsable dependency-cruiser output; check the installed dependency-cruiser and its configuration"
    );
  }
  if (
    !record(result) ||
    !Array.isArray(result.modules) ||
    !record(result.summary) ||
    !Number.isSafeInteger(result.summary.totalCruised) ||
    !result.modules.every(
      (module) =>
        record(module) &&
        typeof module.source === "string" &&
        Array.isArray(module.dependencies) &&
        module.dependencies.every(
          (dependency) =>
            record(dependency) &&
            typeof dependency.module === "string" &&
            typeof dependency.resolved === "string" &&
            Array.isArray(dependency.dependencyTypes)
        )
    )
  ) {
    throw new Error(
      "invalid dependency-cruiser output; check the installed dependency-cruiser and its configuration"
    );
  }
  return result as unknown as CruiseResult;
}

export async function checkModules(
  root: string,
  flags: CheckModulesFlags,
  { print = console.log, cruise = runCruiser, format = formatKnown }: CheckModulesTools = {}
): Promise<number> {
  try {
    const roots = await cruiseRoots(root);
    const base = resolveMoveBase(root, flags.base);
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
    const run = await cruise(root, cruiseArguments(roots));
    if (run.code !== 0) {
      print(
        `dependency-cruiser exited ${run.code}: ${run.stderr.trim()}; fix the tool error and rerun check:modules`
      );
      return 2;
    }
    const result = parseCruiseResult(run.stdout);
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
    const moves = base ? movesOf(root, base) : [];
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
