import { readdir } from "node:fs/promises";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

export interface StateCaller {
  readonly name: string;
  readonly source: string;
  readonly surface: string;
  readonly completion: "removed" | "mounted";
  readonly states: readonly string[];
  readonly fields: readonly string[];
}

export function verifyCallers(
  expected: readonly StateCaller[],
  drivers: Iterable<readonly [string, readonly string[]]>
) {
  const driven = new Map<string, readonly string[]>();
  for (const [name, states] of drivers) {
    if (driven.has(name)) throw new Error(`Duplicate driver: ${name}`);
    driven.set(name, states);
  }
  if (!expected.length) throw new Error("UNKNOWN: no design callers");
  const seen = new Set<string>();
  for (const caller of expected) {
    if (seen.has(caller.name)) throw new Error(`Duplicate caller: ${caller.name}`);
    seen.add(caller.name);
    const covered = driven.get(caller.name);
    if (!covered) throw new Error(`No seeded driver for ${caller.name}`);
    if (caller.states.length === 0 || caller.fields.length === 0) {
      throw new Error(`UNKNOWN: ${caller.name} lacks states or fields`);
    }
    if (new Set(caller.states).size !== caller.states.length || new Set(covered).size !== covered.length) {
      throw new Error(`Duplicate state for ${caller.name}`);
    }
    for (const state of caller.states) {
      if (!covered.includes(state)) throw new Error(`${caller.name}: no seed for ${state}`);
    }
    for (const state of covered) {
      if (!caller.states.includes(state)) throw new Error(`${caller.name}: unexpected ${state}`);
    }
  }
  for (const name of driven.keys()) if (!seen.has(name)) throw new Error(`Unlisted caller: ${name}`);
}

export async function readCallers(directory = import.meta.dirname): Promise<StateCaller[]> {
  const files = (await readdir(directory)).filter(name =>
    name.endsWith(".ts") && !name.endsWith(".test.ts") && name !== "index.ts"
  ).sort();
  const entries: StateCaller[] = [];
  for (const filename of files) {
    const data = await import(pathToFileURL(join(directory, filename)).href);
    if (!Array.isArray(data.callers) || data.callers.length === 0) {
      throw new Error(`UNKNOWN: ${filename} has no design callers`);
    }
    entries.push(...data.callers);
  }
  if (!entries.length) throw new Error("UNKNOWN: no design callers registered");
  return entries;
}
