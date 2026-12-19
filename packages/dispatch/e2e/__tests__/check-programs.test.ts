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
// the test targets of the two packages' BUILD.bazel files and the package scripts they run, so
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
};

/** What the census prints of `clean`'s programs, in the order it reads them. */
const cleanPrograms = [
  "program packages/dispatch/web/tsconfig.app.json, root files: 2",
  "program packages/dispatch/e2e/tsconfig.json, root files: 1",
  "program packages/proof-editor/tsconfig.check.json, root files: 1",
];

const counts = (files: number, held: number): string =>
  `tracked TypeScript files of the two packages: ${files}, in a program: ${held}`;

/** The census over `repo`: its exit status and the lines it printed, the repository's path in
 *  them written `<repo>`. It prints nothing on stderr. */
async function census(repo: string): Promise<{ code: number; lines: string[] }> {
  const { code, stderr, stdout } = await runBounded({
    argv: [process.execPath, script, "--repo", repo],
    bound: "toolRun",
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
      lines: [...cleanPrograms, counts(4, 4)],
    });
  },
  rowLimit("toolRun")
);

test(
  "CP2: a tracked file no program holds is named and fails the census",
  async () => {
    const tree = { ...clean, "packages/dispatch/web/orphan.ts": "export const orphan = 1;\n" };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [...cleanPrograms, counts(5, 4), "in no program: packages/dispatch/web/orphan.ts"],
    });
  },
  rowLimit("toolRun")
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
        counts(4, 4),
        "in 2 programs: packages/dispatch/web/src/app.ts" +
          " (packages/dispatch/web/tsconfig.app.json, packages/dispatch/e2e/tsconfig.json)",
      ],
    });
  },
  rowLimit("toolRun")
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
        counts(6, 4),
        "in no program: packages/dispatch/web/src/view.tsx",
        "in no program: packages/proof-editor/src/editor.d.ts",
        "one base name: packages/dispatch/web/src/view.ts and packages/dispatch/web/src/view.tsx",
        "one base name: packages/proof-editor/src/editor.d.ts and packages/proof-editor/src/editor.ts",
      ],
    });
  },
  rowLimit("toolRun")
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
        counts(4, 4),
        "a program no CI target compiles: packages/dispatch/e2e/tsconfig.json",
      ],
    });
  },
  rowLimit("toolRun")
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
        counts(4, 4),
        "a project a CI target compiles that is no program: packages/dispatch/tsconfig.json" +
          " (//packages/dispatch:typecheck_solution)",
      ],
    });
  },
  rowLimit("toolRun")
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
        counts(4, 4),
        "a project the CI targets compile 2 times: packages/proof-editor/tsconfig.check.json" +
          " (//packages/proof-editor:typecheck, //packages/proof-editor:typecheck_again)",
      ],
    });
  },
  rowLimit("toolRun")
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
        counts(5, 5),
      ],
    });
  },
  rowLimit("toolRun")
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
      lines: [...cleanPrograms, counts(4, 4)],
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
        counts(4, 4),
      ],
    });
  },
  rowLimit("toolRun", "toolRun")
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
        counts(4, 3),
        "in no program: packages/dispatch/e2e/walk.ts",
      ],
    });
  },
  rowLimit("toolRun")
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
        counts(4, 4),
      ],
    });
  },
  rowLimit("toolRun")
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
        counts(7, 7),
      ],
    });
  },
  rowLimit("toolRun")
);

// The app program also lists a JSON file and a file of the repository's own `scripts`, as the
// test program lists its fixtures and the scripts program `scripts/third-party-notices.ts`; the
// parse holds both, and the census counts neither.
test(
  "CP13: JSON roots and root files outside the two packages are not counted",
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
    expect(await census(repo)).toEqual({ code: 0, lines: [...cleanPrograms, counts(4, 4)] });
  },
  rowLimit("toolRun")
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
      lines: [...cleanPrograms, counts(4, 4)],
    });
  },
  rowLimit("toolRun")
);

// The census reads a target's script from a literal alone, so one it cannot read refuses the
// census rather than leaving a step out.
test(
  "CP15: a CI target whose script is no literal is UNKNOWN and fails",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/BUILD.bazel": build(target("typecheck", "script = _TYPECHECK")),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(4, 4),
        "UNKNOWN: the Bazel targets cannot be read: packages/dispatch/BUILD.bazel:" +
          " bun_script_test's script is no literal: _TYPECHECK",
      ],
    });
  },
  rowLimit("toolRun")
);

test(
  "CP16: a package with no BUILD.bazel is UNKNOWN and fails",
  async () => {
    const tree = Object.fromEntries(
      Object.entries(clean).filter(([path]) => path !== "packages/proof-editor/BUILD.bazel")
    );
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(4, 4),
        "UNKNOWN: packages/proof-editor has no BUILD.bazel, so the census reads none of its CI targets",
        "a program no CI target compiles: packages/proof-editor/tsconfig.check.json",
      ],
    });
  },
  rowLimit("toolRun")
);

// A tsc given --noCheck writes outputs and checks nothing (packages/dispatch's
// typecheck:declarations runs one), so a target that runs one compiles no program, through `-p`
// or `-b`, whatever the case of the option.
test(
  "CP17: a CI target whose tsc is given --noCheck compiles no program and fails",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/BUILD.bazel": build(
        target(
          "typecheck_app",
          'command = ["bun", "x", "tsc", "-p", "web/tsconfig.app.json", "--noCheck"]'
        ),
        target("typecheck_e2e", 'command = ["bun", "x", "tsc", "-b", "e2e", "--nocheck"]')
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(4, 4),
        "a program no CI target compiles: packages/dispatch/web/tsconfig.app.json",
        "a program no CI target compiles: packages/dispatch/e2e/tsconfig.json",
      ],
    });
  },
  rowLimit("toolRun")
);

// packages/dispatch's typecheck targets run tsc on Bun's runtime (`bun x --bun tsc`), and a
// script may write `bunx --bun tsc`: each compiles its program as `bun x tsc` does.
test(
  "CP18: a CI target's tsc run on Bun's runtime compiles its program",
  async () => {
    const tree = {
      ...clean,
      "packages/dispatch/BUILD.bazel": build(
        target(
          "typecheck_app",
          'command = ["bun", "x", "--bun", "tsc", "-p", "web/tsconfig.app.json", "--noEmit"]'
        ),
        target("typecheck_e2e", 'command = ["bunx", "--bun", "tsc", "-p", "e2e", "--noEmit"]')
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: [...cleanPrograms, counts(4, 4)],
    });
  },
  rowLimit("toolRun")
);

// `noCheck` in a project's own options, or in a file it extends, makes tsc check nothing in that
// program, whether a `tsc -b` walk reaches it (the app's, through the dispatch typecheck script)
// or a `tsc -p` names it (the editor's, through its script).
test(
  "CP19: a program whose options set noCheck is no program CI compiles, and fails",
  async () => {
    expect(await census(committed(scratch, clean))).toEqual({
      code: 0,
      lines: [...cleanPrograms, counts(4, 4)],
    });
    const tree = {
      ...clean,
      "packages/dispatch/web/tsconfig.app.json": json({
        compilerOptions: { noCheck: true },
        include: ["src/**/*.ts", "src/**/*.tsx"],
      }),
      "packages/proof-editor/tsconfig.base.json": json({ compilerOptions: { noCheck: true } }),
      "packages/proof-editor/tsconfig.check.json": json({
        extends: "./tsconfig.base.json",
        include: ["src/**/*.ts"],
      }),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(4, 4),
        "a program no CI target compiles: packages/dispatch/web/tsconfig.app.json",
        "a program no CI target compiles: packages/proof-editor/tsconfig.check.json",
      ],
    });
  },
  rowLimit("toolRun", "toolRun")
);
