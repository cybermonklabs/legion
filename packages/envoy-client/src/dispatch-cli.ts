import { readFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { goTrimSpace } from "@legion/contracts/go-blank";
import type { RequestCredential } from "./bearer";
import { askInputProblem } from "./dispatch-ask-input";
import {
  commandHelp,
  commandName,
  commandNamePattern,
  commandsHelp,
  type ParsedCommand,
  parseCommand,
} from "./dispatch-command";
import { sendApiCall } from "./dispatch-commands/api";
import { printsJson } from "./dispatch-commands/as-of";
import { askOnceWithinDryRun, DRY_RUN_DEADLINE_MS, defined } from "./dispatch-commands/context";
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
  /** Where the text the model reads goes: results, refusals and notices alike. */
  stdout(text: string): void;
  /** Where a body that is not Dispatch's JSON goes, byte for byte, and alone on standard output:
   *  `dispatch api`'s answer to a 2xx that is stored content or a body that is not JSON
   *  (`DispatchToolResult.body`), a Markdown download's text among them. Without it the bytes go
   *  to `stdout` decoded as UTF-8, for a caller that reads text alone. */
  stdoutBytes?(bytes: Uint8Array): void;
  /** Where a result's warnings go (`DispatchToolResult.warnings`), one line each, beside it. */
  stderr(text: string): void;
  /** A file's text; `-` is all of stdin. The `dispatch` entry reads it as bytes that must be
   *  UTF-8 (`readFileText`), and throws `NotUtf8Error` for bytes that are not, which the command
   *  refuses with Dispatch's own refusal of them. */
  readText(path: string): string;
  readonly cwd: string;
  readonly fetchImpl?: typeof fetch;
  /** The `User-Agent` a Dispatch request of the call sends (`dispatchCommandUserAgent`). */
  readonly userAgent?: string;
  /** The one bound of a CI job's `dispatch result --project` (`ResultBound`, its default in
   *  dispatch-commands/job-result.ts), which a test shortens to run it on the real clock. */
  readonly resultBound?: ResultBound;
  /** How long a dry run waits on Dispatch for its step's answer (`DRY_RUN_DEADLINE_MS` unless
   *  set); a test sets a shorter one. */
  readonly dryRunDeadlineMs?: number;
  /** Which of `names` this process's nearest ancestor runs as; `/proc` by default, a seam for a
   *  test of a shell that carries two hosts' variables. */
  readonly nearestAncestorNamed?: (names: readonly string[]) => string | undefined;
  /** Waits between two polls of `dispatch login --device`'s code; a timer by default, a seam for
   *  a test that answers the poll at once. */
  readonly sleep?: ((ms: number, signal?: AbortSignal) => Promise<void>) | undefined;
  /** The clock a personal token's expiry is read against (`runDispatchCli`'s `dispatchFetch`);
   *  `Date.now` by default, a seam for a test that names the time. */
  readonly now?: () => number;
}

/** What the `dispatch` command names itself when no host plugin's bundle runs it: a checkout's
 *  `bin/dispatch.ts`, which no release built. */
export const DISPATCH_COMMAND_SOURCE_USER_AGENT = "dispatch/0.0.0-dev (source)";

/** A `User-Agent` token's characters: printable ASCII with no space, so no manifest can make a
 *  header value that fetch refuses and every call fails on. */
const USER_AGENT_TOKEN = /^[\x21-\x7e]+$/;

/**
 * The `User-Agent` of the `dispatch` command whose module is at `moduleUrl` (its
 * `import.meta.url`): `dispatch/<version> (<package>)` of the host plugin that ships it, read from
 * the `package.json` at the plugin's root, the directory above the `dist/` the hosts' builds write
 * the bundle into as `dist/dispatch.js`.
 * Any other module, `bin/dispatch.ts` run from a checkout, or a bundle whose
 * manifest gives no name and version, is `DISPATCH_COMMAND_SOURCE_USER_AGENT`. It never throws: no
 * call is refused for how it names itself.
 */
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

/** Claude Code reads back at most 30,000 characters of a command's output by default
 *  (`BASH_MAX_OUTPUT_LENGTH`), and Codex cuts the middle out of a long command output, so under
 *  either the whole output stays under this, with room to spare, every line the CLI adds counted
 *  (`fitOutput`), and the rest goes to a file the output names. */
const CLAUDE_OUTPUT_MAX = 25_000;

/** What the CLI prints when the call reached Dispatch but its local record could not be written. */
const STATE_WRITE_FAILED = "dispatch: Dispatch took the call, but this session's state";

function stateWriteFailed(problem: string): string {
  return `${STATE_WRITE_FAILED} could not be written: ${problem}`;
}

// Workflow guidance belongs in CLI help, not in the generated Dispatch action catalog.
const PLAN_WRITE_HELP =
  "For a Legion plan, set `size` on each `plan_task` you write, including a new `default` block.";

const CHECK_WRITE_HELP =
  "Use GitHub's exact check run name for `ci_check`. For a called workflow, use `<caller> / <job>`. " +
  "If the check needs an individual test result, name a targeted `run`, not a suite job or matrix leg in `ci_check`.";

function commandHelpNotes(tool: string): string {
  switch (tool) {
    case "dispatch_doc_edit":
      return (
        "For a planner step, edit only your subordinate `plan_task` blocks. Use `dispatch doc-edit --issue <KEY> --artifact plan-md`. " +
        "If the plan does not exist, first create it with `dispatch artifact --issue <KEY> --name plan.md`. " +
        "Preserve the architect's other edits.\n\n" +
        `${PLAN_WRITE_HELP}\n\n${CHECK_WRITE_HELP}`
      );
    case "dispatch_artifact":
    case "dispatch_issue":
      return `${PLAN_WRITE_HELP}\n\n${CHECK_WRITE_HELP}`;
    case "dispatch_result":
      return (
        "For a non-CI issue check, record `--verdict fail` if the check fails or its negative control misses the break. " +
        "To carry an unaffected `before_merge` pass, record `--verdict pass` at the new `--commit`. " +
        "In `--observed`, cite the qualifying result ID and its commit instead of new run output. " +
        "Explain why the diff cannot affect the check. Cite the independent review of the carry. " +
        "Copy the original `--negative-control`. Do not rerun the carried check or its control."
      );
    case "dispatch_results":
      return "If `ci_check` names a job that cannot prove the check, tell the architect. An absent run is not a behavior failure.";
    default:
      return "";
  }
}

/** Commands whose output is always a whole JSON value, whatever their `--json` says. */
const WHOLE_JSON_TOOLS: ReadonlySet<string> = new Set([
  "dispatch_config",
  "dispatch_delivery_rank",
]);

/** How long before its personal token's expiry a run warns of it: the token's last 7 days. */
const TOKEN_EXPIRY_WARNING_MS = 7 * 24 * 60 * 60 * 1_000;

/** A line that refuses a call before it reaches Dispatch, each at the start of the line:
 *  `dispatch <command> was not called: …` (an argument problem of a spec command or of
 *  `dispatch login`, exit 2, wherever it is found), or a usage refusal (exit 2), which is
 *  `dispatch: ` and its reason: a spec command's, and `dispatch proxy`'s refusal of its session
 *  or of Dispatch's configuration. The proxy's own refusals (`dispatch proxy: …`) and
 *  `dispatch login`'s answers at the broker (`dispatch login: …`) are of neither form. The CLI's
 *  other `dispatch: ` lines refuse nothing: a warning (`dispatch: warning: `, including every
 *  physical line of a file-not-read notice, and a personal token's expiry, which `runDispatchCli`'s
 *  `dispatchFetch` prints), the note that the session's state was not written
 *  (STATE_WRITE_FAILED), older file-not-read notices matched by their form's start and fixed
 *  ending, and the line that says how many pictures of a result are not written to a file where
 *  no host runs the command (`unwrittenPicturesText`). File-not-read notices can precede a result
 *  or a refusal. */
const NOT_CALLED = new RegExp(`^dispatch (${commandNamePattern(" ")}) was not called: `);
const NOT_A_REFUSAL = [
  DISPATCH_WARNING_PREFIX,
  STATE_WRITE_FAILED,
  // An older checkout notice on one line, of either form. A path-led refusal also starts with
  // `dispatch: /`, and a path can hold the other form's words, so each form is held to its own
  // fixed ending.
  /^dispatch: \/.+? is not read: mkdir -p .*\/\.envoy\/envoy\.json'?$/,
  /^dispatch: \/.+? is not read, and is on another filesystem than .* on the machine that owns it$/,
  /^dispatch: \d+ pictures? of this result (?:is|are) not written to a file: /,
];

export interface CliRefusal {
  /** The refusal's first line. */
  readonly line: string;
  /** The command a `was not called` line names; null for a usage refusal, which names none. */
  readonly command: string | null;
}

/**
 * Each refusal of those two forms the dispatch CLI printed in `text`, by its first line: what a
 * reader of the CLI's output (an agent's transcript, where a pipe can hide the exit) needs to tell
 * a refused call from one Dispatch answered. A line counts only at the start of a line of `text`.
 */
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

/** How long a result waits on the listener for the session's subscriptions, after the write
 *  itself has landed: one attempt, no retry, since the read is best effort. */
const SUBSCRIPTIONS_TIMEOUT_MS = 1_500;

/** The CLI's line beside a result that shows `count` pictures, where no host runs the command:
 *  no session's directory holds them, and the result's text names each picture's address. */
function unwrittenPicturesText(count: number): string {
  const pictures =
    count === 1 ? "1 picture of this result is" : `${count} pictures of this result are`;
  return `dispatch: ${pictures} not written to a file: a command with no host keeps no session's files.`;
}

/**
 * The output, at most `limit` characters (unbounded for a host that shows all of it). Within the
 * limit it is the result text, the picture lines, then the `kept` lines (the follow notice and the
 * CLI's own notes) as given. Past it, the text and every picture line are written whole through
 * `writeFull`, and the output names that file: the result text is cut first, then picture lines are
 * dropped from the end with a line saying how many, while the kept lines stay whole. Only when the
 * kept lines alone pass the limit is the whole output, naming the file first, cut to it.
 */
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
  // The tail's length for each number of picture lines shown, from the parts' lengths alone, one
  // newline between parts; the text needs at least the newline before the marker.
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

/**
 * The host this command runs under. `DISPATCH_HOST` names it, else Claude Code's
 * `CLAUDE_CODE_CHILD_SESSION=1` or the Codex CLI's `CODEX_THREAD_ID`, which each sets in every
 * shell command it runs. A shell that carries Codex's variable beside another host's (a
 * `DISPATCH_HOST` of `claude` or `omp` that host's plugin exported, or
 * `CLAUDE_CODE_CHILD_SESSION=1`) belongs to whichever of `codex`, `claude` and `omp` is the
 * command's nearest ancestor, since one was started from the other's shell and inherited its
 * variables: a Codex session started from a Claude Code or Oh My Pi shell must not act as that
 * session. Where the walk finds none of them, the other host's variables win, as they did before
 * Codex was a host.
 */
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

/**
 * `dispatch proxy --socket <path> -- <command>`: its own arguments (`parseProxyArgv`), then the
 * host, the session, its directory and Dispatch resolved as every spec command resolves them
 * (`hostSessionDirectory`, `hostedDispatch`), under `DISPATCH_TOKEN_BROKER=1` with a DPoP
 * credential, then the proxy itself (`runDispatchProxy`). It reads the settings a spec command
 * reads, but it never runs on the token files: it starts only under `DISPATCH_TOKEN_BROKER=1`,
 * which the files refuse beside them, so it trades its own token at the broker. Every line of its
 * own goes to standard error, since standard output belongs to its command, and none goes to the
 * session's records: it calls neither `refuse` nor `recordOutcome`. A run that cannot start ends
 * with the exit line, as every run does; `--help`, `--dry-run` and a refusal of its own arguments
 * print none. `--dry-run` checks what a run checks before it trades and prints the Dispatch
 * server, the session and the socket on standard output.
 */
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
  // Read before the configuration, whose refusal without the setting would name a bearer the
  // proxy never presents. A value other than 1 is refused there too, unquoted.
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
  // The command's environment is the one the proxy was given, an empty variable kept as it is.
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
 * One spec command: parses `argv` into a Dispatch tool's arguments, runs that tool once as
 * the host session the environment names, and prints what the model reads. The host plugin sets
 * `DISPATCH_HOST`, `ENVOY_CONFIG_FILE` (the envoy.json it chose) and the session's id in the
 * agent's shell (`CLAUDE_CODE_SESSION_ID` under Claude Code, where claude-envoy's QA override
 * `ENVOY_SESSION_ID` wins over it as it does on the session's claim; `DISPATCH_SESSION_ID`
 * elsewhere); an empty variable counts as unset. With `DISPATCH_HOST` unset,
 * `CLAUDE_CODE_CHILD_SESSION=1`, which Claude Code sets in every Bash and hook process it runs, is
 * host `claude`: a Claude Code subagent's Bash can lack what the bridge's `SessionStart` hook
 * writes to `CLAUDE_ENV_FILE` (Claude Code issue 46696). Under Codex the session's id is
 * `CODEX_THREAD_ID`, which Codex sets in every shell command it runs; no Codex hook can export a
 * variable into those shells, so the Codex plugin's own `dispatch` shim sets `DISPATCH_HOST=codex`,
 * and with `DISPATCH_HOST` unset a shell that carries `CODEX_THREAD_ID` and not
 * `CLAUDE_CODE_CHILD_SESSION=1` is host `codex` too (`commandHost`).
 *
 * The envoy.json it reads is the one its session's plugin chose: with `DISPATCH_HOST` set, the file
 * `ENVOY_CONFIG_FILE` names (each plugin sets the two together), else its host's own rule
 * (`envoyConfigPath(host)`); with `DISPATCH_HOST` unset, the rule of whichever host `commandHost`
 * found (`sessionConfigFile(host, env)`), Codex's included. Recomputing the file from a shell's other
 * variables would follow ones a launcher or an outer session left there. Memory a long-lived host
 * kept across calls lives in the session's state directory.
 *
 * Calls that no host session runs: a CI job's `dispatch result --project` (`jobResultCommand`,
 * dispatch-commands/job-result.ts), `dispatch login`, and, where no host is found, each command
 * that `DispatchCommand.hostless` marks (table.ts).
 */
export async function runDispatchCli(
  argv: readonly string[],
  rawEnv: Readonly<Record<string, string | undefined>>,
  io: DispatchCliIo
): Promise<number> {
  // `dispatch api`'s lines from before its request (`note`), held until its answer says where they
  // go: before text they are printed first, as every command prints them, and beside an answer
  // written as bytes, which takes standard output alone, they go to standard error.
  const held: string[] = [];
  const print = (text: string): void => {
    for (const line of held.splice(0)) io.stdout(`${line}\n`);
    io.stdout(text.endsWith("\n") ? text : `${text}\n`);
  };
  /** Writes `bytes` to standard output as they came (`DispatchCliIo.stdoutBytes`), and the held
   *  lines, then `notes`, the CLI's own, to standard error. */
  const writeBody = (bytes: Uint8Array, notes: readonly string[] = []): void => {
    for (const line of [...held.splice(0), ...notes]) io.stderr(`${line}\n`);
    if (io.stdoutBytes === undefined) io.stdout(new TextDecoder().decode(bytes));
    else io.stdoutBytes(bytes);
  };
  // The fetch each Dispatch client of this run is built on, for the credential it presents. Where
  // that is a bearer, as a personal token is, it reads every answer's expiry of the token
  // (`readingTokenExpiry`), and the first one within the token's last TOKEN_EXPIRY_WARNING_MS,
  // and not past, prints the run's one warning of it on standard error, however many requests the
  // run makes. A broker token, a session's traded token and the token files present under DPoP,
  // and Dispatch names no expiry to them nor to the shared token, so their runs print none.
  let expiryWarned = false;
  const dispatchFetch = (credential: RequestCredential): typeof fetch => {
    const fetchImpl = io.fetchImpl ?? fetch;
    if (credential.scheme !== "Bearer") return fetchImpl;
    return readingTokenExpiry(fetchImpl, ({ text, at }) => {
      const left = at - (io.now ?? Date.now)();
      if (expiryWarned || left <= 0 || left > TOKEN_EXPIRY_WARNING_MS) return;
      expiryWarned = true;
      // The line is a warning, which refuses nothing (`NOT_A_REFUSAL`), and names the expiry as
      // Dispatch wrote it.
      io.stderr(
        `dispatch: warning: this personal token expires at ${text}; ask its owner for a new token (Dispatch, Settings, Agent tokens) before then.\n`
      );
    });
  };
  const env: Record<string, string> = {};
  for (const [name, value] of Object.entries(rawEnv)) {
    if (value !== undefined && value !== "") env[name] = value;
  }
  // `dispatch login` logs the machine in, before any session of it exists: a person runs it in a
  // terminal, so it reads no host, no session and no envoy.json (`dispatch-commands/login.ts`).
  // It refuses while either token file is set, after its own `--help`; `tokenFilesTarget` in
  // `dispatch-config.ts` says when a call below runs on the files.
  if (argv[0] === LOGIN_COMMAND) {
    return await loginCommand(argv.slice(1), env, {
      print,
      fetchImpl: io.fetchImpl,
      sleep: io.sleep,
    });
  }
  // A refusal before the call reaches Dispatch, but `dispatch proxy`'s, goes to the session's
  // ledger too, whenever this call knows its session, so a reader of the ledger (pi-envoy's
  // run-end check, the skill-scenario rig) sees a call whose output a pipe, `$(…)` or another
  // program swallowed.
  // The host need not be known for the session to be: a Python `subprocess.run(["dispatch", …])`
  // inherits the session id without `DISPATCH_HOST`. A ledger that cannot be written changes
  // nothing here: the refusal is already printed, and the caller is exiting.
  // The host, worked out once and only when asked: the walk of the parent processes it may take
  // runs at most once per call, for the refusal ledger and the call alike.
  let resolvedHost: { readonly name: string | undefined } | undefined;
  const ledgerHost = (): string | undefined => {
    resolvedHost ??= {
      name: commandHost(env, (names) => (io.nearestAncestorNamed ?? nearestAncestorNamed)(names)),
    };
    return resolvedHost.name;
  };
  /** Appends `text`, a refusal made before the call reached Dispatch, to the ledger of the
   *  session this call knows, if any: Codex's thread under Codex, else the first id of
   *  `SESSION_VARIABLES` that is set. */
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
    } catch {
      // The session's directory is unusable; the printed refusal stands on its own.
    }
  };
  const refuse = (text: string, code: number, tool?: string): number => {
    print(text);
    ledgerRefusal(text, tool);
    return code;
  };

  // No Dispatch tool spec defines `dispatch proxy`: its own parser takes `--` and the command
  // after it, and it prints every line of its own on standard error, since its command's
  // standard output is the command's alone.
  if (argv[0] === PROXY_COMMAND) {
    return await runProxyCommand(argv.slice(1), env, rawEnv, io, ledgerHost);
  }

  // Nor `dispatch envoy-credential`: it reads the Envoy settings of a script, never Dispatch's
  // host or session, and its standard output is the headers a caller feeds curl, so its own
  // lines go to standard error and none to a session's ledger.
  if (argv[0] === ENVOY_CREDENTIAL_COMMAND) {
    return await envoyCredentialCommand(argv.slice(1), env, {
      stdout: (text) => io.stdout(text),
      stderr: (text) => io.stderr(text),
      cwd: io.cwd,
    });
  }

  // A CI job's call prints into its runner's log, a refusal of its argv included: a problem can
  // repeat a word of the argv, such as an unknown flag or a file it could not read, so each is
  // printed as `printable` text (`jobResultCommand`).
  const job = isJobResult(argv);
  let parsed: ParsedCommand;
  try {
    parsed = parseCommand(argv, io);
  } catch (error) {
    return refuse(`dispatch: ${job ? printable(messageFor(error)) : messageFor(error)}`, USAGE);
  }
  if (parsed.kind === "help") {
    if (parsed.tool === undefined) {
      print(commandsHelp(hostlessTools));
    } else {
      const notes = commandHelpNotes(parsed.tool);
      print(notes === "" ? commandHelp(parsed.tool) : `${commandHelp(parsed.tool)}\n${notes}`);
    }
    return OK;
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
  // The local checks of a text alone run here, once the flags are read: before the arguments are
  // checked and before anything that needs Dispatch (its configuration, the refusal of a Dispatch
  // that is off, any client), so the dry run and the call refuse a text from this one step alike,
  // with Dispatch on or off, in Dispatch's own refusal and with its exit code, and send nothing.
  // The command's table entry names the fields held to a Markdown document's rule
  // (`DispatchCommand.documentFields`, `documentPathField`).
  // Such a field's text, given inline or read from a file or stdin, is refused as the upload of a
  // Markdown `--path` file of the same bytes refuses it, the size first, then the first U+0000 or
  // byte that is not UTF-8 (`documentBytesRefusal`), whether or not the bytes read are UTF-8; a
  // text the strict read decoded, and one given inline, can fail only for its size or a U+0000
  // (`documentFieldRefusal`). A text given in argv holds no U+0000 on any kernel. Linux holds one
  // argument to MAX_ARG_STRLEN, 32 pages, which is 128 KiB on 4 KiB pages and 2 MiB on 64 KiB
  // pages, so with 4 KiB pages argv carries no text past 1 MiB, and with 64 KiB pages it can. An
  // in-process caller's text can be either on any kernel. Inline text is checked here however it
  // is given, so nothing here depends on the page size: such a text is refused as a text read from
  // a file is, and the dry run and the call refuse it alike with Dispatch off too.
  // Any other field read from a file or stdin is no document, so it is refused only for bytes that
  // are not UTF-8 (an `unstorable` parse), at their first U+0000 or byte that is not UTF-8
  // (`unstorableBytes`); a U+0000 in its UTF-8 goes to Dispatch, which answers it. Bytes that are
  // not UTF-8 hold such a byte, so each finds a refusal. The file the command uploads is checked
  // as its upload is (`documentFileRead`), which reads it once, only where Dispatch stores it as a
  // Markdown document, and refuses it in the same order: past the bytes one document holds by its
  // size, then by the bytes read, then at the first U+0000 or byte that is not UTF-8. The bytes it
  // read are handed on (`uploadBytes`). The dry run's step and the call check those bytes and do
  // not read the file again. A file it cannot read is no refusal of its text, so it is left to
  // what comes after: the argument check, and then the dry run's step, where it runs, and the
  // call, which read the file and throw the read's own error. It does not read a FIFO, a device or
  // a socket, whose read can wait forever, so the dry run's step asks Dispatch nothing about it,
  // and the call uploads it unchecked, for Dispatch's upload to judge.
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

  if (job) return await jobResultCommand(parsed, env, io, print, refuse);

  // A command that also runs where no host is found (`DispatchCommand.hostless`, table.ts), as in
  // a GitHub Actions job or a program a systemd timer starts, runs there like `dispatch login`: it
  // reads Dispatch from the environment alone (`unhostedDispatch`), keeps no session's state, and
  // runs every check of its own as it does under a host. No session runs it, so there is no
  // session ledger: only a refusal made before a credential is resolved, a usage error the flags
  // or the missing credential make, goes to the ledger of the session the environment names, if
  // any, under its tool; a refusal made after it, by the call's own checks, a failure of the
  // credential, the broker's refusal of a trade among them, or of the request records nothing.
  const hostless = command?.hostless !== undefined && ledgerHost() === undefined;
  // `dispatch api` runs the call as the contract's command does (`sendApiCall`,
  // dispatch-commands/api.ts) once the check every call has passed.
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
      print(JSON.stringify(parsed.args, null, 2));
      return OK;
    }
    const resolved = await unhostedDispatch(env, commandName(parsed.tool));
    if ("problem" in resolved) return refuse(resolved.problem, USAGE, parsed.tool);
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
      print(messageFor(error));
      return REFUSED;
    }
  }

  // Every other command acts as a session (`CallSession`): under a host, that host's session;
  // with none, the session DISPATCH_SESSION_ID names, if any.
  const session = callSession(hostless, ledgerHost(), env);
  if ("problem" in session) return refuse(session.problem, USAGE, parsed.tool);
  const { host, sessionId, dir } = session;
  // With no host a write names the session DISPATCH_SESSION_ID names as its actor, and Dispatch
  // refuses an actor that names another session than the one the credential proves, so a write
  // with no session named is refused here, its dry run too, before anything is sent. An id Go's
  // TrimSpace blanks names none: the actor would read `unknown` (`toolActor`).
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
    // The call's own argument check, so the call refuses no arguments its dry run passed. It runs
    // with Dispatch off too, reading a dashboard-URL ref only against a server it knows. A call
    // whose dry run Dispatch answers (`dryRunAsksDispatch`: a `dispatch result` record) goes on
    // below, as the call itself does.
    const resolved = await dryRunDispatch(session, env, {
      cwd: io.cwd,
      command: commandName(parsed.tool),
    });
    // With no host, a refusal made once a credential is resolved goes to no ledger, as the call's
    // own refusal goes to none; one made where none is set goes to the ledger, as every refusal
    // before a credential does.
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
    // A command whose call asks Dispatch a question before it writes asks it here too, from the
    // session's Dispatch as the call resolves it, and is refused as the call is, with its output
    // and exit code (`DispatchCommand.dryRun`): `dispatch artifact` asks how Dispatch would store
    // its inline text, and whether Dispatch refuses a Markdown file's bytes, and refuses a text
    // the call refuses for its spelling or for the text alone. Nothing else the call reads (this
    // session's state, Dispatch's other answers) is read here. Every line besides a refusal goes
    // to stderr, so the standard output of a dry run that passes is the JSON alone.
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
          // The client stops at the dry run's deadline and asks once within it
          // (askOnceWithinDryRun).
          const { url, credential } = resolved.config;
          return new DispatchClient(url, credential, dispatchFetch(credential), {
            signal: deadline,
            ...askOnceWithinDryRun(deadlineMs),
            userAgent: io.userAgent,
          });
        },
      });
      // The call prints what it throws as `messageFor` prints it, and exits 2 on a
      // `ToolInputError` and 1 on any other error, and so does its dry run.
      if (verdict.kind === "refused") {
        return refuseDryRun(
          messageFor(verdict.refusal),
          verdict.refusal instanceof ToolInputError ? USAGE : REFUSED
        );
      }
      if (verdict.warning !== undefined) io.stderr(`${verdict.warning}\n`);
    }
    print(JSON.stringify(parsed.args, null, 2));
    return OK;
  }
  // The session this call acts as is the session a broker trade writes under, and the command
  // takes the token files (callDispatch).
  const resolved = await callDispatch(session, env, {
    cwd: io.cwd,
    command: commandName(parsed.tool),
  });
  // A call whose whole output is one JSON value (`printsJson`, or a command of `WHOLE_JSON_TOOLS`,
  // which always prints its answer as JSON) prints the CLI's own lines on standard error, so its
  // standard output is the value alone. `dispatch api`'s are held until its answer is known (`held`).
  const wholeJson = WHOLE_JSON_TOOLS.has(parsed.tool) || printsJson(parsed.args);
  const note = (line: string): void => {
    if (wholeJson) io.stderr(`${line}\n`);
    else if (parsed.tool === "dispatch_api") held.push(line);
    else print(line);
  };
  // A checkout's OpenCode-era file, which is not read, is said on every call that reads this
  // session's Dispatch.
  for (const line of resolved.warnings) note(line);
  if ("problem" in resolved) return refuse(resolved.problem, USAGE, parsed.tool);
  const { config } = resolved;
  const fetchImpl = dispatchFetch(config.credential);
  // The fields the executeDispatchTool calls below share,
  // named once so that a field added here reaches them. A function rather than a value, so the
  // session's title file is read as a call is built: inside that call's try, which makes a
  // file that cannot be read the call's refusal (and the record's ledger entry), and for the
  // record only after its session prune, which can remove the session's directory.
  const callFields = (): Pick<
    ExecuteDispatchToolInput,
    "cwd" | "host" | "sessionId" | "sessionTitle" | "config" | "env" | "fetchImpl" | "userAgent"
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
  });

  // A `dispatch result` record's dry run (`dryRunAsksDispatch`) prints the JSON, then the
  // result line the record would print, which Dispatch writes and records nothing
  // for. It needs what the record needs and is refused as the record is, so it runs here, after
  // the same configuration, and through the record's own command. Like every dry run that
  // passed, it leaves no entry in this session's ledger.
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

  // A result names an owner the session is not subscribed to, or the line that subscribes it,
  // only from the listener's record of the session's topics, read (Envoy's settings with it) once,
  // when a result first asks; with Envoy off, or no answer from it, a result says nothing about
  // subscriptions. A session the listener has no record of holds none, and with no host there is
  // no session's envoy.json to read Envoy from. The write has landed by the time a result asks, so
  // nothing here may throw: any failure is null, never a refusal.
  let topics: Promise<readonly string[] | null> | undefined;
  const readTopics = async (): Promise<readonly string[] | null> => {
    if (session.file === undefined) return null;
    try {
      const envoy = await sessionEnvoySettings(session.file, env, {
        cwd: io.cwd,
        nats: false,
        session: session.sessionId,
      });
      if (!envoy.enabled) return null;
      const listener = createEnvoyClient({
        baseUrl: envoy.url,
        fetch: io.fetchImpl ?? fetch,
        credential: envoy.credential,
        timeoutMs: SUBSCRIPTIONS_TIMEOUT_MS,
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

  // With no host no session's state is kept: no state root is pruned, and nothing is remembered.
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
  // The body of an answer written as bytes (`DispatchToolResult.body`), which no line joins.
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
        io.stderr(
          `dispatch: Dispatch ${stillRunningText(toldRunning)} this write under key ${key}, so this command waits up to ${most} for its outcome. Do not stop it: Dispatch finishes ${finishedWriteText(toldRunning)} either way, and a stopped command cannot tell whether it landed.\n`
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
    // A create the near-copy gate stopped exits 1, so a caller that reads the status is never
    // told an issue was filed. Its text is the same either way.
    code = result.refused === true ? REFUSED : OK;
  } catch (error) {
    // A 409 PARENT_STATUS_CONFLICT names each issue that holds the rule and what the refused
    // command's caller does next (`parentStatusConflictLines`), as a near copy's refusal names
    // each open issue.
    text = (parentStatusConflictLines(error, tool, args) ?? [messageFor(error)]).join("\n");
    // A write that landed without its answer succeeds here and says to read back what it made.
    // The executor turns a landing of only one step (a picture, a closing reason), or a blocker
    // write that needs its answer to confirm a link change, into a failure of its own. A call
    // that writes nothing whose answer Dispatch kept no copy of (`DispatchAnswerNotKeptError`)
    // made nothing, so it is no landing: it exits 1 below, its line saying to run it again.
    if (error instanceof DispatchWriteLandedError) {
      entry = { tool, details: { landed_without_answer: error.code } };
      code = OK;
    } else {
      entry = { tool, error: text };
      // An argument the executor refuses (a ref naming another owner, a picture that is not
      // there, an id that matches no ask) is the same usage error as one the parse refuses, and
      // exits 2 alike. `--dry-run` runs the call's own check (checkDispatchCall): the owner,
      // schema, cross-field and picture checks. Those exit 2 from the dry run and from its call,
      // so the two stay one answer. A refusal the executor makes during the call, such as an id
      // of the wrong shape or an ask id prefix matching no ask, only the call reaches.
      // Everything else here exits 1. That is Dispatch's own refusal or failure, a Dispatch the
      // command cannot reach, a trade at the secrets broker that fails, and a call that writes
      // nothing whose answer Dispatch kept no copy of. No argument of the command reaches the
      // client's refusal of a path value that names nothing (`DispatchEmptyPathError`): each flag
      // whose value goes into a URL path is a `path` field of IDENTIFIER_FIELDS
      // (`dispatch-command.ts`), which the parse refuses first, naming the flag.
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
  // An answer written as bytes takes standard output alone, as it came: nothing cuts it or moves
  // it to a file, and the CLI's own lines go to standard error. Its ledger line holds its details.
  if (body !== undefined) {
    writeBody(body, kept);
    return code;
  }
  // With no host the output is never cut (below), so nothing is written to a file.
  const writeFull = (full: string): string => {
    if (dir === undefined) return "not written, since a command with no host keeps no files";
    try {
      return writeLongOutput(dir, full);
    } catch (error) {
      return `not written, ${messageFor(error)}`;
    }
  };
  // A cut JSON object is no JSON object, so a call whose output is one is printed whole on every
  // host, and its kept lines go to standard error.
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
