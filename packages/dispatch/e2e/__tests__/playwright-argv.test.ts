/** `e2e/playwright-argv.ts`'s classification, against the help of the Playwright this checkout
 *  installs.
 *
 *  A reader of a command line takes its rule from that classification. A raise of Playwright that
 *  adds, renames, drops or reclassifies an option that takes a value moves every such reading
 *  silently, and each answers wrongly in a direction nobody looks at: a run given the stubbed
 *  layer's answer meets no stack, a command that names a wall-clock file with no project is
 *  refused or let through on the wrong token, and a run starts the real secrets broker it cannot
 *  reach, or leaves out the one a spec it runs needs.
 *
 *  Which options take a value is a fact about another program's interface, so this checkout
 *  cannot derive it - it can only read it where that program states it and keep the reading
 *  honest. A measured set in the module, behind a row here that re-reads `bunx playwright test
 *  --help` and compares, is that durable form: the module stays a plain constant every caller
 *  can read without spawning anything, and the day the fact changes a test fails instead of a
 *  run.
 */

import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { listsRows, optionThatEnds, optionValueClasses, valuesTakenAt } from "../playwright-argv";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** One option of the help's own option list. `names` holds every spelling the help prints for it,
 *  the short one included; `value` is how the help writes what it takes. */
interface HelpOption {
  readonly names: readonly string[];
  readonly value: "none" | "optional" | "required" | "variadic";
}

/** The option list of `bunx playwright test --help`.
 *
 *  The help prints one option per line, two spaces in, as its spellings and then its value -
 *  `-g, --grep <grep>`, `--debug [mode]`, `--project <project-name...>`, `--ui` - and at least
 *  two spaces before the description. A description that wraps is indented far enough that no
 *  continuation line starts with a dash in column 3, so the signature of each line is all this
 *  reads. */
async function helpOptions(): Promise<readonly HelpOption[]> {
  const { code, named, stderr, stdout } = await runBounded({
    argv: ["bunx", "playwright", "test", "--help"],
    bound: "short",
    cwd: dispatchPackage,
    from: import.meta.url,
  });
  expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
  const options: HelpOption[] = [];
  for (const line of stdout.split("\n")) {
    const signature = /^ {2}(-\S.*?)(?: {2,}|\s*$)/.exec(line)?.[1];
    if (signature === undefined) continue;
    const names = signature.split(/[\s,]+/).filter((token) => /^-{1,2}[A-Za-z][\w-]*$/.test(token));
    if (names.length === 0) continue;
    const value = signature.endsWith("...>")
      ? "variadic"
      : signature.endsWith(">")
        ? "required"
        : signature.endsWith("]")
          ? "optional"
          : "none";
    options.push({ names, value });
  }
  return options;
}

test(
  "every option the help writes with a value is in its own class, in both spellings",
  async () => {
    const options = await helpOptions();
    // A help this read nothing out of would make every assertion below vacuous.
    expect(options.length).toBeGreaterThan(20);
    expect(options.flatMap(({ names }) => names)).toContain("--grep");

    const spellings = (value: HelpOption["value"]) =>
      options
        .filter((option) => option.value === value)
        .flatMap(({ names }) => names)
        .sort();
    // Each class separately: an option the help moved from one to another fails here, where a
    // single flat set of everything that takes a value would still hold it.
    expect(spellings("required")).toEqual([...optionValueClasses.required].sort());
    expect(spellings("optional")).toEqual([...optionValueClasses.optional].sort());
    expect(spellings("variadic")).toEqual([...optionValueClasses.variadic].sort());
  },
  rowLimit("short")
);

test("a required-value option takes the next token whatever it looks like", () => {
  expect(valuesTakenAt(["--grep", "--ui", "--list"], 0)).toBe(1);
  expect(valuesTakenAt(["--output", "--project=stub", "e2e/smoke.e2e.ts"], 0)).toBe(1);
  // Nothing to take: the parser would refuse the line, and a reader of it runs off no end.
  expect(valuesTakenAt(["--grep"], 0)).toBe(0);
});

test("an optional-value option takes the next token only when it does not read as an option", () => {
  expect(valuesTakenAt(["--shuffle", "--ui", "--list"], 0)).toBe(0);
  expect(valuesTakenAt(["--shuffle", "e2e/claim.e2e.ts"], 0)).toBe(1);
  expect(valuesTakenAt(["--only-changed", "e2e/claim.e2e.ts"], 0)).toBe(1);
  // Commander reads a lone `-` and a negative number as values, not options.
  expect(valuesTakenAt(["--shuffle", "-", "e2e/claim.e2e.ts"], 0)).toBe(1);
  expect(valuesTakenAt(["--shuffle", "-5", "e2e/claim.e2e.ts"], 0)).toBe(1);
});

test("a variadic option takes its first value like a required one and stops at the next option", () => {
  expect(valuesTakenAt(["--project", "--ui", "--list"], 0)).toBe(1);
  expect(valuesTakenAt(["--project", "chromium", "firefox", "--list"], 0)).toBe(2);
  expect(valuesTakenAt(["--project", "chromium", "firefox"], 0)).toBe(2);
  expect(valuesTakenAt(["--project", "chromium", "-", "-1.5", "--list"], 0)).toBe(3);
});

test("a flag, a self-contained `--name=value` and a positional take nothing", () => {
  expect(valuesTakenAt(["--list", "--ui"], 0)).toBe(0);
  expect(valuesTakenAt(["--grep=--ui", "--list"], 0)).toBe(0);
  expect(valuesTakenAt(["e2e/smoke.e2e.ts", "--list"], 0)).toBe(0);
  expect(valuesTakenAt(["--", "--ui", "--list"], 0)).toBe(0);
});

// Commander reads a cluster such as `-xg` letter by letter: a flag letter is read and the walk goes
// on, and a letter that takes a value takes the rest of the token as that value, or the tokens
// after it when it is the last letter. `e2e/playwright-argv.ts` holds the listings these rows rest
// on.
test("a short option that ends its cluster takes what it would take standing alone", () => {
  expect(valuesTakenAt(["-xg", "a live broker session"], 0)).toBe(1);
  expect(valuesTakenAt(["-xg", "--ui", "--list"], 0)).toBe(1);
  expect(valuesTakenAt(["-xj", "1"], 0)).toBe(1);
  expect(valuesTakenAt(["-xu", "e2e/claim.e2e.ts"], 0)).toBe(1);
  expect(valuesTakenAt(["-xu", "--list"], 0)).toBe(0);
  // Playwright refuses a letter that is no option of its own (`unknown option '-zg'`) and runs
  // nothing. This reads such a letter as a flag, as the scan of `e2e/visual-run.sh` does.
  expect(valuesTakenAt(["-zg", "t"], 0)).toBe(1);
});

test("a short option inside its cluster takes the rest of the token and nothing after it", () => {
  expect(valuesTakenAt(["-gbroker-approval", "e2e/rich-list-tab.e2e.ts"], 0)).toBe(0);
  expect(valuesTakenAt(["-xgbroker-approval", "e2e/rich-list-tab.e2e.ts"], 0)).toBe(0);
  // `-u` takes `j` as its mode, so no `-j` is read and the `1` is a positional.
  expect(valuesTakenAt(["-uj", "1"], 0)).toBe(0);
});

// After a flag letter commander reads the rest of the token again as a token of its own,
// `-<rest>` (`activeGroup`, playwright-core/lib/utilsBundle.js:55126 at playwright 1.64.1), so a
// rest that begins with a dash is a long option or the separator.
test("a cluster ends in the token commander reads after its flag letters", () => {
  expect(optionThatEnds("-xg")).toBe("-g");
  expect(optionThatEnds("-x-output")).toBe("--output");
  expect(optionThatEnds("-x-ui")).toBe("--ui");
  expect(optionThatEnds("-x-")).toBe("--");
  // `-x3` is `-x` and the negative number `-3`, which commander reads as a positional.
  expect(optionThatEnds("-x3")).toBe("-3");
  // A letter that takes a value takes the rest of the token, and the cluster ends in no option.
  expect(optionThatEnds("-gbroker-approval")).toBeUndefined();
  expect(optionThatEnds("-xgbroker-approval")).toBeUndefined();
  expect(optionThatEnds("-uj")).toBeUndefined();
  // A token that is no cluster is read as it stands, a negative number included.
  for (const token of ["--output", "-g", "-", "-3", "-1.5", "e2e/claim.e2e.ts"]) {
    expect(optionThatEnds(token)).toBe(token);
  }
});

test("a cluster that ends in a long option takes what that option takes", () => {
  // `-x-output other-row` is `-x --output other-row`: `other-row` is the output directory.
  expect(valuesTakenAt(["-x-output", "other-row"], 0)).toBe(1);
  expect(valuesTakenAt(["-x-project", "chromium", "firefox", "--list"], 0)).toBe(2);
  // `--ui` and the separator take nothing.
  expect(valuesTakenAt(["-x-ui", "other-row"], 0)).toBe(0);
  expect(valuesTakenAt(["-x-", "--grep", "other-row"], 0)).toBe(0);
});

test("list mode reads clustered flags and separators without reading option values as flags", () => {
  expect(listsRows(["-x-list"])).toBe(true);
  expect(listsRows(["-x-", "--list"])).toBe(false);
  expect(listsRows(["-xg", "--list"])).toBe(false);
  expect(listsRows(["-x-output", "--list"])).toBe(false);
  expect(listsRows(["--grep", "-x-list"])).toBe(false);
  expect(listsRows(["--grep", "-x-", "--list"])).toBe(true);
  expect(listsRows(["-xg--list"])).toBe(false);
  expect(listsRows(["-xg--list", "--list"])).toBe(true);
});
