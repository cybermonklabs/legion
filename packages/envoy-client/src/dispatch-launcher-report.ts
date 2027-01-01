import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import {
  connectSocket,
  LAUNCHER_COMMAND_TIMEOUT_MS,
  type LauncherCliIo,
  PENDING_ADVICE,
  validateArgv,
  validateIdentityStrings,
  withTimeout,
} from "./dispatch-launcher-cli-shared";
import { checkReportCommit } from "./dispatch-launcher-commit-check";
import { queryAgentIdentity } from "./dispatch-launcher-identity";
import {
  parseV2Error,
  resolveWorkerCredential,
  SEND_TIMEOUT_MS,
  sendToDispatch,
} from "./dispatch-launcher-send";
import {
  isAllowedReportPath,
  newIdempotencyKey,
  readTaskFile,
  type SavedReportFields,
  saveRequest,
} from "./dispatch-saved-request";
import { LAUNCHER_SOCKET_VARIABLE } from "./launcher-client";

const KNOWN_REPORT_FLAGS = new Set(["--body", "--body-file", "--help", "--dry-run"]);

const PENDING_PR_ADVICE =
  "the report is saved and the launcher will send it if the number is correct; run dispatch report again with the right number if the pull request number is wrong";

const SAFE_IDENTITY_FALLBACK =
  "the report is saved and the launcher will retry; run dispatch report again with the right number if the pull request number is wrong";

const PENDING_REPORT_PULL_RE =
  /Dispatch cannot confirm the original identity of ([A-Za-z0-9._-]+\/[A-Za-z0-9._-]+)#(\d+) yet\. ([\s\S]+?)\. Dispatch records pull request IDs/;

const CONTROLS_RE = /\p{Cc}/gu;

const GO_BOILERPLATE_RE =
  /\s*\.?\s*(?:Dispatch records pull request IDs[^.]*\.|Keep this report pending[^.]*\.?)\s*/g;

const IDENTITY_SENTENCE_RE = /Dispatch cannot confirm the original identity of .+? yet\.\s*/g;

const HAS_GO_IDENTITY_PREFIX = /Dispatch cannot confirm the original identity of /;

function pendingReportPullDiagnostic(detail: string): string | undefined {
  const match = PENDING_REPORT_PULL_RE.exec(detail);
  if (match === null) return undefined;
  const repo = match[1]!;
  const number = parseInt(match[2]!, 10);
  if (!Number.isSafeInteger(number) || number < 1) return undefined;
  const reason = match[3]!.replace(CONTROLS_RE, "");
  return (
    `Dispatch cannot confirm the original identity of ${repo}#${number} yet. ` +
    `${reason}. ` +
    "The report is saved and the launcher will retry. " +
    "If that is a wrong number, run dispatch report with the correct one."
  );
}

function safeFallbackDetail(detail: string): string {
  return detail
    .replace(CONTROLS_RE, "")
    .replace(IDENTITY_SENTENCE_RE, "")
    .replace(GO_BOILERPLATE_RE, " ")
    .trim();
}

function reportPath(taskIssue: string, attempt: string): string {
  return `/api/v2/issues/${taskIssue}/runs/${attempt}/reports`;
}

export async function runReportCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  if (argv.length === 0 || argv.includes("--help")) {
    io.stdout(
      `${[
        "dispatch report --body <json>",
        "dispatch report --body-file <path | ->",
        "",
        "Save a report and send it to Dispatch once. --body-file: read body from file (- for stdin).",
      ].join("\n")}\n`
    );
    return argv.includes("--help") ? OK : USAGE;
  }

  const bad = validateArgv(argv, KNOWN_REPORT_FLAGS);
  if (bad.length > 0) {
    io.stderr(`dispatch report: invalid arguments: ${bad.join("; ")}\n`);
    return USAGE;
  }

  if (argv.includes("--dry-run")) {
    io.stdout("dispatch report: dry run, no action taken\n");
    return OK;
  }

  let rawBody: string | undefined;
  let bodyFile: string | undefined;
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === "--body" && i + 1 < argv.length) {
      rawBody = argv[++i];
    } else if (argv[i] === "--body-file" && i + 1 < argv.length) {
      bodyFile = argv[++i];
    }
  }

  if (rawBody !== undefined && bodyFile !== undefined) {
    io.stderr("dispatch report: --body and --body-file both set body\n");
    return USAGE;
  }

  if (bodyFile !== undefined) {
    if (io.readText === undefined) {
      io.stderr("dispatch report: --body-file is not available in this context\n");
      return USAGE;
    }
    try {
      rawBody = io.readText(bodyFile);
    } catch (error) {
      io.stderr(
        `dispatch report: could not read ${bodyFile === "-" ? "stdin" : bodyFile}: ${error instanceof Error ? error.message : String(error)}\n`
      );
      return USAGE;
    }
  }

  if (rawBody === undefined) {
    io.stderr("dispatch report: --body or --body-file is required\n");
    return USAGE;
  }

  let parsed: unknown;
  try {
    parsed = JSON.parse(rawBody);
  } catch {
    io.stderr("dispatch report: body is not valid JSON\n");
    return USAGE;
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    io.stderr("dispatch report: body must be a JSON object\n");
    return USAGE;
  }

  const bodyObj = parsed as Record<string, unknown>;
  if ("session" in bodyObj) {
    io.stderr("dispatch report: body must not contain a session field\n");
    return REFUSED;
  }

  const socket = connectSocket(env);
  if (socket === undefined) {
    io.stderr(
      `dispatch report: not in a managed session (${LAUNCHER_SOCKET_VARIABLE} is not set)\n`
    );
    return REFUSED;
  }

  let saved = false;
  try {
    const identity = await withTimeout(
      queryAgentIdentity(socket),
      LAUNCHER_COMMAND_TIMEOUT_MS,
      "dispatch report",
      () => socket.destroy()
    );

    const savedDir = identity.saved;
    if (typeof savedDir !== "string" || savedDir === "") {
      io.stderr("dispatch report: launcher did not provide a saved directory\n");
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
      io.stderr("dispatch report: no started task. Run dispatch task start first.\n");
      return REFUSED;
    }

    const issueForRequest = taskFile.issue;
    const attempt = taskFile.attempt;
    const launch = taskFile.launch;
    const bindingId = taskFile.binding_id;
    if (
      issueForRequest === undefined ||
      attempt === undefined ||
      launch === undefined ||
      bindingId === undefined
    ) {
      io.stderr("dispatch report: no started task. Run dispatch task start first.\n");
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
        "report",
        io
      )
    ) {
      return REFUSED;
    }

    if ("launch" in bodyObj && bodyObj["launch"] !== launch) {
      io.stderr(
        `dispatch report: body launch ${JSON.stringify(bodyObj["launch"])} does not match identity launch ${launch}\n`
      );
      return REFUSED;
    }
    if ("binding_id" in bodyObj && bodyObj["binding_id"] !== bindingId) {
      io.stderr(
        `dispatch report: body binding_id ${JSON.stringify(bodyObj["binding_id"])} does not match identity binding_id ${bindingId}\n`
      );
      return REFUSED;
    }

    if (identity.role === "implementer") {
      const commitCheck = await checkReportCommit(
        bodyObj,
        io.resolveGitRemote,
        io.queryPullRequest
      );
      if (commitCheck === "not_found") {
        const pr = bodyObj["pull_request"] as { repository: string; number: number };
        io.stderr(
          `dispatch report: commit ${bodyObj["commit"] as string} is not pushed to ${pr.repository} and does not match the merged head of #${pr.number}; push first\n`
        );
        return REFUSED;
      }
    }

    const savedAt = new Date().toISOString();

    const completedBody: Record<string, unknown> = {
      ...bodyObj,
      launch,
      binding_id: bindingId,
      saved_at: savedAt,
    };
    const body = JSON.stringify(completedBody);
    const key = newIdempotencyKey();
    const path = reportPath(issueForRequest, attempt);
    if (!isAllowedReportPath(path)) {
      io.stderr(`dispatch report: generated path ${path} is not a valid report path\n`);
      return REFUSED;
    }

    const fields: SavedReportFields = {
      key,
      kind: "report",
      method: "PUT",
      path,
      body,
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
        io.stderr(`dispatch report: ${sizeError.message}\n`);
        return REFUSED;
      }
      throw sizeError;
    }
    saved = true;
    const resolved = await resolveWorkerCredential(env, identity.session, "report");
    if ("reason" in resolved) {
      io.stderr(`dispatch report: ${resolved.reason}; ${PENDING_ADVICE}\n`);
      io.stdout(`${JSON.stringify({ key, saved: true, sent: false })}\n`);
      return OK;
    }
    const outcome = await sendToDispatch({
      method: "PUT",
      path,
      key,
      body,
      savedDir,
      config: resolved.config,
      fetchImpl: io.fetchImpl,
      timeoutMs: io.reportTimeoutMs ?? SEND_TIMEOUT_MS,
    });
    switch (outcome.kind) {
      case "final":
        if (outcome.status >= 200 && outcome.status < 300) {
          if (outcome.saveError !== undefined)
            io.stderr(`dispatch report: ${outcome.saveError}; ${PENDING_ADVICE}\n`);
          io.stdout(
            `${JSON.stringify({ key, saved: true, sent: true, status: outcome.status })}\n`
          );
          return OK;
        }
        if (outcome.status === 409 && outcome.code === "RUN_REPORT_CONFLICT") {
          io.stderr(
            `dispatch report: Dispatch holds a different report for this launch. This report was not taken.${parseV2Error(outcome.body).error === "this submission already holds different report facts" ? " No further report is needed." : ""}\n`
          );
        }
        io.stderr(`dispatch report: refused (${outcome.status}): ${outcome.body}\n`);
        io.stdout(`${JSON.stringify({ key, saved: true, sent: true, status: outcome.status })}\n`);
        return REFUSED;
      case "historical":
        io.stderr(`dispatch report: ${outcome.detail}; ${PENDING_ADVICE}\n`);
        io.stdout(`${JSON.stringify({ key, saved: true, sent: true })}\n`);
        return OK;
      case "not-yet": {
        if (outcome.code === "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE") {
          const pullDiag = pendingReportPullDiagnostic(outcome.detail);
          if (pullDiag !== undefined) {
            io.stderr(`dispatch report: ${pullDiag}\n`);
          } else if (HAS_GO_IDENTITY_PREFIX.test(outcome.detail)) {
            io.stderr(`dispatch report: ${SAFE_IDENTITY_FALLBACK}\n`);
          } else {
            io.stderr(
              `dispatch report: ${safeFallbackDetail(outcome.detail)}; ${PENDING_PR_ADVICE}\n`
            );
          }
        } else {
          io.stderr(`dispatch report: ${outcome.detail}; ${PENDING_ADVICE}\n`);
        }
        io.stdout(`${JSON.stringify({ key, saved: true, sent: true })}\n`);
        return OK;
      }
      case "no-answer":
        io.stderr(`dispatch report: ${outcome.detail}; ${PENDING_ADVICE}\n`);
        io.stdout(`${JSON.stringify({ key, saved: true, sent: outcome.sent ?? false })}\n`);
        return OK;
    }
  } catch (error) {
    if (saved) {
      io.stderr(`dispatch report: unexpected error after save; ${PENDING_ADVICE}\n`);
      io.stdout(`${JSON.stringify({ saved: true, sent: false })}\n`);
      return OK;
    }
    io.stderr(`dispatch report: ${error instanceof Error ? error.message : String(error)}\n`);
    return REFUSED;
  } finally {
    socket.destroy();
  }
}
