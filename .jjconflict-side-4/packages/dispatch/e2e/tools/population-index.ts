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

function field(value: unknown, key: string): unknown {
  if (typeof value !== "object" || value === null || !(key in value)) return undefined;
  return Object.getOwnPropertyDescriptor(value, key)?.value;
}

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
