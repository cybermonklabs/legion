// check:modules holds the import rules of the Dispatch web app and the proof editor to two known
// lists at the repository root, so that no change adds a breach and the lists only get shorter.
//
//   .dependency-cruiser.json                       the rules (dependency-cruiser 18.9.0)
//   .dependency-cruiser-known-violations.json      each breach of a rule at adoption, with its owner
//   .dependency-cruiser-known-feature-cycles.json  each edge of a cycle of web/src/features folders
//
// It fails on a breach that no entry holds, on an entry that no breach holds (delete it: the
// breach is gone), on an entry with no owner, and on a rule whose entry count is above its count
// at the change base. Run it from anywhere:
//
//   bun packages/dispatch/web/scripts/check-modules.ts           check
//   bun packages/dispatch/web/scripts/check-modules.ts --write   rewrite both lists from the breaches
//
// --write keeps each entry's owner. The base comparison makes a rewrite that adds entries fail.
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join, normalize } from "node:path";

export const ROOTS = ["packages/dispatch/web/src", "packages/proof-editor/src"];
export const KNOWN = ".dependency-cruiser-known-violations.json";
export const KNOWN_CYCLES = ".dependency-cruiser-known-feature-cycles.json";
export const FEATURE_CYCLE = "feature-cycle";
const RELATIVE_EXIT = "no-relative-package-exit";
const FEATURES = "packages/dispatch/web/src/features/";
const TEST_FILE =
  /(\.test\.|\.spec\.|\.e2e\.|fixture|\.coverage\.)[^/]*$|\/(__tests__|fixtures|__fixtures__|testdata)\//;
const OWNER = /^[A-Z][A-Z0-9]*-[0-9]+$/;

export type Entry = { rule: string; from: string; to: string; owner?: string };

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

// The target of an import as an entry names it: the file it resolves to inside ROOTS, else the
// name the import writes. So an installed package's version or store path never moves an entry,
// and the entry is the same whether the checkout holds the file outside ROOTS or not (a Bazel
// test holds only ROOTS).
function target(d: Dependency): string {
  return !d.couldNotResolve && inRoots(d.resolved) ? d.resolved : d.module;
}

// Each breach of an error rule by a file of ROOTS, one per rule a dependency breaks. A file that
// dependency-cruiser reached outside ROOTS (a workspace package it resolved into) adds none, so
// the result does not depend on which other packages the checkout holds. dependency-cruiser tests
// a rule's to.path against the resolved path alone, so a relative import that leaves its package
// but resolves to no file (outside the checked tree) is added here from its written path.
export function breaches(cruise: Cruise): Entry[] {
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

// The edges between two folders of web/src/features that lie on a cycle of folders: each edge
// inside a strongly connected component of two or more folders (Tarjan's algorithm). Production
// files only; type-only imports count.
export function featureCycles(cruise: Cruise): Entry[] {
  const edges = new Map<string, Set<string>>();
  const folder = (path: string): string | undefined =>
    path.startsWith(FEATURES) ? path.slice(FEATURES.length).split("/")[0] : undefined;
  for (const m of cruise.modules) {
    const from = folder(m.source);
    if (from === undefined || !m.source.slice(FEATURES.length).includes("/")) continue;
    if (TEST_FILE.test(m.source)) continue;
    for (const d of m.dependencies) {
      const to = folder(d.resolved);
      if (to === undefined || to === from || !d.resolved.slice(FEATURES.length).includes("/")) {
        continue;
      }
      edges.set(from, (edges.get(from) ?? new Set()).add(to));
      if (!edges.has(to)) edges.set(to, new Set());
    }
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

// The owner that a first listing gives a breach, by the plans that remove it: the issue page's
// folders go with the page (INFRA-1196), api/'s imports of features with the data child
// (INFRA-7103), the proof editor's cycles with the editor child (INFRA-7133), the rest with the
// move waves (INFRA-7732). An owner is a fact for readers; the check counts by rule.
export function firstOwner(e: Entry): string {
  const page = /(^|\/)features\/(issue|issue-page)(\/|$)|^(issue|issue-page)$/;
  if (page.test(e.from) || page.test(e.to)) return "INFRA-1196";
  if (e.from.startsWith("packages/dispatch/web/src/api/")) return "INFRA-7103";
  if (e.from.startsWith("packages/proof-editor/")) return "INFRA-7133";
  return "INFRA-7732";
}

const sorted = (entries: Entry[]): Entry[] =>
  [...entries].sort((a, b) => (key(a) < key(b) ? -1 : key(a) > key(b) ? 1 : 0));

// The list a rewrite writes: one entry per breach, each with the owner of an equal entry of the
// old list where one is left, else its first owner.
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

export type Result = { problems: string[]; report: string[] };

// Compares the breaches with the list (new, stale, owner), and the list with the list at the
// change base (a rule's count may not grow). base is undefined where the run has no base or the
// base holds no list.
export function compare(
  file: string,
  found: Entry[],
  listed: Entry[],
  base: Entry[] | undefined
): Result {
  const problems: string[] = [];
  const report: string[] = [];
  const left = counts(listed, key);
  for (const e of sorted(found)) {
    const n = left.get(key(e)) ?? 0;
    if (n > 0) {
      left.set(key(e), n - 1);
    } else {
      problems.push(`new ${e.rule}: ${e.from} -> ${e.to}`);
    }
  }
  for (const e of sorted(listed)) {
    const n = left.get(key(e)) ?? 0;
    if (n > 0) {
      left.set(key(e), n - 1);
      problems.push(
        `stale entry in ${file}: ${e.rule}: ${e.from} -> ${e.to} (no such breach now; delete the entry, or run with --write)`
      );
    }
    if (!e.owner || !OWNER.test(e.owner)) {
      problems.push(`entry in ${file} with no owner issue key: ${e.rule}: ${e.from} -> ${e.to}`);
    }
  }
  const head = counts(listed, (e) => e.rule);
  const then = base === undefined ? undefined : counts(base, (e) => e.rule);
  const rules = [...new Set([...head.keys(), ...(then?.keys() ?? [])])].sort();
  for (const rule of rules) {
    const now = head.get(rule) ?? 0;
    const before = then?.get(rule) ?? 0;
    report.push(`${rule}: ${now} listed${then ? `, ${before} at the change base` : ""}`);
    if (then && now > before) {
      problems.push(
        `${file}: ${rule} lists ${now} entries, above the ${before} at the change base; the list only gets shorter`
      );
    }
  }
  const owners = [...counts(listed, (e) => e.owner ?? "none")].sort();
  report.push(`entries by owner: ${owners.map(([owner, n]) => `${owner} ${n}`).join(", ")}`);
  return { problems, report };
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

// The lists at the change base, from the change_base repository whose state file
// CHANGE_BASE_STATE names as a runfiles path (bazel/change_base.bzl). A list the base does not
// hold is undefined.
function baseLists(): { note: string; lists?: Record<string, Entry[] | undefined> } {
  const named = process.env.CHANGE_BASE_STATE;
  if (!named) {
    return { note: "no change base named (CHANGE_BASE_STATE unset): no shrink-only comparison" };
  }
  const statePath = join(process.env.TEST_SRCDIR ?? "", named);
  const state = readFileSync(statePath, "utf8").trim();
  if (state !== "base") {
    if (process.env.LEGION_BASE_REQUIRED === "1") {
      throw new Error(`the change base's state is ${state}, and LEGION_BASE_REQUIRED=1`);
    }
    return { note: `the change base's state is ${state}: no shrink-only comparison` };
  }
  const files = join(dirname(statePath), "files");
  const lists: Record<string, Entry[] | undefined> = {};
  for (const file of [KNOWN, KNOWN_CYCLES]) {
    const at = join(files, file);
    lists[file] = existsSync(at) ? readList(at, `the change base's ${file}`) : undefined;
  }
  return { note: "compared with the lists at the change base", lists };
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
      // Follow no import out of ROOTS, so no cycle runs through a file outside them and the graph
      // is the same in a full checkout and in a Bazel test that holds only ROOTS.
      "--do-not-follow",
      `(^|/)node_modules/|^(?!${ROOTS.map((r) => `${r}/`).join("|")})`,
      "--output-type",
      "json",
      ...ROOTS,
    ],
    { cwd: root, encoding: "utf8", maxBuffer: 1 << 30 }
  );
  // dependency-cruiser exits with the count of error breaches; only its output tells a failed run.
  if (run.error || !run.stdout.startsWith("{")) {
    throw new Error(`dependency-cruiser did not finish: ${run.error?.message ?? run.stderr}`);
  }
  return JSON.parse(run.stdout) as Cruise;
}

function main(): number {
  const root = join(import.meta.dir, "..", "..", "..", "..");
  const result = cruise(root);
  // A cruise of a tree it could not read reads as clean; a floor makes that fail.
  if (result.summary.totalCruised < 1000) {
    console.log(
      `check:modules: UNKNOWN: dependency-cruiser read ${result.summary.totalCruised} files`
    );
    return 2;
  }
  const lists: [string, Entry[]][] = [
    [KNOWN, breaches(result)],
    [KNOWN_CYCLES, featureCycles(result)],
  ];
  if (process.argv.includes("--write")) {
    for (const [file, found] of lists) {
      const path = join(root, file);
      const old = existsSync(path) ? readList(path, file) : [];
      writeFileSync(path, `${JSON.stringify(rewrite(found, old), null, 2)}\n`);
      console.log(`check:modules: wrote ${found.length} entries to ${file}`);
    }
    return 0;
  }
  const base = baseLists();
  const problems: string[] = [];
  console.log(`check:modules: dependency-cruiser read ${result.summary.totalCruised} files`);
  for (const [file, found] of lists) {
    const path = join(root, file);
    const listed = existsSync(path) ? readList(path, file) : [];
    const { problems: p, report } = compare(file, found, listed, base.lists?.[file]);
    console.log(`${file}: ${found.length} breaches`);
    for (const line of report) console.log(`  ${line}`);
    problems.push(...p);
  }
  console.log(`check:modules: ${base.note}`);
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
    process.exitCode = main();
  } catch (error) {
    console.error(`check:modules: cannot check: ${error instanceof Error ? error.message : error}`);
    process.exitCode = 2;
  }
}
