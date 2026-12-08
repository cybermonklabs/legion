import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

import { parseProgram } from "../../scripts/check-programs";
import { rowLimit, runBounded } from "./bounded-subprocess";

// The naming rule over every member: the package type-checks as four composite programs joined
// by references, and each tracked TypeScript file is a root of the one program its name and place
// name. The rule is written here (`namedPrograms`), apart from the include and exclude patterns
// that carry it, so a pattern that misses a name or a place the naming rule names fails here. The
// root sets are TypeScript's own parse of each project file, as the census reads them
// (`parseProgram` of `scripts/check-programs.ts`).

const repository = fileURLToPath(new URL("../../../../", import.meta.url));
const dispatchPackage = join(repository, "packages/dispatch");

/** The four programs, each by the project file under `packages/dispatch` that holds it. */
const programs = {
  app: "web/tsconfig.app.json",
  test: "web/tsconfig.test.json",
  scripts: "web/tsconfig.scripts.json",
  e2e: "e2e/tsconfig.json",
} as const;
type Program = keyof typeof programs;
const programNames = Object.keys(programs) as Program[];

/** The programs the naming rule puts `file` in, a path under `packages/dispatch`, by its name
 *  and its place: every `.ts` and `.tsx` file under `e2e/` is the e2e program's; `web/scripts/**`,
 *  `web/vite.config.ts`, the package's own `scripts/**` and each file under `web/src` whose name
 *  holds `-in-build` are the scripts program's; each file under `web/src` whose name holds
 *  `.test.`, `.spec.`, `.e2e.`, `fixture` or `.coverage.`, or that is under a `__tests__`
 *  directory of `web/src`, is the test program's; and every other file of `web/src` is the app's.
 *  A file the rule puts in two programs answers both, and a file it puts nowhere answers none. */
function namedPrograms(file: string): Program[] {
  if (file.startsWith("e2e/")) return ["e2e"];
  if (
    file.startsWith("web/scripts/") ||
    file === "web/vite.config.ts" ||
    file.startsWith("scripts/")
  ) {
    return ["scripts"];
  }
  if (!file.startsWith("web/src/")) return [];
  const name = file.slice(file.lastIndexOf("/") + 1);
  const named: Program[] = [];
  if (
    [".test.", ".spec.", ".e2e.", "fixture", ".coverage."].some((part) => name.includes(part)) ||
    file.split("/").slice(2, -1).includes("__tests__")
  ) {
    named.push("test");
  }
  if (name.includes("-in-build")) named.push("scripts");
  return named.length === 0 ? ["app"] : named;
}

/** The home git runs under: a directory of this file's own, so neither the host's configuration
 *  nor its global ignore file decides what git lists or ignores. */
const gitHome = temporaryDirectory("program-membership-git");

/** A git command run from the repository's root, with none of this process's `GIT_*` variables
 *  and none of the host's configuration: what it read and its exit. */
async function git(...args: string[]): Promise<{ code: number; stdout: string; stderr: string }> {
  const { code, stdout, stderr } = await runBounded({
    argv: ["git", ...args],
    bound: "short",
    cwd: repository,
    env: { PATH: process.env.PATH ?? "", ...versionControlEnvironment(gitHome) },
    from: import.meta.url,
  });
  return { code, stdout, stderr };
}

test(
  "PM1: every tracked TypeScript file of packages/dispatch is a root of the program its name and place name",
  async () => {
    const parsed = programNames.map((program) => ({
      program,
      ...parseProgram(join(dispatchPackage, programs[program])),
    }));
    expect(parsed.flatMap(({ refusals }) => refusals)).toEqual([]);
    const holders = new Map<string, Program[]>();
    for (const { program, roots } of parsed) {
      for (const root of roots) {
        const file = relative(dispatchPackage, root);
        holders.set(file, [...(holders.get(file) ?? []), program]);
      }
    }

    const listed = await git(
      "ls-files",
      "-z",
      "--",
      "packages/dispatch/*.ts",
      "packages/dispatch/*.tsx"
    );
    expect({ code: listed.code, stderr: listed.stderr }).toEqual({ code: 0, stderr: "" });
    const tracked = listed.stdout
      .split("\0")
      .filter((file) => file !== "")
      .map((file) => relative("packages/dispatch", file));
    expect(tracked.length).toBeGreaterThan(0);

    const differing = tracked.flatMap((file) => {
      const named = namedPrograms(file);
      const held = holders.get(file) ?? [];
      return named.length === 1 && held.length === 1 && named[0] === held[0]
        ? []
        : [
            `${file}: the naming rule names ${named.join(" and ") || "no program"}, ` +
              `and it is a root of ${held.join(" and ") || "no program"}`,
          ];
    });
    expect(differing).toEqual([]);
  },
  rowLimit("short")
);

test("PM2: the solution holds no root file and references exactly the four programs", () => {
  const solution = parseProgram(join(dispatchPackage, "tsconfig.json"));
  expect({
    refusals: solution.refusals,
    rootFiles: solution.roots.length,
    references: solution.references.map((config) => relative(dispatchPackage, config)).sort(),
  }).toEqual({ refusals: [], rootFiles: 0, references: Object.values(programs).sort() });
});

test(
  "PM3: each program is composite, emits declarations only, into its own directory under .tsbuild, which git ignores",
  async () => {
    const read = programNames.map((program) => {
      const { options, refusals } = parseProgram(join(dispatchPackage, programs[program]));
      return {
        program,
        refusals,
        composite: options.composite,
        emitDeclarationOnly: options.emitDeclarationOnly,
        noEmit: options.noEmit ?? false,
        outDir: options.outDir === undefined ? undefined : relative(repository, options.outDir),
      };
    });
    expect(read).toEqual(
      programNames.map((program) => ({
        program,
        refusals: [],
        composite: true,
        emitDeclarationOnly: true,
        noEmit: false,
        outDir: `packages/dispatch/.tsbuild/${program}`,
      }))
    );

    // A declaration each program would write there: git reports each path it ignores, one per
    // line, in the order it was given.
    const declarations = read.map(({ outDir }) => `${outDir}/x.d.ts`);
    const ignored = await git("check-ignore", "--", ...declarations);
    expect({
      code: ignored.code,
      ignored: ignored.stdout.split("\n").filter((line) => line !== ""),
      stderr: ignored.stderr,
    }).toEqual({ code: 0, ignored: declarations, stderr: "" });
  },
  rowLimit("short")
);

test("PM4: the scripts program references the app; the test program the app and the scripts; the e2e program all three", () => {
  const nameOf = (config: string): string =>
    programNames.find((program) => join(dispatchPackage, programs[program]) === config) ??
    relative(dispatchPackage, config);
  const graph = Object.fromEntries(
    programNames.map((program) => [
      program,
      parseProgram(join(dispatchPackage, programs[program])).references.map(nameOf).sort(),
    ])
  );
  expect(graph).toEqual({
    app: [],
    test: ["app", "scripts"],
    scripts: ["app"],
    e2e: ["app", "scripts", "test"],
  });
});

const copies = temporaryDirectories("program-membership");

/** The package's real `tsconfig.base.json`, `tsconfig.json` and four programs, copied into a
 *  repository laid out as this one is, with an empty module at each path of `planted` under its
 *  `packages/dispatch`; answers, for each planted path, the programs whose parse holds it as a
 *  root. Each plant is first held to the naming rule: `planted` says the program `namedPrograms`
 *  names. The copy holds the repository's `scripts/third-party-notices.ts` too, which the scripts
 *  program names by its path from `web/`, three directories up. */
function plantedHolders(planted: Readonly<Record<string, Program[]>>): Record<string, Program[]> {
  const files = Object.keys(planted);
  expect(files.map(namedPrograms)).toEqual(Object.values(planted));
  const configs = ["tsconfig.base.json", "tsconfig.json", ...Object.values(programs)];
  expect(configs.filter((config) => !existsSync(join(dispatchPackage, config)))).toEqual([]);
  const root = copies();
  const copy = join(root, "packages/dispatch");
  const write = (path: string): void => {
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, "export {};\n");
  };
  for (const config of configs) {
    mkdirSync(dirname(join(copy, config)), { recursive: true });
    copyFileSync(join(dispatchPackage, config), join(copy, config));
  }
  write(join(root, "scripts/third-party-notices.ts"));
  for (const file of files) write(join(copy, file));
  const roots = programNames.map((program) => ({
    program,
    roots: new Set(parseProgram(join(copy, programs[program])).roots),
  }));
  return Object.fromEntries(
    files.map((file) => [
      file,
      roots.filter((read) => read.roots.has(join(copy, file))).map(({ program }) => program),
    ])
  );
}

// A place that holds tracked files of one extension alone, as `web/scripts` and `scripts` hold
// `.ts` files, can hold the other tomorrow, and an include of one extension leaves it out. The two
// files of each place have stems of their own, since the parse drops a `.tsx` beside a `.ts` of
// its stem.
test("PM5: a planted .ts and .tsx file in web/scripts and in the package's scripts is a root of the scripts program alone", () => {
  const planted: Record<string, Program[]> = {
    "web/scripts/zz-plant.ts": ["scripts"],
    "web/scripts/zz-plant-x.tsx": ["scripts"],
    "scripts/zz-plant.ts": ["scripts"],
    "scripts/zz-plant-x.tsx": ["scripts"],
    "e2e/zz-plant.ts": ["e2e"],
    "e2e/zz-plant-x.tsx": ["e2e"],
    "web/src/features/zz/zz-plant.ts": ["app"],
    "web/src/features/zz/zz-plant-x.tsx": ["app"],
    "web/src/features/zz/__tests__/zz-plant.ts": ["test"],
    "web/src/features/zz/__tests__/zz-plant-x.tsx": ["test"],
  };
  expect(plantedHolders(planted)).toEqual(planted);
});

// An exclude pattern also matches a directory's name and then leaves out every file under it,
// while an include pattern with a wildcard last part matches files alone, so a name pattern that
// matched a directory would leave the production files under it in no program.
test("PM6: a production-named file under a fixtures directory, or under a directory whose name holds .test., is a root of the app program alone", () => {
  const planted: Record<string, Program[]> = {
    "web/src/features/dashboard/fixtures/format.ts": ["app"],
    "web/src/features/zz/widget.test.assets/format.ts": ["app"],
    "web/src/features/zz/zzdir.test.x/format.ts": ["app"],
    "web/src/features/zz/zz.fixture.ts": ["test"],
    "web/src/features/zz/a.test.ts": ["test"],
    "web/src/features/zz/a.test.helpers.ts": ["test"],
    "web/src/features/zz/b.spec.tsx": ["test"],
    "web/src/features/zz/c.e2e.ts": ["test"],
    "web/src/features/zz/d.coverage.tsx": ["test"],
    "web/src/features/zz/zz-in-build-x.ts": ["scripts"],
  };
  expect(plantedHolders(planted)).toEqual(planted);
});

test(
  "PM7: design and consumer roots are disjoint and complete",
  async () => {
    const projects = ["packages/design/tsconfig.json", "packages/design/consumer/tsconfig.json"];
    const parsed = projects.map((project) => parseProgram(join(repository, project)));
    expect(parsed.flatMap(({ refusals }) => refusals)).toEqual([]);
    const roots = parsed.map((program) => new Set(program.roots));
    expect([...roots[0]].filter((file) => roots[1].has(file))).toEqual([]);
    const tracked = await git("ls-files", "--", "packages/design");
    expect({ code: tracked.code, stderr: tracked.stderr }).toEqual({ code: 0, stderr: "" });
    const files = tracked.stdout.split("\n").filter((file) => /\.tsx?$/.test(file));
    const ownership = files.map((file) => ({
      file,
      owners: roots.flatMap((set, index) =>
        set.has(join(repository, file)) ? [projects[index]] : []
      ),
    }));
    expect(ownership).toEqual(
      files.map((file) => ({
        file,
        owners: [file.startsWith("packages/design/consumer/") ? projects[1] : projects[0]],
      }))
    );
    // These entry points keep completeness meaningful before the census has any moved source.
    expect(roots[0].has(join(repository, "packages/design/tests/config.test.ts"))).toBe(true);
    expect(roots[1].has(join(repository, "packages/design/consumer/families.test.tsx"))).toBe(true);
    expect(roots[1].has(join(repository, "packages/design/consumer/driver.ts"))).toBe(true);
  },
  rowLimit("short")
);
