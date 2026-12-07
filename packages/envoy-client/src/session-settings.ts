import type { BrokerSessionName } from "./broker-credential";
import {
  type DispatchConfigResolution,
  type DispatchEnvironment,
  dispatchSettings,
  dispatchUrl,
  lostDispatchUrlNotice,
} from "./dispatch-config";
import {
  type CommandMode,
  type EnvoyConfig,
  type EnvoyHarness,
  envoyConfigPath,
  handedConfigPath,
  type MissingConfig,
  missingConfigNotice,
  offWithError,
  readEnvoyConfig,
} from "./envoy-config";
import { type EnvoyEnvironment, type EnvoySettings, envoySettings } from "./envoy-settings";
import { messageFor } from "./errors";

/** The envoy.json a session reads (`envoyConfigPath`), or why its location cannot be worked out (a
 * relative `XDG_CONFIG_HOME`, `ENVOY_CONFIG_FILE` or harness directory). */
export type SessionConfigFile =
  | { readonly path: string; readonly error: null }
  | { readonly path: null; readonly error: string };

/** The file `harness`'s rule chooses, with the rule's refusal as `error` rather than a throw, so a
 * plugin that cannot work out its file still loads with both sections off. */
export function sessionConfigFile(harness: EnvoyHarness, env: EnvoyEnvironment): SessionConfigFile {
  try {
    return { path: envoyConfigPath(harness, env), error: null };
  } catch (error) {
    return { path: null, error: messageFor(error) };
  }
}

/** The file `ENVOY_CONFIG_FILE` names, the one a plugin hands its session's commands, with a
 * relative path as `error`; null when the variable is unset or empty. */
export function handedConfigFile(env: EnvoyEnvironment): SessionConfigFile | null {
  try {
    const handed = handedConfigPath(env);
    return handed === undefined ? null : { path: handed, error: null };
  } catch (error) {
    return { path: null, error: messageFor(error) };
  }
}

/** Dispatch and Envoy as a session starts with them, and what the session says about it once. */
export interface SessionSettings {
  readonly dispatch: DispatchConfigResolution;
  readonly envoy: EnvoySettings;
  readonly notice: string | null;
}

function startNotice(
  config: EnvoyConfig,
  dispatch: DispatchConfigResolution,
  envoy: EnvoySettings,
  nats: boolean,
  lost: string | undefined
): string | null {
  if (config.kind === "failed") return `${config.error}: Dispatch and Envoy are off`;
  const { missing, checkout } = config;
  const lostNotice = !dispatch.enabled && dispatch.notice === lost ? (lost ?? null) : null;
  const dispatchQuiet = !dispatch.enabled && dispatch.error === null;
  const envoyQuiet = !envoy.enabled && envoy.error === null;
  const parts: string[] = [];
  if (missing !== null && dispatchQuiet && envoyQuiet && lostNotice === null) {
    parts.push(missingConfigNotice(config.path, missing, "Dispatch and Envoy are off"));
  } else {
    if (!dispatch.enabled && dispatch.error !== null)
      parts.push(`Dispatch is off: ${dispatch.error}`);
    else if (lostNotice !== null) parts.push(lostNotice);
    else if (dispatchQuiet && missing !== null) {
      parts.push(missingConfigNotice(config.path, missing, "Dispatch is off"));
    }
    if (!envoy.enabled && envoy.error !== null) parts.push(`Envoy is off: ${envoy.error}`);
    else if (envoyQuiet && missing !== null) {
      const said = lostNotice === null ? missing : { link: null };
      parts.push(missingConfigNotice(config.path, said, "Envoy is off"));
    }
  }
  if (checkout?.kind === "valid" && checkout.envoyError !== null) parts.push(checkout.envoyError);
  if (checkout?.kind === "valid" && checkout.askgateError !== null) {
    parts.push(checkout.askgateError);
  }
  if (checkout?.kind === "valid" && checkout.askNudgeError !== null) {
    parts.push(checkout.askNudgeError);
  }
  if (checkout?.kind === "invalid" && (dispatch.enabled || dispatch.error !== checkout.error)) {
    parts.push(`${checkout.error}; not read while DISPATCH_URL is set`);
  }
  // Once, at the start: why every link this session's Dispatch commands print is a reference.
  if (dispatch.enabled && dispatch.linkNotice !== undefined) parts.push(dispatch.linkNotice);
  parts.push(...config.warnings);
  if (envoy.enabled && nats && "off" in envoy.inbound) {
    parts.push(
      `Envoy's inbound messages are off: ${envoy.inbound.off}; the Envoy tools still work`
    );
  }
  if (envoy.enabled && nats && "relaySetting" in envoy.inbound) {
    parts.push(
      `Envoy's inbound messages come through the listener's relay socket (${envoy.inbound.relaySetting} is listener), which carries no live view: the Agents page shows nothing of this session's turns`
    );
  }
  if (envoy.enabled && envoy.passDeadlineRaisedFrom !== undefined) {
    parts.push(
      `Envoy's pass deadline is ${envoy.passDeadlineMs} ms, not the ${envoy.passDeadlineRaisedFrom} ms ENVOY_PASS_DEADLINE_MS names: a deadline inside one ${envoy.heartbeatMs} ms heartbeat interval would abandon every pass before the next tick, so the registration refresh the heartbeat posts for a stalled pass would never run`
    );
  }
  return parts.length === 0 ? null : parts.join("; ");
}

/** The session a caller acts as, where it has one: the name a broker trade writes under, and
 * nothing else. A plugin passes its own session id — a function where that id changes over the
 * process's life, as Claude Code's does on `/clear` — so the token this session presents names
 * this session (`BrokerSessionName`, src/broker-credential.ts). A command that acts as no
 * session passes nothing, and a trade names whatever `AGENT_SECRETS_SESSION` does. */
export type SessionNameOption = { readonly session?: BrokerSessionName | undefined };

/** Both sections from `file` (`dispatchSettings`, `envoySettings`), each resolved on its own and
 * both at once, so a session whose sections each run a `!` command waits for the slower one rather
 * than for both in turn; and the session's start notice. A file whose location could not be worked
 * out turns both off with that error. `nats: false` is for a session that opens no NATS
 * connection (`envoySettings`), whose notice says nothing of inbound messages. */
export async function sessionSettings(
  file: SessionConfigFile,
  env: EnvoyEnvironment,
  options: { readonly cwd: string; readonly nats?: boolean | undefined } & SessionNameOption
): Promise<SessionSettings> {
  if (file.path === null) {
    const off = offWithError(file.error);
    return { dispatch: off, envoy: off, notice: `${file.error}: Dispatch and Envoy are off` };
  }
  const config = await readEnvoyConfig(file.path, env, options);
  const [dispatch, envoy] = await Promise.all([
    dispatchSettings(env, config, { session: options.session }),
    envoySettings(env, config, { nats: options.nats, session: options.session }),
  ]);
  return {
    dispatch,
    envoy,
    notice: startNotice(
      config,
      dispatch,
      envoy,
      options.nats !== false,
      config.kind === "read" ? lostDispatchUrlNotice(env, config) : undefined
    ),
  };
}

export interface SessionDispatch {
  readonly dispatch: DispatchConfigResolution;
  readonly warnings: readonly string[];
  readonly missing: MissingConfig | null;
}

/** Dispatch from `file`, read now: for a command, which resolves it once, and for a plugin that
 * resolves it on every use rather than once at its start. A file whose location could not be
 * worked out turns Dispatch off with that error. `activeDispatchSettings` turns its `dispatch` into
 * the configuration a caller uses, or null, or a throw. `commands: "kept"` never runs a `!` token
 * command: it takes the outcome one of the session's other Dispatch calls already kept in this
 * process, and with none Dispatch reads as off with an error saying so (`dispatchSettings`), for a
 * caller on a deadline such as the per-request feed of people's answers. `tokenFiles` is the
 * `dispatch` command's alone: it takes `DISPATCH_BROKER_TOKEN_FILE` and
 * `DISPATCH_BROKER_DPOP_KEY_FILE`, which turn Dispatch off for every other caller. */
export async function sessionDispatchSettings(
  file: SessionConfigFile,
  env: DispatchEnvironment,
  options: {
    readonly cwd: string;
    readonly commands?: CommandMode | undefined;
    readonly tokenFiles?: boolean | undefined;
  } & SessionNameOption
): Promise<SessionDispatch> {
  if (file.path === null)
    return { dispatch: offWithError(file.error), warnings: [], missing: null };
  const config = await readEnvoyConfig(file.path, env, options);
  return {
    dispatch: await dispatchSettings(env, config, {
      commands: options.commands,
      session: options.session,
      tokenFiles: options.tokenFiles,
    }),
    warnings: config.kind === "read" ? config.warnings : [],
    missing: config.kind === "read" ? config.missing : null,
  };
}

/** The Dispatch URL `file` and the environment configure now (`dispatchUrl`), read without its
 * token's value, so no `!` command runs; undefined when Dispatch is off before its token is read or
 * the file's location could not be worked out. What a caller on a deadline names to
 * `readSessionAnswers` while `sessionDispatchSettings(…, { commands: "kept" })` is off with an
 * error, so only a list read from that URL stands in. */
export async function sessionDispatchUrl(
  file: SessionConfigFile,
  env: DispatchEnvironment,
  options: { readonly cwd: string }
): Promise<string | undefined> {
  if (file.path === null) return undefined;
  return dispatchUrl(env, await readEnvoyConfig(file.path, env, options));
}

export async function sessionEnvoySettings(
  file: SessionConfigFile,
  env: EnvoyEnvironment,
  options: { readonly cwd: string; readonly nats?: boolean | undefined } & SessionNameOption
): Promise<EnvoySettings> {
  if (file.path === null) return offWithError(file.error);
  return envoySettings(env, await readEnvoyConfig(file.path, env, options), {
    nats: options.nats,
    session: options.session,
  });
}
