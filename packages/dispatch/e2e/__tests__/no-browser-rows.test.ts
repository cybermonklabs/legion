import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

import { type Listing, outOfDefaultProjectNames, rowsOfListing } from "../configurations";
import {
  type Exemption,
  exemptions,
  rowsOfFiles,
  type SuiteRow,
  specFiles,
  staleExemptions,
  unexplainedRows,
} from "../no-browser-rows";
import { rowLimit } from "./bounded-subprocess";
import { listing, projectArguments, retained } from "./playwright-listing";

const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));

const defaultListing = retained(listing(import.meta.url, "e2e/playwright.config.ts", {}));
const multiprocessListing = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_TWO_PROCESS_WITNESS: "1",
    DISPATCH_E2E_WEB_DIST_B: "../dispatch/web/dist",
  })
);
const signInListing = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_SIGNIN: "oidc",
  })
);
const clockListing = retained(
  listing(
    import.meta.url,
    "e2e/playwright.config.ts",
    {},
    projectArguments(outOfDefaultProjectNames)
  )
);

const scannedFiles = specFiles(e2eDirectory);
const realRows = rowsOfFiles(e2eDirectory, scannedFiles);
const realUnexplained = unexplainedRows(realRows, exemptions);
const realStale = staleExemptions(realRows, exemptions);

const noBrowserFixture = "__tests__/fixtures/no-browser-row.fixture.ts";
const browserFixture = "__tests__/fixtures/browser-row.fixture.ts";
const unreadShapesFixture = "__tests__/fixtures/unread-row-shapes.fixture.ts";
const unresolvedShapeFixture = "__tests__/fixtures/unresolved-row-shape.fixture.ts";
const crossFileShapeFixture = "__tests__/fixtures/cross-file-row-shape.fixture.ts";
const namedCallbackFixture = "__tests__/fixtures/named-callback-fixtures.fixture.ts";
const shadowedNamesFixture = "__tests__/fixtures/shadowed-names.fixture.ts";
const rowCalleesFixture = "__tests__/fixtures/row-callees.fixture.ts";
const calleeSpellingsFixture = "__tests__/fixtures/row-callee-spellings.fixture.ts";
const compilerOptionsFixture = "__tests__/fixtures/compiler-options.fixture.ts";

const fixtureRows = rowsOfFiles(e2eDirectory, [
  noBrowserFixture,
  browserFixture,
  unreadShapesFixture,
  unresolvedShapeFixture,
  crossFileShapeFixture,
  namedCallbackFixture,
  shadowedNamesFixture,
  rowCalleesFixture,
  calleeSpellingsFixture,
  compilerOptionsFixture,
]);

function rowsOf(file: string): SuiteRow[] {
  return fixtureRows.filter((row) => row.file === file);
}

const noBrowserFixtureRows = rowsOf(noBrowserFixture);
const browserFixtureRows = rowsOf(browserFixture);
const unreadShapesFixtureRows = rowsOf(unreadShapesFixture);
const unresolvedShapeFixtureRows = rowsOf(unresolvedShapeFixture);
const crossFileShapeFixtureRows = rowsOf(crossFileShapeFixture);
const namedCallbackFixtureRows = rowsOf(namedCallbackFixture);
const shadowedNamesFixtureRows = rowsOf(shadowedNamesFixture);
const rowCalleesFixtureRows = rowsOf(rowCalleesFixture);
const calleeSpellingsFixtureRows = rowsOf(calleeSpellingsFixture);
const compilerOptionsFixtureRows = rowsOf(compilerOptionsFixture);

test("the scan reads files and rows of the real suite", () => {
  expect(scannedFiles.length).toBeGreaterThan(0);
  expect(realRows.length).toBeGreaterThan(0);
});

test("every row of the suite drives a browser or stands on an exemption with a reason", () => {
  expect(realUnexplained).toEqual([]);
});

test("no exemption names a row the suite lost or a row that drives a browser", () => {
  expect(realStale).toEqual([]);
});

test(
  "the scanned files are exactly the files the four Playwright listings run",
  async () => {
    const [plain, multiprocess, signIn, clock] = await Promise.all([
      defaultListing,
      multiprocessListing,
      signInListing,
      clockListing,
    ]);
    const filesOf = (report: Listing): string[] =>
      [...new Set(rowsOfListing(report).map((row) => row.file))].sort();
    const plainFiles = filesOf(plain);
    const multiprocessFiles = filesOf(multiprocess);
    const signInFiles = filesOf(signIn);
    const clockFiles = filesOf(clock);

    expect(plainFiles.length).toBeGreaterThan(0);
    expect(multiprocessFiles.length).toBeGreaterThan(0);
    expect(signInFiles.length).toBeGreaterThan(0);
    expect(clockFiles.length).toBeGreaterThan(0);

    const listed = [
      ...new Set([...plainFiles, ...multiprocessFiles, ...signInFiles, ...clockFiles]),
    ].sort();
    expect(listed).toEqual(scannedFiles);

    if (realUnexplained.length === 0 && realStale.length === 0) {
      console.log(
        "no-browser rows: read the default, DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WEB_DIST_B " +
          "DISPATCH_E2E_TWO_PROCESS_WITNESS=1, DISPATCH_E2E_SIGNIN=oidc DISPATCH_E2E_PROCESSES=2 " +
          "and wall-clock- and bus-project " +
          `listings (${plainFiles.length}, ${multiprocessFiles.length}, ${signInFiles.length} and ` +
          `${clockFiles.length} files, ${listed.length} together); scanned ` +
          `${scannedFiles.length} files and ${realRows.length} rows; found no unexplained ` +
          "no-browser row and no stale exemption."
      );
    }
  },
  rowLimit({ atOnce: ["listing", "listing", "listing", "listing"] })
);

test("a planted row that drives no browser is named, and one that drives a browser is not", () => {
  expect(browserFixtureRows).toEqual([
    {
      file: browserFixture,
      line: 16,
      title: '"a planted row that opens a page drives a browser"',
      fixtures: ["page"],
    },
  ]);

  expect(unexplainedRows([...noBrowserFixtureRows, ...browserFixtureRows], exemptions)).toEqual([
    {
      file: noBrowserFixture,
      line: 15,
      title: '"a planted row that takes no fixture drives no browser"',
      fixtures: [],
    },
  ]);
});

test("a planted row with a computed title, and one with a callback by name, are both named", () => {
  expect(unreadShapesFixtureRows).toEqual([
    {
      file: unreadShapesFixture,
      line: 20,
      title: "computedTitle",
      fixtures: [],
    },
    {
      file: unreadShapesFixture,
      line: 31,
      title: '"a planted row whose callback is declared beside it"',
      fixtures: [],
    },
  ]);

  expect(unexplainedRows(unreadShapesFixtureRows, exemptions)).toEqual(unreadShapesFixtureRows);
});

test("a planted row whose title and whose callback are both passed by name is named too", () => {
  expect(unresolvedShapeFixtureRows.map((row) => row.fixtures)).toEqual([[]]);
  expect(unexplainedRows(unresolvedShapeFixtureRows, exemptions)).toEqual(
    unresolvedShapeFixtureRows
  );
});

test("a planted row whose callback is imported from another module is read there", () => {
  expect(crossFileShapeFixtureRows).toEqual([
    {
      file: crossFileShapeFixture,
      line: 35,
      title: "computedTitle",
      fixtures: [],
    },
  ]);
  expect(unexplainedRows(crossFileShapeFixtureRows, exemptions)).toEqual(crossFileShapeFixtureRows);
});

test("the fixtures of a callback passed by name are read, whatever the row's title is", () => {
  expect(namedCallbackFixtureRows).toEqual([
    {
      file: namedCallbackFixture,
      line: 32,
      title: "computedTitle",
      fixtures: ["page"],
    },
    {
      file: namedCallbackFixture,
      line: 40,
      title: '"a planted row whose callback is a const declared beside it"',
      fixtures: ["request"],
    },
  ]);
  expect(unexplainedRows(namedCallbackFixtureRows, exemptions)).toEqual([
    namedCallbackFixtureRows[1],
  ]);
});

test("a name in a row's callback position is read as what it is bound to", () => {
  expect(shadowedNamesFixtureRows).toEqual([
    {
      file: shadowedNamesFixture,
      line: 50,
      title: '"a planted row whose callback is a for-of const of a declared name"',
      fixtures: [],
    },
    {
      file: shadowedNamesFixture,
      line: 62,
      title: '"a planted row whose callback is a let inside a describe"',
      fixtures: [],
    },
    {
      file: shadowedNamesFixture,
      line: 71,
      title: '"a planted row whose callback is a destructured const"',
      fixtures: [],
    },
    {
      file: shadowedNamesFixture,
      line: 78,
      title: "title",
      fixtures: [],
    },
    {
      file: shadowedNamesFixture,
      line: 83,
      title: '"a planted row whose callback is an import beside a nested function of that name"',
      fixtures: [],
    },
    {
      file: shadowedNamesFixture,
      line: 98,
      title: '"a planted row whose callback is what a call returns"',
      fixtures: [],
    },
    {
      file: shadowedNamesFixture,
      line: 100,
      title: '"a planted row whose callback is a property of an imported object"',
      fixtures: [],
    },
    {
      file: shadowedNamesFixture,
      line: 102,
      title: '"a planted row whose callback is this file\'s own function"',
      fixtures: ["page"],
    },
    {
      file: shadowedNamesFixture,
      line: 104,
      title: '"a planted row whose callback is imported and opens a page"',
      fixtures: ["page"],
    },
  ]);

  expect(unexplainedRows(shadowedNamesFixtureRows, exemptions)).toEqual(
    shadowedNamesFixtureRows.slice(0, 7)
  );
});

test("every member of a test that declares a row is read as one, and no other member is", () => {
  expect(rowCalleesFixtureRows).toEqual([
    {
      file: rowCalleesFixture,
      line: 63,
      title: '"a planted row declared by test.fail"',
      fixtures: [],
    },
    {
      file: rowCalleesFixture,
      line: 65,
      title: "skipTitle",
      fixtures: [],
    },
    {
      file: rowCalleesFixture,
      line: 67,
      title: "fixmeTitle",
      fixtures: [],
    },
    {
      file: rowCalleesFixture,
      line: 69,
      title: "failTitle",
      fixtures: [],
    },
    {
      file: rowCalleesFixture,
      line: 71,
      title: '"a planted row declared by test.fail.only"',
      fixtures: [],
    },
    {
      file: rowCalleesFixture,
      line: 77,
      title: '"a planted row inside a describe block"',
      fixtures: ["page"],
    },
  ]);

  expect(unexplainedRows(rowCalleesFixtureRows, exemptions)).toEqual(
    rowCalleesFixtureRows.slice(0, 5)
  );
});

test("a row is read whatever the test that declares it is called", () => {
  expect(calleeSpellingsFixtureRows).toEqual([
    {
      file: calleeSpellingsFixture,
      line: 45,
      title: '"a planted row declared by an extended test"',
      fixtures: ["request"],
    },
    {
      file: calleeSpellingsFixture,
      line: 49,
      title: '"a planted row declared by a const bound to test"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 53,
      title: '"a planted row declared by an import renamed to it"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 57,
      title: '"a planted row declared through a namespace import"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 62,
      title: '"a planted row declared by element access"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 67,
      title: '"a planted row declared by a parenthesized test"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 76,
      title: '"a planted row inside an extended describe"',
      fixtures: ["page"],
    },
    {
      file: calleeSpellingsFixture,
      line: 94,
      title: '"a planted row declared by a const bound to test.only"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 98,
      title: '"a planted row declared by a destructured skip"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 102,
      title: '"a planted row declared by a destructured fixme"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 106,
      title: '"a planted row declared by a const bound to test.fail"',
      fixtures: [],
    },
    {
      file: calleeSpellingsFixture,
      line: 110,
      title: '"a planted row declared by the only of a const bound to test.fail"',
      fixtures: [],
    },
  ]);

  expect(unexplainedRows(calleeSpellingsFixtureRows, exemptions)).toEqual([
    ...calleeSpellingsFixtureRows.slice(0, 6),
    ...calleeSpellingsFixtureRows.slice(7),
  ]);
});

test("the scan's options are the package's own, so a .tsx callback and process are read", () => {
  expect(compilerOptionsFixtureRows).toEqual([
    {
      file: compilerOptionsFixture,
      line: 30,
      title: '"a planted row whose callback is imported from a .tsx module"',
      fixtures: ["page"],
    },
  ]);

  expect(unexplainedRows(compilerOptionsFixtureRows, exemptions)).toEqual([]);
});

test("an exemption for a row that drives a browser, and one for a row no file holds, are stale", () => {
  const nowDriving: Exemption = {
    file: browserFixture,
    title: browserFixtureRows[0].title,
    reason: "the row drove no browser when this entry was written",
  };
  const departed: Exemption = {
    file: "a-spec-that-left.e2e.ts",
    title: '"a row the suite no longer holds"',
    reason: "the row waited on something no browser did",
  };

  const stale = staleExemptions(browserFixtureRows, [nowDriving, departed]);
  expect(stale.map((entry) => entry.exemption)).toEqual([nowDriving, departed]);
  expect(stale[0].why).toContain("drives a browser now");
  expect(stale[1].why).toContain("no longer holds");
});
