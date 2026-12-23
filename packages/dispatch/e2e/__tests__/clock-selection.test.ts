import { describe, expect, test } from "bun:test";

import {
  clockSpecPattern,
  type TimingFile,
  timingFileWithoutProject,
  viewAckTimingSpecPattern,
} from "../configurations";
import { optionValueClasses } from "../playwright-argv";
import { playwrightArgv } from "./playwright-listing";

const clockFile = "e2e/heavy-bodies.e2e.ts";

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
    title: "a wall-clock file behind `--shuffle --headed`, whose dash token is no seed",
    argv: playwrightArgv("--shuffle", "--headed", "e2e/heavy-bodies.e2e.ts"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "a wall-clock file where the `--ui` before it is `--grep`'s value",
    argv: playwrightArgv("--grep", "--ui", "e2e/heavy-bodies.e2e.ts"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "a wall-clock file whose only `--ui` stands behind the `--` separator",
    argv: playwrightArgv("e2e/heavy-bodies.e2e.ts", "--", "--ui"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "a wall-clock file after a `--` that is `--grep`'s value and no separator",
    argv: playwrightArgv("--grep", "--", "e2e/heavy-bodies.e2e.ts"),
    answer: wallClock("e2e/heavy-bodies.e2e.ts"),
  },
  {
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
    title: "a wall-clock path behind `--shuffle`, which Playwright takes as the seed",
    argv: playwrightArgv("--shuffle", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "a wall-clock path behind `--debug`, a value its own choices refuse",
    argv: playwrightArgv("--debug", "e2e/heavy-bodies.e2e.ts"),
  },
  {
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
    title: "a `bun test` argv that holds a wall-clock name and no `test` command word",
    argv: ["/usr/local/bin/bun", "e2e/__tests__/heavy-bodies-digests.test.ts"],
  },
  {
    title: "a wall-clock file in a user-interface run, where that file's rows are selectable",
    argv: playwrightArgv("--ui", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "that file under `--ui-port`, a user-interface run in another spelling",
    argv: playwrightArgv("--ui-port", "0", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "that file under `--ui-port=0`, the attached spelling of the same run",
    argv: playwrightArgv("--ui-port=0", "e2e/heavy-bodies.e2e.ts"),
  },
  {
    title: "a wall-clock file with the `--ui` written after it, which is a user-interface run",
    argv: playwrightArgv("e2e/heavy-bodies.e2e.ts", "--ui"),
  },
  {
    title: "an ordinary spec where a `--` is `--grep`'s value and the `--ui` after it the mode",
    argv: playwrightArgv("e2e/claim.e2e.ts", "--grep", "--", "--ui"),
  },
  {
    title: "that line with a wall-clock file, which the `--ui` past the `--` yields",
    argv: playwrightArgv("e2e/heavy-bodies.e2e.ts", "--grep", "--", "--ui"),
  },
  {
    title: "a partial wall-clock name, which this reader does not answer for",
    argv: playwrightArgv("--list", "nested"),
  },
  {
    title: "a wall-clock file in a user-interface run whose `--ui` ends a cluster",
    argv: playwrightArgv("-x-ui", "e2e/heavy-bodies.e2e.ts"),
  },
  {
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

describe("the reader against the option classes it steps over", () => {
  test("a value of any class swallows the path, and a dash token behind one does not", () => {
    const rows = [
      ...[...optionValueClasses.required].map((spelling) => ({ spelling, taking: "required" })),
      ...[...optionValueClasses.optional].map((spelling) => ({ spelling, taking: "optional" })),
      ...[...optionValueClasses.variadic].map((spelling) => ({ spelling, taking: "variadic" })),
      { spelling: "--headed", taking: "nothing" },
      { spelling: "--ui", taking: "nothing" },
    ];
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
