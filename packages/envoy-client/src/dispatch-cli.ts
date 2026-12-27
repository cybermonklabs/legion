import { readFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import type { BrokerOperation } from "@legion/cipher-client/token-client";
import { isSessionMoveAPIPath } from "@legion/contracts/dispatch-tools";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { type RequestCredential, underOperation } from "./bearer";
import { askInputProblem } from "./dispatch-ask-input";
import {
  commandHelp,
  commandName,
  commandNamePattern,
  commandsHelp,
  type ParsedArguments,
  type ParsedCommand,
  parseCommand,
} from "./dispatch-command";
import { sendApiCall } from "./dispatch-commands/api";
import { printsJson } from "./dispatch-commands/as-of";
import {
  askOnceWithinDryRun,
  DRY_RUN_DEADLINE_MS,
  deadlineAtRefusal,
  defined,
  withinDeadline,
} from "./dispatch-commands/context";
import { envoyCredentialCommand } from "./dispatch-commands/envoy-credential";
import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import { parentStatusConflictLines } from "./dispatch-commands/failures";
import {
  callDispatch,
  callSession,
  dryRunDispatch,
  hostedDispatch,
  hostSessionDirectory,
  unhostedDispatch,
} from "./dispatch-commands/host-session";
import { isJobResult, jobResultCommand, type ResultBound } from "./dispatch-commands/job-result";
import { loginCommand } from "./dispatch-commands/login";
import {
  documentBytesRefusal,
  documentFieldRefusal,
  documentFileRead,
  uploadedFile,
} from "./dispatch-commands/stored-text";
import { type DispatchToolName, dispatchCommands, hostlessTools } from "./dispatch-commands/table";
import { ENVOY_CREDENTIAL_COMMAND } from "./dispatch-envoy-credential-command";
import {
  checkDispatchCall,
  dispatchServerUrls,
  dryRunAsksDispatch,
  type ExecuteDispatchToolInput,
  executeDispatchTool,
} from "./dispatch-execute";
import { unstorableBytes } from "./dispatch-file-text";
import {
  callerKeyResendText,
  DispatchClient,
  DispatchWriteLandedError,
  finishedWriteText,
  readingTokenExpiry,
  stillRunningText,
} from "./dispatch-http";
import { LOGIN_COMMAND } from "./dispatch-login-command";
import { runDispatchProxy, socketPathTaken } from "./dispatch-proxy";
import { PROXY_COMMAND, parseProxyArgv, proxyExitLine, proxyHelp } from "./dispatch-proxy-command";
import {
  SESSION_VARIABLES,
  sessionDirectory,
  sessionStateRoot,
} from "./dispatch-session-directory";
import {
  appendResult,
  loadSessionMemory,
  pruneSessions,
  type ResultInput,
  readSessionTitle,
  recordOutcome,
  writeLongOutput,
  writePicture,
} from "./dispatch-session-state";
import { followedAsk, followNoticeText } from "./dispatch-subscribe";
import { DISPATCH_WARNING_PREFIX } from "./dispatch-warning";
import { messageFor } from "./errors";
import { nearestAncestorNamed } from "./process-ancestry";
import { printable } from "./runner-log";
import { sessionEnvoySettings } from "./session-settings";
import { ToolInputError } from "./tool-input-errors";
import { createEnvoyClient, EnvoyApiError } from "./transport";

export interface DispatchCliIo {
  stdout(text: string): void;
  stdoutBytes?(bytes: Uint8Array): void;
  stderr(text: string): void;
  readText(path: string): string;
  readonly cwd: string;
  readonly fetchImpl?: typeof fetch;
  readonly userAgent?: string;
  readonly resultBound?: ResultBound;
  readonly dryRunDeadlineMs?: number;
  readonly nearestAncestorNamed?: (names: readonly string[]) => string | undefined;
  readonly sleep?: ((ms: number, signal?: AbortSignal) => Promise<void>) | undefined;
  readonly now?: () => number;
}

export const DISPATCH_COMMAND_SOURCE_USER_AGENT = "dispatch/0.0.0-dev (source)";

const USER_AGENT_TOKEN = /^[\x21-\x7e]+$/;

export function dispatchCommandUserAgent(moduleUrl: string): string {
  try {
    const bundle = fileURLToPath(moduleUrl);
    const dist = dirname(bundle);
    if (basename(bundle) !== "dispatch.js" || basename(dist) !== "dist") {
      return DISPATCH_COMMAND_SOURCE_USER_AGENT;
    }
    const manifest: unknown = JSON.parse(readFileSync(join(dist, "..", "package.json"), "utf8"));
    if (typeof manifest !== "object" || manifest === null)
      return DISPATCH_COMMAND_SOURCE_USER_AGENT;
    const name: unknown = Reflect.get(manifest, "name");
    const version: unknown = Reflect.get(manifest, "version");
    return typeof name === "string" &&
      typeof version === "string" &&
      USER_AGENT_TOKEN.test(name) &&
      USER_AGENT_TOKEN.test(version)
      ? `dispatch/${version} (${name})`
      : DISPATCH_COMMAND_SOURCE_USER_AGENT;
  } catch {
    return DISPATCH_COMMAND_SOURCE_USER_AGENT;
  }
}

const CLAUDE_OUTPUT_MAX = 25_000;

const STATE_WRITE_FAILED = "dispatch: Dispatch took the call, but this session's state";

function stateWriteFailed(problem: string): string {
  return `${STATE_WRITE_FAILED} could not be written: ${problem}`;
}

const WHOLE_JSON_TOOLS: ReadonlySet<string> = new Set([
  "dispatch_config",
  "dispatch_delivery_rank",
]);

const TOKEN_EXPIRY_WARNING_MS = 7 * 24 * 60 * 60 * 1_000;

const NOT_CALLED = new RegExp(`^dispatch (${commandNamePattern(" ")}) was not called: `);
const NOT_A_REFUSAL = [
  DISPATCH_WARNING_PREFIX,
  STATE_WRITE_FAILED,
  /^dispatch: \/.+? is not read: mkdir -p .*\/\.envoy\/envoy\.json'?$/,
  /^dispatch: \/.+? is not read, and is on another filesystem than .* on the machine that owns it$/,
  /^dispatch: \d+ pictures? of this result (?:is|are) not written to a file: /,
];

export interface CliRefusal {
  readonly line: string;
  readonly command: string | null;
}

export function cliRefusals(text: string): CliRefusal[] {
  const found: CliRefusal[] = [];
  for (const line of text.split("\n")) {
    const command = NOT_CALLED.exec(line)?.[1];
    if (command !== undefined) {
      found.push({ line, command });
      continue;
    }
    if (!line.startsWith("dispatch: ")) continue;
    if (NOT_A_REFUSAL.some((ok) => (typeof ok === "string" ? line.startsWith(ok) : ok.test(line))))
      continue;
    found.push({ line, command: null });
  }
  return found;
}

const SUBSCRIPTIONS_TIMEOUT_MS = 1_500;

function unwrittenPicturesText(count: number): string {
  const pictures =
    count === 1 ? "1 picture of this result is" : `${count} pictures of this result are`;
  return `dispatch: ${pictures} not written to a file: a command with no host keeps no session's files.`;
}

export function fitOutput(
  text: string,
  pictures: readonly string[],
  kept: readonly string[],
  limit: number,
  writeFull: (full: string) => string
): string {
  const whole = [text, ...pictures, ...kept].join("\n");
  if (whole.length <= limit) return whole;
  const full = [text, ...pictures].join("\n");
  const marker = `(the full result, ${full.length} characters: ${writeFull(full)})`;
  const droppedLine = (left: number): string =>
    `(${left} more picture line${left === 1 ? "" : "s"} left out: see the full result)`;
  const keptLength = kept.reduce((sum, line) => sum + line.length + 1, 0);
  let pictureLength = pictures.reduce((sum, line) => sum + line.length + 1, 0);
  let shown = pictures.length;
  const tailLength = (): number => {
    const left = pictures.length - shown;
    return (
      marker.length + pictureLength + (left === 0 ? 0 : droppedLine(left).length + 1) + keptLength
    );
  };
  while (shown > 0 && tailLength() + 1 > limit) {
    shown -= 1;
    pictureLength -= (pictures[shown]?.length ?? 0) + 1;
  }
  const left = pictures.length - shown;
  const after = [
    marker,
    ...pictures.slice(0, shown),
    ...(left === 0 ? [] : [droppedLine(left)]),
    ...kept,
  ].join("\n");
  const room = limit - after.length - 1;
  return room >= 0 ? `${text.slice(0, room)}\n${after}` : after.slice(0, limit);
}

function commandHost(
  env: Readonly<Record<string, string>>,
  nearest: (names: readonly string[]) => string | undefined
): string | undefined {
  const inherited =
    (env.DISPATCH_HOST !== undefined && env.DISPATCH_HOST !== "codex") ||
    env.CLAUDE_CODE_CHILD_SESSION === "1";
  if (env.CODEX_THREAD_ID !== undefined && env.DISPATCH_HOST !== "codex") {
    if (!inherited) return "codex";
    if (nearest(["codex", "claude", "omp"]) === "codex") return "codex";
  }
  if (env.DISPATCH_HOST !== undefined) return env.DISPATCH_HOST;
  return env.CLAUDE_CODE_CHILD_SESSION === "1" ? "claude" : undefined;
}

async function runProxyCommand(
  rest: readonly string[],
  env: Readonly<Record<string, string>>,
  rawEnv: Readonly<Record<string, string | undefined>>,
  io: DispatchCliIo,
  hostName: () => string | undefined
): Promise<number> {
  const say = (text: string): void => io.stderr(`${text}\n`);
  const parsed = parseProxyArgv(rest, io.cwd);
  if (parsed.kind === "help") {
    io.stdout(proxyHelp());
    return OK;
  }
  if (parsed.kind === "refused") {
    say(`dispatch proxy: ${parsed.problem} Run dispatch proxy --help.`);
    return USAGE;
  }
  const { dryRun, socket, command } = parsed;
  const cannotStart = (text: string): number => {
    say(text);
    if (!dryRun) say(proxyExitLine(0, 0, 0));
    return USAGE;
  };

  const hosted = hostSessionDirectory(hostName(), env);
  if ("problem" in hosted) return cannotStart(hosted.problem);
  const { sessionId, file } = hosted;
  if ((env.DISPATCH_TOKEN_BROKER ?? "").trim() !== "1") {
    return cannotStart(
      "dispatch proxy: DISPATCH_TOKEN_BROKER is not 1, so this session holds no broker token for the proxy to serve with. The proxy runs only where the deployment trades this session's Dispatch credential at the secrets broker, and never with a bearer."
    );
  }
  const resolved = await hostedDispatch(file, env, { cwd: io.cwd, session: sessionId });
  for (const line of resolved.warnings) say(line);
  if ("problem" in resolved) return cannotStart(resolved.problem);
  const { config } = resolved;
  if (config.credential.scheme !== "DPoP") {
    return cannotStart(
      "dispatch proxy: this session's Dispatch credential is not a DPoP-bound broker token, and the proxy serves only with one."
    );
  }

  if (dryRun) {
    const taken = socketPathTaken(socket);
    if (taken !== undefined) return cannotStart(taken);
    io.stdout(
      [`Dispatch server: ${config.url}`, `Session: ${sessionId}`, `Socket: ${socket}`, ""].join(
        "\n"
      )
    );
    return OK;
  }
  const commandEnv: Record<string, string> = {};
  for (const [name, value] of Object.entries(rawEnv)) {
    if (value !== undefined) commandEnv[name] = value;
  }
  return await runDispatchProxy({
    socket,
    command,
    env,
    commandEnv,
    cwd: io.cwd,
    config,
    sessionId,
    userAgent: io.userAgent,
    stderr: (text) => io.stderr(text),
  });
}

/**
 * Stops admitting broker work when the command ends, then awaits only cooperative shutdowns
 * released by this command. Another caller's live or unbounded participation is never awaited.
 */
export async function runDispatchCli(
  argv: readonly string[],
  rawEnv: Readonly<Record<string, string | undefined>>,
  io: DispatchCliIo
): Promise<number> {
  const finish = new AbortController();
  const owed = new Set<Promise<void>>();
  const operation: BrokerOperation = {
    signal: finish.signal,
    owe: (settlement) => {
      owed.add(settlement);
    },
  };
  try {
    return await runCommandLine(argv, rawEnv, io, operation);
  } finally {
    finish.abort();
    while (owed.size > 0) {
      const settling = [...owed];
      owed.clear();
      await Promise.all(settling);
    }
  }
}

async function runCommandLine(
  argv: readonly string[],
  rawEnv: Readonly<Record<string, string | undefined>>,
  io: DispatchCliIo,
  operation: BrokerOperation
): Promise<number> {
  const held: string[] = [];
  const print = (text: string): void => {
    for (const line of held.splice(0)) io.stdout(`${line}\n`);
    io.stdout(text.endsWith("\n") ? text : `${text}\n`);
  };
  const writeBody = (bytes: Uint8Array, notes: readonly string[] = []): void => {
    for (const line of [...held.splice(0), ...notes]) io.stderr(`${line}\n`);
    if (io.stdoutBytes === undefined) io.stdout(new TextDecoder().decode(bytes));
    else io.stdoutBytes(bytes);
  };
  let expiryWarned = false;
  const dispatchFetch = (credential: RequestCredential): typeof fetch => {
    const fetchImpl = io.fetchImpl ?? fetch;
    if (credential.scheme !== "Bearer") return fetchImpl;
    return readingTokenExpiry(fetchImpl, ({ text, at }) => {
      const left = at - (io.now ?? Date.now)();
      if (expiryWarned || left <= 0 || left > TOKEN_EXPIRY_WARNING_MS) return;
      expiryWarned = true;
      io.stderr(
        `dispatch: warning: this personal token expires at ${text}; ask its owner for a new token (Dispatch, Settings, Agent tokens) before then.\n`
      );
    });
  };
  const env: Record<string, string> = {};
  for (const [name, value] of Object.entries(rawEnv)) {
    if (value !== undefined && value !== "") env[name] = value;
  }
  if (argv[0] === LOGIN_COMMAND) {
    return await loginCommand(argv.slice(1), env, {
      print,
      fetchImpl: io.fetchImpl,
      sleep: io.sleep,
    });
  }
  let resolvedHost: { readonly name: string | undefined } | undefined;
  const ledgerHost = (): string | undefined => {
    resolvedHost ??= {
      name: commandHost(env, (names) => (io.nearestAncestorNamed ?? nearestAncestorNamed)(names)),
    };
    return resolvedHost.name;
  };
  const ledgerRefusal = (text: string, tool?: string): void => {
    const sessionId =
      ledgerHost() === "codex"
        ? env.CODEX_THREAD_ID
        : SESSION_VARIABLES.map((variable) => env[variable]).find((id) => id !== undefined);
    if (sessionId === undefined) return;
    try {
      appendResult(sessionDirectory(env, sessionId), {
        tool: tool ?? "dispatch",
        error: text.trimEnd(),
      });
    } catch {}
  };
  const refuse = (text: string, code: number, tool?: string): number => {
    print(text);
    ledgerRefusal(text, tool);
    return code;
  };

  if (argv[0] === PROXY_COMMAND) {
    return await runProxyCommand(argv.slice(1), env, rawEnv, io, ledgerHost);
  }

  if (argv[0] === ENVOY_CREDENTIAL_COMMAND) {
    return await envoyCredentialCommand(argv.slice(1), env, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
      cwd: io.cwd,
    });
  }

  const refuseParse = (
    refused: Extract<ParsedCommand, { readonly kind: "refused" }>,
    forJob: boolean
  ): number => {
    const problems = forJob ? refused.problems.map(printable) : refused.problems;
    return refused.tool === undefined
      ? refuse([`dispatch: ${problems.join("\n")}`, "Run dispatch --help."].join("\n"), USAGE)
      : refuse(
          new ToolInputError(refused.tool, problems, defined("aboutAFlag", refused.aboutAFlag))
            .message,
          USAGE,
          refused.tool
        );
  };
  const job = isJobResult(argv);
  let pending: ParsedArguments;
  try {
    pending = parseCommand(argv);
  } catch (error) {
    return refuse(`dispatch: ${job ? printable(messageFor(error)) : messageFor(error)}`, USAGE);
  }
  if (pending.kind === "help") {
    print(pending.tool === undefined ? commandsHelp(hostlessTools) : commandHelp(pending.tool));
    return OK;
  }
  if (pending.kind === "refused") return refuseParse(pending, job);
  const projectResult = pending.tool === "dispatch_result" && pending.fields.has("project");
  const { deadlineAt } = pending;
  const underDeadline = deadlineAt === undefined ? {} : { operation };
  const refuseLate = (tool: string): number | undefined => {
    if (deadlineAt === undefined) return undefined;
    const late = projectResult
      ? {
          text: `dispatch ${commandName(tool)} was not called: --deadline-at does not reach a result for a project, set by --project or --project-file; a result of --project keeps its own bound.`,
          code: USAGE,
        }
      : deadlineAtRefusal(commandName(tool), deadlineAt, Date.now());
    return late === undefined ? undefined : refuse(late.text, late.code, tool);
  };
  const lateBeforeReads = refuseLate(pending.tool);
  if (lateBeforeReads !== undefined) return lateBeforeReads;
  let parsed: Exclude<ParsedCommand, { readonly kind: "help" }>;
  try {
    parsed = pending.read(io);
  } catch (error) {
    return refuse(`dispatch: ${job ? printable(messageFor(error)) : messageFor(error)}`, USAGE);
  }
  if (parsed.kind === "refused") return refuseParse(parsed, job);
  const command = dispatchCommands[parsed.tool as DispatchToolName];
  const documentFields = command?.documentFields ?? [];
  if (parsed.kind === "unstorable") {
    const { tool, field, bytes } = parsed;
    const refusal = (documentFields.includes(field) ? documentBytesRefusal : unstorableBytes)(
      field,
      bytes
    );
    return refuse(messageFor(refusal), REFUSED, tool);
  }
  const { idempotencyKey } = parsed;
  const askProblem =
    parsed.tool === "dispatch_ask"
      ? askInputProblem(parsed.args.question, "question")
      : parsed.tool === "dispatch_request_approval"
        ? askInputProblem(parsed.args.summary, "summary")
        : undefined;
  if (askProblem !== undefined) {
    return refuse(
      new ToolInputError(parsed.tool, [askProblem], { aboutAFlag: false }).message,
      USAGE,
      parsed.tool
    );
  }
  for (const field of documentFields) {
    const text = parsed.args[field];
    if (typeof text !== "string") continue;
    const refusal = documentFieldRefusal(field, text);
    if (refusal !== undefined) return refuse(messageFor(refusal), REFUSED, parsed.tool);
  }
  const uploadPath =
    command?.documentPathField === undefined ? undefined : parsed.args[command.documentPathField];
  let pathBytes: Uint8Array<ArrayBuffer> | undefined;
  if (typeof uploadPath === "string") {
    const uploadName = parsed.args.name;
    const read = await documentFileRead(
      uploadedFile(io.cwd, uploadPath, typeof uploadName === "string" ? uploadName : undefined)
    );
    if (read.kind === "refused") return refuse(messageFor(read.refusal), REFUSED, parsed.tool);
    if (read.kind === "passed") pathBytes = read.bytes;
  }
  const lateBeforeRequests = refuseLate(parsed.tool);
  if (lateBeforeRequests !== undefined) return lateBeforeRequests;

  if (job) return await jobResultCommand(parsed, env, io, print, refuse);

  const hostless = command?.hostless !== undefined && ledgerHost() === undefined;
  const privateReservation =
    parsed.tool === "dispatch_api" &&
    parsed.args.method === "POST" &&
    typeof parsed.args.path === "string" &&
    isSessionMoveAPIPath(parsed.args.path);
  const reservationDryRun = "Dispatch session move reservation not sent; request body omitted";
  if (hostless && parsed.tool === "dispatch_api") {
    const { problems, args } = await checkDispatchCall({
      tool: parsed.tool,
      args: parsed.args,
      cwd: io.cwd,
      env,
      serverUrls: [],
    });
    if (problems.length > 0) {
      return refuse(new ToolInputError(parsed.tool, problems).message, USAGE, parsed.tool);
    }
    if (parsed.dryRun) {
      print(privateReservation ? reservationDryRun : JSON.stringify(parsed.args, null, 2));
      return OK;
    }
    const resolved = await unhostedDispatch(env, commandName(parsed.tool));
    if ("problem" in resolved) return refuse(resolved.problem, USAGE, parsed.tool);
    const { url, credential } = resolved.config;
    try {
      const client = new DispatchClient(
        url,
        credential,
        dispatchFetch(credential),
        withinDeadline(deadlineAt, { userAgent: io.userAgent, ...underDeadline })
      );
      const result = await sendApiCall(args, client);
      for (const warning of result.warnings ?? []) io.stderr(`${warning}\n`);
      if (result.body === undefined) print(result.text);
      else writeBody(result.body);
      return OK;
    } catch (error) {
      print(messageFor(error));
      return REFUSED;
    }
  }

  const session = callSession(hostless, ledgerHost(), env);
  if ("problem" in session) return refuse(session.problem, USAGE, parsed.tool);
  const { host, sessionId, dir } = session;
  if (
    hostless &&
    command?.hostless === "named session" &&
    (sessionId === undefined || goTrimSpace(sessionId) === "")
  ) {
    return refuse(
      `dispatch ${commandName(parsed.tool)} was not called: DISPATCH_SESSION_ID names no session. With no host, a write acts as the session DISPATCH_SESSION_ID names.`,
      USAGE,
      parsed.tool
    );
  }

  if (parsed.dryRun && !dryRunAsksDispatch(parsed.tool, parsed.args)) {
    const resolved = await dryRunDispatch(session, env, {
      cwd: io.cwd,
      command: commandName(parsed.tool),
    });
    const refuseDryRun = (text: string, code: number): number => {
      if (session.dir === undefined && "config" in resolved) {
        print(text);
        return code;
      }
      return refuse(text, code, parsed.tool);
    };
    const checked = await checkDispatchCall({
      tool: parsed.tool,
      args: parsed.args,
      cwd: io.cwd,
      env,
      serverUrls: "config" in resolved ? dispatchServerUrls(resolved.config) : [],
      ...defined("idempotencyKey", idempotencyKey),
    });
    if (checked.problems.length > 0) {
      return refuseDryRun(new ToolInputError(parsed.tool, checked.problems).message, USAGE);
    }
    const step = command?.dryRun;
    if (step !== undefined) {
      const deadlineMs = io.dryRunDeadlineMs ?? DRY_RUN_DEADLINE_MS;
      const deadline = AbortSignal.timeout(deadlineMs);
      const verdict = await step({
        tool: parsed.tool,
        args: checked.args,
        cwd: io.cwd,
        ...defined("uploadBytes", pathBytes),
        deadline,
        deadlineMs,
        client: () => {
          for (const warning of resolved.warnings) io.stderr(`${warning}\n`);
          if ("off" in resolved) throw new Error(resolved.off);
          const { url, credential } = resolved.config;
          return new DispatchClient(
            url,
            credential,
            dispatchFetch(credential),
            withinDeadline(deadlineAt, {
              signal: deadline,
              ...underDeadline,
              ...askOnceWithinDryRun(deadlineMs),
              userAgent: io.userAgent,
            })
          );
        },
      });
      if (verdict.kind === "refused") {
        return refuseDryRun(
          messageFor(verdict.refusal),
          verdict.refusal instanceof ToolInputError ? USAGE : REFUSED
        );
      }
      if (verdict.warning !== undefined) io.stderr(`${verdict.warning}\n`);
    }
    print(privateReservation ? reservationDryRun : JSON.stringify(parsed.args, null, 2));
    return OK;
  }
  const resolved = await callDispatch(session, env, {
    cwd: io.cwd,
    command: commandName(parsed.tool),
  });
  const wholeJson = WHOLE_JSON_TOOLS.has(parsed.tool) || printsJson(parsed.args);
  const note = (line: string): void => {
    if (wholeJson) io.stderr(`${line}\n`);
    else if (parsed.tool === "dispatch_api") held.push(line);
    else print(line);
  };
  for (const line of resolved.warnings) note(line);
  if ("problem" in resolved) return refuse(resolved.problem, USAGE, parsed.tool);
  const { config } = resolved;
  const fetchImpl = dispatchFetch(config.credential);
  const callFields = (): Pick<
    ExecuteDispatchToolInput,
    | "cwd"
    | "host"
    | "sessionId"
    | "sessionTitle"
    | "config"
    | "env"
    | "fetchImpl"
    | "userAgent"
    | "deadlineAt"
    | "idempotencyKey"
    | "operation"
  > => ({
    cwd: io.cwd,
    host,
    sessionId,
    sessionTitle:
      env.DISPATCH_SESSION_TITLE ?? (dir === undefined ? undefined : readSessionTitle(dir)),
    config,
    env,
    fetchImpl,
    ...(io.userAgent === undefined ? {} : { userAgent: io.userAgent }),
    ...(deadlineAt === undefined ? {} : { deadlineAt, ...underDeadline }),
    ...(idempotencyKey === undefined ? {} : { idempotencyKey }),
  });

  if (parsed.dryRun) {
    try {
      const result = await executeDispatchTool({
        ...callFields(),
        tool: parsed.tool,
        args: parsed.args,
        dryRun: true,
      });
      for (const warning of result.warnings ?? []) io.stderr(`${warning}\n`);
      print(`${JSON.stringify(parsed.args, null, 2)}\n\n${result.text}`);
      return OK;
    } catch (error) {
      return refuse(
        messageFor(error),
        error instanceof ToolInputError ? USAGE : REFUSED,
        parsed.tool
      );
    }
  }

  let topics: Promise<readonly string[] | null> | undefined;
  const subscriptionsMs = (): number =>
    Math.min(
      SUBSCRIPTIONS_TIMEOUT_MS,
      deadlineAt === undefined ? Number.POSITIVE_INFINITY : deadlineAt - Date.now()
    );
  const readTopics = async (): Promise<readonly string[] | null> => {
    if (session.file === undefined || subscriptionsMs() < 1) return null;
    try {
      const envoy = await sessionEnvoySettings(session.file, env, {
        cwd: io.cwd,
        nats: false,
        session: session.sessionId,
      });
      if (!envoy.enabled) return null;
      const timeoutMs = subscriptionsMs();
      if (timeoutMs < 1) return null;
      const credential =
        deadlineAt === undefined || envoy.credential === undefined
          ? envoy.credential
          : underOperation(envoy.credential, {
              signal: AbortSignal.any([operation.signal, AbortSignal.timeout(timeoutMs)]),
              owe: operation.owe,
            });
      const listener = createEnvoyClient({
        baseUrl: envoy.url,
        fetch: io.fetchImpl ?? fetch,
        credential,
        timeoutMs,
        retry: false,
      });
      return (await listener.getInterest(session.sessionId)).topics;
    } catch (error) {
      return error instanceof EnvoyApiError && error.details.status === 404 ? [] : null;
    }
  };
  const subscriptions = (): Promise<readonly string[] | null> => {
    topics ??= readTopics();
    return topics;
  };

  let follows = new Set<string>();
  if (session.dir !== undefined) {
    try {
      pruneSessions(sessionStateRoot(env), Date.now());
      follows = loadSessionMemory(session.dir, session.sessionId);
    } catch (error) {
      return refuse(`dispatch: ${messageFor(error)}`, USAGE, parsed.tool);
    }
  }
  const { tool, args } = parsed;
  let text: string;
  let body: Uint8Array | undefined;
  const pictures: string[] = [];
  const notes: string[] = [];
  const problems: string[] = [];
  let entry: ResultInput;
  let code: number;
  try {
    const result = await executeDispatchTool({
      ...callFields(),
      tool,
      args,
      ...defined("uploadBytes", pathBytes),
      subscriptions,
      onRunWait: ({ key, withinMs, toldRunning }) => {
        const seconds = Math.ceil(withinMs / 1_000);
        const minutes = Math.floor(seconds / 60);
        const most =
          minutes === 0
            ? `${seconds} s`
            : seconds % 60 === 0
              ? `${minutes} min`
              : `${minutes} min ${seconds % 60} s`;
        const waits = `dispatch: Dispatch ${stillRunningText(toldRunning)} this write under key ${key}, so this command waits up to ${most} for its outcome.`;
        const finishes = `Dispatch finishes ${finishedWriteText(toldRunning)} either way`;
        io.stderr(
          key === idempotencyKey
            ? `${waits} ${finishes}, and if this command is stopped, ${callerKeyResendText(key)} returns its outcome while Dispatch keeps the key.\n`
            : `${waits} Do not stop it: ${finishes}, and a stopped command cannot tell whether it landed.\n`
        );
      },
    });
    text = result.text;
    body = result.body;
    for (const warning of result.warnings ?? []) {
      io.stderr(`${warning}\n`);
    }
    const images = result.images ?? [];
    if (dir === undefined) {
      if (images.length > 0) notes.push(unwrittenPicturesText(images.length));
    } else {
      try {
        for (const image of images) {
          const picture = writePicture(dir, image);
          pictures.push(`- picture: ${picture.path} (${image.mimeType}, ${picture.bytes} bytes)`);
        }
      } catch (error) {
        problems.push(messageFor(error));
      }
    }
    const followed = followedAsk(result.details);
    if (followed !== null && !follows.has(followed.ask)) {
      follows.add(followed.ask);
      notes.push(followNoticeText(followed, await subscriptions()));
    }
    entry = { tool, details: result.details };
    code = result.refused === true ? REFUSED : OK;
  } catch (error) {
    text = (parentStatusConflictLines(error, tool, args) ?? [messageFor(error)]).join("\n");
    if (error instanceof DispatchWriteLandedError) {
      entry = { tool, details: { landed_without_answer: error.code } };
      code = OK;
    } else {
      entry = { tool, error: text };
      code = error instanceof ToolInputError ? USAGE : REFUSED;
    }
  }
  if (session.dir !== undefined) {
    try {
      recordOutcome(session.dir, session.sessionId, follows, entry);
    } catch (error) {
      problems.push(messageFor(error));
    }
  }
  const kept = [...notes, ...problems.map(stateWriteFailed)];
  if (body !== undefined) {
    writeBody(body, kept);
    return code;
  }
  const writeFull = (full: string): string => {
    if (dir === undefined) return "not written, since a command with no host keeps no files";
    try {
      return writeLongOutput(dir, full);
    } catch (error) {
      return `not written, ${messageFor(error)}`;
    }
  };
  if (wholeJson) for (const line of kept) note(line);
  print(
    fitOutput(
      text,
      pictures,
      wholeJson ? [] : kept,
      (host === "claude" || host === "codex") && !wholeJson
        ? CLAUDE_OUTPUT_MAX
        : Number.POSITIVE_INFINITY,
      writeFull
    )
  );
  return code;
}
