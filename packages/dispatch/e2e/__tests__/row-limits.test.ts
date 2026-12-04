// Job: Check row-limits.ts reads every source file and refuses unexplained or underived limits.
import { expect, test } from "bun:test";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { minimumReasonWords } from "../reason-comments";
import { limitsOfFiles, refusedLimits, testFiles, type WallClockLimit } from "../row-limits";

// The scan parses source without loading it. Only the inventory row starts a child: it reads
// Git's index to check the scanner's file list against an independent source.
const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));

const fixture = "__tests__/fixtures/row-limits.fixture.ts";
const spellings = "__tests__/fixtures/row-limits-spellings.fixture.ts";
// These files are scanned too, but their deliberately wrong limits are asserted by path below.
const controls: ReadonlySet<string> = new Set([fixture, spellings]);

function directoryRefusals(limits: readonly WallClockLimit[]) {
  return refusedLimits(limits).filter(({ limit }) => !controls.has(limit.file));
}

const scannedFiles = testFiles(e2eDirectory);
const realLimits = limitsOfFiles(e2eDirectory, scannedFiles);
const realRefused = directoryRefusals(realLimits);
const fixtureLimits = limitsOfFiles(e2eDirectory, [fixture]);

/** One planted limit, by the line the fixture writes it on. */
function planted(line: number): WallClockLimit {
  const found = fixtureLimits.find((limit) => limit.line === line);
  if (found === undefined) throw new Error(`${fixture} states no limit on line ${line}`);
  return found;
}

// A scan that found nothing would satisfy the directory rule. Check that it reads actual
// derived limits, hooks that give reasons, and rows waiting on a bounded child.
test("the scan reads files and limits of the real directory", () => {
  expect(scannedFiles.length).toBeGreaterThan(0);
  expect(realLimits.length).toBeGreaterThan(0);
  expect(realLimits.filter((limit) => limit.stated?.fromBounds).length).toBeGreaterThan(0);
  expect(
    realLimits.some(
      (limit) =>
        limit.kind === "hook" && limit.stated?.fromBounds === false && limit.stated.reason !== ""
    )
  ).toBe(true);
  expect(realLimits.some((limit) => limit.waitsFor.length > 0 && limit.stated?.fromBounds)).toBe(
    true
  );
});

test("the scan reads every file of e2e/__tests__ with a source extension", () => {
  const prefix = "packages/dispatch/e2e/";
  const tracked = execFileSync("git", ["ls-files", "-z", `${prefix}__tests__`], {
    cwd: fileURLToPath(new URL("../../../../", import.meta.url)),
    encoding: "utf8",
    env: { PATH: process.env.PATH, GIT_OPTIONAL_LOCKS: "0" },
  })
    .split("\0")
    .filter((file) => /\.(ts|tsx|js|jsx|mjs|cjs|mts|cts)$/i.test(file))
    .map((file) => file.slice(prefix.length))
    .sort();
  expect(tracked.length).toBeGreaterThan(0);

  const hidden = "__tests__/.hidden/helper.TS";
  const dependency = "__tests__/node_modules/helper.js";
  withSources({ [hidden]: "", [dependency]: "" }, (root) => {
    const read = new Set(scannedFiles);
    expect({
      missingTracked: tracked.filter((file) => !read.has(file)),
      inScratch: testFiles(root),
    }).toEqual({ missingTracked: [], inScratch: [hidden, dependency] });
  });
});

function withSources(
  sources: Readonly<Record<string, string>>,
  read: (root: string) => void
): void {
  const root = mkdtempSync(join(tmpdir(), "row-limits-"));
  try {
    for (const [file, source] of Object.entries(sources)) {
      mkdirSync(join(root, file, ".."), { recursive: true });
      writeFileSync(join(root, file), source);
    }
    read(root);
  } finally {
    rmSync(root, { force: true, recursive: true });
  }
}

const unexplainedRow = 'import { test } from "bun:test";\ntest("planted", () => {}, 999);\n';

// The JSX text contains an unmatched backtick. Parsing the file as TypeScript instead of JSX
// would swallow the planted call. The CommonJS rows use `t` to exercise the `require` binding.
test("source files are parsed according to their extension", () => {
  const cjs = 'const { test: t } = require("bun:test");\nt("planted", () => {}, 999);\n';
  const jsx =
    'import { test } from "bun:test";\n' +
    "const element = <p>one ` tick</p>;\n" +
    'test("planted", () => element, 999);\n';
  withSources(
    {
      "__tests__/control.TSX": jsx,
      "__tests__/control.cjs": cjs,
      "__tests__/control.cts": cjs,
      "__tests__/control.js": unexplainedRow,
      "__tests__/control.jsx": jsx,
      "__tests__/control.mjs": unexplainedRow,
      "__tests__/control.mts": unexplainedRow,
      "__tests__/control.test.json": unexplainedRow,
      "__tests__/control.ts": unexplainedRow,
    },
    (root) => {
      const refused = refusedLimits(limitsOfFiles(root, testFiles(root)));
      expect(refused.map(({ limit }) => `${limit.file}:${limit.line}`)).toEqual([
        "__tests__/control.TSX:3",
        "__tests__/control.cjs:2",
        "__tests__/control.cts:2",
        "__tests__/control.js:2",
        "__tests__/control.jsx:3",
        "__tests__/control.mjs:2",
        "__tests__/control.mts:2",
        "__tests__/control.ts:2",
      ]);
    }
  );
});

test("the scan reads a source file whatever its name: one named as no test file is read", () => {
  const file = "__tests__/planted-row.ts";
  withSources({ [file]: unexplainedRow }, (root) => {
    expect(refusedLimits(limitsOfFiles(root, testFiles(root))).map(({ why }) => why)).toEqual([
      expect.stringContaining(`${file}:2 the row "planted" stops at 999`),
    ]);
  });
});

test("the scan reads a nested fixture's runnable rows", () => {
  const file = "__tests__/fixtures/sub/planted.test.ts";
  withSources({ [file]: unexplainedRow }, (root) => {
    expect(refusedLimits(limitsOfFiles(root, testFiles(root))).map(({ why }) => why)).toEqual([
      expect.stringContaining(`${file}:2 the row "planted" stops at 999`),
    ]);
  });
});

test("a control the tests read by path is the only file whose refusals the directory row allows", () => {
  const other = "__tests__/fixtures/sub/row-limits.fixture.ts";
  withSources({ [fixture]: unexplainedRow, [other]: unexplainedRow }, (root) => {
    const limits = limitsOfFiles(root, testFiles(root));
    expect(refusedLimits(limits).map(({ limit }) => limit.file)).toEqual([fixture, other]);
    expect(directoryRefusals(limits).map(({ why }) => why)).toEqual([
      expect.stringContaining(`${other}:2 the row "planted" stops at 999`),
    ]);
  });
});

// Neither a row written inside a template literal nor an ordinary call inside a hook sets a
// limit; a row's own limit beside them is read, so the scan read the planted file.
test("a number that is no row's or hook's own limit is read nowhere", () => {
  const supervisor = "__tests__/ordinary-call.ts";
  const planted = [
    'import { afterEach, test } from "bun:test";',
    "const made = { stop: (ms: number) => ms };",
    "afterEach(() => made.stop(100));",
    'test("explained", () => {},',
    "  // The planted row drives nothing and states this limit so the scan has one to read.",
    "  5_000);",
  ].join("\n");
  withSources({ [supervisor]: planted }, (root) => {
    const limits = limitsOfFiles(root, [supervisor]);
    expect(limits.map((limit) => limit.stated?.text)).toEqual(["5_000"]);
    expect(refusedLimits(limits)).toEqual([]);
  });
  const file = "__tests__/template.ts";
  const source = "const spec = `test('template', () => {}, 2_000);`;\njudge(2_000);\n";
  withSources({ [file]: source }, (root) => {
    expect(limitsOfFiles(root, [file])).toEqual([]);
  });
});

test("a parameter typed as a callback is a body, not a wall-clock limit", () => {
  const file = "__tests__/rows-with-parameters.ts";
  const source = [
    'import { test } from "bun:test";',
    "function wrapped(skip: boolean) {",
    "  return (name: string, body: () => Promise<void>) => test.skipIf(skip)(name, body, 999);",
    "}",
    "function other(body: number) {",
    '  test("numeric parameter", () => {}, body);',
    "}",
  ].join("\n");
  withSources({ [file]: source }, (root) => {
    expect(limitsOfFiles(root, [file]).map(({ line, stated }) => [line, stated?.text])).toEqual([
      [3, "999"],
      [6, "body"],
    ]);
  });
});

test("a direct Playwright import is not a Bun global", () => {
  const file = "__tests__/mixed.ts";
  const source = [
    'import { test, test as it } from "@playwright/test";',
    'import { test as bunRow } from "bun:test";',
    'test.skip(condition, "not a Bun limit");',
    'it("Playwright row", importedBody);',
    'bunRow("Bun row", () => {}, 999);',
  ].join("\n");
  withSources({ [file]: source }, (root) => {
    expect(limitsOfFiles(root, [file]).map(({ line, stated }) => [line, stated?.text])).toEqual([
      [5, "999"],
    ]);
  });
});

test("every wall-clock limit of the directory is derived or says what it drives", () => {
  expect(realRefused.map(({ why }) => why)).toEqual([]);
});

// Each limit of this fixture is written in a spelling `bun test` honours beyond a bare `test`,
// `it`, hook and `setDefaultTimeout`, and the fixture's header carries the measurement behind
// each. R5 of the spec asks for the limit "in any spelling Bun accepts", so each one is read and
// refused on its own line: `jest.setTimeout`, a renamed `test`, a renamed `setDefaultTimeout`,
// `onTestFinished`, an options object named before the body, a row reached through a `const`
// bound to a `const` bound to `test`, rows reached through a name destructured off
// `await import("bun:test")`, a name bound to it, and a name bound to `require("bun:test")`, and
// a row reached through a `const` bound to a name the file binds to `test` on a later line, which
// one pass over the bindings in source order does not read.
test("a limit Bun honours under a spelling of its own is refused like any other", () => {
  const lines = [26, 28, 30, 33, 38, 42, 45, 48, 51, 59];
  const refused = refusedLimits(limitsOfFiles(e2eDirectory, [spellings]));
  expect(refused.map((refusal) => refusal.limit.line)).toEqual(lines);
  expect(refused.map((refusal) => refusal.limit.kind)).toEqual([
    "file",
    "row",
    "file",
    "hook",
    "row",
    "row",
    "row",
    "row",
    "row",
    "row",
  ]);
  for (const refusal of refused) {
    expect(refusal.why).toStartWith(`${spellings}:${refusal.limit.line} `);
  }
  expect(refused[3].why).toStartWith(`${spellings}:33 the hook onTestFinished stops at 90_000`);
  expect(refused[4].why).toStartWith(
    `${spellings}:38 the row "a row whose options are a name" stops at options under`
  );
  expect(refused[5].why).toStartWith(
    `${spellings}:42 the row "a row declared through a name bound to a name bound to \`test\`"`
  );
  expect(refused[6].why).toStartWith(
    `${spellings}:45 the row "a row declared through a name destructured off the module"`
  );
  expect(refused[9].why).toStartWith(
    `${spellings}:59 the row "a row declared through a name bound to a name bound below it"`
  );
});

// One planted limit of every place a limit is written, none of them a `rowLimit` call and none
// of them under a reason: a literal, a name the file binds, a name it imports, the `timeout` of
// a row's options object, `it`, the two forms a row is reached through here, a hook's own
// second argument, a hook's options object, and the file's own `setDefaultTimeout`.
test("a limit that is neither derived nor explained is refused, wherever it is written", () => {
  const spellings = [43, 45, 47, 49, 51, 53, 55, 57, 59, 61];
  const refused = refusedLimits(spellings.map(planted));
  expect(refused.map((refusal) => refusal.limit.line)).toEqual(spellings);
  for (const refusal of refused) {
    // Every refusal names the file and the line, what states the limit, and the two ways out.
    expect(refusal.why).toStartWith(`${fixture}:${refusal.limit.line} `);
    expect(refusal.why).toContain(refusal.limit.title);
    expect(refusal.why).toContain("call `rowLimit(...)` naming the bounded children");
    expect(refusal.why).toContain("give the limit a line of its own");
  }
  expect(refused[1].why).toStartWith(
    `${fixture}:45 the row "a row whose limit is a literal" stops at 90_000, which is no call of`
  );
  expect(planted(47).stated?.text).toBe("planted");
  expect(planted(49).stated?.text).toBe("minimumReasonWords");
  expect(planted(51).stated?.text).toBe("90_000");
  expect(planted(59).kind).toBe("hook");
  expect(refused[8].why).toStartWith(`${fixture}:59 the hook beforeAll stops at 60_000`);
  expect(refused[0].why).toStartWith(`${fixture}:43 the file's own setDefaultTimeout`);
});

// A modifier of `test` written as a plain property access - `skip` here, and `only`, `todo` and
// `failing` beside it - declares a row Bun takes a limit from like any other, and a reading that
// knew `test` and `test.skipIf(<x>)` alone passed every one of them over. The callee is walked
// down to the identifier it is reached from, so this plant stands for every modifier at once.
test("a limit stated through a modifier of `test` is read like any other row's", () => {
  expect(planted(81).kind).toBe("row");
  expect(planted(81).stated?.text).toBe("90_000");
  const refused = refusedLimits([planted(81)]);
  expect(refused.map((refusal) => refusal.limit.line)).toEqual([81]);
  expect(refused[0].why).toStartWith(
    `${fixture}:81 the row "a row declared through \`skip\`" stops at 90_000, which is no call of`
  );
});

// The one way out that needs no prose, planted both ways: a call of the name this fixture binds
// `rowLimit` to is a limit read from the bounds, and the fixture's own `rowLimit`, which that
// import does not bind, is no such call at all. The alias here is `boundedBy` rather than the
// `rowLimit` every test file uses, so this row fails on a reading that matched the word.
test("a rowLimit is read from the import, and a same-named local function is not", () => {
  expect(planted(79).stated?.text).toBe('boundedBy("short")');
  expect(planted(79).stated?.fromBounds).toBe(true);
  expect(refusedLimits([planted(79)])).toEqual([]);

  expect(planted(73).stated?.text).toBe("rowLimit(90_000)");
  expect(planted(73).stated?.fromBounds).toBe(false);
  const refused = refusedLimits([planted(73), planted(79)]);
  expect(refused.map((refusal) => refusal.limit.line)).toEqual([73]);
  expect(refused[0].why).toStartWith(
    `${fixture}:73 the row "a row whose rowLimit is this file's own" stops at rowLimit(90_000)`
  );
});

// Where the reason has to stand, and how much of a sentence it has to be. A line of its own
// above the limit is kept; `// too short` is refused for saying too little rather than for
// saying nothing, so that failure reads differently from the others; a sentence one blank line
// further up is a sentence the reader of the limit does not see; and one trailing the limit is
// the half a line that is left after it.
test("a reason is read on the line above the limit, and only where it says enough", () => {
  expect(planted(77).stated?.reason).toStartWith("This row starts a server of its own");
  expect(refusedLimits([planted(77)])).toEqual([]);

  const refused = refusedLimits([planted(64), planted(69), planted(71), planted(77)]);
  expect(refused.map((refusal) => refusal.limit.line)).toEqual([64, 69, 71]);
  expect(refused[0].why).toContain(`stops at 90_000 under "too short", which is 2 words`);
  expect(refused[0].why).toContain(`the rule asks for ${minimumReasonWords}`);
  expect(planted(69).stated?.reason).toBe("");
  expect(planted(71).stated?.reason).toBe("");
  expect(refused[2].why).toContain("has no reason on the line above it");
});

// A row that waits for a bounded child and states no limit runs under the lane's `--timeout
// 60000`, which ties with the `short` bound and falls below every other, so the row's clock can
// fire first and the failure names no child. The fixture plants a row that waits through a
// function of its own and states no limit, a hook that calls `runBounded` itself and states
// none, a row that waits under a number and a reason, and a row that states `rowLimit`, which is
// the one of the four that passes: a reason is the way out for a row that drives a process.
test("a row or hook that waits for a bounded child states its limit as a rowLimit call", () => {
  expect(planted(89).stated).toBeUndefined();
  expect(planted(89).waitsFor).toEqual(["`startsAChild` (which waits for `runBounded`)"]);
  expect(planted(93).kind).toBe("hook");
  expect(planted(93).waitsFor).toEqual(["`runBounded`"]);
  expect(planted(97).stated?.reason).toStartWith("This row starts a server of its own");
  expect(planted(99).waitsFor).toEqual(["`runBounded`"]);
  expect(refusedLimits([planted(99)])).toEqual([]);

  const refused = refusedLimits([planted(89), planted(93), planted(97), planted(99)]);
  expect(refused.map((refusal) => refusal.limit.line)).toEqual([89, 93, 97]);
  expect(refused[0].why).toStartWith(
    `${fixture}:89 the row "a row that waits for a bounded child and states no limit" waits ` +
      "for `startsAChild` (which waits for `runBounded`) and states no limit"
  );
  expect(refused[1].why).toStartWith(
    `${fixture}:93 the hook afterEach waits for \`runBounded\` and states no limit`
  );
  expect(refused[2].why).toStartWith(
    `${fixture}:97 the row "a row that waits for a bounded child under a reason" stops at ` +
      "90_000, which is no call of `rowLimit`, and waits for `runBounded`"
  );
  for (const refusal of refused) {
    expect(refusal.why).toContain("state `rowLimit(...)` naming the bounded children");
  }
});

// `whether` and `eventually` read a state until the `short` bound has passed, so a row that calls
// one and states no limit runs under the lane's `--timeout 60000`, which ties with that bound,
// and the row's clock can fire first and the failure names no state. The fixture plants a row
// that calls each and states no limit, both refused, and one under `rowLimit("short")`, which
// passes. No real row that polls is refused, whether its own `rowLimit` or its file's covers it.
test("a row that polls with whether or eventually states a rowLimit of the short bound", () => {
  expect(planted(171).waitsFor).toEqual(["`eventually`"]);
  expect(planted(171).bound).toBe("short");
  expect(planted(175).waitsFor).toEqual(["`whether`"]);
  expect(planted(175).bound).toBe("short");
  expect(planted(184).waitsFor).toEqual(["`eventually`"]);

  const refused = refusedLimits([planted(171), planted(175), planted(184)]);
  expect(refused.map((refusal) => refusal.limit.line)).toEqual([171, 175]);
  expect(refused[0].why).toStartWith(
    `${fixture}:171 the row "a row that polls with eventually and states no limit" waits for ` +
      "`eventually` and states no limit"
  );
  expect(refused[1].why).toStartWith(
    `${fixture}:175 the row "a row that polls with whether and states no limit" waits for ` +
      "`whether` and states no limit"
  );

  const polling = realLimits.filter((limit) =>
    limit.waitsFor.some((wait) => wait.includes("`eventually`") || wait.includes("`whether`"))
  );
  // The files that poll hold at least these four; a correctly bounded polling row in a new file
  // adds one and breaks nothing here.
  expect([...new Set(polling.map((limit) => limit.file))]).toEqual(
    expect.arrayContaining([
      "__tests__/bounded-subprocess.test.ts",
      "__tests__/local-instance-support.test.ts",
      "__tests__/psql-session.test.ts",
      "__tests__/round-robin-proxy.test.ts",
    ])
  );
  expect(realRefused.filter((refusal) => polling.includes(refusal.limit))).toEqual([]);
});

// Bun applies a file's own `setDefaultTimeout` to every row and hook registered after the call,
// so a `rowLimit` there is the limit of each waiting row after it that states none, and a number
// there is not. The file is planted in a scratch directory, its row after the call, because the
// fixture's own `setDefaultTimeout` is a number.
// The refusal of a row under no `rowLimit` names the clock that stops it and what the scan read -
// the bound the row waits for and `rowLimit` of it - and claims no order of clocks, whatever the
// file writes: a number below the bound, above it, at `rowLimit` of it, an expression, a `0`,
// which sets no clock, or nothing, which leaves the row to the lane's `--timeout`.
test("a file's own rowLimit states the limit of each waiting row that states none", () => {
  const root = mkdtempSync(join(tmpdir(), "row-limits-file-wide-"));
  try {
    const file = "__tests__/waits.test.ts";
    const refusedUnder = (fileLimit: string | undefined) => {
      const source = [
        'import { setDefaultTimeout, test } from "bun:test";',
        'import { rowLimit, runBounded } from "./bounded-subprocess";',
        ...(fileLimit === undefined ? [] : [`setDefaultTimeout(${fileLimit});`]),
        'test("waits", () => runBounded({ argv: ["true"], bound: "short", from: "" }));',
        "",
      ];
      writeFileSync(join(root, file), source.join("\n"));
      return refusedLimits(limitsOfFiles(root, [file]));
    };
    mkdirSync(join(root, "__tests__"));
    expect(refusedUnder('rowLimit("short")')).toEqual([]);

    const remedy =
      "state `rowLimit(...)` naming the bounded children and the polls the row waits for - as " +
      "its own limit, or as a file-wide `setDefaultTimeout` written before the row - so the " +
      "limit is read from their bounds, fires after theirs and moves when they move.";
    const reads =
      '; it waits under the `short` bound of 60000 ms, and `rowLimit("short")` is 90000 ms: ';
    const stoppedBy = (fileLimit: string) =>
      `${file}:4 the row "waits" waits for \`runBounded\` and states no limit, so the file's own ` +
      `setDefaultTimeout on line 3 stops it at ${fileLimit}${reads}${remedy}`;

    const fileLimits = ["30_000", "60_000", "61_000", "70_000", "89_999", "90_000", "60 * 1_000"];
    for (const fileLimit of fileLimits) {
      const refused = refusedUnder(fileLimit);
      expect(refused.map((refusal) => refusal.limit.line)).toEqual([3, 4]);
      expect(refused[1].why).toBe(stoppedBy(fileLimit));
    }

    const zero = refusedUnder("0");
    expect(zero.map((refusal) => refusal.limit.line)).toEqual([3, 4]);
    expect(zero[0].why).toBe(
      `${file}:3 the file's own setDefaultTimeout writes 0, which sets no clock for the rows ` +
        "registered after it. That 0 is no call of `rowLimit` and has no reason on the line above " +
        "it: call `rowLimit(...)` naming the bounded children the rows and hooks registered after " +
        "it wait for, so the limit is read from their bounds and moves when they move; or, where " +
        "the rows and hooks registered after it drive a process rather than waiting for one, give " +
        "the limit a line of its own and write the sentence that says what it drives and why that " +
        "long is enough as a comment on the line directly above it."
    );
    expect(zero[1].why).toBe(
      `${file}:4 the row "waits" waits for \`runBounded\` and states no limit, so the file's own ` +
        "setDefaultTimeout on line 3 writes 0, which sets no clock, not even the lane's " +
        `\`--timeout\`, for the rows registered after it${reads}${remedy}`
    );

    const none = refusedUnder(undefined);
    expect(none.map((refusal) => refusal.limit.line)).toEqual([3]);
    expect(none[0].why).toBe(
      `${file}:3 the row "waits" waits for \`runBounded\` and states no limit, so the lane's ` +
        `\`--timeout\` stops it${reads}${remedy}`
    );
  } finally {
    rmSync(root, { force: true, recursive: true });
  }
});

// The shape the listing files write: a listing started at module load,
// `const lane = retained(listing(...))`, and awaited in a row, whose body then holds no call of
// `listing` at all. The fixture plants that name awaited by a row that states no limit, by a row
// under a number and a reason, and by a row under `rowLimit("listing")`, the one of the three that
// passes; and a row that names `runBounded` as a value and calls nothing, which waits for nothing
// and is recorded nowhere, because a bare reference to a bounded export is no wait.
test("a row that awaits a name bound to a listing waits for that listing", () => {
  const waits = ["`startedListing` (which waits for `listing`)"];
  expect(planted(109).stated).toBeUndefined();
  expect(planted(109).waitsFor).toEqual(waits);
  expect(planted(115).stated?.reason).toStartWith("This row starts a server of its own");
  expect(planted(115).waitsFor).toEqual(waits);
  expect(planted(135).waitsFor).toEqual(waits);
  expect(planted(135).bound).toBe("listing");
  expect(fixtureLimits.filter((limit) => limit.line === 140)).toEqual([]);

  const refused = refusedLimits([planted(109), planted(115), planted(135)]);
  expect(refused.map((refusal) => refusal.limit.line)).toEqual([109, 115]);
  expect(refused[0].why).toStartWith(
    `${fixture}:109 the row "a row that awaits a listing started at module load and states no ` +
      'limit" waits for `startedListing` (which waits for `listing`) and states no limit'
  );
  expect(refused[1].why).toStartWith(
    `${fixture}:115 the row "a row that awaits a module-load listing under a reason" stops at ` +
      "90_000, which is no call of `rowLimit`, and waits for `startedListing` (which waits for " +
      "`listing`)"
  );
});

// The same shape with the listing started by a hook: `let assigned;` and
// `beforeAll(() => { assigned = retained(listing(...)); }, rowLimit("listing"))`. The hook calls
// `listing` itself, so it waits for that listing and states `rowLimit("listing")`, and the name
// it writes to is no wait of its. A row that awaits the assigned name waits for the listing as a
// row that awaits a bound one does: under no limit it is refused, under `rowLimit("listing")` it
// passes, and under `rowLimit("short")` it falls short of the `listing` bound.
test("a row that awaits a name assigned to a listing waits for that listing", () => {
  const waits = ["`assigned` (which waits for `listing`)"];
  expect(planted(149).kind).toBe("hook");
  expect(planted(149).waitsFor).toEqual(["`listing`"]);
  expect(planted(149).bound).toBe("listing");
  expect(planted(151).stated).toBeUndefined();
  expect(planted(151).waitsFor).toEqual(waits);
  expect(planted(160).waitsFor).toEqual(waits);
  expect(planted(160).bound).toBe("listing");
  expect(planted(168).bound).toBe("listing");

  const refused = refusedLimits([planted(149), planted(151), planted(160), planted(168)]);
  expect(refused.map((refusal) => refusal.limit.line)).toEqual([151, 168]);
  expect(refused[0].why).toStartWith(
    `${fixture}:151 the row "a row that awaits an assigned listing and states no limit" waits ` +
      "for `assigned` (which waits for `listing`) and states no limit"
  );
  expect(refused[1].why).toStartWith(
    `${fixture}:168 the row "a row that awaits an assigned listing under the short bound" stops ` +
      'at boundedBy("short"), 90000 ms, and waits for `assigned` (which waits for `listing`), ' +
      'under the `listing` bound of 360000 ms: the row needs `rowLimit("listing")`'
  );
});

// The listing files cover both calls in the row body and waits on listings started at module load.
// Every such row is read as waiting for a listing under the `listing` bound.
test("the rows of the listing files are read as waiting for their listings", () => {
  const listingFiles = [
    "__tests__/no-browser-rows.test.ts",
    "__tests__/pull-request-lane.test.ts",
    "__tests__/row-configurations.test.ts",
  ];
  const rows = realLimits.filter(
    (limit) => listingFiles.includes(limit.file) && limit.stated?.fromBounds
  );
  const listings = rows.map(({ file, kind, bound, waitsFor }) => {
    expect(kind).toBe("row");
    expect(bound).toBe("listing");
    if (waitsFor.length === 1 && waitsFor[0] === "`listing`") return `${file} (direct listing)`;
    expect(waitsFor.length).toBeGreaterThan(0);
    for (const wait of waitsFor) expect(wait).toEndWith("(which waits for `listing`)");
    return file;
  });
  expect(listings).toEqual([
    "__tests__/no-browser-rows.test.ts",
    "__tests__/pull-request-lane.test.ts",
    "__tests__/pull-request-lane.test.ts",
    "__tests__/pull-request-lane.test.ts",
    "__tests__/row-configurations.test.ts (direct listing)", // The invalid report tag.
    "__tests__/row-configurations.test.ts (direct listing)", // With and without each job tag.
    "__tests__/row-configurations.test.ts",
    "__tests__/row-configurations.test.ts",
    // The bus project's row: the bus files run in that project and in no other.
    "__tests__/row-configurations.test.ts",
  ]);
});

// A `rowLimit` is held to the bound of what its row waits for, where the scan reads that bound:
// the fixture plants a `listing` call and a `runBounded` naming the `listing` bound, each under
// `rowLimit("short")`, which falls short of it, beside the row under `rowLimit("short")` that
// waits for a `short` child and the row under `rowLimit("listing")` that awaits a listing.
test("a rowLimit below the bound of what its row waits for is refused", () => {
  expect(planted(122).waitsFor).toEqual(["`listing`"]);
  expect(planted(122).bound).toBe("listing");
  expect(planted(122).stated?.total).toBe(90_000);
  expect(planted(129).bound).toBe("listing");
  expect(planted(99).bound).toBe("short");

  const refused = refusedLimits([planted(99), planted(122), planted(129), planted(135)]);
  expect(refused.map((refusal) => refusal.limit.line)).toEqual([122, 129]);
  // Whole, so a claim of which clock fires first cannot come back after the needed total.
  const needs =
    'the row needs `rowLimit("listing")`, 390000 ms, at the least. Name in `rowLimit(...)` ' +
    "every bounded child and every poll the row waits for, so the limit is read from their bounds.";
  expect(refused[0].why).toBe(
    `${fixture}:122 the row "a row that calls a listing under the short bound" stops at ` +
      'boundedBy("short"), 90000 ms, and waits for `listing`, under the `listing` bound of ' +
      `360000 ms: ${needs}`
  );
  expect(refused[1].why).toBe(
    `${fixture}:129 the row "a row whose runBounded names a bound its rowLimit falls short of" ` +
      'stops at boundedBy("short"), 90000 ms, and waits for `runBounded`, under the `listing` ' +
      `bound of 360000 ms: ${needs}`
  );
});

// A file's own `rowLimit` stands for each waiting row of the file that states none, so it is
// held to those rows' bounds as a row's own is. Where the scan reads no total - a spread
// argument - or no bound - a `bound:` the call computes - the names are not checked, and the
// limit is taken as stated. Each shape is a file of its own in a scratch directory, because the
// fixture's own `setDefaultTimeout` is a number.
test("a file's own rowLimit is held to the bound of each waiting row it stands for", () => {
  const root = mkdtempSync(join(tmpdir(), "row-limits-bound-"));
  try {
    mkdirSync(join(root, "__tests__"));
    const plant = (name: string, lines: readonly string[]): string => {
      const file = `__tests__/${name}.test.ts`;
      const header = [
        'import { setDefaultTimeout, test } from "bun:test";',
        'import { rowLimit, runBounded } from "./bounded-subprocess";',
        'import { listing, retained } from "./playwright-listing";',
        'const lane = retained(listing(import.meta.url, "e2e/playwright.config.ts", {}));',
      ];
      writeFileSync(join(root, file), [...header, ...lines, ""].join("\n"));
      return file;
    };
    const awaiting = ['test("awaits", async () => {', "  await lane;", "});"];
    const short = plant("short", ['setDefaultTimeout(rowLimit("short"));', ...awaiting]);
    const long = plant("long", ['setDefaultTimeout(rowLimit("listing"));', ...awaiting]);
    const unread = plant("unread", [
      'test("spread", () => lane, rowLimit(...(["short"] as const)));',
      'const chosen = "listing";',
      'const run = () => runBounded({ argv: [], bound: chosen, from: "" });',
      'test("computed", () => run(), rowLimit("short"));',
    ]);

    const refused = refusedLimits(limitsOfFiles(root, [short, long, unread]));
    expect(refused.map((refusal) => `${refusal.limit.file}:${refusal.limit.line}`)).toEqual([
      `${short}:6`,
    ]);
    expect(refused[0].why).toBe(
      `${short}:6 the row "awaits" states no limit of its own, so the file's own ` +
        'setDefaultTimeout on line 5 stops it at rowLimit("short"), 90000 ms, and waits for ' +
        "`lane` (which waits for `listing`), under the `listing` bound of 360000 ms: the row " +
        'needs `rowLimit("listing")`, 390000 ms, at the least. Name in `rowLimit(...)` every ' +
        "bounded child and every poll the row waits for, so the limit is read from their bounds."
    );
  } finally {
    rmSync(root, { force: true, recursive: true });
  }
});

// A file reaches the bounded modules through `import()` and `require` as well as an import
// declaration. The fixture plants a name destructured off `await import(...)`; this plants a
// namespace bound to `await import(...)` and a name destructured off `require(...)` under a name
// of its own, each called by a row that states no limit.
test("a bounded export reached through import() or require is read as an imported one", () => {
  const root = mkdtempSync(join(tmpdir(), "row-limits-loaded-"));
  try {
    const file = "__tests__/loaded.test.ts";
    mkdirSync(join(root, "__tests__"));
    writeFileSync(
      join(root, file),
      [
        'import { test } from "bun:test";',
        'const bounded = await import("./bounded-subprocess");',
        'const { listing: list } = require("./playwright-listing");',
        'test("namespace", () => bounded.runBounded({ argv: [], bound: "short", from: "" }));',
        'test("required", () => list(import.meta.url, "e2e/playwright.config.ts", {}));',
        "",
      ].join("\n")
    );
    const limits = limitsOfFiles(root, [file]);
    expect(limits.map((limit) => limit.waitsFor)).toEqual([["`bounded.runBounded`"], ["`list`"]]);
    expect(limits.map((limit) => limit.bound)).toEqual(["short", "listing"]);
    expect(refusedLimits(limits).map((refusal) => refusal.limit.line)).toEqual([4, 5]);
  } finally {
    rmSync(root, { force: true, recursive: true });
  }
});

// The evidence a reader of CI records for this check. It prints the result the rule's own test
// asserts, so the line is there only when the rule held in this run.
test("the directory's limits are reported for the record", () => {
  if (realRefused.length === 0) {
    const stated = realLimits.filter(
      (limit) => !controls.has(limit.file) && limit.stated !== undefined
    );
    const derived = stated.filter((limit) => limit.stated?.fromBounds).length;
    console.log(
      `row limits: scanned ${scannedFiles.length} source files and found ${stated.length} ` +
        `wall-clock limits outside the controls in ${new Set(stated.map((limit) => limit.file)).size} files; ` +
        `${derived} are read from the bounds through \`rowLimit\` and the other ` +
        `${stated.length - derived} carry a reason of at least ${minimumReasonWords} words ` +
        "on the line above them."
    );
  }
  expect(realRefused).toEqual([]);
});
