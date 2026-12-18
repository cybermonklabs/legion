import { describe, expect, test } from "bun:test";

import { readShellReport } from "./shell-output";

// The session writes a person's `!command` report as `shellCommandReport` does
// (`packages/pi-envoy/src/typed-shell.ts`): the output fenced, or a sentence for none, and the
// sentences of how it ended, each after a blank line. The terminal draws the fenced text as the
// output and each sentence as a line of its own.
describe("readShellReport", () => {
  test.each([
    [
      "an exit status",
      "```\ncat: missing.txt: No such file or directory\n```\n\nThe command ended with exit status 1.",
      "cat: missing.txt: No such file or directory",
      ["The command ended with exit status 1."],
    ],
    ["a longer fence around backticks", "````\na ``` fenced note\n````", "a ``` fenced note", []],
    [
      "nothing printed and a failure to start",
      "The command printed nothing.\n\nThe command could not start: shell not found.",
      undefined,
      ["The command printed nothing.", "The command could not start: shell not found."],
    ],
    [
      "a cut and a timeout",
      "```\nSome output\nand more\n```\n\nThe output was cut at 8000 characters.\n\nThe command was stopped after 120000 ms.",
      "Some output\nand more",
      ["The output was cut at 8000 characters.", "The command was stopped after 120000 ms."],
    ],
  ] as const)("a report with %s", (_, report, output, notes) => {
    expect(readShellReport(report)).toEqual(output === undefined ? { notes } : { notes, output });
  });
});
