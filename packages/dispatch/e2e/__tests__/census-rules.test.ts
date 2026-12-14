/** Job: bun test cannot say which tests of the whole tree break a rule of the test census, so
 *  these rows hand each rule of the census planted inputs and hold what it finds.
 *
 *  The rows R-S, R-M, R-W, R-T, R-C and R-K hold the rules of what a test checks, `spyon-api`,
 *  `mock-only`, `stopped-write-note`, `source-text-read`, `class-string` and `source-skip`; and
 *  R-Q, R-P, R-L, R-G, R-J and R-H the rules of the harness, `hand-sql`, `psql-child`,
 *  `shell-sleep`, `row-guard`, `junit-reader` and `head-comment-job`. Each is the `rule` of
 *  `e2e/tools/census/rules/<id>.ts`, and each row is one test.
 *
 *  THE FIXTURES. Each planted input is a case of `fixtures/census/<rule id>.txt`, one file for each
 *  rule, read by `census-cases.ts`, because no census rule reads a `.txt` file: an input planted in
 *  this file's code would be an item of the rule it plants, and the census's own files hold no item
 *  of any rule. A case's path decides how its text is read and what a rule skips. A row that names
 *  two inputs has a case for each, and each case gives the row's items.
 *
 *  A row states how many items each of its cases gives, or, for a rule whose items are a test's
 *  titles or a file, the content of each item in order. A row of a rule whose content is the
 *  call's, the line's or the statement's own text is held to its count, since that content would
 *  be an item of a census rule written here.
 */

import { expect, test } from "bun:test";

import { censusRules } from "../tools/census/census";
import type { Rule } from "../tools/census/rule";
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
import { casesOf } from "./census-cases";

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
    id: "R-M10",
    rule: mockOnly,
    what: "a test whose one expect is expect.soft ending in a mock-call matcher is an item",
    expected: ["the title saves softly"],
  },
  // R-M11 holds that a soft expect is an expect: one that asks what the page draws keeps the
  // test from being an item, as an `expect(…)` of it would.
  {
    id: "R-M11",
    rule: mockOnly,
    what: "a test with a mock-call matcher and a soft expect of what the page draws is none",
    expected: 0,
  },
  // R-M12 to R-M15 hold that an expect whose subject reads a mock's record is a mock-call
  // expect, one row for each record; R-M16 that an expect of what a mock answered, used as data,
  // is not.
  {
    id: "R-M12",
    rule: mockOnly,
    what: "a test whose one expect's subject maps the mock's calls is an item",
    expected: ["the search asks for keywords first"],
  },
  {
    id: "R-M13",
    rule: mockOnly,
    what: "a test whose one expect's subject is the mock's results is an item",
    expected: ["the title's save answers once"],
  },
  {
    id: "R-M14",
    rule: mockOnly,
    what: "a test whose one expect's subject reads the mock's last call is an item",
    expected: ["the title saves last"],
  },
  {
    id: "R-M15",
    rule: mockOnly,
    what: "a test whose one expect's subject counts the mock's instances is an item",
    expected: ["the title makes one draft"],
  },
  {
    id: "R-M16",
    rule: mockOnly,
    what: "a test whose one expect is of what a mock returned, used as data, is none",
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
    id: "R-W7",
    rule: stoppedWriteNote,
    what: "a call of the note under the name an aliased import gives it is an item",
    expected: 1,
  },
  // R-W8 and R-W9 hold that the note is found by its module and its export, not by a local name:
  // the alias of R-W7 bound to another module's export is none, and a name destructured off an
  // `import()` of the note's module is the note.
  {
    id: "R-W8",
    rule: stoppedWriteNote,
    what: "a call under the R-W7 alias of an export of that name from another module is none",
    expected: 0,
  },
  {
    id: "R-W9",
    rule: stoppedWriteNote,
    what: "a call of the note destructured under another name off an import() of its module is an item",
    expected: 1,
  },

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
  // R-T12 and R-T13 hold that a read whose path is not built of literals is an item in a file that
  // names a .ts or .tsx path, while a path ending in a literal of another kind stays none.
  {
    id: "R-T12",
    rule: sourceTextRead,
    what: "a read of a loop's variable or a parameter, in a file that names a .tsx path, is an item",
    expected: 2,
  },
  {
    id: "R-T13",
    rule: sourceTextRead,
    what: "a read of a property in a file that names a .ts path is an item, and a read whose path ends in a literal of another kind is none",
    expected: 1,
  },
  {
    id: "R-T14",
    rule: sourceTextRead,
    what: "a read of app.tsx through an aliased import of readFileSync is an item",
    expected: 1,
  },
  // R-T15 and R-T16 hold that a read is found by its module and its export: the R-T14 alias bound
  // to another module's export is none, and a name destructured off a `require` or an `import()`
  // of an fs module is a read.
  {
    id: "R-T15",
    rule: sourceTextRead,
    what: "a read of app.tsx under the R-T14 alias of readFileSync from a module that is not fs is none",
    expected: 0,
  },
  {
    id: "R-T16",
    rule: sourceTextRead,
    what: "a read of app.tsx under a name destructured off a require of node:fs or an import() of fs/promises is an item",
    expected: 1,
  },
  {
    id: "R-T17",
    rule: sourceTextRead,
    what: "a read of a parameter or a loop variable in a file that names a .ts or .tsx path is an item",
    expected: 1,
  },
  {
    id: "R-T18",
    rule: sourceTextRead,
    what: "a read whose path is not a literal in a file that names web/src or a src/ segment is an item",
    expected: 1,
  },
  {
    id: "R-T19",
    rule: sourceTextRead,
    what: "a read whose path is not a literal in a file that names only .json paths is none",
    expected: 0,
  },
  {
    id: "R-T20",
    rule: sourceTextRead,
    what: "a read whose path is not a literal under the census comment of eight words or more is none",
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
  // R-C14 to R-C20 are the sites the rule missed that #7104's rewrite of the web tests' class
  // checks found, each in a minimal case of its shape; R-C21 to R-C25 are comparisons that pin no
  // class string, which stay none; R-C26 is a recorded markup that holds each class, which stays
  // an item now that a function of the file reads by what it returns.
  {
    id: "R-C14",
    rule: classString,
    what: "getAttribute of class compared with toBe to an imported constant is an item",
    expected: ["the compact size draws Request changes at the header's size"],
  },
  {
    id: "R-C15",
    rule: classString,
    what: "getAttribute of class compared with toBe to a property of a namespace import is an item",
    expected: ["outside NoTooltips a refusal draws in main's danger text"],
  },
  {
    id: "R-C16",
    rule: classString,
    what: "a map of class reads compared with toEqual to a list of imported constants is an item",
    expected: ["outside NoTooltips both triggers keep main's compact button"],
  },
  {
    id: "R-C17",
    rule: classString,
    what: "className compared with toBe to an imported constant is an item",
    expected: ["an issue's picture draws in the picture's class"],
  },
  {
    id: "R-C18",
    rule: classString,
    what: "a class read compared with a property of an imported object, alone and as a list, is an item",
    expected: ["Sparkbars colours its bars"],
  },
  {
    id: "R-C19",
    rule: classString,
    what: "a filter callback's parameter over the class reads a function of the test pushes and returns, compared with a string, is an item",
    expected: ["ApprovalSteps with layout contents adds no box of its own"],
  },
  {
    id: "R-C20",
    rule: classString,
    what: "that filter inside a flatMap whose result is compared with an empty list is an item",
    expected: ["ApprovalSteps with layout contents keeps each item the line's own"],
  },
  {
    id: "R-C21",
    rule: classString,
    what: "getAttribute of class compared with toBeNull is none",
    expected: 0,
  },
  {
    id: "R-C22",
    rule: classString,
    what: "class reads compared with toEqual to expect.arrayContaining of a list is none",
    expected: 0,
  },
  {
    id: "R-C23",
    rule: classString,
    what: "class reads compared with toEqual to an empty list is none",
    expected: 0,
  },
  {
    id: "R-C24",
    rule: classString,
    what: "two elements' class reads compared with each other, directly and through a variable, are none",
    expected: 0,
  },
  {
    id: "R-C25",
    rule: classString,
    what: "a callback's parameter over the tokens of a class compared with a token is none",
    expected: 0,
  },
  {
    id: "R-C26",
    rule: classString,
    what: "a record filled by a function of the file that returns a markup of each element's class, compared with a const, is an item",
    expected: ["the held claim keeps its recorded markup"],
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
    id: "R-K6",
    rule: sourceSkip,
    what: "a skip on an aliased import of existsSync of a source path is an item",
    expected: ["the foot draws its box"],
  },
  // R-K7 holds that the gate is found by its module and its export: a function of the file named
  // like the R-K6 alias is none.
  {
    id: "R-K7",
    rule: sourceSkip,
    what: "a skip on a function of the file named like the R-K6 alias, of a source path, is none",
    expected: 0,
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
    what: "a statement reading a constant that names no table, handed to sql of e2e/psql.ts, is an item",
    expected: 2,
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
    expected: 2,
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
    id: "R-Q14",
    rule: handSql,
    what: "a string or template passed to sql or sqlAt of e2e/psql.ts, under any local name, is an item whatever its first word",
    expected: 1,
  },
  {
    id: "R-Q15",
    rule: handSql,
    what: "a string or template written to a psql child's stdin is an item whatever its first word",
    expected: 1,
  },
  {
    id: "R-Q16",
    rule: handSql,
    what: "a string passed to a database client's query, unsafe, exec or execute method is an item whatever its first word",
    expected: 1,
  },
  {
    id: "R-Q17",
    rule: handSql,
    what: "a sql or Bun.sql tagged template is an item whatever its first word",
    expected: 1,
  },
  {
    id: "R-Q18",
    rule: handSql,
    what: "a psql -c argument or psql heredoc body is an item whatever its first word",
    expected: 1,
  },
  {
    id: "R-Q19",
    rule: handSql,
    what: "a statement that matches a SQL shape and is passed to a database client or psql is one item, not two",
    expected: 1,
  },
  {
    id: "R-Q20",
    rule: handSql,
    what: "a page.evaluate string, a RegExp.exec call and a query call on page, document or locator are none",
    expected: 0,
  },
  {
    id: "R-Q21",
    rule: handSql,
    what: "a statement reading a constant that names no table, in a literal that no client call takes, is none",
    expected: 0,
  },
  {
    id: "R-Q22",
    rule: handSql,
    what: "a shell line handing psql -c only a positional parameter, bare or quoted, braced or not, is none",
    expected: 0,
  },
  {
    id: "R-Q23",
    rule: handSql,
    what: "a shell line handing psql -c SQL text that holds a positional parameter, or naming its database by one, is an item",
    expected: 1,
  },
  {
    id: "R-Q24",
    rule: handSql,
    what: "a psql command line with a -c statement that an argv hands to bash -c is an item whatever its first word",
    expected: 1,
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
  {
    id: "R-P8",
    rule: psqlChild,
    what: "an execSync whose command line runs psql is an item",
    expected: 1,
  },
  // R-P9 and R-P10 hold that a psql command line starts a child whatever helper or import takes it:
  // an execSync of another module, and exec through a namespace or under an alias through promisify.
  {
    id: "R-P9",
    rule: psqlChild,
    what: "an execSync of a psql command line imported from a module that is not child_process is an item, as any helper's is",
    expected: 1,
  },
  {
    id: "R-P10",
    rule: psqlChild,
    what: "exec of child_process through a namespace, and under an alias through promisify, whose command line runs psql is an item",
    expected: 1,
  },
  {
    id: "R-P11",
    rule: psqlChild,
    what: "a call of a helper with an options object whose argv property starts with psql is an item",
    expected: 1,
  },
  {
    id: "R-P12",
    rule: psqlChild,
    what: "a call of any helper with an argv array, directly or through a const, whose first word ends in /psql is an item",
    expected: 1,
  },
  {
    id: "R-P13",
    rule: psqlChild,
    what: "a call of any helper with a command line whose program is psql, as an argument or an options property, is an item",
    expected: 1,
  },
  {
    id: "R-P14",
    rule: psqlChild,
    what: "a call of a helper with an argv array whose first element is pg_dump is none",
    expected: 0,
  },
  {
    id: "R-P15",
    rule: psqlChild,
    what: "a spawner's or a helper's argv running bash or sh with -c, whose command string runs psql after an assignment or env, is an item",
    expected: 1,
  },
  {
    id: "R-P16",
    rule: psqlChild,
    what: "an argv running a shell whose command string runs no psql, names psql as an argument or as $0, or that runs a script, is none",
    expected: 0,
  },
  {
    id: "R-P17",
    rule: psqlChild,
    what: "a helper's argv that runs psql after env and an assignment is an item",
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
  // R-G13 to R-G23 hold that a row is a call reached from test, it, xtest or xit through members
  // and calls, under any name the file binds one to, since Bun takes a row's limit in the same
  // places in each; R-G24 that a name bound to a function of the file's own is none.
  {
    id: "R-G13",
    rule: rowGuard,
    what: "a test.only row with a timeout is an item",
    expected: ["the harness starts alone"],
  },
  {
    id: "R-G14",
    rule: rowGuard,
    what: "a test.skip row with a timeout option before its body is an item",
    expected: ["the harness starts later"],
  },
  {
    id: "R-G15",
    rule: rowGuard,
    what: "a test.skipIf row with a timeout is an item",
    expected: ["the title saves quickly"],
  },
  {
    id: "R-G16",
    rule: rowGuard,
    what: "an xtest row with a timeout is an item",
    expected: ["the harness starts"],
  },
  {
    id: "R-G17",
    rule: rowGuard,
    what: "an xit row with a timeout is an item",
    expected: ["the title saves"],
  },
  {
    id: "R-G18",
    rule: rowGuard,
    what: "a test whose options before its body are a const holding a timeout is an item",
    expected: ["the harness starts under its options"],
  },
  {
    id: "R-G19",
    rule: rowGuard,
    what: "a row of test under the name an import renames it to, with a timeout, is an item",
    expected: ["a row declared through a renamed import of test"],
  },
  {
    id: "R-G20",
    rule: rowGuard,
    what: "a row through a const bound to test two names deep, to a modifier, or to a name bound below it, with a timeout, is an item",
    expected: [
      "a row declared through a name bound to a name bound to test",
      "a row declared through a name bound to a modifier",
      "a row declared through a name bound to a name bound below it",
    ],
  },
  {
    id: "R-G21",
    rule: rowGuard,
    what: "a row of test destructured under another name off an import() of bun:test, with a timeout, is an item",
    expected: ["a row declared through a name destructured off the module"],
  },
  {
    id: "R-G22",
    rule: rowGuard,
    what: "a row of test as a member of a name bound to an import() or a require of bun:test, with a timeout, is an item",
    expected: [
      "a row declared through a name bound to the module",
      "a row declared through the module require loads",
    ],
  },
  {
    id: "R-G23",
    rule: rowGuard,
    what: "a row through a modifier the census does not name, called with a timeout, is an item",
    expected: ["the title saves again"],
  },
  {
    id: "R-G24",
    rule: rowGuard,
    what: "a call through a const bound to a function of the file's own, with a third argument, is none",
    expected: 0,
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
  // R-J14 to R-J18 hold the reader of a junit report: a file that names the report and takes
  // values out of text. R-J14 is row I-1 of census.test.ts as it stood at 3366afe5.
  {
    id: "R-J14",
    rule: junitReader,
    what: "a test that runs the junit reporter, reads its report and takes each file attribute out with a regular expression is an item",
    expected: ["packages/dispatch/e2e/__tests__/census.test.ts"],
  },
  {
    id: "R-J15",
    rule: junitReader,
    what: "a test that reads the junit reporter's file and searches its text for a tag is an item",
    expected: ["packages/dispatch/e2e/__tests__/junit-properties.test.ts"],
  },
  {
    id: "R-J16",
    rule: junitReader,
    what: "an XML parser over a report file in a module that names no junit tag is an item",
    expected: ["packages/dispatch/e2e/tools/report-files.ts"],
  },
  {
    id: "R-J17",
    rule: junitReader,
    what: "a module that runs the junit reporter and searches its log for words that are no tag is none",
    expected: 0,
  },
  {
    id: "R-J18",
    rule: junitReader,
    what: "a tag search and a regular expression over markup in a file that names no junit report are none",
    expected: 0,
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

const fixtures = new Map(censusRules.map((rule) => [rule.id, casesOf(`${rule.id}.txt`)]));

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
