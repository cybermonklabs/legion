/** The known-breach files of `check:modules` held against the breaches found: each entry's shape,
 *  owner and key, the new and stale lines, the feature-private rule's public files and the owner
 *  report. */
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { FEATURE_CYCLE, FEATURE_CYCLES_FILE } from "../known-files";
import { trackedFiles } from "../tree-files";
import {
  type Breach,
  CONFIG,
  type CycleStep,
  cruiseRequire,
  type Edge,
  FEATURES,
  featureDirectory,
  type ModuleRule,
  missing,
  record,
} from "./cruise";

const PRIVATE = "feature-private";
const FEATURE_NAME = /^[A-Za-z0-9_-]+$/;
const OWNER = /^[A-Z][A-Z0-9]*-[0-9]+$/;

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

export function featureBreachKey(edge: Edge): string {
  return JSON.stringify([edge.from, edge.to]);
}

export type Print = (line: string) => void;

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

export function edgeLabel(edge: Edge): string {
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

export function knownEntries(root: string, file: string, print: Print): KnownEntry[] {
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

export interface Count {
  entries: number;
  added: number;
  stale: number;
}

export function checkKnown<T>(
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

export function countOf(counts: Map<string, Count>, rule: string): Count {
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

export async function featureProblems(root: string, rules: readonly ModuleRule[], print: Print) {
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

export function reportOwners(entries: readonly KnownEntry[], print: Print) {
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
