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

const generation = retained(
  runBounded({
    argv: ["bun", "e2e/tools/row-map.ts"],
    bound: "generation",
    cwd: dispatchPackage,
    env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
    from: import.meta.url,
    relaysLines: true,
  })
);

test(
  "a fresh generation of the row map refuses nothing",
  async () => {
    const { code, named, stderr } = await generation;
    expect(code, `the generation ${named} exited ${code}:\n${stderr}`).toBe(0);
  },
  rowLimit("generation")
);

test(
  "a row with a note carries it in the map, and is not called unchanged",
  async () => {
    const { code, named, stderr, stdout } = await generation;
    expect(code, `the generation ${named} exited ${code}:\n${stderr}`).toBe(0);
    const lines = stdout.split("\n").filter((line) => line.startsWith("| `e2e/"));
    expect(lines.length, "the map's moved table is empty").toBeGreaterThan(0);
    for (const [key, note] of Object.entries(movedRowNotes)) {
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
