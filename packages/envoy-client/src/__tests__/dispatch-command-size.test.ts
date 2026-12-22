import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import path from "node:path";

// Where the command dispatcher lives, and where its handlers live: the entry validates the call,
// builds one context and calls the handler its table names, and every command's body is a module
// under `dispatch-commands/`. The `dispatch` command's own entry, which parses the command line
// and runs each command through the dispatcher, is `dispatch-cli.ts`. This file holds the bound
// on all three.
const SOURCE = path.join(import.meta.dir, "..");
const ENTRY = path.join(SOURCE, "dispatch-execute.ts");
const HANDLERS = path.join(SOURCE, "dispatch-commands");
const CLI = path.join(SOURCE, "dispatch-cli.ts");

/**
 * How long `executeDispatchTool` is: 23 lines. The test below asserts the bound rather than this
 * number, because a handler moved into or out of the entry is a change to review, not a test to
 * re-record; the number says what the entry costs today.
 */
const ENTRY_LINES_BASE = 23;

/**
 * How long `dispatch-execute.ts` is, counted as its text's lines rather than as its newline
 * count, so a file with a final newline counts the empty line after it: 60 lines. It is the entry
 * and the re-exports its callers import, so it is held to the bound every module of the split is
 * held to, for the same reason.
 */
const FILE_LINES_BASE = 60;

/** What the acceptance asks of the split: a small entry, and no module of it longer than this. */
const ENTRY_BOUND = 100;
const MODULE_BOUND = 1000;

/** The lines of `declaration`'s body in `source`, counted from its first line to its closing brace. */
function declarationLines(source: string, declaration: string): number {
  const lines = source.split("\n");
  const start = lines.findIndex((line) => line.startsWith(declaration));
  if (start === -1) throw new Error(`${declaration} is not declared at the head of a line`);
  const end = lines.findIndex((line, index) => index > start && line === "}");
  if (end === -1) throw new Error(`${declaration} has no closing brace at the head of a line`);
  return end - start + 1;
}

/** Every `.ts` file under `root`, at any depth; an empty list where `root` does not exist. */
function sourceFiles(root: string): string[] {
  let entries: string[];
  try {
    entries = readdirSync(root);
  } catch {
    return [];
  }
  return entries.flatMap((entry) => {
    const full = path.join(root, entry);
    if (statSync(full).isDirectory()) return sourceFiles(full);
    return full.endsWith(".ts") ? [full] : [];
  });
}

describe("the size of the command dispatcher", () => {
  test("executeDispatchTool is an entry no longer than the bound", () => {
    const lines = declarationLines(
      readFileSync(ENTRY, "utf8"),
      "export async function executeDispatchTool("
    );
    expect(
      lines,
      `executeDispatchTool is ${lines} lines; it was ${ENTRY_LINES_BASE} when the split landed`
    ).toBeLessThanOrEqual(ENTRY_BOUND);
  });

  test("dispatch-execute.ts is no longer than the bound", () => {
    const lines = readFileSync(ENTRY, "utf8").split("\n").length;
    expect(
      lines,
      `dispatch-execute.ts is ${lines} lines; it was ${FILE_LINES_BASE} when the split landed`
    ).toBeLessThanOrEqual(MODULE_BOUND);
  });

  // A module that crosses the bound splits along a seam of its own, as `documents.ts` does at
  // `upload-checks.ts` and `issues.ts` at `result-commands.ts`.
  test("no handler module is longer than the bound", () => {
    const tooLong = sourceFiles(HANDLERS)
      .map((file) => ({
        file: path.relative(SOURCE, file),
        lines: readFileSync(file, "utf8").split("\n").length,
      }))
      .filter(({ lines }) => lines > MODULE_BOUND);
    expect(tooLong).toEqual([]);
  });

  // A command's body lives under `dispatch-commands/` and a piece of the command's own plumbing in
  // a module beside it, as the fetch that warns of a personal token's expiry lives in
  // `dispatch-token-expiry-warning.ts`, so the entry stays under the bound its modules keep.
  test("dispatch-cli.ts is no longer than the bound", () => {
    const lines = readFileSync(CLI, "utf8").split("\n").length;
    expect(lines, `dispatch-cli.ts is ${lines} lines`).toBeLessThanOrEqual(MODULE_BOUND);
  });
});
