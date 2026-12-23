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

const repository = fileURLToPath(new URL("../../../../", import.meta.url));
const dispatchPackage = join(repository, "packages/dispatch");

const programs = {
  app: "web/tsconfig.app.json",
  test: "web/tsconfig.test.json",
  scripts: "web/tsconfig.scripts.json",
  e2e: "e2e/tsconfig.json",
} as const;
type Program = keyof typeof programs;
const programNames = Object.keys(programs) as Program[];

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

const gitHome = temporaryDirectory("program-membership-git");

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
