import { spawnSync } from "node:child_process";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, normalize } from "node:path";
import { git } from "./census/git";
import { type Base, changeBase, touchedFiles, unpacked } from "./change-base";
import { movesOf, registryAtCommit, registryInTree } from "./moves";
import { TEST_FILE } from "./tree-files";

export const ROOTS = [
  "packages/dispatch/web/src",
  "packages/dispatch/e2e",
  "packages/proof-editor/src",
];
export const KNOWN = ".dependency-cruiser-known-violations.json";
export const KNOWN_CYCLES = ".dependency-cruiser-known-feature-cycles.json";
export const FEATURE_CYCLE = "feature-cycle";
const RELATIVE_EXIT = "no-relative-package-exit";
const FEATURES = "packages/dispatch/web/src/features/";
const OWNER = /^[A-Z][A-Z0-9]*-[0-9]+$/;

export type Entry = { rule: string; from: string; to: string; owner?: string };

type Paths = string | string[];

export type Rule = {
  name: string;
  severity?: string;
  from: { path?: Paths; pathNot?: Paths };
  to: { path?: Paths; pathNot?: Paths; [condition: string]: unknown };
};

type Dependency = {
  module: string;
  resolved: string;
  couldNotResolve?: boolean;
  dependencyTypes?: string[];
  valid?: boolean;
  rules?: { name: string; severity: string }[];
};
export type Cruise = {
  modules: { source: string; dependencies: Dependency[] }[];
  summary: { totalCruised: number };
};

export const key = (e: Entry): string => `${e.rule}\t${e.from}\t${e.to}`;

const inRoots = (path: string): boolean => ROOTS.some((root) => path.startsWith(`${root}/`));

function target(d: Dependency): string {
  return !d.couldNotResolve && inRoots(d.resolved) ? d.resolved : d.module;
}

const patterns = (paths: Paths | undefined): string[] =>
  paths === undefined ? [] : Array.isArray(paths) ? paths : [paths];

function writtenBreaches(source: string, written: string, rules: readonly Rule[]): string[] {
  if (written.startsWith(".") || written.startsWith("/")) return [];
  const names: string[] = [];
  for (const { name, severity, from, to } of rules) {
    if (severity !== "error" || to.path === undefined) continue;
    if (Object.keys(to).some((condition) => condition !== "path" && condition !== "pathNot")) {
      continue;
    }
    const froms = patterns(from.path);
    const groups =
      froms.length === 0 ? [source] : froms.map((p) => new RegExp(p).exec(source)).find(Boolean);
    if (!groups || patterns(from.pathNot).some((p) => new RegExp(p).test(source))) continue;
    const test = (p: string) =>
      new RegExp(p.replace(/\$(\d)/g, (_, i: string) => groups[Number(i)] ?? "")).test(written);
    if (patterns(to.path).some(test) && !patterns(to.pathNot).some(test)) names.push(name);
  }
  return names;
}

export function breaches(cruise: Cruise, rules: readonly Rule[] = []): Entry[] {
  const found: Entry[] = [];
  for (const m of cruise.modules) {
    if (!inRoots(m.source)) continue;
    for (const d of m.dependencies) {
      const names = new Set<string>();
      for (const rule of d.valid === false ? (d.rules ?? []) : []) {
        if (rule.severity === "error") {
          names.add(rule.name);
        }
      }
      for (const rule of writtenBreaches(m.source, d.module, rules)) names.add(rule);
      const own = /^packages\/[^/]+\//.exec(m.source)?.[0];
      if (own && d.couldNotResolve && d.module.startsWith(".") && !TEST_FILE.test(m.source)) {
        const written = normalize(join(dirname(m.source), d.module));
        if (written.startsWith("packages/") && !written.startsWith(own)) {
          names.add(RELATIVE_EXIT);
        }
      }
      for (const rule of names) {
        found.push({ rule, from: m.source, to: target(d) });
      }
    }
  }
  return found;
}

const featureFolder = (path: string): string | undefined =>
  path.startsWith(FEATURES) ? path.slice(FEATURES.length).split("/")[0] : undefined;

function* folderImports(cruise: Cruise): Generator<[string, string, string]> {
  for (const m of cruise.modules) {
    const from = featureFolder(m.source);
    if (from === undefined || !m.source.slice(FEATURES.length).includes("/")) continue;
    if (TEST_FILE.test(m.source)) continue;
    for (const d of m.dependencies) {
      const to = featureFolder(d.resolved);
      if (to === undefined || to === from || !d.resolved.slice(FEATURES.length).includes("/")) {
        continue;
      }
      yield [from, to, d.resolved];
    }
  }
}

export function folderEdgesInto(cruise: Cruise, files: Set<string>): Set<string> {
  const out = new Set<string>();
  for (const [from, to, file] of folderImports(cruise)) {
    if (files.has(file)) out.add(`${from} -> ${to}`);
  }
  return out;
}

export function featureCycles(cruise: Cruise): Entry[] {
  const edges = new Map<string, Set<string>>();
  for (const [from, to] of folderImports(cruise)) {
    edges.set(from, (edges.get(from) ?? new Set()).add(to));
    if (!edges.has(to)) edges.set(to, new Set());
  }
  const index = new Map<string, number>();
  const low = new Map<string, number>();
  const stack: string[] = [];
  const onStack = new Set<string>();
  const component = new Map<string, number>();
  let next = 0;
  let components = 0;
  const visit = (v: string): void => {
    index.set(v, next);
    low.set(v, next);
    next += 1;
    stack.push(v);
    onStack.add(v);
    for (const w of edges.get(v) ?? []) {
      if (!index.has(w)) {
        visit(w);
        low.set(v, Math.min(low.get(v) ?? 0, low.get(w) ?? 0));
      } else if (onStack.has(w)) {
        low.set(v, Math.min(low.get(v) ?? 0, index.get(w) ?? 0));
      }
    }
    if (low.get(v) === index.get(v)) {
      let w: string | undefined;
      do {
        w = stack.pop();
        if (w === undefined) break;
        onStack.delete(w);
        component.set(w, components);
      } while (w !== v);
      components += 1;
    }
  };
  for (const v of [...edges.keys()].sort()) {
    if (!index.has(v)) visit(v);
  }
  const size = new Map<number, number>();
  for (const c of component.values()) size.set(c, (size.get(c) ?? 0) + 1);
  const found: Entry[] = [];
  for (const [from, tos] of edges) {
    for (const to of tos) {
      const c = component.get(from);
      if (c !== undefined && c === component.get(to) && (size.get(c) ?? 0) > 1) {
        found.push({ rule: FEATURE_CYCLE, from, to });
      }
    }
  }
  return found;
}

export function firstOwner(e: Entry): string {
  const page = /(^|\/)features\/(issue|issue-page)(\/|$)|^(issue|issue-page)$/;
  if (page.test(e.from) || page.test(e.to)) return "INFRA-1196";
  if (e.from.startsWith("packages/dispatch/web/src/api/")) return "INFRA-7103";
  if (e.from.startsWith("packages/proof-editor/")) return "INFRA-7133";
  return "INFRA-7732";
}

const sorted = (entries: Entry[]): Entry[] =>
  [...entries].sort((a, b) => (key(a) < key(b) ? -1 : key(a) > key(b) ? 1 : 0));

export function rewrite(found: Entry[], old: Entry[]): Entry[] {
  const owners = new Map<string, string[]>();
  for (const e of old) {
    if (e.owner) owners.set(key(e), [...(owners.get(key(e)) ?? []), e.owner]);
  }
  return sorted(found).map((e) => {
    const owner = owners.get(key(e))?.shift() ?? firstOwner(e);
    return { rule: e.rule, from: e.from, to: e.to, owner };
  });
}

const counts = (entries: Entry[], by: (e: Entry) => string): Map<string, number> => {
  const out = new Map<string, number>();
  for (const e of entries) out.set(by(e), (out.get(by(e)) ?? 0) + 1);
  return out;
};

export function prune(found: Entry[], listed: Entry[]): Entry[] {
  const left = counts(found, key);
  return listed.filter((e) => {
    const n = left.get(key(e)) ?? 0;
    left.set(key(e), n - 1);
    return n > 0;
  });
}

export function deadPublicFiles(rules: readonly Rule[], files: readonly string[]): string[] {
  const named = patterns(rules.find((r) => r.name === "feature-private")?.to.pathNot);
  const publics = named.filter((pattern) => !pattern.includes("$1"));
  if (publics.length === 0) throw new Error("the rule feature-private names no public file");
  return publics.filter((pattern) => !files.some((file) => new RegExp(pattern).test(file)));
}

export type Result = { problems: string[]; stale: string[]; drift: string[]; report: string[] };

export function touches(
  touched: Set<string> | undefined,
  added: Set<string> = new Set(),
  addedEdges: Set<string> = new Set(),
  removed: Set<string> = new Set()
): (e: Entry) => boolean {
  if (touched === undefined) return () => true;
  const folders = new Set([...touched].map(featureFolder));
  return (e) =>
    e.rule === FEATURE_CYCLE
      ? folders.has(e.from) || addedEdges.has(`${e.from} -> ${e.to}`)
      : touched.has(e.from) || added.has(e.to) || removed.has(e.to);
}

export function compare(
  file: string,
  found: Entry[],
  listed: Entry[],
  base: Entry[] | undefined,
  isTouched: (e: Entry) => boolean = () => true
): Result {
  const problems: string[] = [];
  const stale: string[] = [];
  const drift: string[] = [];
  const report: string[] = [];
  const left = counts(listed, key);
  for (const e of sorted(found)) {
    const n = left.get(key(e)) ?? 0;
    if (n > 0) {
      left.set(key(e), n - 1);
    } else {
      (isTouched(e) ? problems : drift).push(`new ${e.rule}: ${e.from} -> ${e.to}`);
    }
  }
  for (const e of sorted(listed)) {
    const n = left.get(key(e)) ?? 0;
    if (n > 0) {
      left.set(key(e), n - 1);
      (isTouched(e) ? stale : drift).push(
        `stale entry in ${file}: ${e.rule}: ${e.from} -> ${e.to} (no such breach now; run with --prune)`
      );
    }
    if (!e.owner || !OWNER.test(e.owner)) {
      problems.push(`entry in ${file} with no owner issue key: ${e.rule}: ${e.from} -> ${e.to}`);
    }
  }
  if (base !== undefined) {
    const allowed = counts(base, key);
    for (const [k, n] of counts(found, key)) allowed.set(k, Math.max(allowed.get(k) ?? 0, n));
    for (const [k, n] of counts(
      listed.filter((e) => !isTouched(e)),
      key
    )) {
      if (n > (allowed.get(k) ?? 0)) {
        problems.push(
          `${file}: ${k.replaceAll("\t", " ")}, of a file this change does not touch, is neither at the change base nor a breach`
        );
      }
    }
    const now = counts(listed.filter(isTouched), (e) => e.rule);
    const then = counts(base.filter(isTouched), (e) => e.rule);
    for (const [rule, n] of [...now].sort()) {
      if (n > (then.get(rule) ?? 0)) {
        problems.push(
          `${file}: ${rule} lists ${n} entries for the files this change touches, above the ${then.get(rule) ?? 0} at the change base; the list only gets shorter`
        );
      }
    }
  }
  const head = counts(listed, (e) => e.rule);
  for (const rule of [...head.keys()].sort()) report.push(`${rule}: ${head.get(rule)} listed`);
  const owners = [...counts(listed, (e) => e.owner ?? "none")].sort();
  report.push(`entries by owner: ${owners.map(([owner, n]) => `${owner} ${n}`).join(", ")}`);
  return { problems, stale, drift, report };
}

function readList(path: string, what: string): Entry[] {
  const parsed: unknown = JSON.parse(readFileSync(path, "utf8"));
  if (!Array.isArray(parsed)) throw new Error(`${what} is not a JSON array`);
  return parsed.map((raw, i) => {
    const e = raw as Partial<Entry>;
    if (typeof e.rule !== "string" || typeof e.from !== "string" || typeof e.to !== "string") {
      throw new Error(`${what} entry ${i} lacks a string rule, from or to`);
    }
    return e as Entry;
  });
}

async function movesAt(root: string, base: Base | undefined, tree: string | undefined) {
  if (tree !== undefined) return movesOf(root, registryInTree(tree));
  if (base !== undefined) return [];
  const commit = (await git(["merge-base", "HEAD", "origin/main"], root)).trim();
  return movesOf(root, await registryAtCommit(root, commit));
}

function cruise(root: string): Cruise {
  const pkg = join(root, "node_modules", "dependency-cruiser");
  const manifest = JSON.parse(readFileSync(join(pkg, "package.json"), "utf8")) as {
    bin: Record<string, string>;
  };
  const bin = join(pkg, manifest.bin.depcruise ?? "");
  const run = spawnSync(
    "node",
    [
      bin,
      "--config",
      ".dependency-cruiser.json",
      "--do-not-follow",
      `(^|/)node_modules/|^(?!${ROOTS.map((r) => `${r}/`).join("|")})`,
      "--exclude",
      "^$",
      "--output-type",
      "json",
      ...ROOTS,
    ],
    { cwd: root, encoding: "utf8", maxBuffer: 1 << 30 }
  );
  if (run.error || !run.stdout.startsWith("{")) {
    throw new Error(`dependency-cruiser did not finish: ${run.error?.message ?? run.stderr}`);
  }
  return JSON.parse(run.stdout) as Cruise;
}

async function main(args: readonly string[], base: Base | undefined, tree: string | undefined) {
  const root = join(import.meta.dir, "..", "..", "..", "..");
  const result = cruise(root);
  if (result.summary.totalCruised < 1000) {
    console.log(
      `check:modules: UNKNOWN: dependency-cruiser read ${result.summary.totalCruised} files`
    );
    return 2;
  }
  const { forbidden } = JSON.parse(
    readFileSync(join(root, ".dependency-cruiser.json"), "utf8")
  ) as {
    forbidden: Rule[];
  };
  const lists: [string, Entry[]][] = [
    [KNOWN, breaches(result, forbidden)],
    [KNOWN_CYCLES, featureCycles(result)],
  ];
  if (args.includes("--write") || args.includes("--prune")) {
    for (const [file, found] of lists) {
      const path = join(root, file);
      const old = existsSync(path) ? readList(path, file) : [];
      const list = args.includes("--write") ? rewrite(found, old) : prune(found, old);
      writeFileSync(path, `${JSON.stringify(list, null, 2)}\n`);
      console.log(
        `check:modules: wrote ${list.length} entries to ${file}, which held ${old.length}`
      );
    }
    return 0;
  }
  const touched = tree === undefined ? undefined : touchedFiles(root, tree, ROOTS);
  const added = new Set(
    [...(touched ?? [])].filter((path) => tree !== undefined && !existsSync(join(tree, path)))
  );
  const addedEdges = folderEdgesInto(result, added);
  const removed = new Set([...(touched ?? [])].filter((path) => !existsSync(join(root, path))));
  const problems: string[] = [];
  const stale: string[] = [];
  const drift: string[] = [];
  console.log(`check:modules: dependency-cruiser read ${result.summary.totalCruised} files`);
  for (const [file, found] of lists) {
    const path = join(root, file);
    const listed = existsSync(path) ? readList(path, file) : [];
    const atBase = tree === undefined ? undefined : join(tree, file);
    const baseList =
      atBase !== undefined && existsSync(atBase)
        ? readList(atBase, `the change base's ${file}`)
        : undefined;
    const r = compare(file, found, listed, baseList, touches(touched, added, addedEdges, removed));
    console.log(
      `${file}: ${found.length} breaches${baseList ? `, ${baseList.length} entries at the change base` : ""}`
    );
    for (const line of r.report) console.log(`  ${line}`);
    for (const e of args.includes("owners") ? sorted(listed) : []) {
      console.log(`  ${e.owner}: ${e.rule}: ${e.from} -> ${e.to}`);
    }
    problems.push(...r.problems);
    stale.push(...r.stale);
    drift.push(...r.drift);
  }
  const files = result.modules.map((module) => module.source);
  for (const pattern of deadPublicFiles(forbidden, files)) {
    stale.push(`public file of feature-private that is gone: ${pattern}`);
  }
  const moves = await movesAt(root, base, tree);
  if (moves.length === 0) problems.push(...stale);
  else {
    console.log(
      `check:modules: a move (${moves.join(", ")}) leaves ${stale.length} stale line(s):`
    );
    for (const line of stale) console.log(`  ${line}`);
  }
  console.log(
    `check:modules: ${
      touched === undefined
        ? "no base tree: every file checked"
        : `this change touches ${touched.size} file(s) under ${ROOTS.join(", ")}`
    }; ${
      tree !== undefined
        ? "compared with the lists at the change base"
        : `no lists at a change base (state ${base?.state ?? "unset"}): no shrink-only comparison`
    }`
  );
  if (drift.length > 0) {
    console.log(
      `check:modules: ${drift.length} difference(s) in files this change does not touch, from main (drift); --write records them:`
    );
    for (const d of drift.slice(0, 20)) console.log(`  ${d}`);
  }
  for (const p of problems) console.log(`check:modules: ${p}`);
  if (problems.length > 0) {
    console.log(
      `check:modules: ${problems.length} problem(s). A new import must go through a public file (rule feature-private lists them in .dependency-cruiser.json), or the code must move; the known lists only shrink.`
    );
    return 1;
  }
  console.log("check:modules: clean");
  return 0;
}

if (import.meta.main) {
  try {
    const base = changeBase("CHANGE_BASE_STATE");
    process.exitCode = await unpacked(base, (tree) => main(process.argv.slice(2), base, tree));
  } catch (error) {
    console.error(`check:modules: cannot check: ${error instanceof Error ? error.message : error}`);
    process.exitCode = 2;
  }
}
