import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import path from "node:path";

const SOURCE = path.join(import.meta.dir, "..");
const ENTRY = path.join(SOURCE, "dispatch-execute.ts");
const HANDLERS = path.join(SOURCE, "dispatch-commands");

const ENTRY_LINES_BASE = 23;

const FILE_LINES_BASE = 60;

const ENTRY_BOUND = 100;
const MODULE_BOUND = 1000;

function declarationLines(source: string, declaration: string): number {
  const lines = source.split("\n");
  const start = lines.findIndex((line) => line.startsWith(declaration));
  if (start === -1) throw new Error(`${declaration} is not declared at the head of a line`);
  const end = lines.findIndex((line, index) => index > start && line === "}");
  if (end === -1) throw new Error(`${declaration} has no closing brace at the head of a line`);
  return end - start + 1;
}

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

  test("no handler module is longer than the bound", () => {
    const tooLong = sourceFiles(HANDLERS)
      .map((file) => ({
        file: path.relative(SOURCE, file),
        lines: readFileSync(file, "utf8").split("\n").length,
      }))
      .filter(({ lines }) => lines > MODULE_BOUND);
    expect(tooLong).toEqual([]);
  });
});
