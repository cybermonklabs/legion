import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { parseProgram } from "../../scripts/check-programs";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed, json, type Tree } from "./committed-tree";

// `scripts/check-programs.ts`, the census, run as `check:programs` runs it, over a small
// repository each row commits: the census reads the tracked files through `git ls-files`, the
// programs through TypeScript's parse of the project files, and the CI table through `python3`
// reading `.github/ci-gates/dispatch-ui.py` through the real gate reader, so each row writes
// that gate's metadata and the few project and source files its claim needs, and reads the output.

const script = fileURLToPath(new URL("../../scripts/check-programs.ts", import.meta.url));
const scratch = temporaryDirectories("check-programs");

/** A stand-in of dispatch-ui's gate: PROGRAMS has the real one's (filter, project, why) shape. */
function table(entries: readonly (readonly [string, string])[]): string {
  const rows = entries.map(
    ([filter, project]) =>
      `    (${JSON.stringify(filter)}, ${JSON.stringify(project)}, "a stand-in"),\n`
  );
  return `PROGRAMS = [\n${rows.join("")}]\n`;
}

/** The CI table of `clean`, an entry of another gate among its own, which the census leaves out. */
const cleanTable = [
  ["contracts", "packages/contracts"],
  ["dispatch_ui", "packages/dispatch/web/tsconfig.app.json"],
  ["dispatch_ui", "packages/dispatch/e2e/tsconfig.json"],
  ["dispatch_ui", "packages/proof-editor/tsconfig.check.json"],
] as const;

/** A tree whose every tracked TypeScript file is a root of one program the CI table lists: a
 *  solution with two references, one of them to a directory, and the editor's check program
 *  named by its `typecheck` script. */
const clean: Tree = {
  "packages/dispatch/tsconfig.json": json({
    files: [],
    references: [{ path: "./web/tsconfig.app.json" }, { path: "./e2e" }],
  }),
  "packages/dispatch/web/tsconfig.app.json": json({ include: ["src/**/*.ts", "src/**/*.tsx"] }),
  "packages/dispatch/e2e/tsconfig.json": json({ include: ["**/*.ts"] }),
  "packages/dispatch/web/src/app.ts": "export const app = 1;\n",
  "packages/dispatch/web/src/view.tsx": "export const view = 1;\n",
  "packages/dispatch/e2e/walk.ts": "export const walk = 1;\n",
  "packages/proof-editor/package.json": json({
    scripts: {
      typecheck: "bun ../contracts/scripts/gen-api.ts && bunx tsc --noEmit -p tsconfig.check.json",
    },
  }),
  "packages/proof-editor/tsconfig.check.json": json({ include: ["src/**/*.ts"] }),
  "packages/proof-editor/src/editor.ts": "export const editor = 1;\n",
  ".github/scripts/ci_filter_sources.py": readFileSync(
    new URL("../../../../.github/scripts/ci_filter_sources.py", import.meta.url),
    "utf8"
  ),
  ".github/ci-gates/dispatch-ui.py": table(cleanTable),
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
      lines: [...cleanPrograms, counts(4, 4)],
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
      lines: [...cleanPrograms, counts(5, 4), "in no program: packages/dispatch/web/orphan.ts"],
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
        counts(4, 4),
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
        counts(6, 4),
        "in no program: packages/dispatch/web/src/view.tsx",
        "in no program: packages/proof-editor/src/editor.d.ts",
        "one base name: packages/dispatch/web/src/view.ts and packages/dispatch/web/src/view.tsx",
        "one base name: packages/proof-editor/src/editor.d.ts and packages/proof-editor/src/editor.ts",
      ],
    });
  },
  rowLimit("short")
);

test(
  "CP5: a program the CI table does not list fails",
  async () => {
    const tree = {
      ...clean,
      ".github/ci-gates/dispatch-ui.py": table(
        cleanTable.filter(([, project]) => project !== "packages/dispatch/e2e/tsconfig.json")
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(4, 4),
        "a program the CI table does not list: packages/dispatch/e2e/tsconfig.json",
      ],
    });
  },
  rowLimit("short")
);

// The directory `packages/dispatch` names the solution, which is no program once it has
// references.
test(
  "CP6: a CI table entry that is no program fails",
  async () => {
    const tree = {
      ...clean,
      ".github/ci-gates/dispatch-ui.py": table([
        ...cleanTable,
        ["dispatch_ui", "packages/dispatch"],
      ]),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(4, 4),
        "a CI table entry that is no program: packages/dispatch (packages/dispatch/tsconfig.json)",
      ],
    });
  },
  rowLimit("short")
);

test(
  "CP7: a program the CI table lists twice fails",
  async () => {
    const tree = {
      ...clean,
      ".github/ci-gates/dispatch-ui.py": table([
        ...cleanTable,
        ["dispatch_ui", "packages/dispatch/web/tsconfig.app.json"],
      ]),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        ...cleanPrograms,
        counts(4, 4),
        "a CI table entry listed 2 times: packages/dispatch/web/tsconfig.app.json",
      ],
    });
  },
  rowLimit("short")
);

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
      ".github/ci-gates/dispatch-ui.py": table([
        ...cleanTable,
        ["dispatch_ui", "packages/dispatch/web/tsconfig.test.json"],
      ]),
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
  rowLimit("short")
);

// Both trees hold the editor's `tsconfig.json` beside its `tsconfig.check.json`, so a census that
// read one of them whatever the script names prints the wrong one in one of the two runs.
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
      ".github/ci-gates/dispatch-ui.py": table([
        ...cleanTable.filter(([, project]) => !project.startsWith("packages/proof-editor/")),
        ["dispatch_ui", "packages/proof-editor"],
      ]),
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
        counts(4, 3),
        "in no program: packages/dispatch/e2e/walk.ts",
      ],
    });
  },
  rowLimit("short")
);

// One `tsconfig.json` that includes every file, and a CI table that names it.
test(
  "CP11: a package tsconfig with no references is read as one program",
  async () => {
    const tree = {
      ...Object.fromEntries(
        Object.entries(clean).filter(
          ([path]) => !path.startsWith("packages/dispatch/") || !path.endsWith(".json")
        )
      ),
      "packages/dispatch/tsconfig.json": json({
        include: ["web/src/**/*.ts", "web/src/**/*.tsx", "e2e/**/*.ts"],
      }),
      ".github/ci-gates/dispatch-ui.py": table([
        ["dispatch_ui", "packages/dispatch/tsconfig.json"],
        ["dispatch_ui", "packages/proof-editor/tsconfig.check.json"],
      ]),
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
      ".github/ci-gates/dispatch-ui.py": table([
        ...cleanTable,
        ["dispatch_ui", "packages/dispatch/web/tsconfig.scripts.json"],
      ]),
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
  rowLimit("short")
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
  rowLimit("short")
);

test(
  "CP14: a directory entry in the CI table names its tsconfig.json",
  async () => {
    const tree = {
      ...clean,
      ".github/ci-gates/dispatch-ui.py": table(
        cleanTable.map(([filter, project]) =>
          project === "packages/dispatch/e2e/tsconfig.json"
            ? [filter, "packages/dispatch/e2e"]
            : [filter, project]
        )
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: [...cleanPrograms, counts(4, 4)],
    });
  },
  rowLimit("short")
);

test(
  "CP15: invalid and side-effectful PROGRAMS metadata of another gate does not affect the census",
  async () => {
    const tree = {
      ...clean,
      ".github/ci-gates/unrelated.py":
        'from pathlib import Path\nPath("unrelated-gate-ran").write_text("ran")\nPROGRAMS = 17\n',
    };
    const repo = committed(scratch, tree);
    expect(await census(repo)).toEqual({
      code: 0,
      lines: [...cleanPrograms, counts(4, 4)],
    });
    expect(existsSync(join(repo, "unrelated-gate-ran"))).toBe(false);
  },
  rowLimit("short")
);

test(
  "CP16: invalid PROGRAMS in dispatch-ui's own gate is UNKNOWN even when another gate has valid entries",
  async () => {
    const tree = {
      ...clean,
      ".github/ci-gates/dispatch-ui.py": "PROGRAMS = []\n",
      ".github/ci-gates/unrelated.py": table(cleanTable),
    };
    const result = await census(committed(scratch, tree));
    expect(result.code).toBe(1);
    expect(result.lines.some((line) => line.startsWith("UNKNOWN:"))).toBe(true);
    expect(result.lines.join("\n")).toContain(
      "cannot read repository input .github/ci-gates/dispatch-ui.py: PROGRAMS must be a nonempty list"
    );
  },
  rowLimit("short")
);

test(
  "CP17: the census reads only PROGRAMS, not later LISTED metadata in its own gate",
  async () => {
    const tree = {
      ...clean,
      ".github/ci-gates/dispatch-ui.py": `${table(cleanTable)}LISTED = 17\n`,
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: [...cleanPrograms, counts(4, 4)],
    });
  },
  rowLimit("short")
);
