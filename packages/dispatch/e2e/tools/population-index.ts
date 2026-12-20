/** The one reader of the population index (`bazel build //packages/dispatch:e2e_population`
 *  writes bazel-bin/packages/dispatch/e2e_population.json, e2e/population.bzl says what it holds)
 *  that lane-cost.ts and selection-replay.ts share. */
import { readFileSync } from "node:fs";

import { canonicalLabel } from "./bep";

export interface PopulationTarget {
  readonly label: string;
  readonly stack: "real" | "stub";
  readonly projects: readonly string[];
  readonly specs: readonly string[];
}

const isStrings = (value: unknown): value is string[] =>
  Array.isArray(value) && value.every((item) => typeof item === "string");

/** `value`'s own field `key`, or undefined where `value` is no object or has no such field. */
function field(value: unknown, key: string): unknown {
  if (typeof value !== "object" || value === null || !(key in value)) return undefined;
  return Object.getOwnPropertyDescriptor(value, key)?.value;
}

/** Each target of the index at `path`; throws naming the file where it cannot be read, is not an
 *  index, or holds no target, since a count over an empty population counts nothing. */
export function readPopulation(path: string): PopulationTarget[] {
  let value: unknown;
  try {
    value = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    throw new Error(`cannot read the population ${path}: ${(error as Error).message}`);
  }
  const targets = field(value, "targets");
  if (!Array.isArray(targets)) throw new Error(`the population ${path} holds no "targets" list`);
  if (targets.length === 0) throw new Error(`the population ${path} holds no target`);
  return targets.map((target, index) => {
    const label = field(target, "label");
    const stack = field(target, "stack");
    const projects = field(target, "projects");
    const specs = field(target, "specs");
    if (
      typeof label !== "string" ||
      (stack !== "real" && stack !== "stub") ||
      !isStrings(projects) ||
      !isStrings(specs)
    ) {
      throw new Error(
        `target ${index} of the population ${path} is not {"label", "stack": "real" | "stub", "projects", "specs"}`
      );
    }
    return { label: canonicalLabel(label), projects, specs, stack };
  });
}
