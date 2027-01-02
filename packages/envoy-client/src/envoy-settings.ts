import { type PathTrade, usesTokenFile } from "@legion/cipher-client/environment";
import { SESSION_HEARTBEAT_MS } from "@legion/contracts";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { bearerCredential, bearerSource, fileBearer, type RequestCredential } from "./bearer";
import {
  type BrokerSessionName,
  brokerCredential,
  brokerRouteConfigured,
} from "./broker-credential";
import { bindCodexCredential } from "./codex-pane";
import {
  type EnvoyConfig,
  type EnvoyConfigEnvironment,
  type EnvoyFileSettings,
  fileValue,
  httpUrl,
  missingConfigNotice,
  nonEmpty,
  offWithError,
  offWithNotice,
  type SectionOff,
} from "./envoy-config";
import { messageFor } from "./errors";
import type { NatsServers } from "./nats-connection";
import {
  NATS_AUTH_VAR,
  type NatsCredential,
  type NatsTokenFunctions,
  NoSessionNamedError,
  sessionNatsCredential,
  sharedTokenFunctions,
} from "./nats-credential";
import { readSecretFile } from "./secret-file";

export const DEFAULT_ENVOY_URL = "http://127.0.0.1:9020";
export const DEFAULT_HEARTBEAT_MS = SESSION_HEARTBEAT_MS;
export const MIN_PASS_DEADLINE_MS = 30_000;
export const DEFAULT_TMUX_PLACE_CACHE_MS = 30_000;
const MIN_INTERVAL_MS = 25;
const MAX_INTERVAL_MS = 2_147_483_647;

export const REGISTRATION_SETTLE_MS = 5_000;

export const SHUTDOWN_SETTLE_MS = 250;

export const HEARTBEAT_RETRY_MIN_MS = 20_000;
export const HEARTBEAT_RETRY_MAX_MS = 40_000;

export function heartbeatRetryDelayMs(draw: () => number = Math.random): number {
  return Math.round(
    HEARTBEAT_RETRY_MIN_MS + draw() * (HEARTBEAT_RETRY_MAX_MS - HEARTBEAT_RETRY_MIN_MS)
  );
}

export const UNREACHED_RETRY_FIRST_MS = 1_000;
export const UNREACHED_RETRY_MAX_MS = 15_000;

export function unreachedRetryDelayMs(retries: number, draw: () => number = Math.random): number {
  const highestMs = Math.min(UNREACHED_RETRY_MAX_MS, UNREACHED_RETRY_FIRST_MS * 2 ** retries);
  return Math.round(highestMs / 2 + (draw() * highestMs) / 2);
}

function namedInterval(raw: string | undefined): number | undefined {
  const parsed = Number(raw);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : undefined;
}

function resolvedInterval(raw: string | undefined, fallback: number): number {
  const named = namedInterval(raw);
  return named === undefined
    ? fallback
    : Math.min(Math.max(named, MIN_INTERVAL_MS), MAX_INTERVAL_MS);
}

export type EnvoyEnvironment = EnvoyConfigEnvironment & {
  readonly ENVOY_URL?: string | undefined;
  readonly ENVOY_NATS_URL?: string | undefined;
  readonly ENVOY_NATIVE_NATS_URL?: string | undefined;
  readonly ENVOY_TOKEN?: string | undefined;
  readonly ENVOY_TOKEN_FILE?: string | undefined;
  readonly NATS_NKEY_SEED?: string | undefined;
  readonly NATS_NKEY_SEED_FILE?: string | undefined;
  readonly NATS_AUTH?: string | undefined;
  readonly ENVOY_HEARTBEAT_MS?: string | undefined;
  readonly ENVOY_PASS_DEADLINE_MS?: string | undefined;
  readonly ENVOY_TMUX_PLACE_CACHE_MS?: string | undefined;
  readonly ENVOY_INBOUND?: string | undefined;
};

export const ENVOY_INBOUND_VAR = "ENVOY_INBOUND";

export interface NatsSeed {
  readonly value: string;
  readonly source: string;
}

export async function natsSeedFromEnvironment(
  env: EnvoyEnvironment
): Promise<NatsSeed | undefined> {
  const { NATS_NKEY_SEED_FILE: file, NATS_NKEY_SEED: plain } = env;
  if (file !== undefined) {
    if (file === "") throw new Error("NATS_NKEY_SEED_FILE is set but empty");
    return {
      value: await readSecretFile("NATS_NKEY_SEED_FILE", file),
      source: "the file NATS_NKEY_SEED_FILE names",
    };
  }
  if (plain === undefined) return undefined;
  const value = plain.trim();
  if (value.length === 0) throw new Error("NATS_NKEY_SEED is set but empty");
  return { value, source: "NATS_NKEY_SEED" };
}

const NO_NATS_SERVER = "Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)";
const NO_NATS_CONNECTION = "this session opens no NATS connection";

interface NatsInbound {
  readonly natsUrls: readonly string[];
  readonly natsServersSetting: string;
  readonly natsCredential: NatsCredential;
  readonly nativeServers?: NatsServers | undefined;
  readonly nativeServersLeftOut?: string | undefined;
}

interface InboundFault {
  readonly off: string;
  readonly noSessionNamed?: true;
  readonly chosen?: undefined;
}

export type EnvoyInbound =
  | NatsInbound
  | { readonly relaySetting: string; readonly relayCredential: RequestCredential }
  | InboundFault
  | { readonly off: string; readonly chosen: true; readonly view: NatsInbound | InboundFault };

export interface PathServers {
  readonly relay: NatsServers;
  readonly native: NatsServers | undefined;
}

export function pathServers(inbound: EnvoyInbound | undefined): PathServers | undefined {
  if (inbound === undefined || !("natsUrls" in inbound)) return undefined;
  const { natsCredential, natsServersSetting, natsUrls, nativeServers } = inbound;
  return natsCredential.kind === "broker" && natsCredential.broker.file === undefined
    ? { relay: { urls: natsUrls, setting: natsServersSetting }, native: nativeServers }
    : undefined;
}

export interface EnabledEnvoySettings {
  readonly enabled: true;
  readonly url: string;
  readonly credential: RequestCredential | undefined;
  readonly noCredential?: string | undefined;
  readonly inbound: EnvoyInbound;
  readonly heartbeatMs: number;
  readonly tmuxPlaceCacheMs: number;
  readonly passDeadlineMs: number;
  readonly passDeadlineRaisedFrom: number | undefined;
}

export type DisabledEnvoySettings = SectionOff;

export type EnvoySettings = EnabledEnvoySettings | DisabledEnvoySettings;

function natsServerKey(url: string): string {
  const match = /^([a-z][a-z0-9+.-]*):\/\/([^@/]*@)?(\[[^\]]*\]|[^:/]*)(?::(\d+))?(\/.*)?$/i.exec(
    url
  );
  if (match === null) return url;
  const [
    ,
    scheme = "",
    userinfo = "",
    host = "",
    port = scheme.toLowerCase() === "wss" ? "443" : "4222",
    rest = "",
  ] = match;
  return `${scheme.toLowerCase()}://${userinfo}${host.toLowerCase()}:${port}${withoutTrailingSlashes(rest)}`;
}

interface ServerList {
  readonly variable: "ENVOY_NATS_URL" | "ENVOY_NATIVE_NATS_URL";
  readonly field: "natsUrls" | "nativeNatsUrls";
}

const RELAY_LIST: ServerList = { variable: "ENVOY_NATS_URL", field: "natsUrls" };
const NATIVE_LIST: ServerList = { variable: "ENVOY_NATIVE_NATS_URL", field: "nativeNatsUrls" };

function namedServers(env: EnvoyEnvironment, { variable }: ServerList): readonly string[] {
  return (env[variable] ?? "")
    .split(",")
    .map((url) => url.trim())
    .filter((url) => url.length > 0);
}

function natsServers(
  env: EnvoyEnvironment,
  section: EnvoyFileSettings,
  filePath: string,
  list: ServerList
): NatsServers | undefined {
  const named = namedServers(env, list);
  if (named.length > 0) return { urls: named, setting: list.variable };
  const urls = section[list.field] ?? [];
  return urls.length > 0 ? { urls, setting: `envoy.${list.field} in ${filePath}` } : undefined;
}

function otherServers(
  env: EnvoyEnvironment,
  section: EnvoyFileSettings,
  filePath: string,
  list: ServerList,
  remedy: string
): string | undefined {
  const { variable, field } = list;
  const named = new Set(namedServers(env, list).map(natsServerKey));
  if (named.size === 0) return undefined;
  const servers = new Set((section[field] ?? []).map(natsServerKey));
  return named.size === servers.size && [...named].every((server) => servers.has(server))
    ? undefined
    : `${variable} names other servers than ${filePath}'s envoy.${field}; set ${remedy} for them`;
}

function nativeListLeftOut(
  env: EnvoyEnvironment,
  section: EnvoyFileSettings,
  filePath: string
): string | undefined {
  return nonEmpty(env.NATS_AUTH) === undefined && section.natsAuth === "broker"
    ? otherServers(env, section, filePath, NATIVE_LIST, "NATS_AUTH=broker")
    : undefined;
}

async function natsSeed(
  env: EnvoyEnvironment,
  section: EnvoyFileSettings,
  filePath: string
): Promise<NatsSeed | undefined> {
  const fromEnvironment = await natsSeedFromEnvironment(env);
  if (fromEnvironment !== undefined || section.natsSeed === undefined) return fromEnvironment;
  const refusal = otherServers(env, section, filePath, RELAY_LIST, "NATS_NKEY_SEED_FILE");
  if (refusal !== undefined) throw new Error(refusal);
  return {
    value: await fileValue(section.natsSeed, "envoy.natsSeed", filePath, env),
    source: `envoy.natsSeed in ${filePath}`,
  };
}

async function natsCredential(
  env: EnvoyEnvironment,
  section: EnvoyFileSettings,
  filePath: string,
  session: BrokerSessionName | undefined,
  brokerOnly = false,
  tokens?: NatsTokenFunctions | undefined
): Promise<NatsCredential> {
  if (brokerOnly) return sessionBrokerNatsCredential(env, session, NATS_AUTH_VAR, tokens);
  const named = nonEmpty(env.NATS_AUTH);
  const auth =
    named !== undefined
      ? { value: named, source: NATS_AUTH_VAR }
      : section.natsAuth === undefined
        ? undefined
        : { value: section.natsAuth, source: `envoy.natsAuth in ${filePath}` };
  if (auth !== undefined && auth.value !== "broker" && auth.value !== "none") {
    throw new Error(`${auth.source} is neither broker nor none`);
  }
  const seed = await natsSeed(env, section, filePath);
  if (seed !== undefined) {
    if (auth?.value === "broker") {
      throw new Error(
        `${auth.source} is ${auth.value}, and ${seed.source} names an nkey seed: set one of the two`
      );
    }
    return { kind: "seed", seed };
  }
  if (auth?.value !== "broker") {
    if (auth !== undefined || !brokerRouteConfigured(env).traded) return { kind: "none" };
    return sessionBrokerNatsCredential(env, session, "the NATS credential", tokens);
  }
  const credential = sessionBrokerNatsCredential(env, session, auth.source, tokens);
  const refusal =
    named === undefined
      ? otherServers(env, section, filePath, RELAY_LIST, "NATS_AUTH=broker")
      : undefined;
  if (refusal !== undefined) throw new Error(refusal);
  return credential;
}

function sessionBrokerNatsCredential(
  env: EnvoyEnvironment,
  session: BrokerSessionName | undefined,
  source: string,
  tokens: NatsTokenFunctions | undefined
): NatsCredential {
  if (session === undefined) throw new NoSessionNamedError(source);
  const route = brokerRouteConfigured(env);
  if (!route.traded) throw new Error(`${source} is broker, but ${route.gap}`);
  return { kind: "broker", broker: sessionNatsCredential(env, session, source, tokens) };
}

const LOOPBACK_HOST = /^(localhost|127(\.\d{1,3}){3}|\[::1\])$/i;

function natsConflictText(source: string, natsSetting: string): string {
  return `${source} is listener, and ${natsSetting} names NATS servers: set one of the two`;
}

function listenerInbound(
  source: string,
  natsSetting: string | undefined,
  credential: RequestCredential | { readonly noBrokerRoute: string },
  session: BrokerSessionName | undefined
): EnvoyInbound {
  if (natsSetting !== undefined) return { off: natsConflictText(source, natsSetting) };
  if ("noBrokerRoute" in credential) {
    return { off: `${source} is listener, but ${credential.noBrokerRoute}` };
  }
  if (credential.scheme !== "DPoP") {
    return {
      off: `${source} is listener, but the listener's credential is a bearer (ENVOY_TOKEN, ENVOY_TOKEN_FILE or envoy.token), and the relay socket admits only the session's broker token`,
    };
  }
  if (session === undefined) {
    return {
      off: `${source} is listener, but this process names no session for its relay socket's token`,
      noSessionNamed: true,
    };
  }
  return { relaySetting: source, relayCredential: credential };
}

function plainHttpOffMachine(url: string): string | undefined {
  const host = URL.canParse(url) ? new URL(url) : undefined;
  return host?.protocol === "http:" && !LOOPBACK_HOST.test(host.hostname)
    ? host.hostname
    : undefined;
}

export type RelayAlone = (input: {
  readonly servers: NatsServers;
  readonly nativeLeftOut?: string | undefined;
  readonly named: NatsTokenFunctions;
  readonly silent: NatsTokenFunctions;
}) => NatsTokenFunctions;

export function relayPath(env: EnvoyEnvironment, config: EnvoyConfig): PathTrade | undefined {
  if (config.kind !== "read") return undefined;
  const { envoy, path } = config;
  const hasServer =
    natsServers(env, envoy, path, NATIVE_LIST) !== undefined &&
    nativeListLeftOut(env, envoy, path) === undefined;
  return hasServer ? undefined : { paths: ["legacy"] };
}

export async function envoySettings(
  env: EnvoyEnvironment,
  config: EnvoyConfig,
  options: {
    readonly nats?: boolean | undefined;
    readonly session?: BrokerSessionName | undefined;
    readonly codexThread?: string | undefined;
    readonly relayAlone?: RelayAlone | undefined;
  } = {}
): Promise<EnvoySettings> {
  const { codexThread } = options;
  const session = codexThread ?? options.session;
  if (config.kind === "failed") return offWithError(config.error);
  const section = config.envoy;
  if (section.enabled === false) {
    return offWithNotice(`${config.path} sets envoy.enabled to false: Envoy is off`);
  }
  const namedUrl = nonEmpty(env.ENVOY_URL);
  const relayServers = natsServers(env, section, config.path, RELAY_LIST);
  const nativeServers = natsServers(env, section, config.path, NATIVE_LIST);
  const { relayAlone } = options;
  const path = relayAlone && relayPath(env, config);
  const natsSetting = (relayServers ?? nativeServers)?.setting;
  const addressed =
    namedUrl !== undefined ||
    natsSetting !== undefined ||
    section.url !== undefined ||
    section.enabled === true;
  if (!addressed) {
    return offWithNotice(
      config.missing === null
        ? `${config.path} names no Envoy listener or NATS server, and none of ENVOY_URL, ENVOY_NATS_URL and ENVOY_NATIVE_NATS_URL is set: Envoy is off`
        : missingConfigNotice(config.path, config.missing, "Envoy is off")
    );
  }
  if (namedUrl !== undefined && httpUrl(namedUrl) === undefined) {
    return offWithError("ENVOY_URL must be an http or https URL");
  }
  const listener = section.url ?? DEFAULT_ENVOY_URL;
  const url = namedUrl ?? listener;
  const namedInbound = nonEmpty(env.ENVOY_INBOUND);
  const choice =
    namedInbound !== undefined
      ? { value: namedInbound, source: ENVOY_INBOUND_VAR }
      : section.inbound === undefined
        ? undefined
        : { value: section.inbound, source: `envoy.inbound in ${config.path}` };
  if (choice?.value === "listener") {
    const host = plainHttpOffMachine(url);
    if (host !== undefined) {
      const plainHttp = `the listener's address is plain http to ${host}, which is not this machine, so the session's token would cross the network unencrypted; use an https address`;
      return offWithError(
        natsSetting === undefined
          ? `${choice.source} is listener, but ${plainHttp}`
          : `${natsConflictText(choice.source, natsSetting)}. And ${plainHttp}`
      );
    }
  }
  let credential: RequestCredential | undefined;
  let noBrokerRoute = "";
  try {
    const source =
      codexThread !== undefined || usesTokenFile(env)
        ? ({ kind: "none" } as const)
        : await bearerSource(env, "ENVOY", () =>
            section.token === undefined
              ? undefined
              : {
                  token: section.token,
                  field: "envoy.token",
                  path: config.path,
                  server: listener,
                  checkout: false,
                }
          );
    if (source.kind === "none") {
      const route = brokerRouteConfigured(env);
      if (!route.traded) {
        if (codexThread !== undefined) return offWithError(route.gap);
        noBrokerRoute = route.gap;
      } else {
        const broker = brokerCredential(env, session, undefined, path);
        credential = codexThread === undefined ? broker : bindCodexCredential(broker, codexThread);
      }
    } else {
      credential = bearerCredential(
        source.kind === "variable" ? source.token : await fileBearer(source, url, "ENVOY", env)
      );
    }
  } catch (error) {
    return offWithError(messageFor(error));
  }
  const natsInbound = async (
    asksPath: RelayAlone | undefined
  ): Promise<NatsInbound | InboundFault> => {
    if (relayServers === undefined) return { off: NO_NATS_SERVER };
    try {
      const brokerOnly = codexThread !== undefined;
      const nativeServersLeftOut =
        brokerOnly || nativeServers === undefined
          ? undefined
          : nativeListLeftOut(env, section, config.path);
      const tokens =
        path &&
        asksPath?.({
          servers: relayServers,
          nativeLeftOut: nativeServersLeftOut,
          named: sharedTokenFunctions(env, session, path),
          silent: sharedTokenFunctions(env, session),
        });
      return {
        natsUrls: relayServers.urls,
        natsServersSetting: relayServers.setting,
        natsCredential: await natsCredential(
          env,
          section,
          config.path,
          session,
          brokerOnly,
          tokens
        ),
        nativeServers: nativeServersLeftOut === undefined ? nativeServers : undefined,
        nativeServersLeftOut,
      };
    } catch (error) {
      return error instanceof NoSessionNamedError
        ? { off: messageFor(error), noSessionNamed: true }
        : { off: messageFor(error) };
    }
  };
  let inbound: EnvoyInbound;
  if (options.nats === false) inbound = { off: NO_NATS_CONNECTION };
  else if (choice?.value === "off") {
    inbound = {
      off: `${choice.source} is off: Envoy's program beside the agent receives them`,
      chosen: true,
      view: await natsInbound(undefined),
    };
  } else if (choice !== undefined && choice.value !== "nats" && choice.value !== "listener") {
    inbound = { off: `${choice.source} is none of nats, listener and off` };
  } else if (choice?.value === "listener") {
    inbound = listenerInbound(choice.source, natsSetting, credential ?? { noBrokerRoute }, session);
  } else inbound = await natsInbound(relayAlone);
  const heartbeatMs = resolvedInterval(env.ENVOY_HEARTBEAT_MS, DEFAULT_HEARTBEAT_MS);
  const tmuxPlaceCacheMs = resolvedInterval(
    env.ENVOY_TMUX_PLACE_CACHE_MS,
    DEFAULT_TMUX_PLACE_CACHE_MS
  );
  const namedPassDeadlineMs = namedInterval(env.ENVOY_PASS_DEADLINE_MS);
  return {
    enabled: true,
    url: withoutTrailingSlashes(url),
    credential,
    noCredential:
      noBrokerRoute === ""
        ? undefined
        : `ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and ${noBrokerRoute}`,
    inbound,
    heartbeatMs,
    tmuxPlaceCacheMs,
    passDeadlineMs: Math.min(
      Math.max(namedPassDeadlineMs ?? MIN_PASS_DEADLINE_MS, heartbeatMs),
      MAX_INTERVAL_MS
    ),
    passDeadlineRaisedFrom:
      namedPassDeadlineMs !== undefined && namedPassDeadlineMs < heartbeatMs
        ? namedPassDeadlineMs
        : undefined,
  };
}
