/** Job: bun test cannot say which tests of the whole tree break a rule of the test census, so
 *  these rows hand each behaviour rule of the census planted inputs and hold what it finds.
 *
 *  The rows are R-S, R-M, R-W, R-T, R-C and R-K of the plan's W3 (dispatch://INFRA-7719), one
 *  test each: `spyon-api`, `mock-only`, `stopped-write-note`, `source-text-read`, `class-string`
 *  and `source-skip`, each the `rule` of `e2e/tools/census/rules/<id>.ts`. R-T12 and R-T13 are
 *  this change's own: they hold the two forms the rule's first run over the tree read wrongly.
 *
 *  THE FIXTURES. Each planted input is a case of `fixtures/census/<rule id>.txt`, one file for each
 *  rule, because no census rule reads a `.txt` file: an input planted in this file's code would be
 *  an item of the rule it plants, and the census's own files hold no item of any rule. A fixture's
 *  lines before its first case are a note. A case starts with a line `=== <row id> <path>`: the
 *  row it belongs to, and the path from the repository root of the code file whose text the row
 *  hands the rule, since the path decides how the text is parsed and what a rule skips. The
 *  case's text is the lines after that one, up to the next such line or the end of the file. A row
 *  that names two inputs has a case for each, and each case gives the row's items.
 *
 *  A row states how many items each of its cases gives, or, for a rule whose items are a test's
 *  titles, the content of each item in order. A row of a rule whose content is the call's own
 *  text is held to its count, since that content would be an item of a census rule written here.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import type { CensusFile, Rule } from "../tools/census/rule";
import { rule as classString } from "../tools/census/rules/class-string";
import { rule as mockOnly } from "../tools/census/rules/mock-only";
import { rule as sourceSkip } from "../tools/census/rules/source-skip";
import { rule as sourceTextRead } from "../tools/census/rules/source-text-read";
import { rule as spyonApi } from "../tools/census/rules/spyon-api";
import { rule as stoppedWriteNote } from "../tools/census/rules/stopped-write-note";

/** One planted input: the row it belongs to, and the file the row hands the rule. */
type Case = CensusFile & { readonly row: string };

const fixtureDirectory = join(import.meta.dir, "fixtures", "census");
const caseHead = "=== ";

/** The cases of a rule's fixture, in the order the file writes them. */
function casesOf(rule: Rule): readonly Case[] {
  const fixture = `${rule.id}.txt`;
  const cases: { row: string; path: string; lines: string[] }[] = [];
  for (const line of readFileSync(join(fixtureDirectory, fixture), "utf8").split("\n")) {
    if (!line.startsWith(caseHead)) {
      cases.at(-1)?.lines.push(line);
      continue;
    }
    const [row, path, ...rest] = line.slice(caseHead.length).split(" ");
    if (row === undefined || path === undefined || rest.length > 0) {
      throw new Error(`${fixture}: a case starts "=== <row id> <path>", not "${line}"`);
    }
    cases.push({ row, path, lines: [] });
  }
  return cases.map(({ row, path, lines }) => ({ row, path, text: lines.join("\n") }));
}

type Row = {
  readonly id: string;
  readonly rule: Rule;
  readonly what: string;
  /** How many items each case of the row gives, or the content of each item, in order. */
  readonly expected: number | readonly string[];
};

const rows: readonly Row[] = [
  { id: "R-S1", rule: spyonApi, what: "a spy on the api module counts one", expected: 1 },
  { id: "R-S2", rule: spyonApi, what: "that spy written over three lines counts one", expected: 1 },
  {
    id: "R-S3",
    rule: spyonApi,
    what: "a spy on the api module written in comments and in a string counts none",
    expected: 0,
  },
  {
    id: "R-S4",
    rule: spyonApi,
    what: "a spy on another module whose name starts with api counts none",
    expected: 0,
  },
  {
    id: "R-S5",
    rule: spyonApi,
    what: "a spy on the api module through vi counts one",
    expected: 1,
  },

  {
    id: "R-M1",
    rule: mockOnly,
    what: "a test whose one expect ends in toHaveBeenCalledWith is an item",
    expected: ["the title saves"],
  },
  {
    id: "R-M2",
    rule: mockOnly,
    what: "a test with a call matcher and toBeInTheDocument is none",
    expected: 0,
  },
  {
    id: "R-M3",
    rule: mockOnly,
    what: "a test whose call matchers stand inside waitFor is an item",
    expected: ["the title saves once"],
  },
  {
    id: "R-M4",
    rule: mockOnly,
    what: "a test whose one expect ends in .not.toHaveBeenCalled() is an item",
    expected: ["an unchanged title sends nothing"],
  },
  { id: "R-M5", rule: mockOnly, what: "a test with no expect is none", expected: 0 },
  {
    id: "R-M6",
    rule: mockOnly,
    what: "a test.each row is one item keyed by its title",
    expected: ["the title %s saves"],
  },
  {
    id: "R-M7",
    rule: mockOnly,
    what: "two tests of one title in two describes are two keys",
    expected: ["the header > the title saves", "the rail > the title saves"],
  },
  {
    id: "R-M8",
    rule: mockOnly,
    what: "two tests of one title in one describe are the same key twice",
    expected: ["the header > the title saves", "the header > the title saves"],
  },
  {
    id: "R-M9",
    rule: mockOnly,
    what: "a test whose expect stands in a helper it calls is none",
    expected: 0,
  },

  {
    id: "R-W1",
    rule: stoppedWriteNote,
    what: "a call of the note in a component test is an item",
    expected: 1,
  },
  { id: "R-W2", rule: stoppedWriteNote, what: "a comment naming the note is none", expected: 0 },
  {
    id: "R-W3",
    rule: stoppedWriteNote,
    what: "an import of the note with no call is none",
    expected: 0,
  },
  {
    id: "R-W4",
    rule: stoppedWriteNote,
    what: "a call in web/src/features/writes/keyed-write.test.ts itself is none",
    expected: 0,
  },
  {
    id: "R-W5",
    rule: stoppedWriteNote,
    what: "a call in another file named keyed-write.test.ts is an item",
    expected: 1,
  },
  { id: "R-W6", rule: stoppedWriteNote, what: "a call in an e2e helper is an item", expected: 1 },

  {
    id: "R-T1",
    rule: sourceTextRead,
    what: "a read of app.tsx through fileURLToPath and new URL is an item",
    expected: 1,
  },
  {
    id: "R-T2",
    rule: sourceTextRead,
    what: "a read of a joined path ending .ts is an item",
    expected: 1,
  },
  {
    id: "R-T3",
    rule: sourceTextRead,
    what: "a read of a template literal ending .tsx is an item",
    expected: 1,
  },
  {
    id: "R-T4",
    rule: sourceTextRead,
    what: "a read of a path that consts of the file name is an item",
    expected: 1,
  },
  { id: "R-T5", rule: sourceTextRead, what: "Bun.file of a .ts path is an item", expected: 1 },
  {
    id: "R-T6",
    rule: sourceTextRead,
    what: "readFile of node:fs/promises on a .ts path is an item",
    expected: 1,
  },
  {
    id: "R-T7",
    rule: sourceTextRead,
    what: "a read of package.json and of a .json fixture is none",
    expected: 0,
  },
  {
    id: "R-T8",
    rule: sourceTextRead,
    what: "a comment and a string that name a read of a .ts file are none",
    expected: 0,
  },
  {
    id: "R-T9",
    rule: sourceTextRead,
    what: "a read under the census comment of eight words or more, in a new file, is none",
    expected: 0,
  },
  {
    id: "R-T10",
    rule: sourceTextRead,
    what: "an unmarked read of app.tsx added to one-definition.test.ts is an item",
    expected: 1,
  },
  {
    id: "R-T11",
    rule: sourceTextRead,
    what: "a read under the census comment of three words is an item",
    expected: 1,
  },
  // R-T12 and R-T13 hold the two forms the first run over the tree read wrongly: a name is read
  // through the `const` its own scope binds, and a path is the literal it ends in, not every
  // literal a `const` named anywhere in it holds.
  {
    id: "R-T12",
    rule: sourceTextRead,
    what: "a read of a loop's variable or a parameter, where another scope binds the name to a .tsx path, is none",
    expected: 0,
  },
  {
    id: "R-T13",
    rule: sourceTextRead,
    what: "a read of a path under a property of a const that holds a .ts literal is none",
    expected: 0,
  },

  {
    id: "R-C1",
    rule: classString,
    what: "getAttribute of class compared with toBe to a string is an item",
    expected: ["the list keeps its layout"],
  },
  {
    id: "R-C2",
    rule: classString,
    what: "className compared with toEqual to a string is an item",
    expected: ["the chip keeps its class"],
  },
  {
    id: "R-C3",
    rule: classString,
    what: "a record the class reads fill, compared with a const of strings, is an item",
    expected: ["the default shapes keep their recorded class strings"],
  },
  {
    id: "R-C4",
    rule: classString,
    what: "toHaveClass with exact is an item",
    expected: ["the chip carries exactly its classes"],
  },
  { id: "R-C5", rule: classString, what: "toHaveClass without exact is none", expected: 0 },
  { id: "R-C6", rule: classString, what: "className compared with toContain is none", expected: 0 },
  {
    id: "R-C7",
    rule: classString,
    what: "an optional className read compared with toBe to a one-token string is an item",
    expected: ["a hit is drawn in the surface's class"],
  },
  {
    id: "R-C8",
    rule: classString,
    what: "classList.contains compared with true is none",
    expected: 0,
  },
  {
    id: "R-C9",
    rule: classString,
    what: "a function of the file that reads className, compared with a string, is an item",
    expected: ["the chip keeps its recorded class"],
  },
  {
    id: "R-C10",
    rule: classString,
    what: "textContent compared with a string beside a membership check of a class is none",
    expected: 0,
  },
  {
    id: "R-C11",
    rule: classString,
    what: "className compared with === inside every is an item",
    expected: ["every hit is drawn in the surface's class"],
  },
  {
    id: "R-C12",
    rule: classString,
    what: "className.includes compared with true is none",
    expected: 0,
  },
  {
    id: "R-C13",
    rule: classString,
    what: "the R-C7 form in an e2e spec and in a proof-editor test is an item in each",
    expected: ["a hit is drawn in its surface's class"],
  },

  {
    id: "R-K1",
    rule: sourceSkip,
    what: "the dashboard's gate, a const of the file read hundreds of lines below, is an item",
    expected: [
      "the issue page's dashboard > Details on a focused ask reads that ask and its references",
    ],
  },
  {
    id: "R-K2",
    rule: sourceSkip,
    what: "an inline existsSync of a web/src path in test.skip is an item",
    expected: ["the foot draws the writing box"],
  },
  {
    id: "R-K3",
    rule: sourceSkip,
    what: "an existsSync of a program's path in test.skip is none",
    expected: 0,
  },
  { id: "R-K4", rule: sourceSkip, what: "an existsSync outside a skip is none", expected: 0 },
  {
    id: "R-K5",
    rule: sourceSkip,
    what: "the R-K2 form in a proof-editor test is an item",
    expected: ["a typed block draws its frame"],
  },
];

const fixtures = new Map(
  [classString, mockOnly, sourceSkip, sourceTextRead, spyonApi, stoppedWriteNote].map((rule) => [
    rule.id,
    casesOf(rule),
  ])
);

for (const row of rows) {
  test(`${row.id}: ${row.what}`, async () => {
    const planted = (fixtures.get(row.rule.id) ?? []).filter((input) => input.row === row.id);
    expect(planted.length).toBeGreaterThan(0);
    for (const input of planted) {
      const items = await row.rule.find([{ path: input.path, text: input.text }]);
      if (typeof row.expected === "number") {
        expect(items.map((item) => item.file)).toEqual(Array(row.expected).fill(input.path));
      } else {
        expect(items).toEqual(row.expected.map((content) => ({ file: input.path, content })));
      }
    }
  });
}
