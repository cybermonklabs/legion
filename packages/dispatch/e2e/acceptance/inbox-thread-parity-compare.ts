import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";

export type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
export interface Turn {
  id: string;
  text: string;
  unread: boolean;
}
export interface Surface {
  turns: Turn[];
  actions: { name: string; disabled: boolean }[];
  folds: { name: string; expanded: boolean }[];
  quotes: string[];
}
export interface ParityRecord {
  key: string;
  surface?: Surface;
  evidence?: { [key: string]: Json };
  legacy?: { source: string; members: string[] };
}
export interface ParitySnapshot {
  schema: 1;
  fixture: "inbox-thread-parity-1";
  records: ParityRecord[];
  updates: { key: string; milliseconds: number }[];
}
export const CONTROLS = [
  "drop-descendant",
  "drop-answer",
  "other-branch",
  "reader-excerpt",
  "own-refresh",
  "missing-action",
  "forbidden-action",
  "mount-read",
  "wrong-read-set",
] as const;
export type Control = (typeof CONTROLS)[number];

function unique<T extends { key: string }>(items: T[], what: string): Map<string, T> {
  const result = new Map<string, T>();
  for (const item of items) {
    if (typeof item.key !== "string" || result.has(item.key))
      throw new Error(`${what}: missing or duplicate key ${item.key}`);
    result.set(item.key, item);
  }
  return result;
}

function validate(snapshot: ParitySnapshot): void {
  if (
    snapshot.schema !== 1 ||
    snapshot.fixture !== "inbox-thread-parity-1" ||
    !Array.isArray(snapshot.records) ||
    snapshot.records.length === 0 ||
    !Array.isArray(snapshot.updates)
  ) {
    throw new Error("not a complete Inbox parity snapshot (schema 1)");
  }
  unique(snapshot.records, "records");
  unique(snapshot.updates, "updates");
  for (const update of snapshot.updates) {
    if (!Number.isFinite(update.milliseconds) || update.milliseconds < 0)
      throw new Error(`invalid update duration ${update.key}`);
  }
}

function differences(base: unknown, candidate: unknown, path: string, out: string[]): void {
  if (Object.is(base, candidate)) return;
  if (
    base === null ||
    candidate === null ||
    typeof base !== "object" ||
    typeof candidate !== "object"
  ) {
    out.push(`${path}: ${JSON.stringify(base)} -> ${JSON.stringify(candidate)}`);
    return;
  }
  if (Array.isArray(base) !== Array.isArray(candidate)) {
    out.push(`${path}: different value kinds`);
    return;
  }
  const left = base as Record<string, unknown>;
  const right = candidate as Record<string, unknown>;
  const keys = new Set([...Object.keys(left), ...Object.keys(right)]);
  if (Array.isArray(base) && Array.isArray(candidate) && base.length !== candidate.length)
    out.push(`${path}.length: ${base.length} -> ${candidate.length}`);
  for (const key of keys) differences(left[key], right[key], `${path}.${key}`, out);
}

export function expectedCandidate(base: ParitySnapshot): ParitySnapshot {
  validate(base);
  const expected = structuredClone(base);
  const sources = unique(base.records, "records");
  for (const record of expected.records) {
    if (record.legacy !== undefined) {
      const source = sources.get(record.legacy.source)?.surface;
      if (source === undefined || record.surface === undefined)
        throw new Error(`legacy source missing: ${record.key}`);
      const drawn = record.surface.turns;
      record.surface.turns = source.turns.filter((turn) =>
        record.legacy?.members.includes(turn.id)
      );
      if (record.surface.turns.length !== record.legacy.members.length)
        throw new Error(`legacy members missing from reference surface: ${record.key}`);
      for (const turn of drawn) {
        const changed: string[] = [];
        differences(
          turn,
          record.surface.turns.find((recovered) => recovered.id === turn.id),
          `${record.key}.turn.${turn.id}`,
          changed
        );
        if (changed.length > 0)
          throw new Error(`legacy reference changes an already drawn turn: ${changed.join("; ")}`);
      }
      record.surface.folds = record.surface.turns.slice(1, -2).some((turn) => !turn.unread)
        ? [{ name: "Show fewer replies", expanded: true }]
        : [];
    }
    // Only reply-block data may differ between the shared owner list and the acting reader.
    if (record.key.startsWith("reader/") && record.evidence?.focused !== undefined) {
      record.evidence.used = record.evidence.focused;
    }
  }
  return expected;
}

export function compareParity(
  base: ParitySnapshot,
  candidate: ParitySnapshot,
  mode: "base" | "candidate" = "candidate"
): string[] {
  validate(base);
  validate(candidate);
  const expected = mode === "candidate" ? expectedCandidate(base) : structuredClone(base);
  const result: string[] = [];
  const actual = unique(candidate.records, "records");
  for (const record of expected.records)
    differences(record, actual.get(record.key), record.key, result);
  for (const key of actual.keys())
    if (!expected.records.some((record) => record.key === key))
      result.push(`unexpected record ${key}`);
  const updates = unique(candidate.updates, "updates");
  for (const update of expected.updates) {
    const changed = updates.get(update.key);
    if (changed === undefined) result.push(`missing update ${update.key}`);
    else if (changed.milliseconds > update.milliseconds)
      result.push(
        `updates.${update.key}: ${changed.milliseconds} ms exceeds base ${update.milliseconds} ms`
      );
  }
  for (const key of updates.keys())
    if (!base.updates.some((update) => update.key === key)) result.push(`unexpected update ${key}`);
  return result;
}

export function negativeControl(snapshot: ParitySnapshot, control: Control): ParitySnapshot {
  const copy = structuredClone(snapshot);
  const legacy = copy.records.find((record) => record.legacy !== undefined);
  const ordinary = copy.records.find(
    (record) => record.surface !== undefined && record.legacy === undefined
  );
  const need = <T>(value: T | undefined, what: string): T => {
    if (value === undefined) throw new Error(`control ${control} needs ${what}`);
    return value;
  };
  if (control === "drop-descendant" || control === "drop-answer") {
    const surface = need(legacy?.surface, "a legacy subtree");
    const member = surface.turns.findIndex((turn) =>
      turn.id.includes(control === "drop-answer" ? "answer" : "descendant")
    );
    if (member < 0) throw new Error(`control ${control} found no matching member`);
    surface.turns.splice(member, 1);
  } else if (control === "other-branch") {
    need(legacy?.surface, "a legacy subtree").turns.push({
      id: "other-branch",
      text: "An unrelated branch",
      unread: false,
    });
  } else if (control === "reader-excerpt") {
    const record = need(
      copy.records.find((record) => record.key.startsWith("reader/") && record.key.includes("bob")),
      "reader bob"
    );
    need(record.evidence, "reader evidence").used = { reply_block: { text: "Alice-only passage" } };
  } else if (control === "own-refresh") {
    const record = need(
      copy.records.find((record) => record.key.endsWith("/own-send")),
      "an own-send record"
    );
    need(record.evidence, "own-send evidence").refreshed = false;
  } else if (control === "missing-action") {
    const surface = need(ordinary?.surface, "an open surface");
    if (surface.actions.length === 0) throw new Error("control missing-action needs a base action");
    surface.actions.shift();
  } else if (control === "forbidden-action") {
    need(
      copy.records.find((record) => record.key.endsWith("/closed"))?.surface,
      "a closed surface"
    ).actions.push({ name: "Forbidden reply", disabled: false });
  } else {
    const record = need(
      copy.records.find((record) => record.key.endsWith("/read")),
      "a read-mark record"
    );
    const evidence = need(record.evidence, "read-mark evidence");
    evidence[control === "mount-read" ? "mount" : "sustained"] = [
      { read_through: "2099-01-01T00:00:00Z", read_replies: ["another-thread"] },
    ];
  }
  return copy;
}

async function snapshots(path: string): Promise<ParitySnapshot> {
  const found: ParitySnapshot[] = [];
  async function visit(at: string): Promise<void> {
    for (const entry of await readdir(at, { withFileTypes: true })) {
      const name = join(at, entry.name);
      if (entry.isDirectory()) await visit(name);
      else if (entry.name === "parity.json")
        found.push(JSON.parse(await readFile(name, "utf8")) as ParitySnapshot);
    }
  }
  if (path.endsWith(".json")) return JSON.parse(await readFile(path, "utf8")) as ParitySnapshot;
  await visit(path);
  if (found.length === 0) throw new Error(`no parity.json snapshots under ${path}`);
  for (const snapshot of found) validate(snapshot);
  return {
    schema: 1,
    fixture: "inbox-thread-parity-1",
    records: found.flatMap((snapshot) => snapshot.records),
    updates: found.flatMap((snapshot) => snapshot.updates),
  };
}

if (import.meta.main) {
  try {
    const [basePath, candidatePath, option, output] = process.argv.slice(2);
    if (basePath === undefined || candidatePath === undefined)
      throw new Error(
        "usage: bun e2e/acceptance/inbox-thread-parity-compare.ts <base.json|directory> <candidate.json|directory> [--base|--expected-candidate <output.json>|--control=<name> <output.json>]"
      );
    const base = await snapshots(basePath);
    let candidate = await snapshots(candidatePath);
    if (option?.startsWith("--control=")) {
      const control = option.slice("--control=".length) as Control;
      if (!CONTROLS.includes(control) || output === undefined)
        throw new Error(`unknown control or missing output: ${option}`);
      candidate = negativeControl(candidate, control);
      await writeFile(output, `${JSON.stringify(candidate, null, 2)}\n`);
    } else if (option === "--expected-candidate") {
      if (output === undefined) throw new Error("--expected-candidate requires an output path");
      candidate = expectedCandidate(candidate);
      await writeFile(output, `${JSON.stringify(candidate, null, 2)}\n`);
      console.log("CONTROL DATA: base-derived expected candidate; not a candidate recording");
    } else if (option !== undefined && option !== "--base") {
      throw new Error(`unknown option ${option}`);
    }
    const failures = compareParity(base, candidate, option === "--base" ? "base" : "candidate");
    for (const failure of failures) console.error(`FAIL: ${failure}`);
    console.log(
      `${failures.length === 0 ? "PASS" : "FAIL"}: Inbox parity, ${base.records.length} records, ${base.updates.length} live updates`
    );
    process.exitCode = failures.length === 0 ? 0 : 1;
  } catch (error) {
    console.error(`ERROR: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 2;
  }
}
