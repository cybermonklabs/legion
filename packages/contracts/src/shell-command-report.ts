/** The command a person's `!` message says to run, and the report the session writes of it. */

import { MOVED_SESSION_REASON } from "./agent-stream";

/** The command a person's message says to run, or undefined for a message that is no command: the
 *  body whose first character is `!`, without that one character and trimmed, as the CLI's own
 *  bang handler trims it. A body that is a bare `!`, or a `!` and blank space, leaves no command
 *  at all: it is no command, and reaches the model as the prompt it is rather than starting an
 *  empty shell. */
export function shellCommandFrom(body: string): string | undefined {
  if (!body.startsWith("!")) return undefined;
  const command = body.slice(1).trim();
  return command === "" ? undefined : command;
}

/**
 * What a `!command`'s report puts between the person's own line and the rest of it: the output,
 * fenced, and how the command ended. The session writes the report (`shellCommandReport` in
 * `packages/pi-envoy/src/typed-shell.ts`) and publishes it as the person's own user message,
 * because they ran the line and the host wrote nothing; the Agents page reads it back to show the
 * pair once rather than one under the other. The rule is spelt here so neither side can drift
 * from the other.
 */
export const SHELL_COMMAND_REPORT_SEPARATOR = "\n\n";

/** How many characters of a command's output a Dispatch report keeps. */
export const SHELL_OUTPUT_MAX = 8_000;

const EXIT_STATUS_PREFIX = "The command ended with exit status ";
const SIGNAL_PREFIX = "The command was killed by ";
const TIMEOUT_PREFIX = "The command was stopped after ";
const TIMEOUT_SUFFIX = " ms.";
const SPAWN_FAILURE_PREFIX = "The command could not start: ";
const STATUS_END = ".";
const LINE_BREAKS = /[\r\n\u2028\u2029]+/gu;

/** The sentences the session writes and the completed-report parser accepts. */
export const SHELL_COMMAND_REPORT_TEXT = {
  empty: "The command printed nothing.",
  cut: `The output was cut at ${SHELL_OUTPUT_MAX} characters.`,
  withheld: `The agent was not handed this output: ${MOVED_SESSION_REASON}`,
  stopped: "The command was stopped.",
  exitStatus: (code: number | null) => `${EXIT_STATUS_PREFIX}${code}${STATUS_END}`,
  signal: (signal: string) => `${SIGNAL_PREFIX}${signal}${STATUS_END}`,
  timeout: (limitMs: number) => `${TIMEOUT_PREFIX}${limitMs}${TIMEOUT_SUFFIX}`,
  spawnFailure: (detail: string) =>
    `${SPAWN_FAILURE_PREFIX}${detail.replace(LINE_BREAKS, " ")}${STATUS_END}`,
} as const;

/**
 * Whether `text` opens with the exact stored `!` body and a separator. This checks only the
 * prefix, including for refusals. Use `readShellCommandReport` to read a completed report.
 */
export function isShellCommandReport(text: string, body: string): boolean {
  return (
    body.startsWith("!") &&
    text.startsWith(body) &&
    text.startsWith(SHELL_COMMAND_REPORT_SEPARATOR, body.length)
  );
}

/** The part after the command line and separator, or undefined if the turn is not its report. */
export function shellCommandReportOutput(text: string, body: string): string | undefined {
  return isShellCommandReport(text, body)
    ? text.slice(body.length + SHELL_COMMAND_REPORT_SEPARATOR.length)
    : undefined;
}

const FENCE = /^(`{3,})\n/u;
const CUT_TRAILER = SHELL_COMMAND_REPORT_SEPARATOR + SHELL_COMMAND_REPORT_TEXT.cut;
const WITHHELD_TRAILER = SHELL_COMMAND_REPORT_SEPARATOR + SHELL_COMMAND_REPORT_TEXT.withheld;
const EXIT_STATUS_DETAIL = /^-?[1-9]\d*$/u;
const SIGNAL_DETAIL = /^SIG[A-Z0-9]+(?:[+-]\d+)?$/u;
const TIMEOUT_DETAIL = /^-?(?:\d+(?:\.\d+)?(?:e[+-]\d+)?|Infinity)$/u;

function matchesStatus(
  status: string,
  prefix: string,
  detail: RegExp,
  suffix = STATUS_END
): boolean {
  return (
    status.startsWith(prefix) &&
    status.endsWith(suffix) &&
    detail.test(status.slice(prefix.length, -suffix.length))
  );
}

/** A completed `!command` report, as `readShellCommandReport` reads it. */
export interface ShellCommandReport {
  /** Everything after the person's line and the separator: the fenced output and the sentences
   *  after it. */
  readonly report: string;
  /** What the command printed, the text inside the report's fence; absent for a command that
   *  printed nothing or never started. */
  readonly output?: string;
  /** The session's sentences after the output, in order, but for the exit status, which
   *  `exitCode` carries: that it printed nothing, that its output was cut, how else it ended (a
   *  signal, a stop, its time limit, a failure to start), and that the agent was not handed it. */
  readonly notes: readonly string[];
  /** The command's exit status: 0 for a report that names no ending, since the session writes
   *  none for a command that exited 0, else the status the report names; absent for an ending
   *  that is no exit. */
  readonly exitCode?: number;
}

/** The completed report `text` is for the person's stored `!` line `body`, or undefined for a
 *  refusal, any other reply, and a report that does not have the shape the session writes. */
export function readShellCommandReport(text: string, body: string): ShellCommandReport | undefined {
  const report = shellCommandReportOutput(text, body);
  if (report === undefined || shellCommandFrom(body) === undefined) return undefined;
  const notes: string[] = [];
  const fence = FENCE.exec(report)?.[1];
  let output: string | undefined;
  let end: number;
  if (fence === undefined) {
    if (!report.startsWith(SHELL_COMMAND_REPORT_TEXT.empty)) return undefined;
    end = SHELL_COMMAND_REPORT_TEXT.empty.length;
    notes.push(SHELL_COMMAND_REPORT_TEXT.empty);
  } else {
    // The writer chooses a fence longer than any backtick run in the output. Its first
    // reappearance must close the block on its own line after nonempty output.
    const close = report.indexOf(fence, fence.length + 1);
    if (close <= fence.length + 2 || report[close - 1] !== "\n") return undefined;
    output = report.slice(fence.length + 1, close - 1);
    end = close + fence.length;
  }

  let tail = report.slice(end);
  const withheld = tail.endsWith(WITHHELD_TRAILER);
  if (withheld) tail = tail.slice(0, -WITHHELD_TRAILER.length);
  const cut = tail.startsWith(CUT_TRAILER);
  if (cut) {
    tail = tail.slice(CUT_TRAILER.length);
    notes.push(SHELL_COMMAND_REPORT_TEXT.cut);
  }
  let exitCode: number | undefined;
  if (tail === "") {
    exitCode = 0;
  } else {
    if (!tail.startsWith(SHELL_COMMAND_REPORT_SEPARATOR)) return undefined;
    const status = tail.slice(SHELL_COMMAND_REPORT_SEPARATOR.length);
    const code = matchesStatus(status, EXIT_STATUS_PREFIX, EXIT_STATUS_DETAIL)
      ? Number(status.slice(EXIT_STATUS_PREFIX.length, -STATUS_END.length))
      : undefined;
    if (!cut && fence === undefined && status.startsWith(SPAWN_FAILURE_PREFIX)) {
      // A command that never started has no output to fence or cut, and its error is one line.
      if (!status.endsWith(STATUS_END) || status.search(LINE_BREAKS) !== -1) return undefined;
      notes.push(status);
    } else if (code !== undefined && Number.isSafeInteger(code)) {
      exitCode = code;
    } else if (
      code !== undefined ||
      status === SHELL_COMMAND_REPORT_TEXT.stopped ||
      matchesStatus(status, SIGNAL_PREFIX, SIGNAL_DETAIL) ||
      matchesStatus(status, TIMEOUT_PREFIX, TIMEOUT_DETAIL, TIMEOUT_SUFFIX)
    ) {
      notes.push(status);
    } else {
      return undefined;
    }
  }
  if (withheld) notes.push(SHELL_COMMAND_REPORT_TEXT.withheld);
  return {
    notes,
    report,
    ...(output === undefined ? {} : { output }),
    ...(exitCode === undefined ? {} : { exitCode }),
  };
}

/** The whole report after the original command and separator, including its Markdown fence and
 *  any trailers (`readShellCommandReport`'s `report`). */
export function completedShellOutput(text: string, body: string): string | undefined {
  return readShellCommandReport(text, body)?.report;
}
