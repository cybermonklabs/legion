/** What the rows that hold a project of its own to its specs read of the configuration and of CI
 *  (`nats-specs.test.ts`, `k21-specs.test.ts`): which projects select a spec file, and which
 *  projects CI's browser legs name. It reads two files of .github and the configuration it is
 *  handed, and starts nothing. */
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { PlaywrightTestConfig } from "@playwright/test";

const browserWorkflowPath = fileURLToPath(
  new URL("../../../../.github/workflows/dispatch-browser.yaml", import.meta.url)
);
const shardSuitePath = fileURLToPath(
  new URL("../../../../.github/scripts/dispatch-browser-shard-suite.sh", import.meta.url)
);

/** A `testMatch` or `testIgnore`, of the config or of one of its projects. */
type Selector = PlaywrightTestConfig["testMatch"];

/** A project's `testMatch` or `testIgnore` as the RegExps it holds. Every one of the config is a
 *  RegExp at this head; a glob cannot be read from its text, so it is refused by name, as
 *  e2e/__tests__/row-configurations.test.ts refuses one. */
function patterns(given: Selector, what: string): RegExp[] {
  if (given === undefined) return [];
  return (Array.isArray(given) ? given : [given]).map((pattern: string | RegExp) => {
    if (typeof pattern === "string") {
      throw new Error(
        `${what} is the glob ${JSON.stringify(pattern)}, which this file cannot read; write it ` +
          "as a RegExp, as every pattern of e2e/playwright.config.ts is."
      );
    }
    return pattern;
  });
}

/** The projects of `config` that select the spec at `path`, an absolute path, by name. A
 *  project's `testMatch` and `testIgnore` replace the config's own, as Playwright reads them, and
 *  each is matched against the file's absolute path. */
export function selectingProjects(config: PlaywrightTestConfig, path: string): string[] {
  return (config.projects ?? []).flatMap((project) => {
    const named = project.name ?? "a project with no name";
    const match = patterns(project.testMatch ?? config.testMatch, `${named}'s testMatch`);
    const ignore = patterns(project.testIgnore ?? config.testIgnore, `${named}'s testIgnore`);
    return match.some((pattern) => pattern.test(path)) &&
      !ignore.some((pattern) => pattern.test(path))
      ? [named]
      : [];
  });
}

/** The projects the alone job of .github/workflows/dispatch-browser.yaml runs a leg for: the
 *  `project` of each entry of its matrix's `include`. */
export function aloneLegProjects(): string[] {
  const workflow = Bun.YAML.parse(readFileSync(browserWorkflowPath, "utf8")) as {
    jobs?: { alone?: { strategy?: { matrix?: { include?: { project?: unknown }[] } } } };
  } | null;
  return (workflow?.jobs?.alone?.strategy?.matrix?.include ?? []).map((leg) => String(leg.project));
}

/** The projects .github/scripts/dispatch-browser-shard-suite.sh names for its lanes, each as
 *  `--project=<name>`. */
export function shardLaneProjects(): string[] {
  return [...readFileSync(shardSuitePath, "utf8").matchAll(/--project=([\w-]+)/g)].flatMap(
    (found) => (found[1] === undefined ? [] : [found[1]])
  );
}
