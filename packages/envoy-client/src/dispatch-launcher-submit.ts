import { OK, REFUSED } from "./dispatch-commands/exit-codes";
import {
  connectSocket,
  errorCode,
  LAUNCHER_COMMAND_TIMEOUT_MS,
  type LauncherCliIo,
  LauncherTimeoutError,
  PENDING_ADVICE,
  validateIdentityStrings,
  withTimeout,
} from "./dispatch-launcher-cli-shared";
import { declareWait, queryAgentIdentity } from "./dispatch-launcher-identity";
import {
  parseV2Error,
  resolveWorkerCredential,
  type SendOutcome,
  sendToDispatch,
} from "./dispatch-launcher-send";
import {
  acceptedReports,
  isAllowedReportPath,
  isAllowedWaitPath,
  newIdempotencyKey,
  readTaskFile,
  type SavedRequestFields,
  saveRequest,
  waitPath,
} from "./dispatch-saved-request";
import {
  LAUNCHER_SOCKET_VARIABLE,
  LauncherConnectionError,
  type LauncherSocket,
  UnexpectedWaitReply,
} from "./launcher-client";

type Submission =
  | { kind: "report"; body: Record<string, unknown> }
  | { kind: "wait"; body: { waiting_on: string; wake_at: string; own_job: boolean } };
const LAUNCHER_WAIT_SILENCE_MS = 5_000;
const PENDING_WAIT_ADVICE =
  "the wait is saved and the launcher will send it; end the turn without sending again";

export function readBody(
  raw: string | undefined,
  file: string | undefined,
  io: LauncherCliIo
): { value: unknown } | { error: string } {
  if (raw !== undefined && file !== undefined)
    return { error: "--body and --body-file both set body" };
  if (file !== undefined) {
    if (io.readText === undefined) return { error: "--body-file is not available in this context" };
    try {
      raw = io.readText(file);
    } catch (error) {
      return {
        error: `could not read ${file === "-" ? "stdin" : file}: ${error instanceof Error ? error.message : String(error)}`,
      };
    }
  }
  if (raw === undefined) return { error: "--body or --body-file is required" };
  try {
    return { value: JSON.parse(raw) };
  } catch {
    return { error: "--body is not valid JSON" };
  }
}

function startedTask(savedDir: string, session: string, command: string, io: LauncherCliIo) {
  const task = readTaskFile(savedDir);
  if (task?.state !== "started" || task.session !== session || !task.task_key || !task.team_run) {
    io.stderr(`dispatch ${command}: no started task. Run dispatch task start first.\n`);
    return undefined;
  }
  const fields = { issue: task.issue, attempt: task.attempt, binding_id: task.binding_id, session };
  if (!validateIdentityStrings(fields, command, io)) return undefined;
  return { ...fields, launch: task.launch, task_key: task.task_key, team_run: task.team_run };
}

async function maySendWait(socket: LauncherSocket, key: string, io: LauncherCliIo) {
  try {
    const result = await withTimeout(
      declareWait(socket, key),
      LAUNCHER_WAIT_SILENCE_MS,
      "dispatch declare-wait (launcher)",
      undefined,
      io.timerImpl
    );
    return result.state !== "refused";
  } catch (error) {
    if (error instanceof LauncherTimeoutError || error instanceof LauncherConnectionError)
      return true;
    throw error;
  }
}

function line(value: string): string {
  return value.replace(/\p{Cc}/gu, "").trim();
}
function pendingPull(
  body: Record<string, unknown>,
  outcome: Extract<SendOutcome, { kind: "not-yet" }>
): string {
  const { reason } = outcome;
  const pull = body["pull_request"];
  const repo =
    pull && typeof pull === "object" && "repository" in pull ? pull.repository : undefined;
  const number = pull && typeof pull === "object" && "number" in pull ? pull.number : undefined;
  const valid =
    typeof repo === "string" &&
    /^[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+$/.test(repo) &&
    typeof number === "number" &&
    Number.isSafeInteger(number) &&
    number > 0;
  const prefix = valid
    ? `Dispatch cannot confirm the original identity of ${repo}#${number} yet.`
    : "Dispatch cannot confirm the pull request identity yet.";
  const advice =
    "The report is saved and the launcher will retry. If the number is right, end the turn. If that is a wrong number, run dispatch report with the correct one.";
  let detail = line(reason ?? "");
  if (detail.startsWith(prefix)) detail = detail.slice(prefix.length).trim();
  if (detail.startsWith("Dispatch cannot confirm the original identity of ")) detail = "";
  for (const suffix of ["Dispatch records pull request IDs", "Keep this report pending"])
    detail = (detail.split(suffix, 1)[0] ?? "").trim();
  return [
    `HTTP ${outcome.status} ${outcome.code}`,
    outcome.missingKey ? "(no key echo)" : "",
    prefix,
    detail,
    advice,
  ]
    .filter(Boolean)
    .join(" ");
}

function textField(body: string, field: string): string | undefined {
  try {
    const parsed: unknown = JSON.parse(body);
    const value =
      parsed && typeof parsed === "object" && field in parsed
        ? (parsed as Record<string, unknown>)[field]
        : undefined;
    const text = typeof value === "string" ? line(value) : "";
    return text === "" ? undefined : text;
  } catch {
    return undefined;
  }
}

type HeldReport = { path: string; verdict: string | undefined; receipt: string | undefined };

function heldReport(
  savedDir: string,
  launch: { issue: string; attempt: string; launch: number }
): HeldReport | undefined {
  try {
    const accepted = acceptedReports(savedDir, launch);
    const corrected = new Set(
      accepted.map(({ request }) => textField(request.body, "after_receipt")?.toLowerCase())
    );
    return accepted
      .map(({ path, request, answer }) => ({
        path,
        verdict: textField(request.body, "verdict"),
        receipt: textField(answer.body, "id"),
      }))
      .filter(({ receipt }) => receipt === undefined || !corrected.has(receipt))
      .at(-1);
  } catch {
    return undefined;
  }
}

function conflict(verdict: string | undefined, held: HeldReport | undefined): string {
  const refused = "refused (409). Dispatch holds another report of this launch";
  const end = "and end your turn.";
  if (held === undefined)
    return verdict === undefined
      ? `${refused}, and this report was not taken. This command cannot see what that report says. Unless you know that it says what this one says, tell your architect now what is right, ${end}`
      : `${refused}, and this report, with the verdict ${verdict}, was not taken. This command cannot see which verdict that report has. Unless you know that it is ${verdict} too, tell your architect now which verdict is right, ${end}`;
  if (verdict !== undefined && held.verdict === verdict)
    return `${refused}, with the same verdict, ${verdict}, and that report counts. This report was not taken. No further report is needed.`;
  const kept = `and that report counts; it is in the file \`${held.path}\`.`;
  const again = "was not taken, and sending it again does not change that.";
  if (verdict === undefined && held.verdict === undefined)
    return `${refused}, ${kept} This report ${again} If that report does not say what you meant, tell your architect now what is right, ${end}`;
  const verdictText = (word: string | undefined) =>
    word === undefined ? "no verdict" : `the verdict ${word}`;
  return `${refused}, with ${verdictText(held.verdict)}, ${kept} This report, with ${verdictText(verdict)}, ${again} Tell your architect now which verdict is right, ${end}`;
}

function refusal(
  body: Submission,
  outcome: Extract<SendOutcome, { kind: "final" }>,
  held: () => HeldReport | undefined
): string {
  const reason = parseV2Error(outcome.body).error;
  if (
    body.kind === "report" &&
    outcome.status === 409 &&
    outcome.code === "RUN_REPORT_CONFLICT" &&
    reason === "this submission already holds different report facts"
  ) {
    const verdict = body.body["verdict"];
    const counts = held();
    const text = conflict(
      typeof verdict === "string" && verdict !== "" ? verdict : undefined,
      counts
    );
    return counts?.receipt === undefined
      ? text
      : `${text} If Dispatch returned that report to you, report again with "after_receipt": "${counts.receipt}" in the body.`;
  }
  return [`refused (${outcome.status})`, outcome.code, reason].filter(Boolean).join(": ");
}

function failureCode(error: unknown): string {
  if (error instanceof UnexpectedWaitReply) return error.message;
  return errorCode(error) ?? "unknown cause";
}

export async function submit(
  body: Submission,
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  const command = body.kind === "report" ? "report" : "declare-wait";
  const advice = body.kind === "report" ? PENDING_ADVICE : PENDING_WAIT_ADVICE;
  function explain(text: string) {
    io.stderr(`dispatch ${command}: ${line(text)}\n`);
  }
  function refuse(text: string) {
    explain(text);
    return REFUSED;
  }
  const socket = connectSocket(env);
  if (!socket) return refuse(`not in a managed session (${LAUNCHER_SOCKET_VARIABLE} is not set)`);
  try {
    const identity = await withTimeout(
      queryAgentIdentity(socket),
      LAUNCHER_COMMAND_TIMEOUT_MS,
      "launcher identity",
      () => socket.destroy()
    );
    const savedDir = identity.saved;
    if (!savedDir || typeof savedDir !== "string")
      return refuse("launcher did not provide a saved directory");
    const task = startedTask(savedDir, identity.session, command, io);
    if (!task) return REFUSED;
    const { task_key, team_run, ...request } = task;
    const key = newIdempotencyKey();
    const saved_at = new Date().toISOString();
    const common = { ...request, key, saved_at, method: "PUT" as const };
    let fields: SavedRequestFields;
    if (body.kind === "report") {
      for (const field of ["launch", "binding_id"] as const) {
        if (field in body.body && body.body[field] !== request[field])
          return refuse(`body ${field} does not match identity ${field}`);
      }
      const path = `/api/v2/issues/${task.issue}/runs/${task.attempt}/reports`;
      if (!isAllowedReportPath(path))
        return refuse(`generated path ${path} is not a valid report path`);
      fields = {
        ...common,
        kind: "report",
        path,
        body: JSON.stringify({
          ...body.body,
          launch: task.launch,
          binding_id: task.binding_id,
          saved_at,
        }),
      };
    } else {
      const path = waitPath(task.issue, key);
      if (!isAllowedWaitPath(path))
        return refuse(`generated path ${path} is not a valid wait path`);
      const { attempt, launch, session, binding_id } = task;
      fields = {
        ...common,
        kind: "wait",
        path,
        own_job: body.body.own_job,
        body: JSON.stringify({
          task_wait: { task_key, attempt, launch, session, team_run, binding_id, ...body.body },
        }),
      };
    }
    saveRequest(savedDir, fields);
    function answer(sent: boolean, status?: number, notice?: string) {
      io.stdout(`${JSON.stringify({ key, saved: true, sent, status, notice })}\n`);
    }
    try {
      if (body.kind === "wait" && !(await maySendWait(socket, key, io)))
        return refuse("launcher could not read the saved wait");
      const outcome = await sendToDispatch({
        method: fields.method,
        path: fields.path,
        key,
        body: fields.body,
        savedDir,
        config: () => resolveWorkerCredential(env, task.session),
        fetchImpl: io.fetchImpl,
        timerImpl: io.timerImpl,
      });
      if (outcome.kind === "final") {
        if (outcome.saveError !== undefined)
          explain(outcome.status < 300 ? `${outcome.saveError}; ${advice}` : outcome.saveError);
        const accepted = outcome.status >= 200 && outcome.status < 300;
        answer(true, outcome.status, accepted ? textField(outcome.body, "notice") : undefined);
        return accepted ? OK : refuse(refusal(body, outcome, () => heldReport(savedDir, task)));
      }
      if (
        body.kind === "report" &&
        outcome.kind === "not-yet" &&
        outcome.status === 503 &&
        outcome.code === "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
      )
        explain(pendingPull(body.body, outcome));
      else explain(`${outcome.detail}; ${advice}`);
      answer(outcome.kind !== "no-answer" || outcome.sent === true);
      return OK;
    } catch (error) {
      explain(`unexpected error after save (${failureCode(error)}), request ${key}. ${advice}`);
      answer(false);
      return OK;
    }
  } catch (error) {
    return refuse(error instanceof Error ? error.message : String(error));
  } finally {
    socket.destroy();
  }
}
