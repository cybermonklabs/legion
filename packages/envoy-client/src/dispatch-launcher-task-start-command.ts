import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import {
  connectSocket,
  errorSuffix,
  LAUNCHER_COMMAND_TIMEOUT_MS,
  type LauncherCliIo,
  LauncherTimeoutError,
  withTimeout,
} from "./dispatch-launcher-cli-shared";
import { TASK_START_COMMAND } from "./dispatch-launcher-commands";
import { queryAgentIdentity } from "./dispatch-launcher-identity";
import { resolveWorkerCredential } from "./dispatch-launcher-send";
import { authenticatedTaskStart, type PendingLaunch } from "./dispatch-launcher-task-start";
import {
  listPendingReports,
  newestEarlierWait,
  newestUncountedReport,
  readSavedRequest,
  readTaskFile,
  type TaskFile,
  writeTaskFile,
} from "./dispatch-saved-request";
import { LAUNCHER_SOCKET_VARIABLE, LauncherConnectionError } from "./launcher-client";

const HELP_TEXT = [
  "dispatch task start",
  "",
  "Read this session's task assignment from Dispatch.",
  "Prints the task text to stdout on success.",
  "Writes task.json to the saved directory.",
  "",
  "On 409, updates task.json to failed only when the conflict matches the",
  "current started task. A successor's state is never overwritten.",
  "",
  "Without a started task, report and declare-wait direct the agent to run",
  "dispatch task start first.",
].join("\n");

export async function runTaskStartCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  if (argv.length < 2 || argv[0] !== "task" || argv[1] !== "start") {
    io.stderr(`dispatch ${TASK_START_COMMAND}: expected exactly: dispatch task start\n`);
    return USAGE;
  }

  const remaining = argv.slice(2);

  if (remaining.includes("--help")) {
    io.stdout(`${HELP_TEXT}\n`);
    return OK;
  }

  for (const arg of remaining) {
    if (arg !== "--help" && arg !== "--dry-run") {
      io.stderr(`dispatch ${TASK_START_COMMAND}: unknown argument: ${arg}\n`);
      return USAGE;
    }
  }

  if (remaining.includes("--dry-run")) {
    io.stdout(`dispatch ${TASK_START_COMMAND}: dry run, no action taken\n`);
    return OK;
  }

  const socket = connectSocket(env);
  if (socket === undefined) {
    io.stderr(
      `dispatch ${TASK_START_COMMAND}: not in a managed session (${LAUNCHER_SOCKET_VARIABLE} is not set)\n`
    );
    return REFUSED;
  }

  let identityRead = false;
  try {
    const identity = await withTimeout(
      queryAgentIdentity(socket),
      LAUNCHER_COMMAND_TIMEOUT_MS,
      `dispatch ${TASK_START_COMMAND}`,
      () => socket.destroy()
    );

    identityRead = true;
    const session = identity.session;
    if (typeof session !== "string" || session === "") {
      io.stderr(`dispatch ${TASK_START_COMMAND}: launcher did not provide a session\n`);
      return REFUSED;
    }

    const savedDir = identity.saved;
    if (typeof savedDir !== "string" || savedDir === "") {
      io.stderr(`dispatch ${TASK_START_COMMAND}: launcher did not provide a saved directory\n`);
      return REFUSED;
    }

    const pending: PendingLaunch[] = [];
    try {
      const reports = listPendingReports(savedDir);
      for (const reportPath of reports) {
        try {
          const request = readSavedRequest(reportPath);
          if (request.session === session) {
            pending.push({
              attempt: request.attempt,
              launch: request.launch,
            });
          }
        } catch {}
      }
    } catch (error) {
      io.stderr(`dispatch ${TASK_START_COMMAND}: cannot list saved reports${errorSuffix(error)}\n`);
      return REFUSED;
    }

    const result = await authenticatedTaskStart(
      session,
      () => resolveWorkerCredential(env, session),
      pending,
      io.fetchImpl,
      io.sleepImpl,
      io.timerImpl
    );

    if (!result.ok) {
      if (!result.preserve) {
        const existing = readTaskFile(savedDir);
        const started = existing?.state === "started";
        const conflict = result.conflict;
        if (
          !started ||
          (conflict && existing.attempt === conflict.attempt && existing.launch === conflict.launch)
        ) {
          writeTaskFile(savedDir, {
            ...(started ? existing : { session }),
            state: "failed",
            reason: conflict?.reason ?? result.reason,
            at: new Date().toISOString(),
          });
        }
      }
      io.stderr(`dispatch ${TASK_START_COMMAND}: ${result.reason}\n`);
      return REFUSED;
    }

    const startedState: TaskFile = {
      state: "started",
      issue: result.identity.issue,
      task_key: result.identity.task_key,
      attempt: result.identity.attempt,
      launch: result.identity.launch,
      binding_id: result.identity.binding_id,
      team_run: result.identity.team_run,
      session,
      at: result.identity.read_at,
    };
    writeTaskFile(savedDir, startedState);

    const notices: string[] = [];
    try {
      const reportPath = newestUncountedReport(
        savedDir,
        result.identity.attempt,
        result.identity.launch
      );
      if (reportPath !== undefined) {
        notices.push(
          `An earlier start of this work saved a report that does not count. It is in the file \`${reportPath}\`; the answer of Dispatch lies beside it if there is one. Do not do the work again. Check whether that report is still true. If it is, send it as your own with \`dispatch report\`. If it is not, do only what is missing, and report that.`
        );
      }

      const waitPath = newestEarlierWait(savedDir, result.identity.attempt, result.identity.launch);
      if (waitPath !== undefined) {
        notices.push(
          `An earlier start of this work declared a wait. It does not hold for you. It is in the file \`${waitPath}\`. Check whether you still have to wait. If you do, declare it again with \`dispatch declare-wait\`.`
        );
      }
    } catch (error) {
      io.stderr(
        `dispatch ${TASK_START_COMMAND}: cannot read earlier notices${errorSuffix(error)}\n`
      );
    }
    io.stdout(notices.length ? `${notices.join("\n")}\n\n${result.text}` : result.text);
    return OK;
  } catch (error) {
    if (error instanceof LauncherTimeoutError) {
      io.stderr(`dispatch ${TASK_START_COMMAND}: timed out\n`);
      return REFUSED;
    }
    const reason =
      error instanceof LauncherConnectionError
        ? "launcher socket connection failed"
        : identityRead
          ? `cannot update task.json${errorSuffix(error)}`
          : `cannot read launcher identity${errorSuffix(error)}`;
    io.stderr(`dispatch ${TASK_START_COMMAND}: ${reason}\n`);
    return REFUSED;
  } finally {
    socket.destroy();
  }
}
