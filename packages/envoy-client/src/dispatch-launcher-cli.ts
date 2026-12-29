import {
  answerNotKept,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_REPLAYED_HEADER,
  retriesUnderKey,
} from "@legion/contracts/dispatch-api-constants";
import { LauncherWaitBodySchema } from "@legion/contracts/launcher";
import { execFile } from "node:child_process";
import type { RequestCredential } from "./bearer";
import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import {
  type ActiveDispatchConfig,
  type DispatchEnvironment,
  dispatchSettings,
} from "./dispatch-config";
import { DECLARE_WAIT_COMMAND, REPORT_COMMAND } from "./dispatch-launcher-commands";
import {
  declareWait,
  isLauncherManaged,
  launcherSocketPath,
  queryAgentIdentity,
  queryStartTask,
} from "./dispatch-launcher-identity";
import {
  isAllowedReportPath,
  isHistoricalStatus,
  newIdempotencyKey,
  SAVED_REQUEST_SIZE_LIMIT,
  type SavedReportFields,
  type SavedWaitFields,
  saveAnswer,
  saveRequest,
} from "./dispatch-saved-request";
import type { EnvoyConfig } from "./envoy-config";
import type { LauncherAgentIdentity } from "./launcher-client";
import { LAUNCHER_SOCKET_VARIABLE, LauncherSocket } from "./launcher-client";

const NO_FILE: EnvoyConfig = {
  kind: "read",
  path: "",
  dispatch: {},
  envoy: {},
  checkout: null,
  missing: null,
  warnings: [],
};

async function resolveWorkerCredential(
  env: Readonly<Record<string, string | undefined>>,
  session: string | undefined,
  command: string
): Promise<{ readonly config: ActiveDispatchConfig } | { readonly reason: string }> {
  const resolution = await dispatchSettings(env as DispatchEnvironment, NO_FILE, {
    session,
    tokenFiles: true,
  });
  if (resolution.enabled) return { config: resolution };
  if (env.DISPATCH_TOKEN === "") {
    return { reason: "no credential (DISPATCH_TOKEN is not set or empty)" };
  }
  return {
    reason:
      env.DISPATCH_URL === undefined
        ? "DISPATCH_URL is not set"
        : `dispatch ${command}: dispatch config: ${resolution.error ?? resolution.notice}`,
  };
}

function reportPath(taskIssue: string, attempt: string): string {
  return `/api/v2/issues/${taskIssue}/runs/${attempt}/reports`;
}

function validateIdentityStrings(
  fields: { issue: string; attempt: string; binding_id: string; session: string },
  command: string,
  io: LauncherCliIo
): boolean {
  for (const [name, value] of Object.entries(fields)) {
    if (value.length === 0) {
      io.stderr(`dispatch ${command}: identity field ${name} is empty\n`);
      return false;
    }
  }
  return true;
}

const TASK_TEXT_NOT_FOUND = "TASK_TEXT_NOT_FOUND";
const TASK_TEXT_OLD_WAY_MESSAGE = "The daemon sends this task as a message.\n";
const TASK_TEXT_MAX_RETRIES = 3;
const TASK_TEXT_BASE_DELAY_MS = 500;
const TASK_TEXT_REQUEST_TIMEOUT_MS = 30_000;

type TaskReadResult =
  | { readonly ok: true; readonly text: string; readonly readAt: string }
  | { readonly ok: true; readonly oldWay: true }
  | { readonly ok: false; readonly reason: string };

function taskTextPath(issue: string, attempt: string, launch: number): string {
  return `/api/v2/issues/${encodeURIComponent(issue)}/runs/${encodeURIComponent(attempt)}/launches/${launch}/task-text`;
}

interface V2ErrorBody {
  readonly error: string | undefined;
  readonly code: string | undefined;
}

function parseV2Error(bodyText: string): V2ErrorBody {
  try {
    const parsed: unknown = JSON.parse(bodyText);
    if (typeof parsed === "object" && parsed !== null) {
      const obj = parsed as Record<string, unknown>;
      return {
        error: typeof obj.error === "string" ? obj.error : undefined,
        code: typeof obj.code === "string" ? obj.code : undefined,
      };
    }
  } catch {}
  return { error: undefined, code: undefined };
}

function isRetryableStatus(status: number): boolean {
  return status === 429 || status >= 500;
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function authenticatedTaskRead(
  issue: string,
  attempt: string,
  launch: number,
  dispatchUrl: string,
  credential: RequestCredential,
  fetchImpl?: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>
): Promise<TaskReadResult> {
  const secrets = new Set<string>();
  function redact(text: string): string {
    for (const s of secrets) {
      text = text.replaceAll(s, "[REDACTED]");
    }
    return text;
  }
  const refused = (reason: string): TaskReadResult => ({ ok: false, reason: redact(reason) });

  const url = `${dispatchUrl}${taskTextPath(issue, attempt, launch)}`;
  const fetchFn = fetchImpl ?? fetch;
  let retriedAfterStale = false;
  for (let attempt_i = 0; attempt_i <= TASK_TEXT_MAX_RETRIES; attempt_i++) {
    if (attempt_i > 0) {
      const delay = TASK_TEXT_BASE_DELAY_MS * 2 ** (attempt_i - 1);
      await sleep(delay);
    }

    const signal = AbortSignal.timeout(TASK_TEXT_REQUEST_TIMEOUT_MS);

    let headers: Readonly<Record<string, string>>;
    try {
      headers = await credential.headers("POST", url, undefined, signal);
    } catch (error) {
      return refused(
        `task-text: credential failed: ${error instanceof Error ? error.message : String(error)}`
      );
    }

    const currentSecret = credential.secret();
    if (currentSecret !== "") secrets.add(currentSecret);

    let response: Response;
    try {
      response = await fetchFn(url, {
        method: "POST",
        headers,
        signal,
      });
    } catch (error) {
      if (attempt_i < TASK_TEXT_MAX_RETRIES) continue;
      return refused(
        `task-text request failed: ${error instanceof Error ? error.message : String(error)}`
      );
    }

    if (isRetryableStatus(response.status)) {
      try {
        await response.text();
      } catch {}
      if (attempt_i < TASK_TEXT_MAX_RETRIES) continue;
      return refused(`task-text: server returned ${response.status} after retries`);
    }

    let responseBody: string;
    try {
      responseBody = await response.text();
    } catch (error) {
      if (attempt_i < TASK_TEXT_MAX_RETRIES) continue;
      return refused(
        `task-text: response body interrupted: ${error instanceof Error ? error.message : String(error)}`
      );
    }

    if (response.status === 200) {
      let parsed: unknown;
      try {
        parsed = JSON.parse(responseBody);
      } catch {
        return refused("task-text: 200 response is not valid JSON");
      }
      if (typeof parsed !== "object" || parsed === null) {
        return refused("task-text: 200 response is not an object");
      }
      const obj = parsed as Record<string, unknown>;
      if (typeof obj.text !== "string") {
        return refused("task-text: 200 response missing text");
      }
      if (obj.text.trim() === "") {
        return refused("task-text: 200 response has blank text");
      }
      if (typeof obj.read_at !== "string" || Number.isNaN(Date.parse(obj.read_at))) {
        return refused("task-text: 200 response has invalid read_at");
      }
      return { ok: true, text: obj.text, readAt: obj.read_at };
    }

    if (response.status === 401) {
      credential.stale?.(undefined, headers);
      if (!retriedAfterStale && attempt_i < TASK_TEXT_MAX_RETRIES) {
        retriedAfterStale = true;
        continue;
      }
    }

    const v2 = parseV2Error(responseBody);
    const serverDetail = v2.error ?? redact(responseBody).slice(0, 200);

    if (response.status === 404) {
      if (v2.code === TASK_TEXT_NOT_FOUND) {
        return { ok: true, oldWay: true };
      }
      return refused(`task-text: ${v2.code ?? "404"}: ${serverDetail}`);
    }

    if (response.status === 403) {
      return refused(`task-text: login refused: ${serverDetail}`);
    }

    if (response.status === 409) {
      return refused(`task-text: no work to do now: ${serverDetail}`);
    }

    return refused(
      `task-text: HTTP ${response.status}${v2.code !== undefined ? ` (${v2.code})` : ""}: ${serverDetail}`
    );
  }

  return refused("task-text: retries exhausted");
}

interface StartTaskIdentity {
  readonly issue: string;
  readonly task: string;
  readonly attempt: string;
  readonly launch: number;
  readonly bindingId: string;
  readonly earlierReport?: string;
}

export type StartTaskResult =
  | ({
      readonly state: "saved";
      readonly text: string;
      readonly readAt: string;
    } & StartTaskIdentity)
  | ({ readonly state: "legacy" } & StartTaskIdentity)
  | { readonly state: "wait"; readonly reason: string }
  | { readonly state: "none" }
  | { readonly state: "refused"; readonly reason: string };

export interface StartTaskOptions {
  readonly fetchImpl?: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
}

export async function startTask(
  env: Readonly<Record<string, string | undefined>>,
  options?: StartTaskOptions
): Promise<StartTaskResult> {
  const rawToken = env.DISPATCH_TOKEN;
  const redact =
    rawToken !== undefined && rawToken !== ""
      ? (text: string): string => text.replaceAll(rawToken, "[REDACTED]")
      : (text: string): string => text;

  const socket = connectSocket(env);
  if (socket === undefined) {
    return {
      state: "refused",
      reason: `not in a managed session (${LAUNCHER_SOCKET_VARIABLE} is not set)`,
    };
  }

  try {
    const answer = await queryStartTask(socket);
    switch (answer.state) {
      case "may-start": {
        const identity: StartTaskIdentity = {
          issue: answer.issue,
          task: answer.task,
          attempt: answer.attempt,
          launch: answer.launch,
          bindingId: answer.binding_id,
          ...(answer.earlier_report !== undefined ? { earlierReport: answer.earlier_report } : {}),
        };

        const agentIdentity = await queryAgentIdentity(socket);
        const launcherSession = agentIdentity.session;

        if (env.DISPATCH_SESSION_ID !== undefined && env.DISPATCH_SESSION_ID !== launcherSession) {
          return {
            state: "refused",
            reason:
              "session identity conflict: env.DISPATCH_SESSION_ID does not match the launcher session",
          };
        }

        const resolved = await resolveWorkerCredential(env, launcherSession, "start-task");
        if ("reason" in resolved) {
          return { state: "refused", reason: resolved.reason };
        }

        const read = await authenticatedTaskRead(
          answer.issue,
          answer.attempt,
          answer.launch,
          resolved.config.url,
          resolved.config.credential,
          options?.fetchImpl
        );
        if (!read.ok) {
          return { state: "refused", reason: read.reason };
        }
        if ("oldWay" in read) {
          return { state: "legacy", ...identity };
        }
        return {
          state: "saved",
          text: read.text,
          readAt: read.readAt,
          ...identity,
        };
      }
      case "wait":
        if (typeof answer.reason !== "string") {
          return {
            state: "refused",
            reason: "wait: launcher returned a non-string reason",
          };
        }
        return { state: "wait", reason: redact(answer.reason) };
      case "none":
        return { state: "none" };
    }
  } catch (error) {
    return {
      state: "refused",
      reason: redact(error instanceof Error ? error.message : String(error)),
    };
  } finally {
    socket.destroy();
  }
}

export { DECLARE_WAIT_COMMAND, REPORT_COMMAND } from "./dispatch-launcher-commands";

export interface PullRequestMeta {
  readonly merged: boolean;
  readonly head_sha: string;
}

export type QueryPullRequest = (
  repository: string,
  number: number
) => Promise<PullRequestMeta | "not_found" | "error">;

export interface LauncherCliIo {
  stdout(text: string): void;
  stderr(text: string): void;
  readonly fetchImpl?: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
  readonly readText?: (path: string) => string;
  readonly resolveGitRemote?: (repository: string) => string;
  readonly queryPullRequest?: QueryPullRequest;
}

export function isAgentCommand(argv: readonly string[]): boolean {
  return argv[0] === "agent";
}

export function isStartTaskCommand(argv: readonly string[]): boolean {
  return argv[0] === "start-task";
}

export function isDeclareWaitCommand(argv: readonly string[]): boolean {
  return argv[0] === DECLARE_WAIT_COMMAND;
}

export function isReportCommand(argv: readonly string[]): boolean {
  return argv[0] === REPORT_COMMAND;
}

const GIT_LS_REMOTE_TIMEOUT_MS = 15_000;
const GH_API_TIMEOUT_MS = 15_000;
const FULL_SHA_RE = /^[0-9a-f]{40}(?:[0-9a-f]{24})?$/;

function isValidRepoPath(repo: string): boolean {
  if (!/^[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+$/.test(repo)) return false;
  for (const segment of repo.split("/")) {
    if (segment === "." || segment === "..") return false;
  }
  return true;
}

function isPullRequestBody(value: unknown): value is { repository: string; number: number } {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const obj = value as Record<string, unknown>;
  return (
    typeof obj["repository"] === "string" &&
    typeof obj["number"] === "number" &&
    Number.isInteger(obj["number"]) &&
    (obj["number"] as number) >= 1
  );
}

function gitLsRemote(repository: string): Promise<{ ok: true; stdout: string } | { ok: false }> {
  return new Promise((resolve) => {
    const gitChild = execFile(
      "git",
      ["ls-remote", "--heads", "--", repository],
      {
        timeout: GIT_LS_REMOTE_TIMEOUT_MS,
        maxBuffer: 4 * 1024 * 1024,
        env: {
          PATH: process.env.PATH,
          HOME: process.env.HOME,
          GIT_TERMINAL_PROMPT: "0",
          GIT_SSH_COMMAND: "ssh -o BatchMode=yes -o ConnectTimeout=10",
          ...(process.env.GH_TOKEN !== undefined && { GH_TOKEN: process.env.GH_TOKEN }),
          ...(process.env.GITHUB_TOKEN !== undefined && { GITHUB_TOKEN: process.env.GITHUB_TOKEN }),
          ...(process.env.GH_CONFIG_DIR !== undefined && {
            GH_CONFIG_DIR: process.env.GH_CONFIG_DIR,
          }),
          ...(process.env.XDG_CONFIG_HOME !== undefined && {
            XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME,
          }),
        },
      },
      (error, stdout) => {
        if (error) {
          resolve({ ok: false });
        } else {
          resolve({ ok: true, stdout });
        }
      }
    );
    gitChild.stdin?.end();
  });
}

function ghQueryPull(
  repository: string,
  number: number
): Promise<PullRequestMeta | "not_found" | "error"> {
  return new Promise((resolve) => {
    const ghChild = execFile(
      "gh",
      [
        "api",
        `repos/${repository}/pulls/${number}`,
        "--jq",
        "{merged: .merged, head_sha: .head.sha}",
      ],
      {
        timeout: GH_API_TIMEOUT_MS,
        maxBuffer: 1024 * 1024,
        env: {
          PATH: process.env.PATH,
          HOME: process.env.HOME,
          GH_NO_UPDATE_NOTIFIER: "1",
          GH_PROMPT_DISABLED: "1",
          GH_HOST: "github.com",
          ...(process.env.GH_TOKEN !== undefined && { GH_TOKEN: process.env.GH_TOKEN }),
          ...(process.env.GITHUB_TOKEN !== undefined && {
            GITHUB_TOKEN: process.env.GITHUB_TOKEN,
          }),
          ...(process.env.GH_CONFIG_DIR !== undefined && {
            GH_CONFIG_DIR: process.env.GH_CONFIG_DIR,
          }),
          ...(process.env.XDG_CONFIG_HOME !== undefined && {
            XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME,
          }),
        },
      },
      (error, stdout, stderr) => {
        if (error) {
          if (/\bHTTP 404\b/.test(stderr)) {
            resolve("not_found");
          } else {
            resolve("error");
          }
          return;
        }
        try {
          const parsed: unknown = JSON.parse(stdout);
          if (typeof parsed === "object" && parsed !== null) {
            const obj = parsed as Record<string, unknown>;
            if (typeof obj["merged"] === "boolean" && typeof obj["head_sha"] === "string") {
              resolve({
                merged: obj["merged"],
                head_sha: obj["head_sha"],
              });
              return;
            }
          }
          resolve("error");
        } catch {
          resolve("error");
        }
      }
    );
    ghChild.stdin?.end();
  });
}

export async function checkCommitPushed(
  remoteUrl: string,
  repository: string,
  pullNumber: number,
  commit: string,
  queryPull: QueryPullRequest = ghQueryPull
): Promise<"pushed" | "merged_head" | "unreachable" | "not_found"> {
  const branchResult = await gitLsRemote(remoteUrl);
  if (!branchResult.ok) return "unreachable";

  for (const line of branchResult.stdout.split("\n")) {
    const sha = line.split("\t")[0];
    if (sha === commit) return "pushed";
  }

  const prMeta = await queryPull(repository, pullNumber);
  if (prMeta === "error") return "unreachable";
  if (prMeta === "not_found") return "not_found";
  if (prMeta.merged && prMeta.head_sha === commit) return "merged_head";

  return "not_found";
}

function connectSocket(
  env: Readonly<Record<string, string | undefined>>
): LauncherSocket | undefined {
  const path = launcherSocketPath(env);
  if (path === undefined) return undefined;
  const socket = new LauncherSocket(path);
  socket.connect();
  return socket;
}

export async function launcherIdentity(
  env: Readonly<Record<string, string | undefined>>
): Promise<LauncherAgentIdentity | undefined> {
  const socket = connectSocket(env);
  if (socket === undefined) return undefined;
  try {
    return await queryAgentIdentity(socket);
  } finally {
    socket.destroy();
  }
}

export async function runAgentCommand(
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  const socket = connectSocket(env);
  if (socket === undefined) {
    io.stderr(
      `dispatch agent: not in a managed session (${LAUNCHER_SOCKET_VARIABLE} is not set)\n`
    );
    return REFUSED;
  }

  try {
    const identity = await queryAgentIdentity(socket);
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
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  const result = await startTask(env, { fetchImpl: io.fetchImpl });
  switch (result.state) {
    case "saved": {
      let text = result.text;
      if (result.earlierReport !== undefined) {
        const notice = [
          "An earlier start of this work saved a report that came too late to count.",
          `It is in the file \`${result.earlierReport}\`.`,
          "Do not do the work again.",
          "Check whether that report is still true.",
          "If it is, send it as your own with `dispatch report`.",
          "If it is not, do only what is missing, and report that.",
        ].join(" ");
        text = `${notice}\n\n${text}`;
      }
      io.stdout(text);
      return OK;
    }
    case "legacy":
      io.stdout(TASK_TEXT_OLD_WAY_MESSAGE);
      return OK;
    case "wait":
      io.stderr(`dispatch start-task: wait: ${result.reason}\n`);
      return REFUSED;
    case "none":
      io.stderr("dispatch start-task: no task is waiting\n");
      return REFUSED;
    case "refused":
      io.stderr(`dispatch start-task: ${result.reason}\n`);
      return REFUSED;
  }
}

export async function runDeclareWaitCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  if (argv.length === 0 || argv[0] === "--help") {
    io.stdout(
      `${[
        "dispatch declare-wait --body <json>",
        "dispatch declare-wait --body-file <path | ->",
        "dispatch declare-wait --waiting-on <text> --wake-at <iso> --own-job | --no-own-job",
        "",
        "Save a wait to the durable store, then declare it to the launcher.",
        "The wait is saved atomically before declaring.",
        "--body: exact JSON text with waiting_on, wake_at and own_job.",
        "--body-file: read the JSON text from a file, or - for stdin.",
        "--own-job: the agent waits for a job of its own in this pod.",
        "  Such a wait keeps the pod awake and holds a planned replacement back.",
      ].join("\n")}\n`
    );
    return argv[0] === "--help" ? OK : USAGE;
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
    const result = LauncherWaitBodySchema.safeParse(raw);
    if (!result.success) {
      io.stderr(`dispatch declare-wait: body does not match schema: ${result.error.message}\n`);
      return USAGE;
    }
    parsed = result.data;
  } else {
    if (waitingOn === undefined || wakeAt === undefined) {
      io.stderr("dispatch declare-wait: --body or both --waiting-on and --wake-at are required\n");
      return USAGE;
    }
    if (ownJob === undefined) {
      io.stderr("dispatch declare-wait: --own-job or --no-own-job is required\n");
      return USAGE;
    }
    const result = LauncherWaitBodySchema.safeParse({
      waiting_on: waitingOn,
      wake_at: wakeAt,
      own_job: ownJob,
    });
    if (!result.success) {
      io.stderr(`dispatch declare-wait: ${result.error.message}\n`);
      return USAGE;
    }
    parsed = result.data;
  }
  const body = JSON.stringify(parsed);

  const socket = connectSocket(env);
  if (socket === undefined) {
    io.stderr(
      `dispatch declare-wait: not in a managed session (${LAUNCHER_SOCKET_VARIABLE} is not set)\n`
    );
    return REFUSED;
  }

  try {
    const identity = await queryAgentIdentity(socket);
    if (
      identity.attempt === undefined ||
      identity.launch === undefined ||
      identity.binding_id === undefined
    ) {
      io.stderr("dispatch declare-wait: agent has no current task launch\n");
      return REFUSED;
    }

    const issueForRequest = identity.task_issue;
    if (issueForRequest === undefined) {
      io.stderr("dispatch declare-wait: agent has no task issue\n");
      return REFUSED;
    }

    if (
      !validateIdentityStrings(
        {
          issue: issueForRequest,
          attempt: identity.attempt,
          binding_id: identity.binding_id,
          session: identity.session,
        },
        "declare-wait",
        io
      )
    ) {
      return REFUSED;
    }

    const key = newIdempotencyKey();
    const fields: SavedWaitFields = {
      key,
      kind: "wait",
      body,
      issue: issueForRequest,
      attempt: identity.attempt,
      launch: identity.launch,
      binding_id: identity.binding_id,
      session: identity.session,
      saved_at: new Date().toISOString(),
    };

    const serialized = `${JSON.stringify({ v: 1, ...fields })}\n`;
    const fileSize = Buffer.byteLength(serialized, "utf8");
    if (fileSize > SAVED_REQUEST_SIZE_LIMIT) {
      io.stderr(
        `dispatch declare-wait: saved request is ${fileSize} bytes, limit is ${SAVED_REQUEST_SIZE_LIMIT}\n`
      );
      return REFUSED;
    }

    saveRequest(identity.saved, fields);

    const result = await declareWait(socket, key);
    switch (result.state) {
      case "answered":
        io.stdout(
          `${JSON.stringify({ key, state: "answered", status: result.status }, null, 2)}\n`
        );
        return result.status >= 200 && result.status < 300 ? OK : REFUSED;
      case "saved":
        io.stdout(`${JSON.stringify({ key, state: "saved" })}\n`);
        return OK;
    }
  } catch (error) {
    io.stderr(`dispatch declare-wait: ${error instanceof Error ? error.message : String(error)}\n`);
    return REFUSED;
  } finally {
    socket.destroy();
  }
}

export async function runReportCommand(
  argv: readonly string[],
  env: Readonly<Record<string, string | undefined>>,
  io: LauncherCliIo
): Promise<number> {
  if (argv.length === 0 || argv[0] === "--help") {
    io.stdout(
      `${[
        "dispatch report --body <json>",
        "dispatch report --body-file <path | ->",
        "",
        "Save a report to the durable store, then send it once.",
        "In a managed session, the identity comes from the launcher.",
        "The report is saved before sending. After the command, only the daemon sends it.",
        "--body-file: read the JSON text from a file, or - for stdin.",
      ].join("\n")}\n`
    );
    return argv[0] === "--help" ? OK : USAGE;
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
    const identity = await queryAgentIdentity(socket);
    if (
      identity.attempt === undefined ||
      identity.launch === undefined ||
      identity.binding_id === undefined
    ) {
      io.stderr("dispatch report: agent has no current task launch\n");
      return REFUSED;
    }

    const issueForRequest = identity.task_issue;
    if (issueForRequest === undefined) {
      io.stderr("dispatch report: agent has no task issue\n");
      return REFUSED;
    }

    if (
      !validateIdentityStrings(
        {
          issue: issueForRequest,
          attempt: identity.attempt,
          binding_id: identity.binding_id,
          session: identity.session,
        },
        "report",
        io
      )
    ) {
      return REFUSED;
    }

    if ("launch" in bodyObj && bodyObj.launch !== identity.launch) {
      io.stderr(
        `dispatch report: body launch ${JSON.stringify(bodyObj.launch)} does not match identity launch ${identity.launch}\n`
      );
      return REFUSED;
    }
    if ("binding_id" in bodyObj && bodyObj.binding_id !== identity.binding_id) {
      io.stderr(
        `dispatch report: body binding_id ${JSON.stringify(bodyObj.binding_id)} does not match identity binding_id ${identity.binding_id}\n`
      );
      return REFUSED;
    }

    const completedBody: Record<string, unknown> = {
      ...bodyObj,
      launch: identity.launch,
      binding_id: identity.binding_id,
    };
    const body = JSON.stringify(completedBody);

    const key = newIdempotencyKey();
    const path = reportPath(issueForRequest, identity.attempt);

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
      attempt: identity.attempt,
      launch: identity.launch,
      binding_id: identity.binding_id,
      session: identity.session,
      saved_at: new Date().toISOString(),
    };

    const serialized = `${JSON.stringify({ v: 1, ...fields })}\n`;
    const fileSize = Buffer.byteLength(serialized, "utf8");
    if (fileSize > SAVED_REQUEST_SIZE_LIMIT) {
      io.stderr(
        `dispatch report: saved request is ${fileSize} bytes, limit is ${SAVED_REQUEST_SIZE_LIMIT}\n`
      );
      return REFUSED;
    }

    if (identity.role === "implementer") {
      const bodyCommit = bodyObj.commit;
      if (
        isPullRequestBody(bodyObj.pull_request) &&
        typeof bodyCommit === "string" &&
        FULL_SHA_RE.test(bodyCommit) &&
        isValidRepoPath(bodyObj.pull_request.repository)
      ) {
        const prObj = bodyObj.pull_request;
        const remoteUrl = io.resolveGitRemote
          ? io.resolveGitRemote(prObj.repository)
          : `https://github.com/${prObj.repository}.git`;
        const queryPull = io.queryPullRequest ?? ghQueryPull;
        const pushStatus = await checkCommitPushed(
          remoteUrl,
          prObj.repository,
          prObj.number,
          bodyCommit,
          queryPull
        );
        if (pushStatus === "not_found") {
          io.stderr(
            `dispatch report: commit ${bodyCommit} is not on any branch of ${prObj.repository} and does not match the merged head of pull request #${prObj.number}; push first\n`
          );
          return REFUSED;
        }
      }
    }

    saveRequest(identity.saved, fields);
    saved = true;

    const resolved = await resolveWorkerCredential(env, identity.session, "report");
    if ("reason" in resolved) {
      io.stderr(
        `dispatch report: ${resolved.reason}; report saved and will be sent by the daemon\n`
      );
      io.stdout(`${JSON.stringify({ key, saved: true, sent: false })}\n`);
      return OK;
    }

    const credential = resolved.config.credential;
    const secrets = new Set<string>();
    function redact(text: string): string {
      for (const s of secrets) {
        text = text.replaceAll(s, "[REDACTED]");
      }
      return text;
    }
    function savedNotSent(detail: string): number {
      io.stderr(
        `dispatch report: ${redact(detail)}; report is saved and will be sent by the daemon\n`
      );
      io.stdout(`${JSON.stringify({ key, saved: true, sent: false })}\n`);
      return OK;
    }
    function savedAndSent(detail: string): number {
      io.stderr(
        `dispatch report: ${redact(detail)}; report is saved and will be sent by the daemon\n`
      );
      io.stdout(`${JSON.stringify({ key, saved: true, sent: true })}\n`);
      return OK;
    }

    const fetchFn = io.fetchImpl ?? fetch;
    const url = `${resolved.config.url}${path}`;

    let credHeaders: Readonly<Record<string, string>>;
    try {
      credHeaders = await credential.headers("PUT", url);
    } catch (error) {
      return savedNotSent(
        `credential failed: ${error instanceof Error ? error.message : String(error)}`
      );
    }
    const currentSecret = credential.secret();
    if (currentSecret !== "") secrets.add(currentSecret);

    let response: Response;
    try {
      response = await fetchFn(url, {
        method: "PUT",
        headers: {
          "Content-Type": "application/json",
          [IDEMPOTENCY_KEY_HEADER]: key,
          ...credHeaders,
        },
        body,
        redirect: "manual",
      });
    } catch {
      return savedNotSent("send failed");
    }

    let responseBody: string;
    try {
      responseBody = await response.text();
    } catch {
      return savedAndSent("response interrupted");
    }

    const responseKey = response.headers.get(IDEMPOTENCY_KEY_HEADER);
    const replayed = response.headers.get(IDEMPOTENCY_REPLAYED_HEADER) === "?1";

    if (responseKey !== key) {
      return savedAndSent("response did not echo the request key");
    }

    let responseCode: string | undefined;
    try {
      const parsed: unknown = JSON.parse(responseBody);
      if (typeof parsed === "object" && parsed !== null && "code" in parsed) {
        const c = (parsed as Record<string, unknown>)["code"];
        if (typeof c === "string") responseCode = c;
      }
    } catch {}

    if (response.status === 200 && isHistoricalStatus(responseBody)) {
      return savedAndSent(
        "Dispatch kept the report but it does not count toward the task because the launch is over"
      );
    }

    if (response.status === 409 && responseCode === "KEY_COMMITTED") {
      return savedAndSent("key committed but answer not available");
    }

    let parsedResponseBody: unknown;
    try {
      parsedResponseBody = JSON.parse(responseBody);
    } catch {
      parsedResponseBody = undefined;
    }
    if (answerNotKept(response.status, replayed, parsedResponseBody)) {
      return savedAndSent("answer not kept");
    }

    if (response.status === 401) {
      return savedAndSent("credential refused");
    }

    if (retriesUnderKey(response.status, responseCode)) {
      return savedAndSent("temporary failure");
    }

    const answer = {
      status: response.status,
      body: responseBody,
      at: new Date().toISOString(),
    };
    saveAnswer(identity.saved, key, answer);

    if (response.status >= 200 && response.status < 300) {
      io.stdout(`${JSON.stringify({ key, saved: true, sent: true, status: response.status })}\n`);
      return OK;
    }

    io.stderr(`dispatch report: refused (${response.status}): ${redact(responseBody)}\n`);
    io.stdout(`${JSON.stringify({ key, saved: true, sent: true, status: response.status })}\n`);
    return REFUSED;
  } catch (error) {
    if (saved) {
      io.stderr(
        "dispatch report: unexpected error after save; report is saved and will be sent by the daemon\n"
      );
      io.stdout(`${JSON.stringify({ saved: true, sent: false })}\n`);
      return OK;
    }
    io.stderr(`dispatch report: ${error instanceof Error ? error.message : String(error)}\n`);
    return REFUSED;
  } finally {
    socket.destroy();
  }
}

export { isLauncherManaged, launcherSocketPath };
