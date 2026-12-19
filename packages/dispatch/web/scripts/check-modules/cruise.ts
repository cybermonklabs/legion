/** What `check:modules` hands dependency-cruiser and reads back from it: the script roots, the
 *  arguments, the module rules, its parsed output, and each breach and feature cycle in it. */
import { lstatSync, readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { extname, join } from "node:path";
import { fileURLToPath } from "node:url";

import { indexEntries, PACKAGES, SCRIPT_EXTENSIONS } from "../tree-files";

export const DEPENDENCY_CRUISER = fileURLToPath(
  new URL("../../bin/dependency-cruiser.mjs", import.meta.resolve("dependency-cruiser"))
);

export const CONFIG = ".dependency-cruiser.json";
export const FEATURES = "packages/dispatch/web/src/features/";

// Resolve picomatch and the baseline schema from the same dependency-cruiser installation that
// the command runs.
export const cruiseRequire = createRequire(DEPENDENCY_CRUISER);
const picomatch: { scan(path: string): { isGlob: boolean } } = cruiseRequire("picomatch");

export function missing(error: unknown): boolean {
  return (error as NodeJS.ErrnoException).code === "ENOENT";
}

export function isCheckedModule(path: string): boolean {
  return PACKAGES.some((pkg) => path.startsWith(`${pkg}/`));
}

export class RootRefusal extends Error {}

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

export interface CycleStep {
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

export interface Edge {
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
    // An npm import is keyed by its written name: its resolved path holds the installed version
    // and Bun's peer hash, which a version move changes.
    to: dependency.dependencyTypes.some((type) => type.startsWith("npm"))
      ? dependency.module
      : dependency.resolved,
    unresolvedTo: dependency.module,
    dependencyTypes: dependency.dependencyTypes,
    rule: { name: rule.name, severity: rule.severity },
    ...(cycle && { cycle }),
  };
}

export function featureDirectory(path: string): string | undefined {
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

/** Keep each broken rule on each dependency. Unlike the summary, this preserves new rings
 * among files that already had a different cycle. */
export function collectBreaches(result: CruiseResult, rules: readonly ModuleRule[]) {
  const testPath = rules.find(({ name }) => name === "production-imports-no-test")?.to?.path;
  if (typeof testPath !== "string") {
    throw new Error(`${CONFIG}: production-imports-no-test must have one string in to.path`);
  }
  const testFile = new RegExp(testPath);
  const modules: Breach[] = [];
  const graph = new Map<string, Set<string>>();
  const writtenRules = writtenNameRules(rules);
  const circular = new Set(rules.filter((rule) => rule.to?.circular).map((rule) => rule.name));
  for (const { source, dependencies } of result.modules) {
    if (!isCheckedModule(source)) continue;
    const from = testFile.test(source) ? undefined : featureDirectory(source);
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
      if (!from || dependency.couldNotResolve || testFile.test(dependency.resolved)) continue;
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

export function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function parseCruiseResult(text: string): CruiseResult {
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
