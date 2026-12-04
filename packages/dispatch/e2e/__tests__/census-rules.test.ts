/** Job: bun test cannot say which tests of the whole tree break a rule of the test census, so
 *  these rows hand each rule of the census planted inputs and hold what it finds.
 *
 *  The rows are R-S, R-M, R-W, R-T, R-C and R-K of the plan's W3 (dispatch://INFRA-7719), for
 *  the rules of what a test checks, `spyon-api`, `mock-only`, `stopped-write-note`,
 *  `source-text-read`, `class-string` and `source-skip`; and R-Q, R-P, R-L, R-G, R-J and R-H, for
 *  the rules of the harness, `hand-sql`, `psql-child`, `shell-sleep`, `row-guard`, `junit-reader`
 *  and `head-comment-job`. Each is the `rule` of `e2e/tools/census/rules/<id>.ts`, and each row is
 *  one test. R-S6, R-T12, R-T13, R-Q13, R-P6, R-L6, R-G11 and R-G12 are this change's own: each
 *  holds a form that the rule's first run over the tree read wrongly. R-P7 holds the rule table's
 *  `$` form, which no row of the plan plants.
 *
 *  THE FIXTURES. Each planted input is a case of `fixtures/census/<rule id>.txt`, one file for each
 *  rule, because no census rule reads a `.txt` file: an input planted in this file's code would be
 *  an item of the rule it plants, and the census's own files hold no item of any rule. A fixture's
 *  lines before its first case are a note. A case starts with a line `=== <row id> <path>`: the
 *  row it belongs to, and the path from the repository root of the code, shell or SQL file whose
 *  text the row hands the rule, since the path decides how the text is read and what a rule skips.
 *  The case's text is the lines after that one, up to the next such line or the end of the file.
 *  A row that names two inputs has a case for each, and each case gives the row's items.
 *
 *  A row states how many items each of its cases gives, or, for a rule whose items are a test's
 *  titles or a file, the content of each item in order. A row of a rule whose content is the
 *  call's, the line's or the statement's own text is held to its count, since that content would
 *  be an item of a census rule written here.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import type { CensusFile, Rule } from "../tools/census/rule";
import { rule as classString } from "../tools/census/rules/class-string";
import { rule as handSql } from "../tools/census/rules/hand-sql";
import { rule as headCommentJob } from "../tools/census/rules/head-comment-job";
import { rule as junitReader } from "../tools/census/rules/junit-reader";
import { rule as mockOnly } from "../tools/census/rules/mock-only";
import { rule as psqlChild } from "../tools/census/rules/psql-child";
import { rule as rowGuard } from "../tools/census/rules/row-guard";
import { rule as shellSleep } from "../tools/census/rules/shell-sleep";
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
    id: "R-S6",
    rule: spyonApi,
    what: "a spy on the api module wrapped in a type assertion counts one",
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

  {
    id: "R-Q1",
    rule: handSql,
    what: "a lowercase statement adding rows over three lines, in a template, a heredoc, an SQL file and a quoted shell string, is an item in each",
    expected: 1,
  },
  {
    id: "R-Q2",
    rule: handSql,
    what: "an upper-case statement reading a column of a table is an item",
    expected: 1,
  },
  { id: "R-Q3", rule: handSql, what: "a statement making a table is an item", expected: 1 },
  {
    id: "R-Q4",
    rule: handSql,
    what: "a statement reading a constant that names no table is none",
    expected: 0,
  },
  {
    id: "R-Q5",
    rule: handSql,
    what: "a test's and a describe's title that reads as a statement removing rows, the test's body a function or a name, is none",
    expected: 0,
  },
  { id: "R-Q6", rule: handSql, what: "a literal under e2e/__recordings__ is none", expected: 0 },
  {
    id: "R-Q7",
    rule: handSql,
    what: "a shell line handing psql a statement removing rows is an item",
    expected: 1,
  },
  { id: "R-Q8", rule: handSql, what: "a statement in a shell comment is none", expected: 0 },
  {
    id: "R-Q9",
    rule: handSql,
    what: "a statement making a temporary table is an item",
    expected: 1,
  },
  {
    id: "R-Q10",
    rule: handSql,
    what: "a heredoc statement making a temporary table of a query, on one line and over four, is an item",
    expected: 1,
  },
  {
    id: "R-Q11",
    rule: handSql,
    what: "a real statement in the census's own test file is an item, while its planted inputs stay in fixtures",
    expected: 1,
  },
  {
    id: "R-Q12",
    rule: handSql,
    what: "a statement in an SQL file of e2e is an item, and one in its comment is none",
    expected: 1,
  },
  {
    id: "R-Q13",
    rule: handSql,
    what: "a jq program filtering on a field named from, and building a key of that name, is none",
    expected: 0,
  },

  {
    id: "R-P1",
    rule: psqlChild,
    what: "a spawn of an argv whose first word is psql is an item",
    expected: 1,
  },
  {
    id: "R-P2",
    rule: psqlChild,
    what: "Bun.spawn of a cmd whose command ends in /psql is an item",
    expected: 1,
  },
  {
    id: "R-P3",
    rule: psqlChild,
    what: "a shell line whose command word is psql, after env and a continued line or inside $(), is an item",
    expected: 1,
  },
  {
    id: "R-P4",
    rule: psqlChild,
    what: "psql in a shell comment and as an argument is none",
    expected: 0,
  },
  { id: "R-P5", rule: psqlChild, what: "a spawn of pg_dump is none", expected: 0 },
  {
    id: "R-P6",
    rule: psqlChild,
    what: "a call of execFile through promisify whose command is psql is an item",
    expected: 1,
  },
  {
    id: "R-P7",
    rule: psqlChild,
    what: "a template of Bun's shell that runs psql after env is an item",
    expected: 1,
  },

  { id: "R-L1", rule: shellSleep, what: "a sleep of five seconds is an item", expected: 1 },
  {
    id: "R-L2",
    rule: shellSleep,
    what: "a sleep of a fifth of a second, alone and in a function's braces, is an item",
    expected: 1,
  },
  { id: "R-L3", rule: shellSleep, what: "a sleep of a variable is none", expected: 0 },
  {
    id: "R-L4",
    rule: shellSleep,
    what: "a sleep in a comment and sleep as an argument are none",
    expected: 0,
  },
  {
    id: "R-L5",
    rule: shellSleep,
    what: "a sleep after do in an until loop is an item",
    expected: 1,
  },
  {
    id: "R-L6",
    rule: shellSleep,
    what: "a sleep on a line after a here-string, which reads no lines, is an item",
    expected: 1,
  },

  {
    id: "R-G1",
    rule: rowGuard,
    what: "a test with a number as its third argument is an item",
    expected: ["the harness starts"],
  },
  {
    id: "R-G2",
    rule: rowGuard,
    what: "a test whose timeout is a rowLimit call is one item, keyed by its titles",
    expected: ["the harness > stops its children"],
  },
  {
    id: "R-G3",
    rule: rowGuard,
    what: "a test with a timeout option before its body is an item",
    expected: ["the title saves"],
  },
  {
    id: "R-G4",
    rule: rowGuard,
    what: "a test.each row with a timeout is an item",
    expected: ["the row %s starts"],
  },
  {
    id: "R-G5",
    rule: rowGuard,
    what: "an it.skipIf row with a timeout is an item",
    expected: ["the title saves"],
  },
  { id: "R-G6", rule: rowGuard, what: "a test with no timeout is none", expected: 0 },
  {
    id: "R-G7",
    rule: rowGuard,
    what: "a test whose options hold no timeout is none",
    expected: 0,
  },
  { id: "R-G8", rule: rowGuard, what: "a hook with a timeout is none", expected: 0 },
  {
    id: "R-G9",
    rule: rowGuard,
    what: "a rowLimit call outside a test's timeout is an item",
    expected: 1,
  },
  {
    id: "R-G10",
    rule: rowGuard,
    what: "a rowLimit call exported by a web/src helper that is no test file is an item",
    expected: 1,
  },
  {
    id: "R-G11",
    rule: rowGuard,
    what: "a rowLimit imported under another name and called as a hook's timeout is an item",
    expected: 1,
  },
  {
    id: "R-G12",
    rule: rowGuard,
    what: "a test whose body is a function's name and whose third argument is a timeout is an item, and one with options before that body is none",
    expected: ["the header > its chips fit the frame"],
  },

  {
    id: "R-J1",
    rule: junitReader,
    what: "a function comparing a tag's name with the testcase tag is an item",
    expected: ["packages/dispatch/e2e/tools/junit-names.ts"],
  },
  {
    id: "R-J2",
    rule: junitReader,
    what: "a case of the testsuite tag is an item",
    expected: ["packages/dispatch/e2e/tools/junit-files.ts"],
  },
  {
    id: "R-J3",
    rule: junitReader,
    what: "matchAll of a regular expression holding the testcase tag is an item",
    expected: ["packages/dispatch/e2e/tools/junit-count.ts"],
  },
  {
    id: "R-J4",
    rule: junitReader,
    what: "parseFromString with an XML type in a file that names the testsuite tag is an item",
    expected: ["packages/dispatch/web/src/lib/junit-suites.ts"],
  },
  {
    id: "R-J5",
    rule: junitReader,
    what: "a function that returns the junit file's text, alone in its module, is none",
    expected: 0,
  },
  {
    id: "R-J6",
    rule: junitReader,
    what: "a junit file's path joined and passed as an output path is none",
    expected: 0,
  },
  { id: "R-J7", rule: junitReader, what: "the junit reporter's flag is none", expected: 0 },
  {
    id: "R-J8",
    rule: junitReader,
    what: "a template that builds a suite's fixture text is none",
    expected: 0,
  },
  { id: "R-J9", rule: junitReader, what: "prose naming the junit report is none", expected: 0 },
  {
    id: "R-J10",
    rule: junitReader,
    what: "a map keyed by Playwright's TestCase type is none",
    expected: 0,
  },
  {
    id: "R-J11",
    rule: junitReader,
    what: "the R-J1 form in another module of the census is an item",
    expected: ["packages/dispatch/e2e/tools/census/other.ts"],
  },
  {
    id: "R-J12",
    rule: junitReader,
    what: "the R-J1 form in the rule's own module is none",
    expected: 0,
  },
  {
    id: "R-J13",
    rule: junitReader,
    what: "the R-J1 form under e2e/__recordings__ is an item",
    expected: ["packages/dispatch/e2e/__recordings__/reader.ts"],
  },

  {
    id: "R-H1",
    rule: headCommentJob,
    what: "a Job line of eight words or more in the first comment, before the imports, after a shebang or use strict, is none",
    expected: 0,
  },
  {
    id: "R-H2",
    rule: headCommentJob,
    what: "a Job line after the imports is an item",
    expected: ["packages/dispatch/e2e/__tests__/harness-start.test.ts"],
  },
  {
    id: "R-H3",
    rule: headCommentJob,
    what: "a Job line of five words is an item",
    expected: ["packages/dispatch/e2e/__tests__/harness-start.test.ts"],
  },
  {
    id: "R-H4",
    rule: headCommentJob,
    what: "a module with no comment is an item",
    expected: ["packages/dispatch/e2e/tools/lane-times.ts"],
  },
  {
    id: "R-H5",
    rule: headCommentJob,
    what: "a shell file whose comment after its shebang holds a Job line of eight words is none",
    expected: 0,
  },
  {
    id: "R-H6",
    rule: headCommentJob,
    what: "a reporter of e2e with no Job line is an item",
    expected: ["packages/dispatch/e2e/rows-reporter.ts"],
  },
  {
    id: "R-H7",
    rule: headCommentJob,
    what: "a module of e2e outside the rule's set is none",
    expected: 0,
  },
];

const fixtures = new Map(
  [
    classString,
    handSql,
    headCommentJob,
    junitReader,
    mockOnly,
    psqlChild,
    rowGuard,
    shellSleep,
    sourceSkip,
    sourceTextRead,
    spyonApi,
    stoppedWriteNote,
  ].map((rule) => [rule.id, casesOf(rule)])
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
