import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { SourceFile } from "./source";

/**
 * The component directories outside this package, from the repository root, that the design rules
 * needing TypeScript's checker (`typedDesignViolations`) check. A program of real components and
 * their libraries costs seconds, so this package's test (`consumers.test.ts`) checks them all in
 * one program, under this package's case limit; each consumer's own design test runs the rules
 * that read the text alone (`untypedDesignViolations`). A directory added here also joins the data
 * of this package's `bun_test` (BUILD.bazel), with every source its components import.
 */
export const typedRuleConsumers: readonly string[] = ["packages/activity/web/src/surfaces/pulls"];

/** A test, a browser test's helper or a fixture, which is no component. */
const NOT_COMPONENT = /(\.test|-browser|-fixture)\.tsx?$/;

/** The scripts of each consumer directory, under `root`, the repository root. */
export function consumerScripts(root: string): SourceFile[] {
  return typedRuleConsumers.flatMap((directory) => {
    const folder = join(root, directory);
    return readdirSync(folder)
      .filter((name) => /\.tsx?$/.test(name) && !NOT_COMPONENT.test(name))
      .sort()
      .map((name) => ({
        path: join(folder, name),
        text: readFileSync(join(folder, name), "utf8"),
      }));
  });
}
