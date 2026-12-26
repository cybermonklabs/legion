import type { BrokerSessionName } from "./broker-credential";
import { type CodexPaneEnvironment, codexPaneBroker } from "./codex-pane";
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

export async function sessionSettings(
  file: SessionConfigFile,
  env: EnvoyEnvironment & CodexPaneEnvironment,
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
  const pane = await codexPaneBroker(env, options.session, options.codexPaneWait);
  if ("error" in pane) {
    const off = offWithError(pane.error);
    return { dispatch: off, envoy: off, notice: pane.error };
  }
  env = { ...env, ...pane.env };
  const config = await readEnvoyConfig(file.path, env, options);
  const [dispatch, envoy] = await Promise.all([
    dispatchSettings(env, config, { session: options.session }),
    envoySettings(env, config, {
      nats: options.nats,
      session: options.session,
      brokerOnly: pane.required,
    }),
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

export async function sessionDispatchSettings(
  file: SessionConfigFile,
  env: DispatchEnvironment & CodexPaneEnvironment,
  options: {
    readonly cwd: string;
    readonly commands?: CommandMode | (() => CommandMode) | undefined;
    readonly tokenFiles?: boolean | undefined;
  } & SessionNameOption
): Promise<SessionDispatch> {
  if (file.path === null)
    return { dispatch: offWithError(file.error), warnings: [], missing: null };
  const pane = await codexPaneBroker(env, options.session);
  if ("error" in pane) return { dispatch: offWithError(pane.error), warnings: [], missing: null };
  env = { ...env, ...pane.env };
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

export async function sessionDispatchUrl(
  file: SessionConfigFile,
  env: DispatchEnvironment & CodexPaneEnvironment,
  options: { readonly cwd: string } & SessionNameOption
): Promise<string | undefined> {
  if (file.path === null) return undefined;
  const pane = await codexPaneBroker(env, options.session);
  if ("error" in pane) return undefined;
  env = { ...env, ...pane.env };
  return dispatchUrl(env, await readEnvoyConfig(file.path, env, options));
}

export async function sessionEnvoySettings(
  file: SessionConfigFile,
  env: EnvoyEnvironment & CodexPaneEnvironment,
  options: { readonly cwd: string; readonly nats?: boolean | undefined } & SessionNameOption
): Promise<EnvoySettings> {
  if (file.path === null) return offWithError(file.error);
  const pane = await codexPaneBroker(env, options.session);
  if ("error" in pane) return offWithError(pane.error);
  env = { ...env, ...pane.env };
  return envoySettings(env, await readEnvoyConfig(file.path, env, options), {
    nats: options.nats,
    session: options.session,
    brokerOnly: pane.required,
  });
}
