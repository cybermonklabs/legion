import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

interface Target {
  readonly label: string;
  readonly projects: readonly string[];
  readonly specs: readonly string[];
}

interface Spec {
  readonly reason: string | null;
  readonly spec: string;
  readonly targets: readonly string[];
}

interface Index {
  readonly specs: readonly Spec[];
  readonly targets: readonly Target[];
}

const path = join(import.meta.dir, "..", "e2e_population.json");
const index = JSON.parse(readFileSync(path, "utf8")) as Index;

test("the index holds targets and spec files", () => {
  expect(index.targets.length).toBeGreaterThan(0);
  expect(index.specs.length).toBeGreaterThan(0);
});

test("the index covers each browser runner even when another target runs its spec", () => {
  const runners = process.env.BROWSER_RUNNERS?.split(" ").filter(Boolean) ?? [];
  expect(runners.length).toBeGreaterThan(0);
  const indexed = new Set(index.targets.map((target) => target.label));
  expect(runners.filter((label) => !indexed.has(label))).toEqual([]);
});

test("each spec file runs in a target or names why none runs it", () => {
  const unrun = index.specs.filter((spec) => spec.targets.length === 0 && !spec.reason);
  expect(unrun.map((spec) => spec.spec)).toEqual([]);
});

test("each target runs a spec file in a project", () => {
  const empty = index.targets.filter((target) => !target.specs.length || !target.projects.length);
  expect(empty.map((target) => target.label)).toEqual([]);
});
