/** The timing file a Playwright command names without the project that runs it, and its kind,
 *  read as `e2e/playwright.config.ts` reads them before it refuses such a command
 *  (`e2e/configurations.ts`'s `timingFileWithoutProject`).
 *
 *  Both directions cost a reader something, and only one of them is loud. A command the reader
 *  misses runs no row of the file the person named - for example, Playwright answers "No tests
 *  found", or drops a filter written after a `--` and runs the whole default selection instead -
 *  and no such answer names a cure, which is the whole reason the refusal exists (INFRA-1280). A
 *  command the reader answers for where Playwright would have run it is refused for nothing,
 *  and the rows below are the shapes that invite that reading: an option whose value is a file
 *  name or a grep, a `--` the filter sits behind, a user-interface run, which lists the
 *  non-default projects and lets a file filter select their rows, a filter holding part of a
 *  wall-clock name rather than the whole of it, and an argv that is not a Playwright command
 *  line at all.
 *
 *  The user-interface carve-out pulls the other way, and the rows hold both of its edges: a
 *  `--ui` an option swallowed (`--grep --ui <file>`) and a `--ui` behind the `--` are no
 *  user-interface run and the file is refused, while a `--ui` written after the file is one and
 *  the file is left alone.
 *
 *  A `--` is two things, and the rows hold both: the separator the scan ends at, and some
 *  option's own value, which it steps over. `--grep -- <file>` is the second, so the scan goes
 *  on past that `--` to the file and refuses it, and `<file> --grep -- --ui` is the second
 *  again, so the `--ui` past that `--` is the mode and the file is left alone.
 *
 *  Every row is a command a person or CI can type, written as the whole `process.argv` the
 *  Playwright process reads: the executable, the script, the `test` command word and the rest
 *  (`playwrightArgv`, `playwright-listing.ts`).
 */
import { describe, expect, test } from "bun:test";

import {
  clockSpecPattern,
  detailsAckFileOnCommandLine,
  detailsAckSpecPattern,
  type TimingFile,
  timingFileWithoutProject,
  viewAckTimingSpecPattern,
} from "../configurations";
import { optionValueClasses } from "../playwright-argv";
import { playwrightArgv } from "./playwright-listing";

const clockFile = "e2e/heavy-bodies.e2e.ts";

/** The answer for `file`, a wall-clock file named with no project. */
function wallClock(file: string): TimingFile {
  return { file, kind: "wall-clock" };
}

const refused: readonly { title: string; argv: readonly string[]; answer: TimingFile }[] = [
  {
    title: "the path of a wall-clock spec, which is what a person copies out of the suite",
    argv: playwrightArgv("e2e/heavy-bodies.e2e.ts"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "that spec's bare name, which Playwright matches against the whole path",
    argv: playwrightArgv("heavy-bodies"),
    answer: wallClock("heavy-bodies"),
  },
  {
    title: "one row of a wall-clock spec, named by its file and line",
    argv: playwrightArgv("e2e/heavy-bodies.e2e.ts:245"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts:245"),
  },
  {
    title: "the other wall-clock spec, which `chromium-alone` alone runs",
    argv: playwrightArgv("e2e/nested-directive.e2e.ts"),
    answer: wallClock("e2e/nested-directive.e2e.ts"),
  },
  {
    title: "the on-demand view timing file without its project",
    argv: playwrightArgv("e2e/issue-page-view-ack.e2e.ts"),
    answer: { file: "e2e/issue-page-view-ack.e2e.ts", kind: "view-switch" },
  },
  {
    title: "the on-demand view timing file with a CI clock project",
    argv: playwrightArgv("--project=chromium-alone", "e2e/issue-page-view-ack.e2e.ts"),
    answer: { file: "e2e/issue-page-view-ack.e2e.ts", kind: "view-switch" },
  },
  {
    title: "an option's own value standing between the command word and the filter",
    argv: playwrightArgv("--repeat-each", "2", "heavy-bodies"),
    answer: wallClock("heavy-bodies"),
  },
  {
    // The dash token is not the seed: an optional-value option leaves a token that begins with
    // a dash alone, measured at Playwright 1.64.1 (e2e/playwright-argv.ts). `--headed` is a
    // flag of its own, so the path behind it is a file this command does name.
    title: "a wall-clock file behind `--shuffle --headed`, whose dash token is no seed",
    argv: playwrightArgv("--shuffle", "--headed", "e2e/heavy-bodies.e2e.ts"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
    // `--ui` here is `--grep`'s value and no mode: a required-value option takes the token after
    // it whatever it looks like (e2e/playwright-argv.ts). Driven at this head, `--list --grep
    // --ui e2e/heavy-bodies.e2e.ts` exits 1 with this refusal's own command line; the same
    // selection written so this reader passes it - `--list --grep --ui
    // 'e2e/heavy.bodies.e2e.ts'` - exits 1 with `Error: No tests found.` above `Make sure that
    // arguments are regular expressions matching test files.`, which is the answer this refusal
    // exists to replace.
    title: "a wall-clock file where the `--ui` before it is `--grep`'s value",
    argv: playwrightArgv("--grep", "--ui", "e2e/heavy-bodies.e2e.ts"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
    // The scan stops at the `--`, so the `--ui` behind it is no carve-out; Playwright reads it as
    // no mode at all. Driven at this head, `--list e2e/heavy-bodies.e2e.ts -- --ui` exits 1 with
    // this refusal's own command line, and `--list 'e2e/heavy.bodies.e2e.ts' -- --ui`, the same
    // selection this reader passes, exits 1 with `Error: No tests found.` above `Make sure that
    // arguments are regular expressions matching test files.`
    title: "a wall-clock file whose only `--ui` stands behind the `--` separator",
    argv: playwrightArgv("e2e/heavy-bodies.e2e.ts", "--", "--ui"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
    // The `--` is `--grep`'s own value, so it is no separator and the scan goes on past it to the
    // file. Driven at this head, `--list --grep -- e2e/heavy-bodies.e2e.ts` exits 1 with this
    // refusal's own command line. A scan that stopped at that `--` read no filter and left the
    // run to Playwright, which keeps `args.slice(0, args.length - postDashCount)` of its filters,
    // `postDashCount` being the tokens after the first `--` of its argv
    // (playwright/lib/program.js:51-53), so here it keeps none: `--list --grep --
    // 'e2e/heavy.bodies.e2e.ts'`, the same selection this reader passes, exits 1 with `Error: No
    // tests found` above `Total: 0 tests in 0 files`.
    title: "a wall-clock file after a `--` that is `--grep`'s value and no separator",
    argv: playwrightArgv("--grep", "--", "e2e/heavy-bodies.e2e.ts"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
    // `-x-` is `-x --` to commander, so every token after it is a filter, the `--ui` too, and the
    // line holds no `--` token for Playwright's drop to count from: it keeps both filters, and no
    // project the run selects holds the file (`e2e/playwright-argv.ts`).
    title: "a wall-clock file after the `--` that `-x-` ends in, where a `--ui` is a filter",
    argv: playwrightArgv("-x-", "--ui", "e2e/heavy-bodies.e2e.ts"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
];

const allowed: readonly { title: string; argv: readonly string[] }[] = [
  {
    title: "a title grep that holds a wall-clock name",
    argv: playwrightArgv("--grep", "heavy-bodies"),
  },
  {
    title: "that grep in the attached spelling, which carries its own value",
    argv: playwrightArgv("--grep=heavy-bodies"),
  },
  {
    title: "that grep in its short spelling",
    argv: playwrightArgv("-g", "heavy-bodies"),
  },
  {
    title: "a short grep whose value is a path, which is a title pattern all the same",
    argv: playwrightArgv("-g", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "an option's value before a filter that names a spec of the default projects",
    argv: playwrightArgv("--reporter", "list", "e2e/claim.e2e.ts"),
  },
  {
    // `--list --shuffle e2e/claim.e2e.ts` lists the whole default selection, the path having
    // become the seed, so the command names no file and Playwright runs it.
    title: "a wall-clock path behind `--shuffle`, which Playwright takes as the seed",
    argv: playwrightArgv("--shuffle", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    // `--list --debug e2e/claim.e2e.ts` exits 1 with "option '--debug [mode]' argument
    // 'e2e/claim.e2e.ts' is invalid. Allowed choices are inspector, cli.": the path is the
    // option's own value, which Playwright's choices refuse.
    title: "a wall-clock path behind `--debug`, a value its own choices refuse",
    argv: playwrightArgv("--debug", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    // The path becomes a git ref: `--list --only-changed <path>` and the attached
    // `--only-changed=<path>` print the same "Cannot detect changed files for --only-changed
    // mode: git diff <path> --name-only", measured at Playwright 1.64.1 (e2e/playwright-argv.ts).
    title: "a wall-clock path behind `--only-changed`, which Playwright takes as a git ref",
    argv: playwrightArgv("--only-changed", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "the command the configuration's own refusal prints, which carries its project",
    argv: playwrightArgv("--project=chromium-alone", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "that command with the project named in the detached spelling",
    argv: playwrightArgv("--project", "chromium-alone", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "the on-demand view timing file with its own project",
    argv: playwrightArgv("--project=chromium-view-ack-timing", "e2e/issue-page-view-ack.e2e.ts"),
  },
  {
    title: "a directory, which names no wall-clock file",
    argv: playwrightArgv("e2e/"),
  },
  {
    title: "a spec of the default projects",
    argv: playwrightArgv("e2e/claim.e2e.ts"),
  },
  {
    title: "a wall-clock name standing behind the `--` separator",
    argv: playwrightArgv("--reporter=list", "--", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    // A worker re-evaluates the configuration with Playwright's own argv, and a bun test or a
    // tool imports it with an argv of its own; none of them may meet the refusal.
    title: "a `bun test` argv that holds a wall-clock name and no `test` command word",
    argv: ["/usr/local/bin/bun", "e2e/__tests__/heavy-bodies-digests.test.ts"],
  },
  {
    // The user interface lists the non-default projects so that they can be selected by name:
    // `listTests` sets `includeNonDefaultProjects: true` (`playwright/lib/runner/index.js:6971`)
    // under the comment that says so (`:6970`), and `listFiles` sets it in its own options
    // object (`:6937`), so this command does select rows and the refusal's premise does not hold
    // for it; the cure it prints would drop the `--ui` the reader asked for
    // (e2e/configurations.ts).
    title: "a wall-clock file in a user-interface run, where that file's rows are selectable",
    argv: playwrightArgv("--ui", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    // `--ui-port` takes the token after it, so the port is read as its value either way: what
    // this row holds is the carve-out, read inside the scan and before the `valuesTakenAt` step
    // (`timingFileWithoutProject`, e2e/configurations.ts). Driven at this head, `--list --ui-port
    // 0 e2e/heavy-bodies.e2e.ts` is not refused: it printed `Listening on
    // http://localhost:29092` and held the port open until a 45-second `timeout` killed it,
    // exit 124.
    title: "that file under `--ui-port`, a user-interface run in another spelling",
    argv: playwrightArgv("--ui-port", "0", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    // The attached spelling carries its own value, so `valuesTakenAt` takes nothing after it and
    // the carve-out is read off the token itself. Driven at this head, `--list --ui-port=0
    // e2e/heavy-bodies.e2e.ts` is not refused: it printed `Listening on http://localhost:45340`
    // and held the port open until a 45-second `timeout` killed it, exit 124.
    title: "that file under `--ui-port=0`, the attached spelling of the same run",
    argv: playwrightArgv("--ui-port=0", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    // The scan holds the first wall-clock filter rather than answering for it, so a `--ui` after
    // the file still yields. Driven at this head, `--list e2e/heavy-bodies.e2e.ts --ui` is not
    // refused: it reaches the user interface's own path and exits 1 on `ProtocolError: Protocol
    // error (Browser.getVersion): Internal server error, session closed.`, this container having
    // no X server.
    title: "a wall-clock file with the `--ui` written after it, which is a user-interface run",
    argv: playwrightArgv("e2e/heavy-bodies.e2e.ts", "--ui"),
  },
  {
    // `--grep` takes the `--` after it as its value, so the `--ui` that follows is the mode and
    // no file is named here at all. Driven at this head, `--list e2e/claim.e2e.ts --grep --
    // --ui` is not refused: it reaches the user interface's own path and exits 1 on
    // `ProtocolError: Protocol error (Browser.getVersion): Internal server error, session
    // closed.`
    title: "an ordinary spec where a `--` is `--grep`'s value and the `--ui` after it the mode",
    argv: playwrightArgv("e2e/claim.e2e.ts", "--grep", "--", "--ui"),
  },
  {
    // The same line with the wall-clock file in it: the scan holds that file, steps over the
    // `--` as `--grep`'s value rather than stopping at it, and gives the file up when it reaches
    // the `--ui`. Driven at this head, `--list e2e/heavy-bodies.e2e.ts --grep -- --ui` is not
    // refused and exits 1 on the same `ProtocolError` line.
    title: "that line with a wall-clock file, which the `--ui` past the `--` yields",
    argv: playwrightArgv("e2e/heavy-bodies.e2e.ts", "--grep", "--", "--ui"),
  },
  {
    // Measured at this head: `--list nested` is not refused and Playwright answers "No tests
    // found. Make sure that arguments are regular expressions matching test files." above
    // "Total: 0 tests in 0 files". A filter is read as naming a wall-clock file only where its
    // text holds that file's whole name, and this one holds a part of `nested-directive`.
    title: "a partial wall-clock name, which this reader does not answer for",
    argv: playwrightArgv("--list", "nested"),
  },
  {
    // `-x-ui` is `-x --ui` to commander, a user-interface run (`e2e/playwright-argv.ts`).
    title: "a wall-clock file in a user-interface run whose `--ui` ends a cluster",
    argv: playwrightArgv("-x-ui", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    // `-x-output` is `-x --output` to commander, so the path is the output directory.
    title: "a wall-clock path as the directory of the `--output` that `-x-output` ends in",
    argv: playwrightArgv("-x-output", "e2e/heavy-bodies.e2e.ts"),
  },
];

describe("the command lines the configuration refuses", () => {
  for (const row of refused) {
    test(row.title, () => {
      expect(timingFileWithoutProject(row.argv)).toEqual(row.answer);
    });
  }
});

describe("the command lines it leaves alone", () => {
  for (const row of allowed) {
    test(row.title, () => {
      expect(timingFileWithoutProject(row.argv)).toBeUndefined();
    });
  }
});

describe("the view-switch timing project's wildcard selection", () => {
  const file = "e2e/issue-page-view-ack.e2e.ts";
  for (const pattern of ["chromium-view-ack-*", "*view-ack*", "*", "chromium-view-ack-timing*"]) {
    test(`a matching project pattern ${pattern} runs the timing file`, () => {
      expect(
        timingFileWithoutProject(playwrightArgv(`--project=${pattern}`, file))
      ).toBeUndefined();
    });
  }

  for (const pattern of [
    "chromium-alone*",
    "xchromium-view-ack-*",
    "chromium-view-ack-*x",
    "chromium-view-ack-.+",
    "chromium-view-ack-?iming",
    "chromium-view-ack-[t]iming",
  ]) {
    test(`a project pattern ${pattern} that selects no timing project is refused`, () => {
      expect(timingFileWithoutProject(playwrightArgv(`--project=${pattern}`, file))).toEqual({
        file,
        kind: "view-switch",
      });
    });
  }

  test("a variadic mixed-case pattern beside a non-matching project still selects the timing project", () => {
    expect(
      timingFileWithoutProject(
        playwrightArgv("--project", "chromium-alone", "CHROMIUM-VIEW-ACK-*", "--list", file)
      )
    ).toBeUndefined();
  });

  test("another option's value cannot select the timing project", () => {
    expect(
      timingFileWithoutProject(playwrightArgv("--output", "--project=chromium-view-ack-*", file))
    ).toEqual({ file, kind: "view-switch" });
  });

  test("a project pattern behind the option separator cannot select the timing project", () => {
    expect(
      timingFileWithoutProject(playwrightArgv(file, "--", "--project=chromium-view-ack-*"))
    ).toEqual({ file, kind: "view-switch" });
  });
});

/** The pinned Playwright's option table, read where this tree reads it: `optionValueClasses`
 *  (`e2e/playwright-argv.ts`), whose own test re-runs `bunx playwright test --help` and fails
 *  when that table adds, renames, drops or reclassifies an option
 *  (`e2e/__tests__/playwright-argv.test.ts`). Reading it a second time here would be a second
 *  copy of the same fact, one of which could age while the other did not. */
describe("the reader against the option classes it steps over", () => {
  test("a value of any class swallows the path, and a dash token behind one does not", () => {
    const rows = [
      ...[...optionValueClasses.required].map((spelling) => ({ spelling, taking: "required" })),
      ...[...optionValueClasses.optional].map((spelling) => ({ spelling, taking: "optional" })),
      ...[...optionValueClasses.variadic].map((spelling) => ({ spelling, taking: "variadic" })),
      // Two tokens no class holds: a flag, which takes nothing and leaves the path a filter,
      // and the user interface's own, which ends the scan wherever in it the token stands.
      { spelling: "--headed", taking: "nothing" },
      { spelling: "--ui", taking: "nothing" },
    ];
    // A parse that found nothing would assert nothing below.
    expect(rows.length).toBeGreaterThan(30);
    const named = (answer: TimingFile | undefined) =>
      answer === undefined ? "no file named" : `${answer.kind} ${answer.file}`;
    const answers = rows.map(({ spelling }) => {
      const alone = timingFileWithoutProject(playwrightArgv(spelling, clockFile));
      const behindDash = timingFileWithoutProject(playwrightArgv(spelling, "--headed", clockFile));
      return [
        `${spelling} <path> → ${named(alone)}`,
        `${spelling} --headed <path> → ${named(behindDash)}`,
      ].join(", ");
    });
    // An option that takes a value, of whatever class, takes the path and the command names no
    // file; a flag leaves the path a positional filter. Behind the dash token `--headed`, which
    // is a flag, the path is readable where the option's value stopped at it: a required value
    // takes `--headed` itself, an optional one takes nothing. The variadic `--project` is the
    // exception in both forms, because the project question is asked before the scan: it names
    // `--headed` and the path as its projects, so the command names a project and this reader
    // answers for no file. The user-interface spellings - `--ui`, `--ui-host` and `--ui-port` -
    // name no file either way, since the scan ends on them: the user interface lists the
    // non-default projects and a file filter does select their rows, so the refusal's premise
    // does not hold for such a command (e2e/configurations.ts).
    const refusedFile = named(wallClock(clockFile));
    const expected = rows.map(({ spelling, taking }) => {
      const userInterface = spelling === "--ui" || spelling.startsWith("--ui-");
      const namesAFilter = taking === "nothing" && !userInterface;
      const behindDash = !userInterface && taking !== "variadic";
      return [
        `${spelling} <path> → ${namesAFilter ? refusedFile : "no file named"}`,
        `${spelling} --headed <path> → ${behindDash ? refusedFile : "no file named"}`,
      ].join(", ");
    });
    expect(answers).toEqual(expected);
  });
});

describe("the pattern the wall-clock projects select their files by", () => {
  test("it holds no module those specs import, which is what the `.e2e.ts` suffix is for", () => {
    expect(clockSpecPattern.test("e2e/heavy-bodies.ts")).toBe(false);
    expect(clockSpecPattern.test("e2e/heavy-bodies-page.ts")).toBe(false);
    expect(clockSpecPattern.test("e2e/heavy-streamed-turn.e2e.ts")).toBe(false);
    expect(clockSpecPattern.test("e2e/issue-page-view-ack.e2e.ts")).toBe(false);
    expect(viewAckTimingSpecPattern.test("e2e/issue-page-view-ack.e2e.ts")).toBe(true);
    expect(viewAckTimingSpecPattern.test("e2e/issue-page-view-ack.ts")).toBe(false);
  });
});

/** The Details press timing file, as a person copies it out of the suite. */
const detailsAckFile = "e2e/issue-page-details-ack.e2e.ts";

// The Details press timing file runs only in `chromium-details-ack`, a project out of the default
// selection, so a command that names the file without that project runs no row of it and is
// refused (`detailsAckFileOnCommandLine`), read as the wall-clock files' refusal reads a line.
describe("the command lines that name the Details press timing file", () => {
  const refusedLines: readonly { title: string; argv: readonly string[]; answer: string }[] = [
    { answer: detailsAckFile, argv: playwrightArgv(detailsAckFile), title: "its path alone" },
    {
      answer: "issue-page-details-ack",
      argv: playwrightArgv("issue-page-details-ack"),
      title: "its bare name",
    },
    {
      answer: `${detailsAckFile}:120`,
      argv: playwrightArgv(`${detailsAckFile}:120`),
      title: "one of its rows, by its line",
    },
    {
      answer: detailsAckFile,
      argv: playwrightArgv("--project=chromium-alone", detailsAckFile),
      title: "its path with a wall-clock project, which does not run it",
    },
  ];
  for (const row of refusedLines) {
    test(`refuses ${row.title}`, () => {
      expect(detailsAckFileOnCommandLine(row.argv)).toBe(row.answer);
    });
  }
  const allowedLines: readonly { title: string; argv: readonly string[] }[] = [
    {
      argv: playwrightArgv("--project=chromium-details-ack", detailsAckFile, "--workers=1"),
      title: "its path with its own project",
    },
    { argv: playwrightArgv("--project=*", detailsAckFile), title: "a project pattern" },
    { argv: playwrightArgv(detailsAckFile, "--ui"), title: "a user-interface session" },
    { argv: playwrightArgv("issue-page-details-ack-other"), title: "a longer name" },
    { argv: playwrightArgv(clockFile), title: "a wall-clock file" },
  ];
  for (const row of allowedLines) {
    test(`leaves alone ${row.title}`, () => {
      expect(detailsAckFileOnCommandLine(row.argv)).toBeUndefined();
    });
  }
  test("its pattern selects the spec and not the module it imports", () => {
    expect(detailsAckSpecPattern.test(detailsAckFile)).toBe(true);
    expect(detailsAckSpecPattern.test("e2e/issue-page-details-ack.ts")).toBe(false);
    expect(clockSpecPattern.test(detailsAckFile)).toBe(false);
  });
});
