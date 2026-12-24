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

const index = JSON.parse(readFileSync(join(import.meta.dir, "..", "e2e_population.json"), "utf8")) as {
  readonly specs: readonly Spec[];
  readonly targets: readonly Target[];
};

test("the index holds targets and spec files", () => {
  expect(index.targets.length).toBeGreaterThan(0);
  expect(index.specs.length).toBeGreaterThan(0);
});

test("each spec file runs in a target or names why none runs it", () => {
  expect(index.specs.filter((spec) => spec.targets.length === 0 && !spec.reason).map((spec) => spec.spec)).toEqual([]);
});

test("each target runs a spec file in a project", () => {
  expect(
    index.targets.filter((target) => target.specs.length === 0 || target.projects.length === 0).map((target) => target.label)
  ).toEqual([]);
});
