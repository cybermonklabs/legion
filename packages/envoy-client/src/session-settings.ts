import { isAbsolute, join } from "node:path";
import type { BrokerSessionName } from "./broker-credential";
import { bindCodexCredential, type CodexRoleEnvironment, codexRoleBroker } from "./codex-pane";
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

type WorkerEnvironment = Readonly<Record<string, string | undefined>> & CodexRoleEnvironment & {
  readonly LEGION_CODEX_QUEUE_REMOTE?: string | undefined;
};

// A plugin starts before the bridge receives thread/start. At that point it
// can record the rollout, but it cannot register the thread or use tools.
export function codexWorkerLaunch(env: WorkerEnvironment): boolean {
  const generation = Number(env.LEGION_GENERATION);
  return (
    Number.isSafeInteger(generation) && generation > 0 &&
    env.CODEX_HOME !== undefined && isAbsolute(env.CODEX_HOME) &&
    env.LEGION_CODEX_THREAD_FILE === join(env.CODEX_HOME, `thread-${generation}.json`) &&
    env.LEGION_CODEX_QUEUE_REMOTE?.startsWith("unix:///") === true
  );
}

export async function codexWorkerAdmitted(
  env: WorkerEnvironment,
  thread: string | undefined
): Promise<boolean> {
  if (!thread || !codexWorkerLaunch(env)) return false;
  const broker = await codexRoleBroker(env, thread);
  return !("error" in broker) && broker.thread === thread;
}

export type SessionConfigFile =
  | { readonly path: string; readonly error: null }
  | { readonly path: null; readonly error: string };

export function sessionConfigFile(harness: EnvoyHarness, env: EnvoyEnvironment): SessionConfigFile {
  try {
    return { path: envoyConfigPath(harness, env), error: null };
  } catch (error) {
    return { path: null, error: messageFor(error) };
  }
}

export function handedConfigFile(env: EnvoyEnvironment): SessionConfigFile | null {
  try {
    const handed = handedConfigPath(env);
    return handed === undefined ? null : { path: handed, error: null };
  } catch (error) {
    return { path: null, error: messageFor(error) };
  }
}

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
  if (checkout?.kind === "valid" && checkout.askNudgeError !== null) {
    parts.push(checkout.askNudgeError);
  }
  if (checkout?.kind === "invalid" && (dispatch.enabled || dispatch.error !== checkout.error)) {
    parts.push(`${checkout.error}; not read while DISPATCH_URL is set`);
  }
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

export type SessionNameOption = { readonly session?: BrokerSessionName | undefined };

function bindCodexDispatch(
  dispatch: DispatchConfigResolution,
  thread: string | undefined
): DispatchConfigResolution {
  return dispatch.enabled && thread !== undefined
    ? { ...dispatch, credential: bindCodexCredential(dispatch.credential, thread) }
    : dispatch;
}

export async function sessionSettings(
  file: SessionConfigFile,
  env: EnvoyEnvironment & CodexRoleEnvironment,
  options: {
    readonly cwd: string;
    readonly nats?: boolean | undefined;
    readonly codexPaneWait?: AbortSignal | undefined;
  } & SessionNameOption
): Promise<SessionSettings> {
  if (file.path === null) {
    const off = offWithError(file.error);
    return { dispatch: off, envoy: off, notice: `${file.error}: Dispatch and Envoy are off` };
  }
  const broker = await codexRoleBroker(env, options.session, options.codexPaneWait);
  if ("error" in broker) {
    const off = offWithError(broker.error);
    return { dispatch: off, envoy: off, notice: broker.error };
  }
  env = { ...env, ...broker.env };
  const config = await readEnvoyConfig(file.path, env, options);
  const [resolvedDispatch, envoy] = await Promise.all([
    dispatchSettings(env, config, { session: broker.thread ?? options.session }),
    envoySettings(env, config, {
      nats: options.nats,
      session: options.session,
      codexThread: broker.thread,
    }),
  ]);
  const dispatch = bindCodexDispatch(resolvedDispatch, broker.thread);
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

export async function sessionDispatchSettings(
  file: SessionConfigFile,
  env: DispatchEnvironment & CodexRoleEnvironment,
  options: {
    readonly cwd: string;
    readonly commands?: CommandMode | (() => CommandMode) | undefined;
    readonly tokenFiles?: boolean | undefined;
  } & SessionNameOption
): Promise<SessionDispatch> {
  if (file.path === null)
    return { dispatch: offWithError(file.error), warnings: [], missing: null };
  const broker = await codexRoleBroker(env, options.session);
  if ("error" in broker)
    return { dispatch: offWithError(broker.error), warnings: [], missing: null };
  env = { ...env, ...broker.env };
  const config = await readEnvoyConfig(file.path, env, options);
  const dispatch = await dispatchSettings(env, config, {
    commands: options.commands,
    session: broker.thread ?? options.session,
    tokenFiles: options.tokenFiles,
  });
  return {
    dispatch: bindCodexDispatch(dispatch, broker.thread),
    warnings: config.kind === "read" ? config.warnings : [],
    missing: config.kind === "read" ? config.missing : null,
  };
}

export async function sessionDispatchUrl(
  file: SessionConfigFile,
  env: DispatchEnvironment & CodexRoleEnvironment,
  options: { readonly cwd: string } & SessionNameOption
): Promise<string | undefined> {
  if (file.path === null) return undefined;
  const broker = await codexRoleBroker(env, options.session);
  if ("error" in broker) return undefined;
  env = { ...env, ...broker.env };
  return dispatchUrl(env, await readEnvoyConfig(file.path, env, options));
}

export async function sessionEnvoySettings(
  file: SessionConfigFile,
  env: EnvoyEnvironment & CodexRoleEnvironment,
  options: { readonly cwd: string; readonly nats?: boolean | undefined } & SessionNameOption
): Promise<EnvoySettings> {
  if (file.path === null) return offWithError(file.error);
  const broker = await codexRoleBroker(env, options.session);
  if ("error" in broker) return offWithError(broker.error);
  env = { ...env, ...broker.env };
  return envoySettings(env, await readEnvoyConfig(file.path, env, options), {
    nats: options.nats,
    session: options.session,
    codexThread: broker.thread,
  });
}
