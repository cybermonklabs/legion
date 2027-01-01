import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import {
  connectSocket,
  LAUNCHER_COMMAND_TIMEOUT_MS,
  type LauncherCliIo,
  validateArgv,
  withTimeout,
} from "./dispatch-launcher-cli-shared";
import {
  DECLARE_WAIT_COMMAND,
  OLD_START_TASK_COMMAND,
  REPORT_COMMAND,
} from "./dispatch-launcher-commands";
import { isLauncherManaged, queryAgentIdentity } from "./dispatch-launcher-identity";
import { readBody, submit } from "./dispatch-launcher-submit";
import type { LauncherAgentIdentity } from "./launcher-client";
import { LAUNCHER_SOCKET_VARIABLE } from "./launcher-client";

const KNOWN_WAIT_FLAGS = new Set([
  "--body",
  "--body-file",
  "--waiting-on",
  "--wake-at",
  "--own-job",
  "--no-own-job",
  "--help",
  "--dry-run",
]);
const KNOWN_AGENT_FLAGS = new Set(["--help", "--dry-run"]);
const KNOWN_START_TASK_FLAGS = new Set(["--help", "--dry-run"]);

export function isAgentCommand(argv: readonly string[]): boolean {
  return argv[0] === "agent";
}

export function isStartTaskCommand(argv: readonly string[]): boolean {
  return argv[0] === OLD_START_TASK_COMMAND;
}

export function isTaskStartCommand(argv: readonly string[]): boolean {
  return argv[0] === "task" && argv[1] === "start";
}

export function isDeclareWaitCommand(argv: readonly string[]): boolean {
  return argv[0] === DECLARE_WAIT_COMMAND;
}

export function isReportCommand(argv: readonly string[]): boolean {
  return argv[0] === REPORT_COMMAND;
}

export async function launcherIdentity(
  env: Readonly<Record<string, string | undefined>>
): Promise<LauncherAgentIdentity | undefined> {
  const socket = connectSocket(env);
  if (socket === undefined) return undefined;
  try {
    return await withTimeout(
      queryAgentIdentity(socket),
      LAUNCHER_COMMAND_TIMEOUT_MS,
      "dispatch identity",
      () => socket.destroy()
    );
  } finally {
    socket.destroy();
  }
}

export async function runAgentCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  if (argv.includes("--help")) {
    io.stdout("dispatch agent\n\nPrint the agent identity from the launcher.\n");
    return OK;
  }

  const bad = validateArgv(argv, KNOWN_AGENT_FLAGS);
  if (bad.length > 0) {
    io.stderr(`dispatch agent: invalid arguments: ${bad.join("; ")}\n`);
    return USAGE;
  }

  if (argv.includes("--dry-run")) {
    io.stdout("dispatch agent: dry run, no action taken\n");
    return OK;
  }

  const socket = connectSocket(env);
  if (socket === undefined) {
    io.stderr(
      `dispatch agent: not in a managed session (${LAUNCHER_SOCKET_VARIABLE} is not set)\n`
    );
    return REFUSED;
  }

  try {
    const identity = await withTimeout(
      queryAgentIdentity(socket),
      LAUNCHER_COMMAND_TIMEOUT_MS,
      "dispatch agent",
      () => socket.destroy()
    );
    io.stdout(`${JSON.stringify(identity, null, 2)}\n`);
    return OK;
  } catch (error) {
    io.stderr(`dispatch agent: ${error instanceof Error ? error.message : String(error)}\n`);
    return REFUSED;
  } finally {
    socket.destroy();
  }
}

export async function runStartTaskCommand(
  _argv: readonly string[],
  _env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  io.stderr("dispatch start-task is replaced by dispatch task start.\n");
  return USAGE;
}

const ISO_DATETIME_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/;

function parseWaitBody(
  raw: unknown
): { waiting_on: string; wake_at: string; own_job: boolean } | string {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    return "body does not match schema: body must be a JSON object";
  }
  const obj = raw as Record<string, unknown>;
  if (typeof obj["waiting_on"] !== "string" || obj["waiting_on"] === "") {
    return "body does not match schema: waiting_on must be a non-empty string";
  }
  if (typeof obj["wake_at"] !== "string" || !ISO_DATETIME_RE.test(obj["wake_at"])) {
    return "body does not match schema: wake_at must be an ISO 8601 datetime string with a time component";
  }
  if (typeof obj["own_job"] !== "boolean") {
    return "body does not match schema: own_job must be a boolean";
  }
  return { waiting_on: obj["waiting_on"], wake_at: obj["wake_at"], own_job: obj["own_job"] };
}

export async function runDeclareWaitCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  if (argv.length === 0 || argv.includes("--help")) {
    io.stdout(
      `${[
        "dispatch declare-wait --body <json>",
        "dispatch declare-wait --body-file <path | ->",
        "dispatch declare-wait --waiting-on <text> --wake-at <iso> --own-job | --no-own-job",
        "",
        "Save a wait and send it to Dispatch. --body: JSON with waiting_on, wake_at, own_job.",
        "--body-file: read body from a file (- for stdin). --own-job: pod stays awake for the job.",
      ].join("\n")}\n`
    );
    return argv.includes("--help") ? OK : USAGE;
  }

  const bad = validateArgv(argv, KNOWN_WAIT_FLAGS);
  if (bad.length > 0) {
    io.stderr(`dispatch declare-wait: invalid arguments: ${bad.join("; ")}\n`);
    return USAGE;
  }

  if (argv.includes("--dry-run")) {
    io.stdout("dispatch declare-wait: dry run, no action taken\n");
    return OK;
  }

  let rawBody: string | undefined;
  let bodyFile: string | undefined;
  let waitingOn: string | undefined;
  let wakeAt: string | undefined;
  let ownJob: boolean | undefined;
  let sawOwnJob = false;
  let sawNoOwnJob = false;
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === "--body" && i + 1 < argv.length) {
      rawBody = argv[++i];
    } else if (argv[i] === "--body-file" && i + 1 < argv.length) {
      bodyFile = argv[++i];
    } else if (argv[i] === "--waiting-on" && i + 1 < argv.length) {
      waitingOn = argv[++i];
    } else if (argv[i] === "--wake-at" && i + 1 < argv.length) {
      wakeAt = argv[++i];
    } else if (argv[i] === "--own-job") {
      ownJob = true;
      sawOwnJob = true;
    } else if (argv[i] === "--no-own-job") {
      ownJob = false;
      sawNoOwnJob = true;
    }
  }

  if (
    (rawBody !== undefined || bodyFile !== undefined) &&
    (waitingOn !== undefined || wakeAt !== undefined || sawOwnJob || sawNoOwnJob)
  ) {
    const flag = bodyFile === undefined ? "--body" : "--body-file";
    io.stderr(
      `dispatch declare-wait: ${flag} cannot be combined with --waiting-on, --wake-at, --own-job or --no-own-job\n`
    );
    return USAGE;
  }
  if (sawOwnJob && sawNoOwnJob) {
    io.stderr("dispatch declare-wait: --own-job and --no-own-job cannot both be given\n");
    return USAGE;
  }

  let parsed: { waiting_on: string; wake_at: string; own_job: boolean };
  if (rawBody !== undefined || bodyFile !== undefined) {
    const input = readBody(rawBody, bodyFile, io);
    if ("error" in input) {
      io.stderr(`dispatch declare-wait: ${input.error}\n`);
      return USAGE;
    }
    const result = parseWaitBody(input.value);
    if (typeof result === "string") {
      io.stderr(`dispatch declare-wait: ${result}\n`);
      return USAGE;
    }
    parsed = result;
  } else {
    if (waitingOn === undefined || wakeAt === undefined) {
      io.stderr("dispatch declare-wait: --body or both --waiting-on and --wake-at are required\n");
      return USAGE;
    }
    if (!ISO_DATETIME_RE.test(wakeAt)) {
      io.stderr(
        "dispatch declare-wait: body does not match schema: wake_at must be an ISO 8601 datetime string with a time component\n"
      );
      return USAGE;
    }
    if (ownJob === undefined) {
      io.stderr("dispatch declare-wait: --own-job or --no-own-job is required\n");
      return USAGE;
    }
    parsed = { waiting_on: waitingOn, wake_at: wakeAt, own_job: ownJob };
  }

  return submit({ kind: "wait", body: parsed }, env, io);
}

export { runReportCommand } from "./dispatch-launcher-report";

export { isLauncherManaged };
