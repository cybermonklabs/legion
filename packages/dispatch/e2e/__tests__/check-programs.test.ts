import { expect, test } from "bun:test";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { parseProgram } from "../../scripts/check-programs";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed, json, type Tree } from "./committed-tree";

// `scripts/check-programs.ts`, the census, run as `check:programs` runs it, over a small
// repository each row commits: the census reads the tracked files through `git ls-files`, the
// programs through TypeScript's parse of the project files, and the projects CI compiles through
// the test targets of the checked packages' BUILD.bazel files and the package scripts they run, so
// each row writes stand-ins of those BUILD files and the few manifest, project and source files
// its claim needs, and reads the lines the census printed.

const script = fileURLToPath(new URL("../../scripts/check-programs.ts", import.meta.url));
const scratch = temporaryDirectories("check-programs");

/** A stand-in BUILD.bazel: each call of `calls`, one target each. */
function build(...calls: string[]): string {
  return `load("//bazel/bun:defs.bzl", "bun_script_test")\n\n${calls.join("\n")}`;
}

/** A `bun_script_test` target named `name`, with `attributes`, each a Starlark `key = value`. */
function target(name: string, ...attributes: string[]): string {
  const lines = [`name = ${JSON.stringify(name)}`, ...attributes, 'data = glob(["**"])'];
  return `bun_script_test(\n${lines.map((line) => `    ${line},\n`).join("")})\n`;
}

/** The one target of each package's stand-in BUILD.bazel in `clean`: `bun run typecheck`. */
const typecheckBuild = build(target("typecheck"));

/** A tree whose every tracked TypeScript file is a root of one program CI compiles: a solution
 *  with two references, one of them to a directory, which the package's typecheck target builds
 *  with `tsc -b`, and the editor's check program named by its `typecheck` script, which the
 *  editor's typecheck target runs. */
const clean: Tree = {
  "packages/dispatch/BUILD.bazel": typecheckBuild,
  "packages/dispatch/package.json": json({
    scripts: {
      typecheck: "bun ../contracts/scripts/gen-api.ts && bunx tsc -b --clean && bunx tsc -b",
    },
  }),
  "packages/dispatch/tsconfig.json": json({
    files: [],
    references: [{ path: "./web/tsconfig.app.json" }, { path: "./e2e" }],
  }),
  "packages/dispatch/web/tsconfig.app.json": json({ include: ["src/**/*.ts", "src/**/*.tsx"] }),
  "packages/dispatch/e2e/tsconfig.json": json({ include: ["**/*.ts"] }),
  "packages/dispatch/web/src/app.ts": "export const app = 1;\n",
  "packages/dispatch/web/src/view.tsx": "export const view = 1;\n",
  "packages/dispatch/e2e/walk.ts": "export const walk = 1;\n",
  "packages/proof-editor/BUILD.bazel": typecheckBuild,
  "packages/proof-editor/package.json": json({
    scripts: {
      typecheck: "bun ../contracts/scripts/gen-api.ts && bunx tsc --noEmit -p tsconfig.check.json",
    },
  }),
  "packages/proof-editor/tsconfig.check.json": json({ include: ["src/**/*.ts"] }),
  "packages/proof-editor/src/editor.ts": "export const editor = 1;\n",
  "packages/design/BUILD.bazel": build(
    target("typecheck"),
    target(
      "consumer_typecheck",
      'directory = "packages/design/consumer"',
      'script = "typecheck"'
    )
  ),
  "packages/design/package.json": json({ scripts: { typecheck: "tsc --noEmit -p ." } }),
  "packages/design/tsconfig.json": json({
    include: ["src/**/*", "tests/**/*"],
    exclude: ["consumer/**"],
  }),
  "packages/design/src/control.ts": "export const control = 1;\n",
  "packages/design/tests/control.test.ts": "export const checked = 1;\n",
  "packages/design/consumer/package.json": json({ scripts: { typecheck: "tsc --noEmit -p ." } }),
  "packages/design/consumer/tsconfig.json": json({ include: ["src/**/*", "*.ts", "*.tsx"] }),
  "packages/design/consumer/src/main.tsx": "export const consumer = 1;\n",
  "packages/design/consumer/driver.ts": "export const driver = 1;\n",
};

const designPrograms = [
  "program packages/design/tsconfig.json, root files: 2",
  "program packages/design/consumer/tsconfig.json, root files: 2",
];

/** What the census prints of `clean`'s programs, in the order it reads them. */
const cleanPrograms = [
  "program packages/dispatch/web/tsconfig.app.json, root files: 2",
  "program packages/dispatch/e2e/tsconfig.json, root files: 1",
  "program packages/proof-editor/tsconfig.check.json, root files: 1",
  ...designPrograms,
];

const counts = (files: number, held: number): string =>
  `tracked TypeScript files of the checked packages: ${files}, in a program: ${held}`;

/** The census over `repo`: its exit status and the lines it printed, the repository's path in
 *  them written `<repo>`. It prints nothing on stderr. */
async function census(repo: string): Promise<{ code: number; lines: string[] }> {
  const { code, stderr, stdout } = await runBounded({
    argv: [process.execPath, script, "--repo", repo],
    bound: "short",
    cwd: repo,
    from: import.meta.url,
  });
  expect(stderr).toBe("");
  return { code, lines: stdout.replaceAll(repo, "<repo>").trimEnd().split("\n") };
}

test(
  "CP1: a tree whose every tracked TypeScript file is a root of exactly one program passes and prints each program's count",
  async () => {
    expect(await census(committed(scratch, clean))).toEqual({
      code: 0,
      lines: [...cleanPrograms, counts(8, 8)],
    });
  },
  rowLimit("short")
);

test(
  "CP2: a tracked file no program holds is named and fails the census",
  async () => {
    const tree = { ...clean, "packages/dispatch/web/orphan.ts": "export const orphan = 1;\n" };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [...cleanPrograms, counts(9, 8), "in no program: packages/dispatch/web/orphan.ts"],
    });
  },
  rowLimit("short")
);

test(
  "CP3: a tracked file two programs hold is named with both programs and fails",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/e2e/tsconfig.json": json({ include: ["**/*.ts", "../web/src/app.ts"] }),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "program packages/dispatch/web/tsconfig.app.json, root files: 2",
        "program packages/dispatch/e2e/tsconfig.json, root files: 2",
        "program packages/proof-editor/tsconfig.check.json, root files: 1",
        ...designPrograms,
        counts(8, 8),
        "in 2 programs: packages/dispatch/web/src/app.ts" +
          " (packages/dispatch/web/tsconfig.app.json, packages/dispatch/e2e/tsconfig.json)",
      ],
    });
  },
  rowLimit("short")
);

// The parse keeps the `.ts` of two files whose names differ only in their extension and drops the
// other, so the `.tsx` and the `.d.ts` are each in no program as well as one half of a pair.
test(
  "CP4: two tracked files whose names differ only in their extension are named as a pair and fail",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/web/src/view.ts": "export const view = 2;\n",
      "packages/proof-editor/src/editor.d.ts": "export declare const editor: number;\n",
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(10, 8),
        "in no program: packages/dispatch/web/src/view.tsx",
        "in no program: packages/proof-editor/src/editor.d.ts",
        "one base name: packages/dispatch/web/src/view.ts and packages/dispatch/web/src/view.tsx",
        "one base name: packages/proof-editor/src/editor.d.ts and packages/proof-editor/src/editor.ts",
      ],
    });
  },
  rowLimit("short")
);

// The package's typecheck target names its own `tsc -b` and builds only the app's program.
test(
  "CP5: a program no CI target compiles fails",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/BUILD.bazel": build(
        target("typecheck", 'command = ["bun", "x", "tsc", "-b", "web/tsconfig.app.json"]')
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(8, 8),
        "a program no CI target compiles: packages/dispatch/e2e/tsconfig.json",
      ],
    });
  },
  rowLimit("short")
);

// A second target compiles the solution as a project of its own (`-p .`), which is no program once
// it has references.
test(
  "CP6: a project a CI target compiles that is no program fails",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/BUILD.bazel": build(
        target("typecheck"),
        target("typecheck_solution", 'command = ["bun", "x", "tsc", "--noEmit", "-p", "."]')
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(8, 8),
        "a project a CI target compiles that is no program: packages/dispatch/tsconfig.json" +
          " (//packages/dispatch:typecheck_solution)",
      ],
    });
  },
  rowLimit("short")
);

test(
  "CP7: a program two CI targets compile fails",
  async () => {
    const tree = {
      ...clean,
      "packages/proof-editor/BUILD.bazel": build(
        target("typecheck"),
        target("typecheck_again", 'script = "typecheck"')
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(8, 8),
        "a project the CI targets compile 2 times: packages/proof-editor/tsconfig.check.json" +
          " (//packages/proof-editor:typecheck, //packages/proof-editor:typecheck_again)",
      ],
    });
  },
  rowLimit("short")
);

// The typecheck target's `tsc -b` builds the solution, so a reference added to it is compiled too.
test(
  "CP8: a reference added to the solution is read as a program",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/tsconfig.json": json({
        files: [],
        references: [
          { path: "./web/tsconfig.app.json" },
          { path: "./e2e" },
          { path: "./web/tsconfig.test.json" },
        ],
      }),
      "packages/dispatch/web/tsconfig.app.json": json({
        include: ["src/**/*.ts", "src/**/*.tsx"],
        exclude: ["src/**/*.test.ts"],
      }),
      "packages/dispatch/web/tsconfig.test.json": json({ include: ["src/**/*.test.ts"] }),
      "packages/dispatch/web/src/app.test.ts": "export const appTest = 1;\n",
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: [
        "program packages/dispatch/web/tsconfig.app.json, root files: 2",
        "program packages/dispatch/e2e/tsconfig.json, root files: 1",
        "program packages/dispatch/web/tsconfig.test.json, root files: 1",
        "program packages/proof-editor/tsconfig.check.json, root files: 1",
        ...designPrograms,
        counts(9, 9),
      ],
    });
  },
  rowLimit("short")
);

// Both trees hold the editor's `tsconfig.json` beside its `tsconfig.check.json`, so a census that
// read one of them whatever the script names prints the wrong one in one of the two runs. The
// editor's typecheck target runs the same script, so CI compiles the project it names.
test(
  "CP9: the proof editor's program is the project its typecheck script names",
  async () => {
    const editorConfig = json({ include: ["src/**/*.ts"] });
    const named = {
      ...clean,
      "packages/proof-editor/tsconfig.json": editorConfig,
      "packages/proof-editor/package.json": json({
        scripts: { typecheck: "bunx tsc --noEmit --project tsconfig.check.json" },
      }),
    };
    expect(await census(committed(scratch, named))).toEqual({
      code: 0,
      lines: [...cleanPrograms, counts(8, 8)],
    });
    const unnamed = {
      ...named,
      "packages/proof-editor/package.json": json({ scripts: { typecheck: "bunx tsc --noEmit" } }),
    };
    expect(await census(committed(scratch, unnamed))).toEqual({
      code: 0,
      lines: [
        "program packages/dispatch/web/tsconfig.app.json, root files: 2",
        "program packages/dispatch/e2e/tsconfig.json, root files: 1",
        "program packages/proof-editor/tsconfig.json, root files: 1",
        ...designPrograms,
        counts(8, 8),
      ],
    });
  },
  rowLimit("short", "short")
);

test(
  "CP10: a program with no root file is UNKNOWN and fails",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/e2e/tsconfig.json": json({ include: ["**/*.tsx"] }),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "program packages/dispatch/web/tsconfig.app.json, root files: 2",
        "program packages/dispatch/e2e/tsconfig.json, root files: 0",
        "UNKNOWN: error TS18003: No inputs were found in config file" +
          " '<repo>/packages/dispatch/e2e/tsconfig.json'." +
          ` Specified 'include' paths were '["**/*.tsx"]' and 'exclude' paths were '[]'.`,
        "UNKNOWN: packages/dispatch/e2e/tsconfig.json has 0 root files",
        "program packages/proof-editor/tsconfig.check.json, root files: 1",
        ...designPrograms,
        counts(8, 7),
        "in no program: packages/dispatch/e2e/walk.ts",
      ],
    });
  },
  rowLimit("short")
);

// One `tsconfig.json` that includes every file, which the typecheck target's `tsc -b` builds.
test(
  "CP11: a package tsconfig with no references is read as one program",
  async () => {
    const tree = {
      ...Object.fromEntries(
        Object.entries(clean).filter(
          ([path]) =>
            !path.startsWith("packages/dispatch/") ||
            !path.endsWith(".json") ||
            path === "packages/dispatch/package.json"
        )
      ),
      "packages/dispatch/tsconfig.json": json({
        include: ["web/src/**/*.ts", "web/src/**/*.tsx", "e2e/**/*.ts"],
      }),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: [
        "program packages/dispatch/tsconfig.json, root files: 3",
        "program packages/proof-editor/tsconfig.check.json, root files: 1",
        ...designPrograms,
        counts(8, 8),
      ],
    });
  },
  rowLimit("short")
);

// `tsc --showConfig` leaves `web/scripts/today.ts` out of the `files` it prints for these
// includes; TypeScript's parse, which the census reads, holds all three.
test(
  "CP12: a root file matched by an include pattern that starts with ../ is counted",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/tsconfig.json": json({
        files: [],
        references: [
          { path: "./web/tsconfig.app.json" },
          { path: "./e2e" },
          { path: "./web/tsconfig.scripts.json" },
        ],
      }),
      "packages/dispatch/web/tsconfig.scripts.json": json({
        include: ["scripts/**/*.ts", "vite.config.ts", "../scripts/**/*.ts"],
      }),
      "packages/dispatch/web/scripts/today.ts": "export const today = 1;\n",
      "packages/dispatch/web/vite.config.ts": "export default {};\n",
      "packages/dispatch/scripts/search.ts": "export const search = 1;\n",
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: [
        "program packages/dispatch/web/tsconfig.app.json, root files: 2",
        "program packages/dispatch/e2e/tsconfig.json, root files: 1",
        "program packages/dispatch/web/tsconfig.scripts.json, root files: 3",
        "program packages/proof-editor/tsconfig.check.json, root files: 1",
        ...designPrograms,
        counts(11, 11),
      ],
    });
  },
  rowLimit("short")
);

// The app program also lists a JSON file and a file of the repository's own `scripts`, as the
// test program lists its fixtures and the scripts program `scripts/third-party-notices.ts`; the
// parse holds both, and the census counts neither.
test(
  "CP13: JSON roots and root files outside the checked packages are not counted",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/web/tsconfig.app.json": json({
        compilerOptions: { module: "esnext", moduleResolution: "bundler", resolveJsonModule: true },
        files: ["../../../scripts/notices.ts"],
        include: ["src/**/*.ts", "src/**/*.tsx", "src/**/*.json"],
      }),
      "packages/dispatch/web/src/data.json": json({ data: 1 }),
      "scripts/notices.ts": "export const notices = 1;\n",
    };
    const repo = committed(scratch, tree);
    expect(parseProgram(join(repo, "packages/dispatch/web/tsconfig.app.json")).roots).toEqual(
      expect.arrayContaining([
        join(repo, "packages/dispatch/web/src/data.json"),
        join(repo, "scripts/notices.ts"),
      ])
    );
    expect(await census(repo)).toEqual({ code: 0, lines: [...cleanPrograms, counts(8, 8)] });
  },
  rowLimit("short")
);

// The typecheck target names e2e's program by its directory.
test(
  "CP14: a directory a CI target's tsc names stands for its tsconfig.json",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/BUILD.bazel": build(
        target("typecheck", 'command = ["bun", "x", "tsc", "-b", "web/tsconfig.app.json", "e2e"]')
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: [...cleanPrograms, counts(8, 8)],
    });
  },
  rowLimit("short")
);

test(
  "CP15: the design package and consumer each own their tracked files exactly once",
  async () => {
    const tree = {
      ...clean,
      "packages/design/src/extra.tsx": "export const extra = 1;\n",
      "packages/design/consumer/families.test.tsx": "export const family = 1;\n",
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: [
        ...cleanPrograms.slice(0, -2),
        "program packages/design/tsconfig.json, root files: 3",
        "program packages/design/consumer/tsconfig.json, root files: 3",
        counts(10, 10),
      ],
    });
  },
  rowLimit("short")
);

test(
  "CP16: a design file outside both programs fails",
  async () => {
    const tree = { ...clean, "packages/design/orphan.ts": "export const orphan = 1;\n" };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [...cleanPrograms, counts(9, 8), "in no program: packages/design/orphan.ts"],
    });
  },
  rowLimit("short")
);

test(
  "CP17: a consumer file also owned by design fails",
  async () => {
    const tree = {
      ...clean,
      "packages/design/tsconfig.json": json({
        include: ["src/**/*", "tests/**/*", "consumer/src/main.tsx"],
        exclude: [],
      }),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms.slice(0, -2),
        "program packages/design/tsconfig.json, root files: 3",
        "program packages/design/consumer/tsconfig.json, root files: 2",
        counts(8, 8),
        "in 2 programs: packages/design/consumer/src/main.tsx" +
          " (packages/design/tsconfig.json, packages/design/consumer/tsconfig.json)",
      ],
    });
  },
  rowLimit("short")
);

// The census reads a target's script from a literal alone, so one it cannot read refuses the
// census rather than leaving a step out.
test(
  "CP18: a CI target whose script is no literal is UNKNOWN and fails",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/BUILD.bazel": build(target("typecheck", "script = _TYPECHECK")),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(8, 8),
        "UNKNOWN: the Bazel targets cannot be read: packages/dispatch/BUILD.bazel:" +
          " bun_script_test's script is no literal: _TYPECHECK",
      ],
    });
  },
  rowLimit("short")
);

test(
  "CP19: a package with no BUILD.bazel is UNKNOWN and fails",
  async () => {
    const tree = Object.fromEntries(
      Object.entries(clean).filter(([path]) => path !== "packages/proof-editor/BUILD.bazel")
    );
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(8, 8),
        "UNKNOWN: packages/proof-editor has no BUILD.bazel, so the census reads none of its CI targets",
        "a program no CI target compiles: packages/proof-editor/tsconfig.check.json",
      ],
    });
  },
  rowLimit("short")
);
