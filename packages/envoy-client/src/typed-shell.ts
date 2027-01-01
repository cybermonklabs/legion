import { basename } from "node:path";
import {
  MOVED_SESSION_REASON,
  SHELL_COMMAND_REPORT_SEPARATOR,
  SHELL_COMMAND_REPORT_TEXT,
  SHELL_OUTPUT_MAX,
} from "@legion/contracts/agent-stream";
import { cutText } from "@legion/contracts/text-cut";
import { messageFor } from "./errors";
import { jsonLineRecord } from "./json-line-record";
import { killGroup, spawnWatched } from "./process-group";

const SHELL_OUTPUT_BYTES = 4 * SHELL_OUTPUT_MAX;

const SHELL_DRAIN_GRACE_MS = 1_000;

const SHELL_COMMAND_HEADING =
  "A person ran this shell command in this session from Dispatch. Nothing is asked of you; this is the command and what it printed.";

export interface ShellCommandResult {
  readonly output: string;
  readonly cut: boolean;
  readonly status: string | undefined;
  readonly keptBytes: number;
}

export const SHELL_RECORD_FILE = "ENVOY_SHELL_RECORD_FILE";

export interface ShellCommandRecord {
  readonly index: number;
  readonly armedMs: number;
  readonly endedBy: "limit" | "stop" | "exit";
}

export interface ShellConfig {
  readonly shell: string;
  readonly env: Record<string, string | undefined>;
  readonly prefix?: string;
}

let commandsStarted = 0;

const recordShellCommand = jsonLineRecord<ShellCommandRecord>(process.env, SHELL_RECORD_FILE);

function shellInvocation(
  command: string,
  config: ShellConfig
): {
  readonly argv: string[];
  readonly env: Record<string, string>;
} {
  const childEnv: Record<string, string> = {};
  for (const [key, value] of Object.entries(config.env)) {
    if (value !== undefined) childEnv[key] = value;
  }
  delete childEnv["BASH_ENV"];
  delete childEnv["ENV"];
  const args = basename(config.shell).includes("zsh") ? ["-f", "-c"] : ["-c"];
  return {
    argv: [config.shell, ...args, config.prefix ? `${config.prefix} ${command}` : command],
    env: childEnv,
  };
}

type ShellSubprocess = Bun.Subprocess<"pipe", "pipe", "pipe">;

class BoundedOutput {
  readonly #kept = new Uint8Array(SHELL_OUTPUT_BYTES);
  #length = 0;

  take(chunk: Uint8Array): void {
    const room = this.#kept.length - this.#length;
    if (room <= 0) return;
    const keep = chunk.length <= room ? chunk : chunk.subarray(0, room);
    this.#kept.set(keep, this.#length);
    this.#length += keep.length;
  }

  get bytes(): number {
    return this.#length;
  }

  text(): string {
    return new TextDecoder().decode(this.#kept.subarray(0, this.#length));
  }
}

interface StreamRead {
  readonly read: Promise<void>;
  readonly cancel: () => void;
}

function drain(stream: ReadableStream<Uint8Array>, output: BoundedOutput): StreamRead {
  const reader = stream.getReader();
  const read = (async () => {
    try {
      for (;;) {
        const chunk = await reader.read();
        if (chunk.done) return;
        output.take(chunk.value);
      }
    } catch {}
  })();
  return {
    read,
    cancel: () => {
      void reader.cancel().catch(() => {});
    },
  };
}

async function drained(reads: readonly StreamRead[]): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  const give = setTimeout(() => {
    for (const read of reads) read.cancel();
    resolve();
  }, SHELL_DRAIN_GRACE_MS);
  try {
    await Promise.race([Promise.all(reads.map((read) => read.read)), promise]);
  } finally {
    clearTimeout(give);
  }
}

export async function runShellCommand(
  command: string,
  options: {
    readonly cwd: string;
    readonly limitMs: number;
    readonly shellConfig: ShellConfig;
    readonly started?: (stop: () => void) => void;
  }
): Promise<ShellCommandResult> {
  let child: ShellSubprocess;
  let endGroup: () => void;
  try {
    const invocation = shellInvocation(command, options.shellConfig);
    ({ child, endGroup } = spawnWatched(invocation.argv, {
      cwd: options.cwd,
      env: invocation.env,
      stderr: "pipe",
      stdout: "pipe",
    }));
  } catch (error) {
    return {
      cut: false,
      output: "",
      status: SHELL_COMMAND_REPORT_TEXT.spawnFailure(messageFor(error)),
      keptBytes: 0,
    };
  }
  const index = commandsStarted;
  commandsStarted += 1;
  const printed = new BoundedOutput();
  const reads = [drain(child.stdout, printed), drain(child.stderr, printed)];
  let ended: "limit" | "stop" | undefined;
  let over = false;
  const kill = (why: "limit" | "stop"): void => {
    if (over) return;
    ended ??= why;
    child.kill("SIGKILL");
    killGroup(child.pid);
  };
  const limit = setTimeout(() => kill("limit"), options.limitMs);
  options.started?.(() => kill("stop"));
  try {
    await child.exited;
  } finally {
    over = true;
    clearTimeout(limit);
    endGroup();
  }
  recordShellCommand?.({ index, armedMs: options.limitMs, endedBy: ended ?? "exit" });
  await drained(reads);
  const output = printable(printed.text());
  const cut = output.length > SHELL_OUTPUT_MAX;
  return {
    cut,
    output: cutText(output, SHELL_OUTPUT_MAX).trimEnd(),
    status: statusOf(child, ended, options.limitMs),
    keptBytes: printed.bytes,
  };
}

function printable(output: string): string {
  return output.replace(/\p{Cc}/gu, (control) =>
    control === "\n" || control === "\t" ? control : ""
  );
}

function statusOf(
  child: ShellSubprocess,
  ended: "limit" | "stop" | undefined,
  limitMs: number
): string | undefined {
  if (ended === "limit") return SHELL_COMMAND_REPORT_TEXT.timeout(limitMs);
  if (ended === "stop") return SHELL_COMMAND_REPORT_TEXT.stopped;
  if (child.signalCode !== null) return SHELL_COMMAND_REPORT_TEXT.signal(String(child.signalCode));
  if (child.exitCode !== 0) return SHELL_COMMAND_REPORT_TEXT.exitStatus(child.exitCode);
  return undefined;
}

function fenced(output: string): string {
  let longest = 0;
  for (const run of output.match(/`+/g) ?? []) longest = Math.max(longest, run.length);
  const fence = "`".repeat(Math.max(3, longest + 1));
  return `${fence}\n${output}\n${fence}`;
}

export function shellCommandReport(line: string, result: ShellCommandResult): string {
  const output = result.output === "" ? SHELL_COMMAND_REPORT_TEXT.empty : fenced(result.output);
  const parts = [line, output];
  if (result.cut) parts.push(SHELL_COMMAND_REPORT_TEXT.cut);
  if (result.status !== undefined) parts.push(result.status);
  return parts.join(SHELL_COMMAND_REPORT_SEPARATOR);
}

export function shellCommandWithheldReport(report: string): string {
  return `${report}${SHELL_COMMAND_REPORT_SEPARATOR}${SHELL_COMMAND_REPORT_TEXT.withheld}`;
}

export function shellCommandMessage(report: string): string {
  return `${SHELL_COMMAND_HEADING}${SHELL_COMMAND_REPORT_SEPARATOR}${report}`;
}

function shellCommandRefusal(line: string, why: string): string {
  return `${line}${SHELL_COMMAND_REPORT_SEPARATOR}The command was not run: ${why}`;
}

export function shellCommandBusyReport(line: string, running: string): string {
  return shellCommandRefusal(line, `this session is still running !${running}.`);
}

export function shellCommandShutdownReport(line: string): string {
  return shellCommandRefusal(line, "this session is shutting down.");
}

export function shellCommandMovedReport(line: string): string {
  return shellCommandRefusal(line, MOVED_SESSION_REASON);
}

export function shellCommandStaleReport(line: string): string {
  return shellCommandRefusal(line, "the session is no longer current.");
}

export function shellCommandStoppedReport(line: string): string {
  return shellCommandRefusal(line, "the session was stopped before the command started.");
}

export function shellCommandEnvironmentRefusal(line: string, detail: string): string {
  return shellCommandRefusal(line, `the host process environment is not available — ${detail}`);
}

export const SHELL_COMMAND_LATE_REPLY =
  "The command was not run: it did not return to this session before the 60-second deadline.";
