/** Job: bun test hands a row no planted input of its own, so this module reads the cases the census
 *  tests plant from their fixtures and writes planted files into a scratch tree for them.
 *
 *  A fixture is a `.txt` file under `fixtures/census/`, since no census rule reads a `.txt` file:
 *  an input planted in a test's code would be an item of the rule it plants. Its lines before its
 *  first case are a note. A case starts with a line `=== <row id> <path>`: the row it belongs to,
 *  and the path from the repository root of the file whose text the row hands the census. The
 *  case's text is the lines after that one, up to the next such line or the end of the file.
 *  `census-rules.test.ts` and `no-fixed-wait.test.ts` read their cases here; `census.test.ts`
 *  writes its scratch trees with `writeFiles`.
 */

import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

import type { CensusFile } from "../tools/census/rule";

/** One planted input: the row it belongs to, and the file the row hands the census. */
export type Case = CensusFile & { readonly row: string };

const fixtureDirectory = join(import.meta.dir, "fixtures", "census");
const caseHead = "=== ";

/** The cases of the fixture `fixtures/census/<name>`, in the order the file writes them. */
export function casesOf(name: string): Case[] {
  const cases: { row: string; path: string; lines: string[] }[] = [];
  for (const line of readFileSync(join(fixtureDirectory, name), "utf8").split("\n")) {
    if (!line.startsWith(caseHead)) {
      cases.at(-1)?.lines.push(line);
      continue;
    }
    const [row, path, ...rest] = line.slice(caseHead.length).split(" ");
    if (row === undefined || path === undefined || rest.length > 0) {
      throw new Error(`${name}: a case starts "=== <row id> <path>", not "${line}"`);
    }
    cases.push({ row, path, lines: [] });
  }
  return cases.map(({ row, path, lines }) => ({ row, path, text: lines.join("\n") }));
}

/** Writes each file of `files`, by its path from `root`, with the directories it needs. */
export function writeFiles(root: string, files: Readonly<Record<string, string>>): void {
  for (const [path, text] of Object.entries(files)) {
    const full = join(root, path);
    mkdirSync(dirname(full), { recursive: true });
    writeFileSync(full, text, "utf8");
  }
}
