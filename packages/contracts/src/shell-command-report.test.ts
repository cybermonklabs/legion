import { describe, expect, test } from "bun:test";
import {
  completedShellOutput,
  isShellCommandReport,
  readShellCommandReport,
  shellCommandFrom,
  shellCommandReportOutput,
} from "./shell-command-report";

describe("the command a person's message says to run", () => {
  test("is the rest of a line whose first character is the mark, trimmed as the CLI trims it", () => {
    expect(shellCommandFrom("!printf hi")).toBe("printf hi");
    expect(shellCommandFrom("!!printf hi")).toBe("!printf hi");
    expect(shellCommandFrom("!   printf hi  ")).toBe("printf hi");
    expect(shellCommandFrom("!cd /tmp\nls")).toBe("cd /tmp\nls");
  });

  test("is nothing for a message that is no command, a bare mark included", () => {
    expect(shellCommandFrom("printf hi")).toBeUndefined();
    expect(shellCommandFrom(" !printf hi")).toBeUndefined();
    expect(shellCommandFrom("Where is the dashboard?")).toBeUndefined();
    expect(shellCommandFrom("")).toBeUndefined();
    // A mark with nothing after it leaves no command at all, so it is the person's prompt and
    // starts no empty shell.
    expect(shellCommandFrom("!")).toBeUndefined();
    expect(shellCommandFrom("!   ")).toBeUndefined();
    expect(shellCommandFrom("!\n")).toBeUndefined();
  });
});

// The one rule the session writes a `!command`'s report by and the Agents page reads it back by:
// the person's own line, whole, then a blank line, then what the command printed.
test("a turn's text is the report of the `!` message whose body it carries", () => {
  expect(isShellCommandReport("!printf hi\n\n```\nhi\n```", "!printf hi")).toBe(true);
  expect(isShellCommandReport("!true\n\nThe command printed nothing.", "!true")).toBe(true);
  expect(isShellCommandReport("printf hi\n\nhi", "printf hi")).toBe(false);
  expect(isShellCommandReport("!printf hi", "!printf hi")).toBe(false);
  // One line break is not the separator, and a report of another command is not this one's.
  expect(isShellCommandReport("!printf hi\nhi", "!printf hi")).toBe(false);
  expect(isShellCommandReport("!printf bye\n\nbye", "!printf hi")).toBe(false);
  // The body is the person's line as they sent it and as Dispatch stored it, every space around
  // the mark kept. A report opening with the trimmed command is the report of no message here,
  // so the page would draw that person's line twice: once as their message, once as the report.
  expect(isShellCommandReport("! ls\n\n```\none.txt\n```", "! ls")).toBe(true);
  expect(isShellCommandReport("!ls\n\n```\none.txt\n```", "! ls")).toBe(false);
  expect(
    isShellCommandReport("!  git status\n\nThe command printed nothing.", "!  git status")
  ).toBe(true);
  expect(isShellCommandReport("!git status\n\nThe command printed nothing.", "!  git status")).toBe(
    false
  );
  expect(isShellCommandReport("!ls\t\n\nThe command printed nothing.", "!ls\t")).toBe(true);
  expect(isShellCommandReport("!ls\n\nThe command printed nothing.", "!ls\t")).toBe(false);
});

test("a shell command report keeps everything after the original command and separator", () => {
  const output = "```\none.txt\n```\n\nThe command printed one line.";
  expect(shellCommandReportOutput(`! ls\t\n\n${output}`, "! ls\t")).toBe(output);
  expect(shellCommandReportOutput(`!ls\n\n${output}`, "! ls\t")).toBeUndefined();
  expect(shellCommandReportOutput("!true\n\n", "!true")).toBe("");
});

const NOTHING = "The command printed nothing.";
const WITHHELD =
  "The agent was not handed this output: this session is no longer the one open here.";

test.each([
  ["normal exit", "```\nhello\n```", { exitCode: 0, notes: [], output: "hello" }],
  ["empty output", NOTHING, { exitCode: 0, notes: [NOTHING] }],
  [
    "nested fences",
    "````\n```text\nhello\n```\n````",
    { exitCode: 0, notes: [], output: "```text\nhello\n```" },
  ],
  [
    "nonzero exit",
    `${NOTHING}\n\nThe command ended with exit status 3.`,
    { exitCode: 3, notes: [NOTHING] },
  ],
  [
    "negative exit",
    "```\nhello\n```\n\nThe command ended with exit status -1.",
    { exitCode: -1, notes: [], output: "hello" },
  ],
  [
    "stopped",
    `${NOTHING}\n\nThe command was stopped.`,
    { notes: [NOTHING, "The command was stopped."] },
  ],
  [
    "killed",
    `${NOTHING}\n\nThe command was killed by SIGTERM.`,
    { notes: [NOTHING, "The command was killed by SIGTERM."] },
  ],
  [
    "cut, timed out and withheld",
    [
      "```\nhello\n```",
      "The output was cut at 8000 characters.",
      "The command was stopped after 120000 ms.",
      WITHHELD,
    ].join("\n\n"),
    {
      notes: [
        "The output was cut at 8000 characters.",
        "The command was stopped after 120000 ms.",
        WITHHELD,
      ],
      output: "hello",
    },
  ],
  [
    "withheld",
    `\`\`\`\nhello\n\`\`\`\n\n${WITHHELD}`,
    { exitCode: 0, notes: [WITHHELD], output: "hello" },
  ],
  [
    "failed to start",
    `${NOTHING}\n\nThe command could not start: shell not found.`,
    { notes: [NOTHING, "The command could not start: shell not found."] },
  ],
])("reads the output, the notes and the exit status of a %s report", (_form, report, reading) => {
  const body = "! printf hello\t";
  expect(readShellCommandReport(`${body}\n\n${report}`, body)).toEqual({ report, ...reading });
  expect(completedShellOutput(`${body}\n\n${report}`, body)).toBe(report);
});

test("a report that is not the session's shape reads as no report", () => {
  const body = "!ls";
  for (const report of [
    "```\nhello",
    "``````",
    "The command printed something.",
    `${NOTHING}\n\nThe command ended with exit status null.`,
    `${NOTHING}\n\nThe command ended with exit status 0.`,
    `${NOTHING}\nThe command was stopped.`,
  ]) {
    expect(readShellCommandReport(`${body}\n\n${report}`, body)).toBeUndefined();
  }
  expect(readShellCommandReport("!ls\n\n```\nhello\n```", "! ls")).toBeUndefined();
});

test("a spawn failure with multiline details is not a completed report", () => {
  const body = "!pwd";
  for (const lineBreak of ["\n", "\r", "\r\n"]) {
    const output = `The command printed nothing.\n\nThe command could not start: shell not found${lineBreak}Check settings.`;
    expect(completedShellOutput(`${body}\n\n${output}`, body)).toBeUndefined();
  }
});
