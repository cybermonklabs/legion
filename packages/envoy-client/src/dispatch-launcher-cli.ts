import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import {
  connectSocket,
  LAUNCHER_COMMAND_TIMEOUT_MS,
  type LauncherCliIo,
  LauncherTimeoutError,
  validateArgv,
  validateIdentityStrings,
  withTimeout,
} from "./dispatch-launcher-cli-shared";
import {
  DECLARE_WAIT_COMMAND,
  OLD_START_TASK_COMMAND,
  REPORT_COMMAND,
  TASK_START_COMMAND,
} from "./dispatch-launcher-commands";
import type { PullRequestMeta, QueryPullRequest } from "./dispatch-launcher-commit-check";
import {
  declareWait,
  isLauncherManaged,
  launcherSocketPath,
  queryAgentIdentity,
} from "./dispatch-launcher-identity";
import { resolveWorkerCredential, SEND_TIMEOUT_MS, sendToDispatch } from "./dispatch-launcher-send";
import {
  isAllowedWaitPath,
  newIdempotencyKey,
  readTaskFile,
  type SavedWaitFields,
  saveRequest,
  waitPath,
} from "./dispatch-saved-request";
import type { LauncherAgentIdentity } from "./launcher-client";
import { LAUNCHER_SOCKET_VARIABLE, LauncherConnectionError } from "./launcher-client";

const LAUNCHER_WAIT_SILENCE_MS = 5_000;
const PENDING_WAIT_ADVICE =
  "the wait is saved and the launcher will send it; end the turn without sending again";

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

export {
  DECLARE_WAIT_COMMAND,
  OLD_START_TASK_COMMAND,
  REPORT_COMMAND,
  TASK_START_COMMAND,
} from "./dispatch-launcher-commands";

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

  if (rawBody !== undefined && bodyFile !== undefined) {
    io.stderr("dispatch declare-wait: --body and --body-file both set body\n");
    return USAGE;
  }

  if (bodyFile !== undefined) {
    if (waitingOn !== undefined || wakeAt !== undefined || sawOwnJob || sawNoOwnJob) {
      io.stderr(
        "dispatch declare-wait: --body-file cannot be combined with --waiting-on, --wake-at, --own-job or --no-own-job\n"
      );
      return USAGE;
    }
    if (io.readText === undefined) {
      io.stderr("dispatch declare-wait: --body-file is not available in this context\n");
      return USAGE;
    }
    try {
      rawBody = io.readText(bodyFile);
    } catch (error) {
      io.stderr(
        `dispatch declare-wait: could not read ${bodyFile === "-" ? "stdin" : bodyFile}: ${error instanceof Error ? error.message : String(error)}\n`
      );
      return USAGE;
    }
  }

  if (
    rawBody !== undefined &&
    (waitingOn !== undefined || wakeAt !== undefined || sawOwnJob || sawNoOwnJob)
  ) {
    io.stderr(
      "dispatch declare-wait: --body cannot be combined with --waiting-on, --wake-at, --own-job or --no-own-job\n"
    );
    return USAGE;
  }
  if (sawOwnJob && sawNoOwnJob) {
    io.stderr("dispatch declare-wait: --own-job and --no-own-job cannot both be given\n");
    return USAGE;
  }

  let parsed: { waiting_on: string; wake_at: string; own_job: boolean };
  if (rawBody !== undefined) {
    let raw: unknown;
    try {
      raw = JSON.parse(rawBody);
    } catch {
      io.stderr("dispatch declare-wait: --body is not valid JSON\n");
      return USAGE;
    }
    const result = parseWaitBody(raw);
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

  const socket = connectSocket(env);
  if (socket === undefined) {
    io.stderr(
      `dispatch declare-wait: not in a managed session (${LAUNCHER_SOCKET_VARIABLE} is not set)\n`
    );
    return REFUSED;
  }

  let savedKey: string | undefined;
  try {
    const identity = await withTimeout(
      queryAgentIdentity(socket),
      LAUNCHER_COMMAND_TIMEOUT_MS,
      "dispatch declare-wait",
      () => socket.destroy()
    );

    const savedDir = identity.saved;
    if (typeof savedDir !== "string" || savedDir === "") {
      io.stderr("dispatch declare-wait: launcher did not provide a saved directory\n");
      return REFUSED;
    }

    let taskFile: ReturnType<typeof readTaskFile>;
    try {
      taskFile = readTaskFile(savedDir);
    } catch {
      taskFile = undefined;
    }
    if (
      taskFile === undefined ||
      taskFile.state !== "started" ||
      taskFile.session !== identity.session
    ) {
      io.stderr("dispatch declare-wait: no started task. Run dispatch task start first.\n");
      return REFUSED;
    }

    const issueForRequest = taskFile.issue;
    const attempt = taskFile.attempt;
    const launch = taskFile.launch;
    const bindingId = taskFile.binding_id;
    const taskKey = taskFile.task_key;
    const teamRun = taskFile.team_run;
    if (
      issueForRequest === undefined ||
      attempt === undefined ||
      launch === undefined ||
      bindingId === undefined ||
      !taskKey ||
      !teamRun
    ) {
      io.stderr("dispatch declare-wait: no started task. Run dispatch task start first.\n");
      return REFUSED;
    }
    if (
      !validateIdentityStrings(
        {
          issue: issueForRequest,
          attempt,
          binding_id: bindingId,
          session: identity.session,
        },
        "declare-wait",
        io
      )
    ) {
      return REFUSED;
    }

    const key = newIdempotencyKey();
    const dispatchPath = waitPath(issueForRequest, key);
    if (!isAllowedWaitPath(dispatchPath)) {
      io.stderr(`dispatch declare-wait: generated path ${dispatchPath} is not a valid wait path\n`);
      return REFUSED;
    }

    const taskWaitBody = JSON.stringify({
      task_wait: {
        task_key: taskKey,
        attempt,
        launch,
        session: identity.session,
        team_run: teamRun,
        binding_id: bindingId,
        waiting_on: parsed.waiting_on,
        wake_at: parsed.wake_at,
        own_job: parsed.own_job,
      },
    });

    const savedAt = new Date().toISOString();
    const fields: SavedWaitFields = {
      key,
      kind: "wait",
      method: "PUT",
      path: dispatchPath,
      body: taskWaitBody,
      own_job: parsed.own_job,
      issue: issueForRequest,
      attempt,
      launch,
      binding_id: bindingId,
      session: identity.session,
      saved_at: savedAt,
    };

    try {
      saveRequest(savedDir, fields);
    } catch (sizeError) {
      if (sizeError instanceof Error && sizeError.message.includes("byte limit")) {
        io.stderr(`dispatch declare-wait: ${sizeError.message}\n`);
        return REFUSED;
      }
      throw sizeError;
    }
    savedKey = key;

    try {
      const result = await withTimeout(
        declareWait(socket, key),
        LAUNCHER_WAIT_SILENCE_MS,
        "dispatch declare-wait (launcher)",
        undefined
      );
      if (result.state === "refused") {
        io.stderr("dispatch declare-wait: launcher could not read the saved wait\n");
        return REFUSED;
      }
    } catch (launcherError) {
      if (
        !(
          launcherError instanceof LauncherTimeoutError ||
          launcherError instanceof LauncherConnectionError
        )
      )
        throw launcherError;
    }

    const resolved = await resolveWorkerCredential(env, identity.session, "declare-wait");
    if ("reason" in resolved) {
      io.stderr(`dispatch declare-wait: ${resolved.reason}; ${PENDING_WAIT_ADVICE}\n`);
      io.stdout(`${JSON.stringify({ key, saved: true, sent: false })}\n`);
      return OK;
    }
    const outcome = await sendToDispatch({
      method: "PUT",
      path: dispatchPath,
      key,
      body: taskWaitBody,
      savedDir,
      config: resolved.config,
      fetchImpl: io.fetchImpl,
      timeoutMs: io.reportTimeoutMs ?? SEND_TIMEOUT_MS,
    });
    switch (outcome.kind) {
      case "final":
        if (outcome.status >= 200 && outcome.status < 300) {
          if (outcome.saveError !== undefined)
            io.stderr(`dispatch declare-wait: ${outcome.saveError}; ${PENDING_WAIT_ADVICE}\n`);
          io.stdout(
            `${JSON.stringify({ key, saved: true, sent: true, status: outcome.status })}\n`
          );
          return OK;
        }
        io.stderr(`dispatch declare-wait: refused (${outcome.status}): ${outcome.body}\n`);
        io.stdout(`${JSON.stringify({ key, saved: true, sent: true, status: outcome.status })}\n`);
        return REFUSED;
      case "historical":
        io.stderr(`dispatch declare-wait: ${outcome.detail}; ${PENDING_WAIT_ADVICE}\n`);
        io.stdout(`${JSON.stringify({ key, saved: true, sent: true })}\n`);
        return OK;
      case "not-yet":
        io.stderr(`dispatch declare-wait: ${outcome.detail}; ${PENDING_WAIT_ADVICE}\n`);
        io.stdout(`${JSON.stringify({ key, saved: true, sent: true })}\n`);
        return OK;
      case "no-answer":
        io.stderr(`dispatch declare-wait: ${outcome.detail}; ${PENDING_WAIT_ADVICE}\n`);
        io.stdout(`${JSON.stringify({ key, saved: true, sent: outcome.sent ?? false })}\n`);
        return OK;
    }
  } catch (error) {
    io.stderr(`dispatch declare-wait: ${error instanceof Error ? error.message : String(error)}\n`);
    if (savedKey !== undefined) {
      io.stderr(`dispatch declare-wait: ${PENDING_WAIT_ADVICE}\n`);
      io.stdout(`${JSON.stringify({ key: savedKey, saved: true, sent: false })}\n`);
      return OK;
    }
    return REFUSED;
  } finally {
    socket.destroy();
  }
}

export {
  connectSocket,
  LAUNCHER_COMMAND_TIMEOUT_MS,
  type LauncherCliIo,
  LauncherTimeoutError,
  PENDING_ADVICE,
  VALUE_FLAGS,
  validateArgv,
  validateIdentityStrings,
  withTimeout,
} from "./dispatch-launcher-cli-shared";
export { runReportCommand } from "./dispatch-launcher-report";

export type { PullRequestMeta, QueryPullRequest };
export { isLauncherManaged, launcherSocketPath };
