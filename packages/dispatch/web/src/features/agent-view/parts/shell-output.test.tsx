import { afterEach, expect, test } from "bun:test";
import {
  readShellCommandReport,
  SHELL_COMMAND_REPORT_TEXT,
} from "@legion/contracts/shell-command-report";
import { cleanup, render, screen } from "@testing-library/react";

import { ShellOutputPart, shellOutputPart } from "./shell-output";

afterEach(cleanup);

const LINE = "!cat missing.txt";

/** The part a person's `!` line and the session's report of it become, drawn as the row draws it. */
function drawReport(text: string) {
  const report = readShellCommandReport(text, LINE);
  if (report === undefined) throw new Error("the session's report did not read");
  const part = shellOutputPart(report, LINE);
  render(<ShellOutputPart {...part} status={{ type: "complete" }} />);
  return screen.getByTestId("agent-terminal");
}

// The session writes a person's `!command` report as `shellCommandReport` does
// (`packages/pi-envoy/src/typed-shell.ts`): the output fenced, or a sentence for none, and the
// sentences of how it ended, each after a blank line.
test("a person's `!command` draws its `$` line, what it printed and its exit code, not the exit sentence", () => {
  const terminal = drawReport(
    `${LINE}\n\n\`\`\`\ncat: missing.txt: No such file or directory\n\`\`\`\n\nThe command ended with exit status 1.`
  );
  expect(terminal).toHaveAttribute("data-state", "failed");
  expect(terminal).toHaveTextContent("$ cat missing.txt");
  expect(terminal).toHaveTextContent("exit 1");
  expect(terminal.querySelector("pre")?.textContent).toBe(
    "cat: missing.txt: No such file or directory"
  );
  expect(terminal).not.toHaveTextContent("The command ended with exit status 1.");
});

test("a `!command` that ended by a stop keeps that sentence as a note and draws no exit code", () => {
  const cut = SHELL_COMMAND_REPORT_TEXT.cut;
  const stopped = SHELL_COMMAND_REPORT_TEXT.timeout(120_000);
  const terminal = drawReport(`${LINE}\n\n\`\`\`\nSome output\n\`\`\`\n\n${cut}\n\n${stopped}`);
  expect(terminal).toHaveTextContent("$ cat missing.txt");
  expect(terminal).not.toHaveTextContent("exit");
  expect([...terminal.querySelectorAll("p")].map((note) => note.textContent)).toEqual([
    cut,
    stopped,
  ]);
});

test("a `!command` that exited 0 draws its exit badge though the report names no ending", () => {
  const terminal = drawReport(`${LINE}\n\n\`\`\`\nhello\n\`\`\``);
  expect(terminal).toHaveAttribute("data-state", "done");
  expect(terminal).toHaveTextContent("exit 0");
});
