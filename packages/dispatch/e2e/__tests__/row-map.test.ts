/** This test generates the row map itself on each run. It reads no map from a file.
 *
 *  `e2e/tools/row-map.ts` generates the map, and the test reads the map from the tool's output.
 *  Git does not keep `e2e/row-map.md`. A map that drifts from the suite is worse than none: it
 *  reads as a current account of what moved and what did not, so a row added, moved or tagged
 *  since would be covered by a sentence nobody wrote about it. A map generated on each run does
 *  not drift.
 *
 *  The test fails on each refusal of the tool. Among the refusals are:
 *
 *  - A note for a row that does not exist.
 *  - A recording that no row owns.
 *  - A missing, empty, repeated or disagreeing `@stack` declaration.
 *  - Real-stack rows in a file that does not declare `@stack real`.
 *  - An `@stack real` declaration for a file that the listed projects should run but do not.
 *
 *  Two rows check what the declaration reader reads and what faults it reports.
 */

import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import { movedRowNotes, unchangedByTheMove } from "../stub/moved-row-notes";
import { stackDeclarations } from "../stub/stack-declaration";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { retained } from "./playwright-listing";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** The generation of the map. It starts once, when this file loads, and each row that reads the
 *  map awaits it. `bunfig.toml` runs the rows in random order, so no row depends on another. */
const generation = retained(
  runBounded({
    argv: ["bun", "e2e/tools/row-map.ts"],
    bound: "generation",
    cwd: dispatchPackage,
    // The generation lists the config in a subprocess of its own, and a listing runs no
    // `globalSetup`, so it starts no stack and nothing of this shell's environment reaches it.
    env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
    from: import.meta.url,
    // The two listings are bounded children of the generation, so their cost lines are in its
    // stderr. This brings them up to the reader rather than losing them with the rest of it.
    relaysLines: true,
  })
);

/** Each refusal of the tool stops it with a non-zero code and its reason on stderr, so this row
 *  fails on each refusal and shows the reason. */
test(
  "a fresh generation of the row map refuses nothing",
  async () => {
    const { code, named, stderr } = await generation;
    expect(code, `the generation ${named} exited ${code}:\n${stderr}`).toBe(0);
  },
  rowLimit("generation")
);

test(
  "the row map includes the separately scheduled large-document cost file",
  async () => {
    const { code, named, stderr, stdout } = await generation;
    expect(code, `the generation ${named} exited ${code}:\n${stderr}`).toBe(0);
    expect(stdout).toContain("| `e2e/large-document-cost.e2e.ts` |");
  },
  rowLimit("generation")
);

/** A row the map says is unchanged is a row no reviewer looks at, so a row whose assertions
 *  did move must carry its own note and not that sentence. The generation writes one or the
 *  other. This row holds the map that the generation prints to that rule, which is the half a
 *  reader of k2 depends on. */
test(
  "a row with a note carries it in the map, and is not called unchanged",
  async () => {
    const { code, named, stderr, stdout } = await generation;
    expect(code, `the generation ${named} exited ${code}:\n${stderr}`).toBe(0);
    const lines = stdout.split("\n").filter((line) => line.startsWith("| `e2e/"));
    expect(lines.length, "the map's moved table is empty").toBeGreaterThan(0);
    for (const [key, note] of Object.entries(movedRowNotes)) {
      // The first separator only: a row inside a `describe` carries more of them in its title.
      const separator = key.indexOf(" › ");
      const file = key.slice(0, separator);
      const title = key.slice(separator + " › ".length);
      const row = lines.find(
        (line) => line.startsWith(`| \`e2e/${file}\` | ${title} |`) && !line.includes(" | --- |")
      );
      expect(row, `the map holds no moved row for ${key}`).toBeDefined();
      expect(row, `${key}: the map does not carry this row's note`).toContain(note);
      expect(
        row?.includes(unchangedByTheMove),
        `${key}: the map calls this row unchanged while e2e/stub/moved-row-notes.ts says its ` +
          "assertions moved"
      ).toBe(false);
    }
  },
  rowLimit("generation")
);

function withSpecFiles(files: Record<string, string>, check: (directory: string) => void): void {
  const directory = mkdtempSync(join(tmpdir(), "row-map-"));
  try {
    for (const [file, source] of Object.entries(files)) {
      const path = join(directory, file);
      mkdirSync(dirname(path), { recursive: true });
      writeFileSync(path, source);
    }
    check(directory);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

test("the walk reads both choices, including declarations in nested directories", () => {
  withSpecFiles(
    {
      "claim.e2e.ts": "/** @stack real The server grants the claim. */\n",
      "nested/board.stub.e2e.ts": [
        "/** @stack stub",
        " *  A recording holds the board,",
        " *\t  including its empty columns.  ",
        " */",
      ].join("\n"),
      "sessions.multiprocess.e2e.ts": [
        "/** Rows for a shared session.",
        " *",
        " *  @stack real Two servers read the same session.",
        " */",
        'import "@playwright/test";',
      ].join("\n"),
      "node_modules/package/dep.e2e.ts": "// A dependency's spec, not the suite's.",
      "playwright-report/trace.e2e.ts": "// A test artifact, not the suite's.",
      "test-results/trace.e2e.ts": "// A test artifact, not the suite's.",
    },
    (directory) => {
      expect(stackDeclarations(directory)).toEqual({
        "claim.e2e.ts": { choice: "real", text: "The server grants the claim." },
        "nested/board.stub.e2e.ts": {
          choice: "stub",
          text: "A recording holds the board, including its empty columns.",
        },
        "sessions.multiprocess.e2e.ts": {
          choice: "real",
          text: "Two servers read the same session.",
        },
      });
    }
  );
});

test("the walk reports every faulty spec and the fault in file order", () => {
  withSpecFiles(
    {
      "wrong-real.stub.e2e.ts": "/** @stack real The server grants the claim. */",
      "missing-tag.e2e.ts": "/** Mentions name@stack and @stack-like but has no tag. */",
      "empty-text.stub.e2e.ts": "/** @stack stub \n * \t\n */",
      "missing-header.e2e.ts": " \n/** @stack real The server grants the claim. */",
      "empty-choice.e2e.ts": "/** @stack */",
      "unknown-choice.e2e.ts": "/** @stack fake The server grants the claim. */",
      "doubled.e2e.ts": "/** @stack real The server grants the claim.\n * @stack real Another. */",
      "empty-text.e2e.ts": "/** @stack real */",
      "wrong-stub.e2e.ts": "/** @stack stub A recording holds the board. */",
    },
    (directory) => {
      let error: unknown;
      try {
        stackDeclarations(directory);
      } catch (caught) {
        error = caught;
      }
      if (!(error instanceof Error)) throw new Error("Expected one Error from the walk.");
      const [heading, ...faults] = error.message.split("\n");
      expect(heading).toMatch(/@stack real.*@stack stub/);
      expect(faults).toEqual([
        expect.stringMatching(/doubled\.e2e\.ts:.*more than one @stack/),
        expect.stringMatching(/empty-choice\.e2e\.ts:.*choice real or stub/),
        expect.stringMatching(/empty-text\.e2e\.ts:.*no text.*server behaviour/),
        expect.stringMatching(/empty-text\.stub\.e2e\.ts:.*no text.*recording or a builder/),
        expect.stringMatching(/missing-header\.e2e\.ts:.*\/\*\*.*first byte/),
        expect.stringMatching(/missing-tag\.e2e\.ts:.*no @stack tag/),
        expect.stringMatching(/unknown-choice\.e2e\.ts:.*choice real or stub/),
        expect.stringMatching(
          /wrong-real\.stub\.e2e\.ts:.*@stack real.*projects \(stub, stub-phone, stub-layout\)/
        ),
        expect.stringMatching(/wrong-stub\.e2e\.ts:.*@stack stub.*real-stack projects/),
      ]);
    }
  );
});
