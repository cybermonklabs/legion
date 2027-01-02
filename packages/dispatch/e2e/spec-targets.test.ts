import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

interface Target {
  readonly label: string;
  readonly models: "fake" | null;
  readonly projects: readonly string[];
  readonly specs: readonly string[];
}

interface Spec {
  readonly reason: string | null;
  readonly spec: string;
  readonly targets: readonly string[];
}

interface Index {
  readonly discovery: readonly string[];
  readonly specs: readonly Spec[];
  readonly targets: readonly Target[];
}

const root = join(import.meta.dir, "..");
const index = JSON.parse(readFileSync(join(root, "e2e_population.json"), "utf8")) as Index;
const standInRow = /\bneedsStandIns\(\)/u;

test("the index holds targets and spec files", () => {
  expect(index.targets.length).toBeGreaterThan(0);
  expect(index.specs.length).toBeGreaterThan(0);
});

test("each spec file runs in a target or names why none runs it", () => {
  const unrun = index.specs.filter((spec) => spec.targets.length === 0 && !spec.reason);
  expect(unrun.map((spec) => spec.spec)).toEqual([]);
});

test("each target runs a spec file in a project", () => {
  const empty = index.targets.filter((target) => !target.specs.length || !target.projects.length);
  expect(empty.map((target) => target.label)).toEqual([]);
});

test("a target that only lists spec files counts for no project and covers no spec file", () => {
  const running = new Set([
    ...index.targets.map((target) => target.label),
    ...index.specs.flatMap((spec) => spec.targets),
  ]);
  expect(index.discovery.filter((label) => running.has(label))).toEqual([]);
});

test("each spec file with a row that needs the stand-in models runs in a target that starts them", () => {
  const starting = new Set(
    index.targets.filter((target) => target.models === "fake").map((target) => target.label)
  );
  const needing = index.specs.filter((spec) =>
    standInRow.test(readFileSync(join(root, spec.spec), "utf8"))
  );
  expect(needing.length).toBeGreaterThan(0);
  const unstarted = needing.filter((spec) => !spec.targets.some((label) => starting.has(label)));
  expect(unstarted.map((spec) => spec.spec)).toEqual([]);
});
