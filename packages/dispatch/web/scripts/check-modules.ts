// check:modules holds the import rules of the Dispatch web app, its e2e code and the proof editor
// to two known lists at the repository root, so that no change adds a breach and the lists only get
// shorter.
//
//   .dependency-cruiser.json                       the rules (dependency-cruiser 18.9.0)
//   .dependency-cruiser-known-violations.json      each breach of a rule at adoption, with its owner
//   .dependency-cruiser-known-feature-cycles.json  each edge of a cycle of web/src/features folders
//
// For the imports of each file the change touches, it fails on a breach that no entry holds and on
// an entry that no breach holds (delete it: the breach is gone). It fails on an entry with no
// owner, on a public file of the rule feature-private that matches no tracked file under
// web/src/features, and on a rule whose entries for the files the change touches outnumber those
// at the change base. A file the change does not touch is the same as on main, so a difference
// there is drift on main: the check reports it, and the list may record it. A feature-cycle entry
// belongs to each file of its first folder. A run with no change-base repository (a local run)
// checks every file and compares no list with a base.
//
// A change that adds a directory under tools/moves/registry/ is a move (tools/moves). A move
// rewrites paths by its path map and cannot also delete entries, so under a move the check prints
// a stale entry and a public file that matches no tracked file, and passes on them; the next change
// of the wave deletes them. The base of that test is the change-base repository's, else --base
// <ref>, else the merge base of HEAD with origin/main; with none of them it grants no move.
// Run it from anywhere:
//
//   bun packages/dispatch/web/scripts/check-modules.ts                  check
//   bun packages/dispatch/web/scripts/check-modules.ts --base <ref>     check, a move judged at <ref>
//   bun packages/dispatch/web/scripts/check-modules.ts --report owners  check, and print each entry
//                                                                       with its rule and owner
//   bun packages/dispatch/web/scripts/check-modules.ts --prune          delete each stale entry
//   bun packages/dispatch/web/scripts/check-modules.ts --write          rewrite both lists from the
//                                                                       breaches
//
// --prune and --write keep each entry's owner. The base comparison makes a rewrite that adds
// entries for the files a change touches fail.
import { spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, normalize } from "node:path";
import { git } from "./census/git";
import { changeBase, touchedFiles } from "./change-base";
import { commitOf, movesOf, REGISTRY, registryAtCommit, registryInTree } from "./moves";
import { trackedFiles } from "./tree-files";

export const ROOTS = [
  "packages/dispatch/web/src",
  "packages/dispatch/e2e",
  "packages/proof-editor/src",
];
export const KNOWN = ".dependency-cruiser-known-violations.json";
export const KNOWN_CYCLES = ".dependency-cruiser-known-feature-cycles.json";
export const FEATURE_CYCLE = "feature-cycle";
// The rule whose to.pathNot names the public files of each feature (R5's rule 2).
export const FEATURE_PRIVATE = "feature-private";
const RELATIVE_EXIT = "no-relative-package-exit";
const FEATURES = "packages/dispatch/web/src/features/";
const TEST_FILE =
  /(\.test\.|\.spec\.|\.e2e\.|fixture|\.coverage\.)[^/]*$|\/(__tests__|fixtures|__fixtures__|testdata)\//;
const OWNER = /^[A-Z][A-Z0-9]*-[0-9]+$/;
// The environment variable that names the state file of the change-base repository
// (bazel/change_base.bzl), as a runfiles path. Unset in a local run.
const BASE_STATE = "CHANGE_BASE_STATE";
// The environment variable that names the list of the files git tracks (bazel/tracked_files.bzl),
// as a runfiles path. Unset in a local run, which asks git.
const TRACKED_FILES = "TRACKED_FILES";
// This script, from the repository root: a tree that holds it holds both known lists.
const SCRIPT = "packages/dispatch/web/scripts/check-modules.ts";

export type Entry = { rule: string; from: string; to: string; owner?: string };

type Paths = string | string[];

// A forbidden rule of .dependency-cruiser.json, as far as breaches() reads it.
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

// Why a cruise shows nothing about the tree, or undefined where it read each root: a cruise of a
// root it could not read reads as clean.
export function unread({ modules, summary }: Cruise): string | undefined {
  if (summary.totalCruised < 1000) return `dependency-cruiser read ${summary.totalCruised} files`;
  const empty = ROOTS.filter((root) => !modules.some((m) => m.source.startsWith(`${root}/`)));
  return empty.length === 0
    ? undefined
    : `dependency-cruiser read no file under ${empty.join(", ")}`;
}

// The target of an import as an entry names it: the file it resolves to inside ROOTS, else the
// name the import writes. So an installed package's version or store path never moves an entry,
// and the entry is the same whether the checkout holds the file outside ROOTS or not (a Bazel
// test holds only ROOTS).
function target(d: Dependency): string {
  return !d.couldNotResolve && inRoots(d.resolved) ? d.resolved : d.module;
}

const patterns = (paths: Paths | undefined): string[] =>
  paths === undefined ? [] : Array.isArray(paths) ? paths : [paths];

// The error rules whose path conditions alone refuse the bare name an import writes (a package or
// an alias, not a relative path) in source. A rule's $1 in to is the first group of the from.path
// that matched. A rule with a condition other than a path (circular, dependencyTypes) is left out.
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

// Each breach of an error rule by a file of ROOTS, one per rule a dependency breaks. A file that
// dependency-cruiser reached outside ROOTS (a workspace package it resolved into) adds none, so
// the result does not depend on which other packages the checkout holds. dependency-cruiser tests
// a rule's to.path against the resolved path alone, so a relative import that leaves its package
// but resolves to no file (outside the checked tree) is added here from its written path, and a
// bare name that resolves elsewhere (a tsconfig paths alias of a package) is tested against the
// path conditions of rules too.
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

// Each import of a production file in a folder of web/src/features from a file in another folder:
// the two folders and the imported file. Files directly in features/ belong to no folder.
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

// The folder edges ("from -> to") that an import of a file in files makes.
export function folderEdgesInto(cruise: Cruise, files: Set<string>): Set<string> {
  const out = new Set<string>();
  for (const [from, to, file] of folderImports(cruise)) {
    if (files.has(file)) out.add(`${from} -> ${to}`);
  }
  return out;
}

// The edges between two folders of web/src/features that lie on a cycle of folders: each edge
// inside a strongly connected component of two or more folders (Tarjan's algorithm). Production
// files only; type-only imports count.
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

// problems fail the run; drift and moved are printed, and pass.
export type Result = { problems: string[]; drift: string[]; moved: string[]; report: string[] };

// An entry belongs to the change when the change touches its from file, or adds its to file (a new
// file can take over an import that an unchanged file writes). A feature-cycle entry belongs to
// it when the change touches a file of its first folder, or when the edge is in addedEdges (an
// import behind it resolves to a file the change adds). touched undefined means every file (no
// base tree).
export function touches(
  touched: Set<string> | undefined,
  added: Set<string> = new Set(),
  addedEdges: Set<string> = new Set()
): (e: Entry) => boolean {
  if (touched === undefined) return () => true;
  const folders = new Set([...touched].map(featureFolder));
  return (e) =>
    e.rule === FEATURE_CYCLE
      ? folders.has(e.from) || addedEdges.has(`${e.from} -> ${e.to}`)
      : touched.has(e.from) || added.has(e.to);
}

// Compares the breaches with the list (new, stale, owner), and the list with the list at the
// change base. isTouched tells an entry of a file the change touches. base is undefined where
// the run has no base or the base holds no list. Under a move (moved), a stale entry is printed
// and passes: a move rewrites the paths of the lists and cannot also delete entries.
export function compare(
  file: string,
  found: Entry[],
  listed: Entry[],
  base: Entry[] | undefined,
  isTouched: (e: Entry) => boolean = () => true,
  moved = false
): Result {
  const problems: string[] = [];
  const drift: string[] = [];
  const movedLeft: string[] = [];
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
      const stale = `stale entry in ${file}: ${e.rule}: ${e.from} -> ${e.to}`;
      if (moved) {
        movedLeft.push(`${stale} (a move leaves it; the next change deletes it)`);
      } else {
        (isTouched(e) ? problems : drift).push(
          `${stale} (no such breach now; delete the entry, or run with --prune)`
        );
      }
    }
    if (!e.owner || !OWNER.test(e.owner)) {
      problems.push(`entry in ${file} with no owner issue key: ${e.rule}: ${e.from} -> ${e.to}`);
    }
  }
  if (base !== undefined) {
    // An entry of a file the change does not touch may record main: it is at the base or a breach.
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
  return { problems, drift, moved: movedLeft, report };
}

// The list without its stale entries (each entry that no breach matches, one for one), in its
// order and with each other entry as it is, its owner among its fields; and the stale entries.
export function prune(found: Entry[], listed: Entry[]): { kept: Entry[]; pruned: Entry[] } {
  const left = counts(found, key);
  const kept: Entry[] = [];
  const pruned: Entry[] = [];
  for (const e of listed) {
    const n = left.get(key(e)) ?? 0;
    if (n > 0) {
      left.set(key(e), n - 1);
      kept.push(e);
    } else {
      pruned.push(e);
    }
  }
  return { kept, pruned };
}

// The path that a public-file pattern of feature-private names: the pattern with its anchors and
// escapes taken out, as the rule writes each public file (^packages/...\.tsx$).
const namedPath = (pattern: string): string =>
  pattern.replace(/^\^/, "").replace(/\$$/, "").replace(/\\(.)/g, "$1");

// The public files of the rule feature-private (each to.pathNot pattern but the feature's own
// folder, which holds $1) that match no tracked file under web/src/features: a name that a rename
// or a deletion left behind, or a typing slip, which would let nothing through and reads as a rule.
// Throws where the rules hold no feature-private rule with a to.pathNot list.
export function deadPublicFiles(rules: readonly Rule[], tracked: readonly string[]): string[] {
  const rule = rules.find((r) => r.name === FEATURE_PRIVATE);
  if (rule === undefined)
    throw new Error(`.dependency-cruiser.json holds no rule ${FEATURE_PRIVATE}`);
  const publics = patterns(rule.to.pathNot).filter((p) => !p.includes("$1"));
  if (publics.length === 0) {
    throw new Error(`the rule ${FEATURE_PRIVATE} names no public file in its to.pathNot`);
  }
  const features = tracked.filter((path) => path.startsWith(FEATURES));
  return publics
    .filter((p) => {
      const test = new RegExp(p);
      return !features.some((path) => test.test(path));
    })
    .map((p) => `${namedPath(p)} (pattern ${p})`);
}

// --report owners: each entry of a list with its rule and owner, and the count of each owner.
export function ownerReport(file: string, listed: Entry[]): string[] {
  const lines = [`${file}: ${listed.length} entries`];
  for (const e of sorted(listed)) {
    lines.push(`  ${e.rule}  ${e.from} -> ${e.to}  owner ${e.owner ?? "none"}`);
  }
  const owners = [...counts(listed, (e) => e.owner ?? "none")].sort();
  lines.push(`  owners: ${owners.map(([owner, n]) => `${owner} ${n}`).join(", ") || "none"}`);
  return lines;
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

// What the change-base repository must hold for this check: both lists, this script (to tell a base
// older than the lists), each root (to tell the files the change touches) and the move registry.
const BASE_PATHS = [KNOWN, KNOWN_CYCLES, SCRIPT, ...ROOTS.map((root) => `${root}/`), REGISTRY];

// The change base as a directory of the base's files, where the run has one. state is the state
// of the change_base repository (bazel/change_base.bzl) whose state file CHANGE_BASE_STATE names,
// or unset in a run with no such repository (a local run). Under state base, tree is that
// repository's files.tar unpacked into a temporary directory, which remove() deletes.
export type BaseTree = { state: string; tree?: string; remove(): void };

function baseTree(): BaseTree {
  const base = changeBase(BASE_STATE);
  if (base?.files === undefined) return { state: base?.state ?? "unset", remove: () => {} };
  const repository = dirname(base.files);
  const held = readFileSync(join(repository, "paths"), "utf8").split("\n").filter(Boolean);
  const missing = BASE_PATHS.filter(
    (path) => !held.some((p) => p === path || (p.endsWith("/") && path.startsWith(p)))
  );
  if (missing.length > 0) {
    throw new Error(
      `the change base ${repository} does not hold ${missing.join(", ")}: add them to the paths of its change_base in MODULE.bazel`
    );
  }
  const archive = join(repository, "files.tar");
  if (!existsSync(archive)) throw new Error(`the change base holds no ${archive}`);
  const tree = mkdtempSync(join(tmpdir(), "check-modules-base-"));
  const remove = () => rmSync(tree, { recursive: true, force: true });
  const untar = spawnSync("tar", ["-xf", archive, "-C", tree], { encoding: "utf8" });
  if (untar.error || untar.status !== 0) {
    remove();
    throw new Error(
      `tar -xf ${archive} exited ${untar.status}: ${untar.error?.message ?? untar.stderr.trim()}`
    );
  }
  return { state: base.state, tree, remove };
}

// The directories a change adds under tools/moves/registry/, and the base that judged them: the
// change base's tree, else the commit --base names, else the merge base of HEAD with origin/main.
// A run with neither a change base nor origin/main grants no move, and the note says so.
export async function movesAgainst(
  root: string,
  base: BaseTree,
  ref: string | undefined,
  list?: string
): Promise<{ moves: string[]; note: string; judged: boolean }> {
  if (base.tree !== undefined) {
    return {
      moves: await movesOf(root, registryInTree(base.tree), list),
      note: "at the change base",
      judged: true,
    };
  }
  if (process.env[BASE_STATE]) {
    return {
      moves: [],
      note: `the change base's state is ${base.state}, so no move is granted`,
      judged: false,
    };
  }
  if (ref !== undefined) {
    const commit = await commitOf(root, ref);
    if (commit === undefined) throw new Error(`--base ${ref} names no commit`);
    return {
      moves: await movesOf(root, await registryAtCommit(root, commit)),
      note: `at --base ${ref} = ${commit}`,
      judged: true,
    };
  }
  try {
    const main = await commitOf(root, "origin/main");
    if (main === undefined)
      return { moves: [], note: "no origin/main, so no move is granted", judged: false };
    const commit = (await git(["merge-base", "HEAD", main], root, [0, 1])).trim();
    if (commit === "") {
      return {
        moves: [],
        note: "HEAD shares no commit with origin/main, so no move is granted",
        judged: false,
      };
    }
    return {
      moves: await movesOf(root, await registryAtCommit(root, commit)),
      note: `at the merge base of HEAD with origin/main, ${commit}`,
      judged: true,
    };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return {
      moves: [],
      note: `git cannot read origin/main (${message}), so no move is granted`,
      judged: false,
    };
  }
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
      // The configuration leaves fixtures out of the graph, where production-imports-no-test
      // cannot see an import of one; this check reads every file.
      "--exclude",
      "^$",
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

export type Flags = { mode: "check" | "prune" | "write"; report: boolean; base?: string };

const USAGE =
  "usage: check-modules.ts [--base <ref>] [--report owners], or check-modules.ts --prune, or check-modules.ts --write";

// The command line after the script. Throws, with the usage, on anything else.
export function flagsOf(args: readonly string[]): Flags {
  const flags: Flags = { mode: "check", report: false };
  for (let i = 0; i < args.length; i += 1) {
    const arg = args[i];
    if ((arg === "--prune" || arg === "--write") && flags.mode === "check") {
      flags.mode = arg === "--prune" ? "prune" : "write";
    } else if (arg === "--report" && args[i + 1] === "owners" && !flags.report) {
      flags.report = true;
      i += 1;
    } else if (
      arg === "--base" &&
      flags.base === undefined &&
      args[i + 1]?.startsWith("-") === false
    ) {
      flags.base = args[i + 1];
      i += 1;
    } else {
      throw new Error(`${arg} is not an option here; ${USAGE}`);
    }
  }
  if (flags.mode !== "check" && (flags.report || flags.base !== undefined)) {
    throw new Error(`--${flags.mode} takes no other option; ${USAGE}`);
  }
  return flags;
}

const listAt = (dir: string, file: string, what: string): Entry[] | undefined =>
  existsSync(join(dir, file)) ? readList(join(dir, file), what) : undefined;

// The list file at the change base, or undefined where the base is older than this check. Throws
// where the base holds this check and not the list: with no list to compare with, each entry the
// change adds would pass.
function baseListAt(tree: string, file: string): Entry[] | undefined {
  const list = listAt(tree, file, `the change base's ${file}`);
  if (list === undefined && existsSync(join(tree, SCRIPT))) {
    throw new Error(`the change base holds ${SCRIPT} and no ${file}`);
  }
  return list;
}

// The list of the files git tracks for a tree with no .git, which cannot be asked. Throws where
// such a run names no list: each file a glob took would read as tracked.
function trackedList(root: string): string | undefined {
  const named = process.env[TRACKED_FILES];
  if (named) return join(process.env.TEST_SRCDIR ?? "", named);
  if (existsSync(join(root, ".git"))) return undefined;
  throw new Error(`${root} holds no .git and ${TRACKED_FILES} names no list of its tracked files`);
}

export async function check(
  root: string,
  result: Cruise,
  forbidden: Rule[],
  lists: [string, Entry[]][],
  base: BaseTree,
  flags: Flags,
  list?: string
): Promise<number> {
  // Under a base tree, only the entries of the files the change touches must match the lists.
  const tree = base.tree;
  const touched = tree === undefined ? undefined : touchedFiles(root, tree, ROOTS);
  const added = new Set(
    [...(touched ?? [])].filter((path) => tree !== undefined && !existsSync(join(tree, path)))
  );
  const addedEdges = folderEdgesInto(result, added);
  const { moves, note, judged } = await movesAgainst(root, base, flags.base, list);
  const moved = moves.length > 0;
  const problems: string[] = [];
  const drift: string[] = [];
  const movedLeft: string[] = [];
  const heads: [string, Entry[]][] = [];
  const older: string[] = [];
  for (const [file, found] of lists) {
    const listed = listAt(root, file, file) ?? [];
    heads.push([file, listed]);
    const baseList = tree === undefined ? undefined : baseListAt(tree, file);
    if (tree !== undefined && baseList === undefined) older.push(file);
    const r = compare(file, found, listed, baseList, touches(touched, added, addedEdges), moved);
    console.log(
      `${file}: ${found.length} breaches${baseList ? `, ${baseList.length} entries at the change base` : ""}`
    );
    for (const line of r.report) console.log(`  ${line}`);
    problems.push(...r.problems);
    drift.push(...r.drift);
    movedLeft.push(...r.moved);
  }
  // A public file of rule 2 is a pattern of a path; one that matches no tracked file lets nothing
  // through.
  const tracked = await trackedFiles(root, [FEATURES.slice(0, -1)], list);
  if (tracked.length === 0) {
    console.log(`check:modules: UNKNOWN: read no tracked file under ${FEATURES}`);
    return 2;
  }
  const dead = deadPublicFiles(forbidden, tracked);
  console.log(
    `check:modules: ${FEATURE_PRIVATE}'s public files read against ${tracked.length} tracked files under ${FEATURES}: ${dead.length} match none`
  );
  for (const d of dead) {
    (moved ? movedLeft : problems).push(
      `a public file of ${FEATURE_PRIVATE} matches no tracked file under ${FEATURES}: ${d}`
    );
  }
  console.log(
    `check:modules: ${
      touched === undefined
        ? "no base tree: every file checked"
        : `this change touches ${touched.size} file(s) under ${ROOTS.join(", ")}`
    }; ${
      tree === undefined
        ? `no lists at a change base (state ${base.state}): no shrink-only comparison`
        : older.length === 0
          ? "compared with the lists at the change base"
          : `the change base is older than this check and holds no ${older.join(", ")}: no shrink-only comparison`
    }`
  );
  console.log(
    moved
      ? `check:modules: move: applies, the head adds ${moves.join(", ")} (${note}), so a stale entry or public file prints and passes`
      : `check:modules: move: does not apply, ${judged ? `the head adds no directory under ${REGISTRY} (${note})` : note}`
  );
  if (drift.length > 0) {
    console.log(
      `check:modules: ${drift.length} difference(s) in files this change does not touch, from main (drift); --write records them:`
    );
    for (const d of drift.slice(0, 20)) console.log(`  ${d}`);
  }
  for (const m of movedLeft) console.log(`check:modules: ${m}`);
  let status = 0;
  if (flags.report) {
    for (const [file, listed] of heads)
      for (const line of ownerReport(file, listed)) console.log(line);
    const cycles = lists.find(([file]) => file === KNOWN_CYCLES)?.[1].length ?? 0;
    const listedCycles = heads.find(([file]) => file === KNOWN_CYCLES)?.[1].length ?? 0;
    console.log(
      `check:modules: feature-directory edges inside a cycle: ${cycles}; ${KNOWN_CYCLES} holds ${listedCycles} entries`
    );
    if (heads.every(([, listed]) => listed.length === 0)) {
      console.log("check:modules: --report owners: UNKNOWN: the known lists hold no entry");
      status = 2;
    }
  }
  for (const p of problems) console.log(`check:modules: ${p}`);
  if (problems.length > 0) {
    console.log(
      `check:modules: ${problems.length} problem(s). A new import must go through a public file (rule feature-private lists them in .dependency-cruiser.json), or the code must move; the known lists only shrink.`
    );
    return 1;
  }
  if (status === 0) console.log("check:modules: clean");
  return status;
}

async function main(args: readonly string[]): Promise<number> {
  const flags = flagsOf(args);
  if (flags.base !== undefined && process.env[BASE_STATE]) {
    throw new Error(
      `--base names the base of a run with no change-base repository, and ${BASE_STATE} names one`
    );
  }
  const root = join(import.meta.dir, "..", "..", "..", "..");
  const result = cruise(root);
  const fault = unread(result);
  if (fault !== undefined) {
    console.log(`check:modules: UNKNOWN: ${fault}`);
    return 2;
  }
  console.log(`check:modules: dependency-cruiser read ${result.summary.totalCruised} files`);
  const { forbidden } = JSON.parse(
    readFileSync(join(root, ".dependency-cruiser.json"), "utf8")
  ) as {
    forbidden: Rule[];
  };
  const lists: [string, Entry[]][] = [
    [KNOWN, breaches(result, forbidden)],
    [KNOWN_CYCLES, featureCycles(result)],
  ];
  if (flags.mode === "write") {
    for (const [file, found] of lists) {
      const old = listAt(root, file, file) ?? [];
      writeFileSync(join(root, file), `${JSON.stringify(rewrite(found, old), null, 2)}\n`);
      console.log(`check:modules: wrote ${found.length} entries to ${file}`);
    }
    return 0;
  }
  if (flags.mode === "prune") {
    for (const [file, found] of lists) {
      const { kept, pruned } = prune(found, listAt(root, file, file) ?? []);
      writeFileSync(join(root, file), `${JSON.stringify(kept, null, 2)}\n`);
      console.log(
        `check:modules: pruned ${pruned.length} stale entries from ${file}, kept ${kept.length}`
      );
      for (const e of pruned)
        console.log(`  ${e.rule}: ${e.from} -> ${e.to} (owner ${e.owner ?? "none"})`);
    }
    return 0;
  }
  const base = baseTree();
  try {
    return await check(root, result, forbidden, lists, base, flags, trackedList(root));
  } finally {
    base.remove();
  }
}

if (import.meta.main) {
  try {
    process.exitCode = await main(process.argv.slice(2));
  } catch (error) {
    console.error(`check:modules: cannot check: ${error instanceof Error ? error.message : error}`);
    process.exitCode = 2;
  }
}
