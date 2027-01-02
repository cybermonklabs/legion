import { readFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { normalizeSubscriptionTopic } from "@legion/contracts";
import { sessionMoveReservationMethod } from "@legion/contracts/dispatch-tools";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { cutText } from "@legion/contracts/text-cut";
import type { RequestCredential } from "./bearer";
import { architectCommand, runArchitectCommand } from "./dispatch-architect-commands";
import { askInputProblem } from "./dispatch-ask-input";
import {
  commandHelp,
  commandName,
  commandNamePattern,
  commandsHelp,
  type ParsedCommand,
  parseCommand,
  retiredCommandRefusal,
} from "./dispatch-command";
import { sendApiCall } from "./dispatch-commands/api";
import { printsJson } from "./dispatch-commands/as-of";
import {
  askOnceWithin,
  type DispatchText,
  DRY_RUN_DEADLINE_MS,
  defined,
} from "./dispatch-commands/context";
import { resolveIssueDocumentId } from "./dispatch-commands/document-targets";
import { envoyCredentialCommand } from "./dispatch-commands/envoy-credential";
import { OK, REFUSED, USAGE } from "./dispatch-commands/exit-codes";
import { parentStatusConflictLines } from "./dispatch-commands/failures";
import {
  callDispatch,
  callSession,
  dryRunDispatch,
  HOSTS,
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
  DispatchClient,
  DispatchWriteLandedError,
  finishedWriteText,
  stillRunningText,
} from "./dispatch-http";
import {
  isAgentCommand,
  isDeclareWaitCommand,
  isLauncherManaged,
  isReportCommand,
  isStartTaskCommand,
  isTaskStartCommand,
  launcherIdentity,
  runAgentCommand,
  runDeclareWaitCommand,
  runReportCommand,
  runStartTaskCommand,
} from "./dispatch-launcher-cli";
import { runTaskStartCommand as runNewTaskStartCommand } from "./dispatch-launcher-task-start-command";
import { LISTEN_COMMAND, listenHelp, parseListenArgv } from "./dispatch-listen-command";
import { LOGIN_COMMAND } from "./dispatch-login-command";
import { runDispatchProxy, socketPathTaken } from "./dispatch-proxy";
import { PROXY_COMMAND, parseProxyArgv, proxyExitLine, proxyHelp } from "./dispatch-proxy-command";
import {
  registeredCodexSession,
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
import { tokenExpiryWarningFetch } from "./dispatch-token-expiry-warning";
import { DISPATCH_STATUS_PREFIX, DISPATCH_WARNING_PREFIX } from "./dispatch-warning";
import { messageFor } from "./errors";
import { nearestAncestorNamed } from "./process-ancestry";
import { printable, visibleControls } from "./runner-log";
import { sessionEnvoySettings } from "./session-settings";
import { ToolInputError } from "./tool-input-errors";
import { createEnvoyClient, EnvoyApiError } from "./transport";

export interface DispatchCliIo {
  stdout(text: string): void;
  stdoutBytes?(bytes: Uint8Array): void;
  stderr(text: string): void;
  readonly terminal?: boolean;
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
  writeFull: (full: string) => string,
  closing?: string
): string {
  const whole = [text, ...pictures, ...kept].join("\n");
  if (whole.length <= limit) return whole;
  const full = [text, ...pictures].join("\n");
  const marker = `(the full result, ${full.length} characters: ${writeFull(full)})`;
  const droppedLine = (left: number): string =>
    `(${left} more picture line${left === 1 ? "" : "s"} left out: see the full result)`;
  const last = closing === undefined ? kept : [closing, ...kept];
  const lastLength = last.reduce((sum, line) => sum + line.length + 1, 0);
  let pictureLength = pictures.reduce((sum, line) => sum + line.length + 1, 0);
  let shown = pictures.length;
  const tailLength = (): number => {
    const left = pictures.length - shown;
    return (
      marker.length + pictureLength + (left === 0 ? 0 : droppedLine(left).length + 1) + lastLength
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
    ...last,
  ].join("\n");
  const room = limit - after.length - 1;
  return room >= 0 ? `${cutText(text, room)}\n${after}` : cutText(after, limit);
}

function printedText({ text, stored }: DispatchText, terminal: boolean): string {
  if (terminal || stored === undefined) return visibleControls(text);
  const { start, end } = stored;
  return `${visibleControls(text.slice(0, start))}${text.slice(start, end)}${visibleControls(text.slice(end))}`;
}

function commandHost(
  env: Readonly<Record<string, string>>,
  nearest: (names: readonly string[]) => string | undefined
): string | undefined {
  if (
    env["LEGION_CODEX_THREAD_FILE"] !== undefined ||
    env["LEGION_CODEX_PANE_RECEIPT"] !== undefined
  ) {
    return "codex";
  }
  const inherited =
    (env["DISPATCH_HOST"] !== undefined && env["DISPATCH_HOST"] !== "codex") ||
    env["CLAUDE_CODE_CHILD_SESSION"] === "1";
  if (env["CODEX_THREAD_ID"] !== undefined && env["DISPATCH_HOST"] !== "codex") {
    if (!inherited) return "codex";
    if (nearest(["codex", "claude", "omp"]) === "codex") return "codex";
  }
  if (env["DISPATCH_HOST"] !== undefined) return env["DISPATCH_HOST"];
  return env["CLAUDE_CODE_CHILD_SESSION"] === "1" ? "claude" : undefined;
}

async function managedDispatchSession(
  rawEnv: Readonly<Record<string, string | undefined>>
): Promise<{ session: string | undefined } | { problem: string }> {
  if (!isLauncherManaged(rawEnv)) return { session: undefined };
  try {
    const identity = await launcherIdentity(rawEnv);
    if (identity === undefined || goTrimSpace(identity.session) === "") {
      return { problem: "dispatch: launcher socket set but identity unavailable" };
    }
    return { session: identity.session };
  } catch (error) {
    return { problem: `dispatch: launcher identity failed: ${messageFor(error)}` };
  }
}

function programWithoutPlugin(program: string | undefined): boolean {
  return !HOSTS.some((host) => program === host);
}

async function runProxyCommand(
  rest: readonly string[],
  env: Record<string, string>,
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

  const managed = await managedDispatchSession(rawEnv);
  if ("problem" in managed) return cannotStart(managed.problem);
  const program = hostName();
  const hostless = managed.session !== undefined && programWithoutPlugin(program);
  const hosted = callSession(hostless, program, env, managed.session);
  if ("problem" in hosted) return cannotStart(hosted.problem);
  const sessionId = hosted.dispatchSessionId;
  if (sessionId === undefined) return cannotStart("dispatch proxy: no session");
  if ((env["DISPATCH_TOKEN_BROKER"] ?? "").trim() !== "1") {
    return cannotStart(
      "dispatch proxy: DISPATCH_TOKEN_BROKER is not 1, so this session holds no broker token for the proxy to serve with. The proxy runs only where the deployment trades this session's Dispatch credential at the secrets broker, and never with a bearer."
    );
  }
  const resolved = await callDispatch(hosted, env, {
    cwd: io.cwd,
    command: PROXY_COMMAND,
  });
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

const SESSION_ID_FROM_OUTSIDE = /^[A-Za-z0-9_-]{1,128}$/;

async function runListenCommand(
  rest: readonly string[],
  env: Record<string, string>,
  rawEnv: Readonly<Record<string, string | undefined>>,
  io: DispatchCliIo,
  hostName: () => string | undefined,
  dispatchFetch: (credential: RequestCredential) => typeof fetch
): Promise<number> {
  const say = (text: string): void => io.stderr(`dispatch listen: ${text}\n`);
  const refuse = (text: string): number => {
    say(text);
    return USAGE;
  };
  const parsed = parseListenArgv(rest);
  if (parsed.kind === "help") {
    io.stdout(listenHelp());
    return OK;
  }
  if (parsed.kind === "refused") return refuse(`${parsed.problem} Run dispatch listen --help.`);
  const managed = await managedDispatchSession(rawEnv);
  if ("problem" in managed) return refuse(managed.problem);
  const program = hostName();
  const hosted = callSession(programWithoutPlugin(program), program, env, managed.session);
  if ("problem" in hosted) return refuse(hosted.problem);
  const session = hosted.dispatchSessionId;
  if (session === undefined)
    return refuse(
      "This shell names no session. Set DISPATCH_SESSION_ID to an id that is this agent's own, such as the id of its conversation."
    );
  if (!SESSION_ID_FROM_OUTSIDE.test(session))
    return refuse(
      `The session id ${JSON.stringify(session)} does not fit. Envoy takes 1 to 128 letters, digits, "_" and "-".`
    );
  const resolved = await callDispatch(hosted, env, { cwd: io.cwd, command: LISTEN_COMMAND });
  for (const line of resolved.warnings) say(line);
  if ("problem" in resolved) return refuse(resolved.problem);
  const { config } = resolved;
  if (config.credential.scheme !== "Bearer")
    return refuse(
      "This session signs in to Dispatch at the secrets broker, and its plugin receives its messages. This command is for a session with an agent token (DISPATCH_TOKEN or DISPATCH_TOKEN_FILE)."
    );
  const { userAgent = DISPATCH_COMMAND_SOURCE_USER_AGENT } = io;
  const { listen } = await import("./dispatch-listen");
  return await listen({
    server: parsed.server,
    follow: parsed.follow.map(normalizeSubscriptionTopic),
    untilMessage: parsed.untilMessage,
    session,
    directory: sessionDirectory(env, session),
    config,
    cwd: io.cwd,
    version: userAgent.split(/[/ ]/)[1] ?? "",
    userAgent,
    fetchImpl: dispatchFetch(config.credential),
    print: (text) => io.stdout(text),
    say,
  });
}

/** The HTTP status an error carries, where an answer came, else undefined.
 *
 * It reads the number rather than the class, because more than one class carries one: a refusal of
 * Dispatch's own, and a listener's, which holds it under `details`. Only 4xx and 5xx count: a 2xx
 * on an error of another kind, such as a body that did not parse, is not what a reader of a
 * refusal needs.
 */
function answeredStatus(error: unknown): number | undefined {
  const held = (value: unknown): unknown =>
    typeof value === "object" && value !== null
      ? (value as { status?: unknown }).status
      : undefined;
  const nested =
    typeof error === "object" && error !== null
      ? (error as { details?: unknown }).details
      : undefined;
  for (const found of [held(error), held(nested)]) {
    if (typeof found === "number" && Number.isInteger(found) && found >= 400 && found <= 599) {
      return found;
    }
  }
  return undefined;
}

export async function runDispatchCli(
  argv: readonly string[],
  rawEnv: Readonly<Record<string, string | undefined>>,
  raw: DispatchCliIo
): Promise<number> {
  const io: DispatchCliIo = {
    ...raw,
    stdout: (text) => raw.stdout(visibleControls(text)),
    stderr: (text) => raw.stderr(visibleControls(text)),
  };
  const held: string[] = [];
  const print = (text: string, stdout = io.stdout): void => {
    for (const line of held.splice(0)) io.stdout(`${line}\n`);
    stdout(text.endsWith("\n") ? text : `${text}\n`);
  };
  const writeBody = (bytes: Uint8Array, notes: readonly string[] = []): void => {
    for (const line of [...held.splice(0), ...notes]) io.stderr(`${line}\n`);
    if (raw.stdoutBytes === undefined) raw.stdout(new TextDecoder().decode(bytes));
    else raw.stdoutBytes(bytes);
  };
  const dispatchFetch = tokenExpiryWarningFetch(io);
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
  let managedSession: string | undefined;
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
        ? (registeredCodexSession(env) ?? env["CODEX_THREAD_ID"])
        : SESSION_VARIABLES.map((variable) => env[variable]).find((id) => id !== undefined);
    const localSessionId = sessionId ?? managedSession;
    if (localSessionId === undefined) return;
    try {
      appendResult(sessionDirectory(env, localSessionId), {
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
  const refuseUnset = (text: string, tool?: string): number => {
    io.stderr(text.endsWith("\n") ? text : `${text}\n`);
    ledgerRefusal(text, tool);
    return USAGE;
  };

  if (argv[0] === PROXY_COMMAND) {
    return await runProxyCommand(argv.slice(1), env, rawEnv, io, ledgerHost);
  }

  if (argv[0] === LISTEN_COMMAND) {
    return await runListenCommand(argv.slice(1), env, rawEnv, io, ledgerHost, dispatchFetch);
  }

  if (argv[0] === ENVOY_CREDENTIAL_COMMAND) {
    return await envoyCredentialCommand(argv.slice(1), env, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
      cwd: io.cwd,
    });
  }

  if (isAgentCommand(argv)) {
    return await runAgentCommand(argv.slice(1), rawEnv, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
    });
  }

  if (isTaskStartCommand(argv)) {
    return await runNewTaskStartCommand(argv, rawEnv, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
      fetchImpl: io.fetchImpl,
    });
  }

  if (isStartTaskCommand(argv)) {
    return await runStartTaskCommand(argv.slice(1), rawEnv, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
      fetchImpl: io.fetchImpl,
    });
  }

  if (isDeclareWaitCommand(argv)) {
    return await runDeclareWaitCommand(argv.slice(1), rawEnv, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
      readText: (path) => io.readText(path),
    });
  }

  if (isReportCommand(argv)) {
    return await runReportCommand(argv.slice(1), rawEnv, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
      fetchImpl: io.fetchImpl,
      readText: (path) => io.readText(path),
    });
  }

  const architect = architectCommand(argv);
  if (architect !== undefined) {
    return await runArchitectCommand(architect, argv, rawEnv, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
      documentId: async (issue, reference) => {
        const agent = isLauncherManaged(rawEnv) ? await launcherIdentity(rawEnv) : undefined;
        if (agent !== undefined) env["DISPATCH_SESSION_ID"] = agent.session;
        const resolved = await unhostedDispatch(env, architect);
        if ("problem" in resolved) throw new Error(resolved.problem);
        const { url, credential } = resolved.config;
        const client = new DispatchClient(url, credential, dispatchFetch(credential), {
          userAgent: io.userAgent,
        });
        return await resolveIssueDocumentId(client, issue, reference);
      },
      fetchImpl: io.fetchImpl,
    });
  }

  const job = isJobResult(argv);
  let parsed: ParsedCommand;
  try {
    parsed = parseCommand(argv, io);
  } catch (error) {
    return refuse(`dispatch: ${job ? printable(messageFor(error)) : messageFor(error)}`, USAGE);
  }
  if (parsed.kind === "help") {
    print(parsed.tool === undefined ? commandsHelp(hostlessTools) : commandHelp(parsed.tool));
    return OK;
  }
  if (parsed.kind === "retired") {
    const session = callSession(ledgerHost() === undefined, ledgerHost(), env);
    const caller = "problem" in session ? session : { sessionId: session.localSessionId };
    return refuse(retiredCommandRefusal(parsed.command, caller), USAGE);
  }
  if (parsed.kind === "refused") {
    const problems = job ? parsed.problems.map(printable) : parsed.problems;
    return parsed.tool === undefined
      ? refuse([`dispatch: ${problems.join("\n")}`, "Run dispatch --help."].join("\n"), USAGE)
      : refuse(
          new ToolInputError(parsed.tool, problems, defined("aboutAFlag", parsed.aboutAFlag))
            .message,
          USAGE,
          parsed.tool
        );
  }

  const managed = await managedDispatchSession(rawEnv);
  if ("problem" in managed) return refuse(managed.problem, REFUSED);
  managedSession = managed.session;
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
  const askProblem =
    parsed.tool === "dispatch_ask"
      ? askInputProblem(parsed.args["question"], "question")
      : parsed.tool === "dispatch_request_approval"
        ? askInputProblem(parsed.args["summary"], "summary")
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
    const uploadName = parsed.args["name"];
    const read = await documentFileRead(
      uploadedFile(io.cwd, uploadPath, typeof uploadName === "string" ? uploadName : undefined)
    );
    if (read.kind === "refused") return refuse(messageFor(read.refusal), REFUSED, parsed.tool);
    if (read.kind === "passed") pathBytes = read.bytes;
  }

  if (job) return await jobResultCommand(parsed, env, io, print, refuse, refuseUnset);

  /** State on standard error the status of an answer `dispatch api` could not use.
   *
   * A refusal's code word does not always name one status: the server answers
   * FILE_STORE_UNAVAILABLE with 502 and with 503, and DOC_SCHEMA with 409 for a stored document
   * outside its schema and 500 for an internal failure. Standard output keeps the refusal's own
   * words; a reader that must decide whether to ask again reads the number from here.
   */
  const stateStatus = (error: unknown): void => {
    if (parsed.tool !== "dispatch_api") return;
    const answered = answeredStatus(error);
    if (answered !== undefined) io.stderr(`${DISPATCH_STATUS_PREFIX}${answered}\n`);
  };
  const program = ledgerHost();
  const hostless =
    managedSession === undefined
      ? command?.hostless !== undefined && program === undefined
      : programWithoutPlugin(program);
  const privateReservation =
    parsed.tool === "dispatch_api" &&
    typeof parsed.args["path"] === "string" &&
    parsed.args["method"] !== undefined &&
    parsed.args["method"] === sessionMoveReservationMethod(parsed.args["path"]);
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
    const resolved = await unhostedDispatch(env, commandName(parsed.tool), managedSession);
    if ("problem" in resolved) return refuseUnset(resolved.problem, parsed.tool);
    const { url, credential } = resolved.config;
    try {
      const client = new DispatchClient(url, credential, dispatchFetch(credential), {
        userAgent: io.userAgent,
      });
      const result = await sendApiCall(args, client);
      for (const warning of result.warnings ?? []) io.stderr(`${warning}\n`);
      if (result.body === undefined) print(result.text);
      else writeBody(result.body);
      return OK;
    } catch (error) {
      // The hostless call returns here, not through the tail below, so the status is stated here
      // too: a reader of this command needs the number from every path it refuses by.
      stateStatus(error);
      print(messageFor(error));
      return REFUSED;
    }
  }

  const session = callSession(hostless, program, env, managedSession);
  if ("problem" in session) return refuseUnset(session.problem, parsed.tool);
  const { host, dir, dispatchSessionId: sessionId } = session;
  if (
    hostless &&
    command?.hostless === "named session" &&
    (sessionId === undefined || goTrimSpace(sessionId) === "")
  ) {
    return refuseUnset(
      `dispatch ${commandName(parsed.tool)} was not called: DISPATCH_SESSION_ID names no session. With no host, a write acts as the session DISPATCH_SESSION_ID names.`,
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
          return new DispatchClient(url, credential, dispatchFetch(credential), {
            signal: deadline,
            ...askOnceWithin(deadlineMs),
            userAgent: io.userAgent,
          });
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
  const machineReadable = wholeJson || parsed.tool === "dispatch_api";
  // A machine-readable answer is never cut: a reader of `dispatch api` takes its standard
  // output as one JSON value, and a cut body with a notice after it is neither the answer
  // nor an error. Only a person's view is bounded.
  const outputMax =
    (host === "claude" || host === "codex") && !machineReadable
      ? CLAUDE_OUTPUT_MAX
      : Number.POSITIVE_INFINITY;
  const note = (line: string): void => {
    // `dispatch api` writes one machine-readable answer, so every word of ours goes to standard
    // error: a reader of its standard output must not have to tell an answer from a note.
    if (machineReadable) io.stderr(`${line}\n`);
    else print(line);
  };
  if ("problem" in resolved) {
    for (const line of resolved.warnings) io.stderr(`${line}\n`);
    return refuseUnset(resolved.problem, parsed.tool);
  }
  for (const line of resolved.warnings) note(line);
  const { config } = resolved;
  const fetchImpl = dispatchFetch(config.credential);
  const callFields = (): Pick<
    ExecuteDispatchToolInput,
    | "cwd"
    | "host"
    | "sessionId"
    | "localSessionId"
    | "sessionTitle"
    | "config"
    | "env"
    | "fetchImpl"
    | "userAgent"
  > => ({
    cwd: io.cwd,
    host,
    sessionId,
    ...defined("localSessionId", session.localSessionId),
    sessionTitle:
      env["DISPATCH_SESSION_TITLE"] ?? (dir === undefined ? undefined : readSessionTitle(dir)),
    config,
    env,
    fetchImpl,
    ...(io.userAgent === undefined ? {} : { userAgent: io.userAgent }),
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

  let writtenLine = "";
  let topics: Promise<readonly string[] | null> | undefined;
  const readTopics = async (): Promise<readonly string[] | null> => {
    if (session.file === undefined) return null;
    try {
      const envoy = await sessionEnvoySettings(session.file, env, {
        cwd: io.cwd,
        nats: false,
        session: session.localSessionId,
      });
      if (!envoy.enabled || envoy.credential === undefined) return null;
      const listener = createEnvoyClient({
        baseUrl: envoy.url,
        fetch: io.fetchImpl ?? fetch,
        credential: { ...envoy.credential, allowAnonymousFallback: false },
        timeoutMs: SUBSCRIPTIONS_TIMEOUT_MS,
        retry: false,
      });
      return (await listener.getInterest(session.localSessionId)).topics;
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
      follows = loadSessionMemory(session.dir, session.localSessionId);
    } catch (error) {
      return refuseUnset(`dispatch: ${messageFor(error)}`, parsed.tool);
    }
  }
  const { tool, args } = parsed;
  let answer: DispatchText;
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
      onWritten: (line) => {
        if (line.length > outputMax / 2) return;
        print(line);
        writtenLine = visibleControls(`${line}\n`);
      },
      onRunWait: ({ key, withinMs, toldRunning }) => {
        const seconds = Math.ceil(withinMs / 1_000);
        const minutes = Math.floor(seconds / 60);
        const most =
          minutes === 0
            ? `${seconds} s`
            : seconds % 60 === 0
              ? `${minutes} min`
              : `${minutes} min ${seconds % 60} s`;
        io.stderr(
          `dispatch: Dispatch ${stillRunningText(toldRunning)} this write under key ${key}, so this command waits up to ${most} for its outcome. Do not stop it: Dispatch finishes ${finishedWriteText(toldRunning)} either way, and a stopped command cannot tell whether it landed.\n`
        );
      },
    });
    answer = result;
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
    answer = {
      text: (parentStatusConflictLines(error, tool, args) ?? [messageFor(error)]).join("\n"),
    };
    // Here, where the status is known, and not at a later return: a refusal leaves this command
    // by more than one path, and a reader needs the number from every one of them.
    stateStatus(error);
    if (error instanceof DispatchWriteLandedError) {
      entry = { tool, details: { landed_without_answer: error.code } };
      code = OK;
    } else {
      entry = { tool, error: answer.text };
      code = error instanceof ToolInputError ? USAGE : REFUSED;
    }
  }
  if (session.dir !== undefined) {
    try {
      recordOutcome(session.dir, session.localSessionId, follows, entry);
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
  if (machineReadable) for (const line of kept) io.stderr(`${line}\n`);
  const output = fitOutput(
    printedText(answer, raw.terminal === true),
    pictures.map(visibleControls),
    machineReadable ? [] : kept.map(visibleControls),
    outputMax,
    writeFull,
    answer.closing === undefined ? undefined : visibleControls(answer.closing)
  );
  print(
    output.startsWith(writtenLine) ? output.slice(writtenLine.length) : output,
    answer.stored === undefined ? io.stdout : raw.stdout
  );
  return code;
}
