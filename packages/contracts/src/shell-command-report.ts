export const MOVED_SESSION_REASON = "this session is no longer the one open here.";

export function shellCommandFrom(body: string): string | undefined {
  if (!body.startsWith("!")) return undefined;
  const command = body.slice(1).trim();
  return command === "" ? undefined : command;
}

export const SHELL_COMMAND_REPORT_SEPARATOR = "\n\n";

export const SHELL_OUTPUT_MAX = 8_000;

const EXIT_STATUS_PREFIX = "The command ended with exit status ";
const SIGNAL_PREFIX = "The command was killed by ";
const TIMEOUT_PREFIX = "The command was stopped after ";
const TIMEOUT_SUFFIX = " ms.";
const SPAWN_FAILURE_PREFIX = "The command could not start: ";
const STATUS_END = ".";
const LINE_BREAKS = /[\r\n\u2028\u2029]+/gu;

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

export function isShellCommandReport(text: string, body: string): boolean {
  return (
    body.startsWith("!") &&
    text.startsWith(body) &&
    text.startsWith(SHELL_COMMAND_REPORT_SEPARATOR, body.length)
  );
}

export function shellCommandReportOutput(text: string, body: string): string | undefined {
  return isShellCommandReport(text, body)
    ? text.slice(body.length + SHELL_COMMAND_REPORT_SEPARATOR.length)
    : undefined;
}

const FENCE = /^(`{3,})\n/u;
const CUT_TRAILER = SHELL_COMMAND_REPORT_SEPARATOR + SHELL_COMMAND_REPORT_TEXT.cut;
const WITHHELD_TRAILER = SHELL_COMMAND_REPORT_SEPARATOR + SHELL_COMMAND_REPORT_TEXT.withheld;
const EXIT_STATUS_DETAIL = /^-?[1-9]\d*$/u;
const SIGNAL_DETAIL = /^(?:SIG[A-Z0-9]+(?:[+-]\d+)?|[1-9]\d*)$/u;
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

export interface ShellCommandReport {
  readonly report: string;
  readonly output?: string;
  readonly notes: readonly string[];
  readonly exitCode?: number;
}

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
