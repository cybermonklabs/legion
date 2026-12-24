import {
  access,
  chmod,
  type FileHandle,
  lstat,
  mkdtemp,
  open,
  readFile,
  readlink,
  rm,
  stat,
} from "node:fs/promises";
import { homedir, tmpdir } from "node:os";
import * as path from "node:path";
import { z } from "zod";
import { hasErrnoCode, messageFor } from "./errors";
import { jsonErrorPosition } from "./json-position";
import { spawnWatched, type WatchedCommand } from "./process-group";
import { sendable } from "./secret-file";

export type EnvoyHarness = "omp" | "claude" | "codex" | "command";

export type EnvoyConfigEnvironment = {
  readonly HOME?: string | undefined;
  readonly XDG_CONFIG_HOME?: string | undefined;
  readonly ENVOY_CONFIG_FILE?: string | undefined;
  readonly OMP_PROFILE?: string | undefined;
  readonly PI_CODING_AGENT_DIR?: string | undefined;
  readonly CLAUDE_CONFIG_DIR?: string | undefined;
  readonly CLAUDE_CODE_CHILD_SESSION?: string | undefined;
  readonly DISPATCH_URL?: string | undefined;
} & Readonly<Record<string, string | undefined>>;

export const COMMAND_TIMEOUT_MS = 10_000;

const COMMAND_TIMEOUT_VARIABLE = "ENVOY_COMMAND_TIMEOUT_MS";

const LONGEST_TIMEOUT_MS = 2_147_483_647;

export function commandTimeoutMs(env: EnvoyConfigEnvironment): number {
  const text = env[COMMAND_TIMEOUT_VARIABLE] ?? "";
  const ms = /^[1-9]\d*$/.test(text) ? Number(text) : Number.NaN;
  return ms <= LONGEST_TIMEOUT_MS ? ms : COMMAND_TIMEOUT_MS;
}

export function nonEmpty(value: string | undefined): string | undefined {
  return value === undefined || value === "" ? undefined : value;
}

function absolute(name: string, value: string): string;
function absolute(name: string, value: string | undefined): string | undefined;
function absolute(name: string, value: string | undefined): string | undefined {
  if (value !== undefined && !path.isAbsolute(value)) {
    throw new Error(`${name} is ${value}, which is not an absolute path`);
  }
  return value;
}

function neutralConfig(env: EnvoyConfigEnvironment): { path: string } | { error: string } {
  const xdgConfigHome = nonEmpty(env.XDG_CONFIG_HOME);
  if (xdgConfigHome !== undefined && !path.isAbsolute(xdgConfigHome)) {
    return { error: `XDG_CONFIG_HOME is ${xdgConfigHome}, which is not an absolute path` };
  }
  const configHome = xdgConfigHome ?? path.join(nonEmpty(env.HOME) ?? homedir(), ".config");
  return { path: path.resolve(configHome, "legion", "envoy.json") };
}

const HARNESS_DIRECTORY_VARIABLE = {
  omp: "PI_CODING_AGENT_DIR",
  claude: "CLAUDE_CONFIG_DIR",
} as const;

type PluginHarness = keyof typeof HARNESS_DIRECTORY_VARIABLE;

const PLUGIN_HARNESSES = Object.keys(HARNESS_DIRECTORY_VARIABLE) as readonly PluginHarness[];

function namedDirectory(harness: PluginHarness, env: EnvoyConfigEnvironment): string | undefined {
  if (harness === "omp") {
    const profile = nonEmpty(env.OMP_PROFILE);
    if (profile === undefined || profile === "default") return undefined;
  }
  return nonEmpty(env[HARNESS_DIRECTORY_VARIABLE[harness]]);
}

function harnessDirectory(harness: EnvoyHarness, env: EnvoyConfigEnvironment): string | undefined {
  if (harness === "codex") return undefined;
  for (const plugin of harness === "command" ? PLUGIN_HARNESSES : [harness]) {
    if (harness === "command" && plugin === "claude" && env.CLAUDE_CODE_CHILD_SESSION !== "1") {
      continue;
    }
    const directory = namedDirectory(plugin, env);
    if (directory !== undefined) return absolute(HARNESS_DIRECTORY_VARIABLE[plugin], directory);
  }
  return undefined;
}

export function handedConfigPath(env: EnvoyConfigEnvironment): string | undefined {
  const handed = nonEmpty(env.ENVOY_CONFIG_FILE);
  return handed === undefined ? undefined : path.resolve(absolute("ENVOY_CONFIG_FILE", handed));
}

export function envoyConfigPath(harness: EnvoyHarness, env: EnvoyConfigEnvironment): string {
  const handedFirst = harness === "command" ? handedConfigPath(env) : undefined;
  if (handedFirst !== undefined) return handedFirst;
  const directory = harnessDirectory(harness, env);
  if (directory !== undefined) return path.resolve(directory, "envoy.json");
  const handed = handedConfigPath(env);
  if (handed !== undefined) return handed;
  const neutral = neutralConfig(env);
  if ("error" in neutral) throw new Error(neutral.error);
  return neutral.path;
}

const httpUrlSchema = z.url({ protocol: /^https?$/, error: "must be an http or https URL" });

const DispatchSectionSchema = z.strictObject({
  enabled: z.boolean().optional(),
  serverUrl: httpUrlSchema.optional(),
  token: z.string().optional(),
});

const EnvoySectionSchema = z.strictObject({
  enabled: z.boolean().optional(),
  url: httpUrlSchema.optional(),
  natsUrls: z.array(z.string().trim().min(1, "must not be empty")).optional(),
  token: z.string().optional(),
  natsSeed: z.string().optional(),
  natsAuth: z.string().optional(),
  inbound: z.string().optional(),
});

const EnvoyFileSchema = z.looseObject({
  $schema: z.string().optional(),
  dispatch: DispatchSectionSchema.optional(),
  envoy: EnvoySectionSchema.optional(),
});

const CheckoutFileSchema = z.looseObject({
  $schema: z.string().optional(),
  dispatch: DispatchSectionSchema.optional(),
});

const SessionSwitchSectionSchema = z.strictObject({ enabled: z.boolean().optional() });

export type SessionSwitchSetting = { readonly enabled: boolean; readonly error: string | null };

type EnvoyFile = z.infer<typeof EnvoyFileSchema>;

export type DispatchFileSettings = Readonly<z.infer<typeof DispatchSectionSchema>>;

export type EnvoyFileSettings = Readonly<z.infer<typeof EnvoySectionSchema>>;

export type CheckoutEnvoyConfig =
  | {
      readonly kind: "valid";
      readonly path: string;
      readonly dispatch: DispatchFileSettings;
      readonly envoyError: string | null;
      readonly askNudgeError: string | null;
    }
  | { readonly kind: "invalid"; readonly path: string; readonly error: string };

export interface MissingConfig {
  readonly link: string | null;
  readonly oldUserFileNotice?: string;
}

export type EnvoyConfig =
  | { readonly kind: "failed"; readonly path: string; readonly error: string }
  | {
      readonly kind: "read";
      readonly path: string;
      readonly dispatch: DispatchFileSettings;
      readonly envoy: EnvoyFileSettings;
      readonly checkout: CheckoutEnvoyConfig | null;
      readonly missing: MissingConfig | null;
      readonly warnings: readonly string[];
    };

export type ReadEnvoyConfig = Extract<EnvoyConfig, { readonly kind: "read" }>;

export type SectionOff =
  | { readonly enabled: false; readonly notice: string; readonly error: null }
  | { readonly enabled: false; readonly notice: null; readonly error: string };

export function offWithNotice(notice: string): SectionOff {
  return { enabled: false, notice, error: null };
}

export function offWithError(error: string): SectionOff {
  return { enabled: false, notice: null, error };
}

export function httpUrl(value: string): URL | undefined {
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return undefined;
  }
  return url.protocol === "http:" || url.protocol === "https:" ? url : undefined;
}

type ParsedFile<Settings> =
  | { readonly kind: "absent"; readonly link: string | null }
  | { readonly kind: "invalid"; readonly reason: string }
  | { readonly kind: "valid"; readonly settings: Settings };

function describeSchemaIssue(filePath: string, error: z.ZodError): string {
  const issue = error.issues[0];
  if (!issue) return `${filePath}: invalid envoy.json`;
  if (issue.code === "unrecognized_keys") {
    const section = issue.path.join(".");
    const keys = issue.keys.map((key) => `${section}.${key}`).join(", ");
    return `${filePath}: unrecognized ${section} key(s): ${keys}`;
  }
  return `${filePath}: ${issue.path.join(".")}: ${issue.message}`;
}

async function danglingLink(filePath: string): Promise<string | null> {
  try {
    return (await lstat(filePath)).isSymbolicLink() ? await readlink(filePath) : null;
  } catch {
    return null;
  }
}

async function exists(file: string): Promise<boolean> {
  try {
    await access(file);
    return true;
  } catch {
    return false;
  }
}

async function parseFile<Settings>(
  filePath: string,
  schema: z.ZodType<Settings>,
  checkout: boolean
): Promise<ParsedFile<Settings>> {
  let raw: string;
  try {
    raw = await readFile(filePath, "utf-8");
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT") || hasErrnoCode(error, "ENOTDIR")) {
      return { kind: "absent", link: checkout ? null : await danglingLink(filePath) };
    }
    return { kind: "invalid", reason: `${filePath}: could not be read (${messageFor(error)})` };
  }
  let parsedJson: unknown;
  try {
    parsedJson = JSON.parse(raw);
  } catch {
    const position = jsonErrorPosition(raw);
    return {
      kind: "invalid",
      reason: `${filePath}: invalid JSON${position === undefined ? "" : ` at ${position}`}`,
    };
  }
  if (typeof parsedJson === "object" && parsedJson !== null && "natsUrls" in parsedJson) {
    return {
      kind: "invalid",
      reason: checkout
        ? `${filePath}: the top-level natsUrls is not read, and a checkout's envoy.json holds only a dispatch section`
        : `${filePath}: the top-level natsUrls is not read; move it to envoy.natsUrls`,
    };
  }
  const parsed = schema.safeParse(parsedJson);
  if (!parsed.success) {
    return { kind: "invalid", reason: describeSchemaIssue(filePath, parsed.error) };
  }
  return { kind: "valid", settings: parsed.data };
}

type CommandOutcome =
  | { readonly value: string }
  | { readonly failure: string; readonly timedOut: boolean };

type KeptOutcome = CommandOutcome & { readonly at: number };

const FAILURE_KEPT_MS = 60_000;

const COMMAND_OUTCOMES: unique symbol = Symbol.for("legion.envoy-config.commands.v1");
const COMMAND_RUNS: unique symbol = Symbol.for("legion.envoy-config.command-runs.v1");
const processGlobal = globalThis as typeof globalThis & {
  [COMMAND_OUTCOMES]?: Map<string, KeptOutcome>;
  [COMMAND_RUNS]?: Map<string, Promise<KeptOutcome>>;
};
const commandOutcomes: Map<string, KeptOutcome> = processGlobal[COMMAND_OUTCOMES] ?? new Map();
processGlobal[COMMAND_OUTCOMES] = commandOutcomes;
const commandRuns: Map<string, Promise<KeptOutcome>> = processGlobal[COMMAND_RUNS] ?? new Map();
processGlobal[COMMAND_RUNS] = commandRuns;

async function unnamedFile(): Promise<FileHandle> {
  const directory = await mkdtemp(path.join(tmpdir(), "envoy-command-"));
  try {
    await chmod(directory, 0o700);
    return await open(path.join(directory, "stdout"), "wx+", 0o600);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

async function readOutput(file: FileHandle): Promise<string> {
  const output = Buffer.alloc((await file.stat()).size);
  let read = 0;
  while (read < output.length) {
    const { bytesRead } = await file.read(output, read, output.length - read, read);
    if (bytesRead === 0) break;
    read += bytesRead;
  }
  return output.toString("utf-8", 0, read);
}

/** Runs `command` with its stdout to `file`, which it closes before it answers. */
async function runCommand(
  command: string,
  env: EnvoyConfigEnvironment,
  cwd: string,
  file: FileHandle
): Promise<CommandOutcome> {
  const timeoutMs = commandTimeoutMs(env);
  const childEnv: Record<string, string> = {};
  for (const [name, variable] of Object.entries(env)) {
    if (variable !== undefined) childEnv[name] = variable;
  }
  try {
    let watched: WatchedCommand<number, "ignore">;
    try {
      watched = spawnWatched(["/bin/sh", "-c", command], {
        cwd,
        env: childEnv,
        stdout: file.fd,
        stderr: "ignore",
      });
    } catch (error) {
      return { failure: `could not start: ${messageFor(error)}`, timedOut: false };
    }
    const { child, endGroup } = watched;
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      endGroup();
    }, timeoutMs);
    try {
      await child.exited;
    } finally {
      clearTimeout(timer);
    }
    endGroup();
    if (timedOut) {
      return {
        failure: `did not finish within ${timeoutMs / 1000} s, and does not run again in this process`,
        timedOut: true,
      };
    }
    if (child.exitCode !== 0) {
      return {
        failure: `exited with ${child.signalCode ?? `status ${child.exitCode}`}`,
        timedOut: false,
      };
    }
    const value = (await readOutput(file)).trim();
    if (value.length === 0) return { failure: "printed nothing", timedOut: false };
    if (!sendable(value)) {
      return {
        failure: "printed more than one line, or whitespace inside its value",
        timedOut: false,
      };
    }
    return { value };
  } finally {
    await file.close();
  }
}

/**
 * The outcome of the run of `command` under `key` that a read awaits: one running or freshly
 * retained after asynchronous setup, or one it starts. A function given as `commands` is asked
 * only when a command would start, so a caller on a deadline answers with the time setup left;
 * undefined where it answers `kept` with no retained outcome.
 */
async function commandRun(
  key: string,
  command: string,
  env: EnvoyConfigEnvironment,
  cwd: string,
  commands: "run" | (() => CommandMode)
): Promise<KeptOutcome | undefined> {
  const running = commandRuns.get(key);
  if (running !== undefined) return running;
  const file = await unnamedFile();
  const completed = commandOutcomes.get(key);
  if (
    completed !== undefined &&
    ("value" in completed || completed.timedOut || Date.now() - completed.at < FAILURE_KEPT_MS)
  ) {
    await file.close();
    return completed;
  }
  const started = commandRuns.get(key);
  if (started !== undefined || (commands !== "run" && commands() === "kept")) {
    await file.close();
    return started ?? completed;
  }
  // No await separates this lookup and registration, so one run serves concurrent readers.
  const run = runCommand(command, env, cwd, file)
    .then((ran) => {
      const kept = { ...ran, at: Date.now() };
      commandOutcomes.set(key, kept);
      return kept;
    })
    .finally(() => commandRuns.delete(key));
  commandRuns.set(key, run);
  return run;
}

export type CommandMode = "run" | "kept";

export async function fileValue(
  value: string,
  field: string,
  filePath: string,
  env: EnvoyConfigEnvironment,
  commands: CommandMode | (() => CommandMode) = "run"
): Promise<string> {
  if (!value.startsWith("!")) {
    if (!sendable(value)) {
      throw new Error(`${filePath}: ${field} holds whitespace or a control character`);
    }
    return value;
  }
  const command = value.slice(1);
  const cwd = path.dirname(path.resolve(filePath));
  const key = JSON.stringify([command, filePath, cwd]);
  let outcome = commandOutcomes.get(key);
  if (
    outcome === undefined ||
    ("failure" in outcome && !outcome.timedOut && Date.now() - outcome.at >= FAILURE_KEPT_MS)
  ) {
    let ran: KeptOutcome | undefined;
    if (commands !== "kept") ran = await commandRun(key, command, env, cwd, commands);
    if (ran !== undefined) outcome = ran;
    else if (outcome === undefined) {
      throw new Error(
        `${filePath}: ${field}'s command has not run in this process yet, and this read does not run it`
      );
    }
  }
  if ("failure" in outcome) throw new Error(`${filePath}: ${field}'s command ${outcome.failure}`);
  return outcome.value;
}

export type DeviceOf = (directory: string) => Promise<number | undefined>;

async function statDevice(directory: string): Promise<number | undefined> {
  try {
    return (await stat(directory)).dev;
  } catch {
    return undefined;
  }
}

async function moveNotice(
  oldFile: string,
  newFile: string,
  move: string,
  deviceOf: DeviceOf
): Promise<string> {
  const oldDevice = await deviceOf(path.dirname(oldFile));
  let ancestor = path.dirname(newFile);
  let newDevice = await deviceOf(ancestor);
  while (newDevice === undefined && path.dirname(ancestor) !== ancestor) {
    ancestor = path.dirname(ancestor);
    newDevice = await deviceOf(ancestor);
  }
  if (oldDevice !== undefined && newDevice !== undefined && oldDevice !== newDevice) {
    return `${oldFile} is not read, and is on another filesystem than ${newFile} (a mount): create ${newFile}, and move ${oldFile} on the machine that owns it`;
  }
  return `${oldFile} is not read: ${move}`;
}

async function oldUserFileNotice(
  filePath: string,
  env: EnvoyConfigEnvironment,
  deviceOf: DeviceOf
): Promise<string | undefined> {
  const home = nonEmpty(env.HOME) ?? homedir();
  const old = path.join(home, ".config", "opencode", "envoy.json");
  if (!(await exists(old))) return undefined;

  const selected = path.resolve(filePath);
  const userFile = path.resolve(home, ".config", "legion", "envoy.json");
  if (selected === userFile) {
    return await moveNotice(
      old,
      userFile,
      "mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/",
      deviceOf
    );
  }

  const profileFile = PLUGIN_HARNESSES.map((harness) => namedDirectory(harness, env)).some(
    (directory) =>
      directory !== undefined &&
      path.isAbsolute(directory) &&
      selected === path.resolve(directory, "envoy.json")
  );
  if (profileFile) {
    return `${old} is not read for this profile; copy or link it to ${filePath}, or write that file`;
  }

  const configHome = nonEmpty(env.XDG_CONFIG_HOME);
  const neutral = neutralConfig(env);
  if (
    configHome !== undefined &&
    path.isAbsolute(configHome) &&
    "path" in neutral &&
    selected === neutral.path
  ) {
    return `${old} is not read under XDG_CONFIG_HOME=${configHome}`;
  }
  return undefined;
}

export function missingConfigNotice(filePath: string, missing: MissingConfig, off: string): string {
  const link = missing.link === null ? "" : ` (a link to ${missing.link}, which does not exist)`;
  const old = missing.oldUserFileNotice === undefined ? "" : `; ${missing.oldUserFileNotice}`;
  return `no envoy.json at ${filePath}${link}: ${off}${old}`;
}

export async function readEnvoyConfig(
  filePath: string,
  env: EnvoyConfigEnvironment,
  options: { readonly cwd: string; readonly deviceOf?: DeviceOf | undefined }
): Promise<EnvoyConfig> {
  const deviceOf = options.deviceOf ?? statDevice;
  const resolvedChosen = path.resolve(filePath);
  const checkoutPath = path.resolve(options.cwd, ".envoy", "envoy.json");
  const oldCheckout = path.resolve(options.cwd, ".opencode", "envoy.json");
  const [chosen, checkoutFile, oldCheckoutThere] = await Promise.all([
    parseFile(filePath, EnvoyFileSchema, false),
    checkoutPath === resolvedChosen
      ? Promise.resolve({ kind: "absent" as const, link: null })
      : parseFile(checkoutPath, CheckoutFileSchema, true),
    oldCheckout === resolvedChosen ? Promise.resolve(false) : exists(oldCheckout),
  ]);
  if (chosen.kind === "invalid") return { kind: "failed", path: filePath, error: chosen.reason };
  const own: EnvoyFile = chosen.kind === "valid" ? chosen.settings : {};
  let checkout: CheckoutEnvoyConfig | null = null;
  if (checkoutFile.kind === "invalid") {
    checkout = { kind: "invalid", path: checkoutPath, error: checkoutFile.reason };
  } else if (checkoutFile.kind === "valid") {
    checkout = {
      kind: "valid",
      path: checkoutPath,
      dispatch: checkoutFile.settings.dispatch ?? {},
      envoyError: Object.hasOwn(checkoutFile.settings, "envoy")
        ? `${checkoutPath}: envoy is not read from a checkout's envoy.json; put it in ${filePath}`
        : null,
      askNudgeError: Object.hasOwn(checkoutFile.settings, "askNudge")
        ? `askNudge in ${checkoutPath} is not read; set it in ${filePath}`
        : null,
    };
  }
  const checkoutMissing =
    checkoutPath === resolvedChosen
      ? chosen.kind === "absent"
      : checkoutFile.kind === "absent" ||
        (checkoutFile.kind === "invalid" && !(await exists(checkoutPath)));
  const warnings =
    oldCheckout !== resolvedChosen && checkoutMissing && oldCheckoutThere
      ? [
          await moveNotice(
            oldCheckout,
            checkoutPath,
            `mkdir -p ${path.dirname(checkoutPath)} && mv ${oldCheckout} ${checkoutPath}`,
            deviceOf
          ),
        ]
      : [];
  const unreadOldUserFile =
    chosen.kind === "absent" ? await oldUserFileNotice(filePath, env, deviceOf) : undefined;
  return {
    kind: "read",
    path: filePath,
    dispatch: own.dispatch ?? {},
    envoy: own.envoy ?? {},
    checkout,
    missing:
      chosen.kind === "absent"
        ? {
            link: chosen.link,
            ...(unreadOldUserFile === undefined ? {} : { oldUserFileNotice: unreadOldUserFile }),
          }
        : null,
    warnings,
  };
}

export async function askNudgeSetting(filePath: string): Promise<SessionSwitchSetting> {
  const unread = (error: string): SessionSwitchSetting => ({ enabled: true, error });
  let raw: string;
  try {
    raw = await readFile(filePath, "utf-8");
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT") || hasErrnoCode(error, "ENOTDIR")) {
      return { enabled: true, error: null };
    }
    return unread(
      `${filePath}: could not be read (${messageFor(error)}); askNudge.enabled is not read`
    );
  }
  let parsedJson: unknown;
  try {
    parsedJson = JSON.parse(raw);
  } catch {
    const position = jsonErrorPosition(raw);
    const at = position === undefined ? "" : ` at ${position}`;
    return unread(`${filePath}: invalid JSON${at}; askNudge.enabled is not read`);
  }
  if (typeof parsedJson !== "object" || parsedJson === null || !("askNudge" in parsedJson)) {
    return { enabled: true, error: null };
  }
  const parsed = z.object({ askNudge: SessionSwitchSectionSchema }).safeParse(parsedJson);
  if (!parsed.success) {
    const unknownKey = parsed.error.issues[0]?.code === "unrecognized_keys";
    return unread(
      unknownKey
        ? `${describeSchemaIssue(filePath, parsed.error)}; the one askNudge key is askNudge.enabled, true or false`
        : `${filePath}: askNudge.enabled must be true or false`
    );
  }
  return { enabled: parsed.data.askNudge.enabled ?? true, error: null };
}
