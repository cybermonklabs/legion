import { mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import { delimiter, dirname, join, posix } from "node:path";
import { fileURLToPath } from "node:url";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import {
  versionControlEnvironment,
  versionControlIdentity,
} from "@legion/test-fixtures/version-control-environment";
import {
  BIOME,
  type CheckModulesFlags,
  type CruiseResult,
  checkModules,
  cruiseArguments,
  cruiseRoots,
  DEPENDENCY_CRUISER,
  readModuleRules,
} from "../../web/scripts/check-modules";
import { FEATURE_CYCLES_FILE, MODULE_VIOLATIONS_FILE } from "../../web/scripts/known-files";
import { runBounded } from "./bounded-subprocess";

export const repoRoot = fileURLToPath(new URL("../../../..", import.meta.url));
export const web = "packages/dispatch/web/src";
export const features = `${web}/features`;
export const configName = ".dependency-cruiser.json";
const git = hostTool("git");

export function fixtureRepository(scratch: (label: string) => string) {
  if (git === null) throw new Error("no git on PATH");
  const gitPath = git;
  const root = realpathSync(scratch("repo"));
  const env = {
    PATH: `${dirname(gitPath)}${delimiter}${process.env.PATH ?? ""}`,
    TMPDIR: scratch("tmp"),
    ...versionControlEnvironment(scratch("home")),
    ...bunCacheOff,
    GIT_AUTHOR_NAME: versionControlIdentity.JJ_USER,
    GIT_AUTHOR_EMAIL: versionControlIdentity.JJ_EMAIL,
    GIT_COMMITTER_NAME: versionControlIdentity.JJ_USER,
    GIT_COMMITTER_EMAIL: versionControlIdentity.JJ_EMAIL,
  };
  const run = (argv: string[]) =>
    runBounded({ argv, cwd: root, env, from: import.meta.url, bound: "short" });
  const gitRun = async (...args: string[]) => {
    const result = await run([gitPath, ...args]);
    if (result.code !== 0)
      throw new Error(`${result.named} exited ${result.code}: ${result.stderr}`);
    return result.stdout.trim();
  };
  const write = (path: string, text: string) => {
    const file = join(root, path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, text);
  };
  const read = (path: string) => readFileSync(join(root, path), "utf8");
  const configure = (
    publicEntries: readonly string[] = [],
    paths: Record<string, string[]> = {}
  ) => {
    const config = JSON.parse(readFileSync(join(repoRoot, configName), "utf8"));
    const featureRule = config.forbidden.find(
      ({ name }: { name: string }) => name === "feature-private"
    );
    featureRule.to.pathNot = [`^${features}/$1/`, ...publicEntries];
    write(configName, JSON.stringify(config));
    write(
      "packages/dispatch/tsconfig.json",
      JSON.stringify({
        compilerOptions: {
          allowJs: true,
          moduleResolution: "Bundler",
          resolveJsonModule: true,
          paths,
        },
        include: ["web/src/**/*", "../proof-editor/src/**/*"],
      })
    );
  };
  const cruise = async (args: string[]) => {
    const result = await run([process.execPath, DEPENDENCY_CRUISER, ...args]);
    return { code: result.code, stdout: result.stdout, stderr: result.stderr };
  };
  return {
    root,
    write,
    read,
    configure,
    git: gitRun,
    run,
    cruise,
    import(from: string, to: string, kind: "static" | "type" | "dynamic" = "static") {
      const relative = posix.relative(posix.dirname(from), to);
      const name = JSON.stringify(relative.startsWith("../") ? relative : `./${relative}`);
      return kind === "type"
        ? `import type { T } from ${name};\n`
        : kind === "dynamic"
          ? `void import(${name});\n`
          : `import ${name};\n`;
    },
    async stage() {
      await gitRun("init", "-q", "--template=");
      await gitRun("add", "--", "packages", configName);
    },
    known(modules: readonly unknown[] = [], cycles: readonly unknown[] = []) {
      write(MODULE_VIOLATIONS_FILE, JSON.stringify(modules));
      write(FEATURE_CYCLES_FILE, JSON.stringify(cycles));
    },
    useBiomeConfig() {
      const config = JSON.parse(readFileSync(join(repoRoot, "biome.json"), "utf8"));
      config.vcs.enabled = false; // This fixture has no VCS ignore rules.
      write("biome.json", JSON.stringify(config));
      // Biome refuses a configuration whose `extends` names a missing file.
      const lengths = "packages/dispatch/biome-lengths.json";
      write(lengths, readFileSync(join(repoRoot, lengths), "utf8"));
    },
    rules: () => readModuleRules(root),
    async capture(): Promise<CruiseResult> {
      const result = await cruise(cruiseArguments(await cruiseRoots(root)));
      if (result.code !== 0) throw new Error(result.stderr);
      return JSON.parse(result.stdout);
    },
    async gate(flags: CheckModulesFlags = {}, captured?: CruiseResult) {
      const lines: string[] = [];
      const calls: string[][] = [];
      const status = await checkModules(root, flags, {
        print: (line) => lines.push(line),
        cruise: (_root, args) => {
          calls.push(args);
          return captured
            ? Promise.resolve({ code: 0, stdout: JSON.stringify(captured), stderr: "" })
            : cruise(args);
        },
        format: async (_root, paths) => {
          const result = await run([process.execPath, BIOME, "format", "--write", ...paths]);
          if (result.code !== 0) throw new Error(result.stderr);
        },
      });
      return { status, lines, calls, text: lines.join("\n") };
    },
  };
}
