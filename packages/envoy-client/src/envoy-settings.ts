import { usesTokenFile } from "@legion/cipher-client/environment";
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
  httpUrl,
  missingConfigNotice,
  nonEmpty,
  offWithError,
  offWithNotice,
  type SectionOff,
} from "./envoy-config";
import { messageFor } from "./errors";
import type { NatsServers } from "./nats-connection";
import { NATS_AUTH_VAR, NoSessionNamedError } from "./nats-credential";

export const DEFAULT_ENVOY_URL = "http://127.0.0.1:9020";
export const DEFAULT_HEARTBEAT_MS = SESSION_HEARTBEAT_MS;
export const MIN_PASS_DEADLINE_MS = 30_000;
export const DEFAULT_TMUX_PLACE_CACHE_MS = 30_000;
const MIN_INTERVAL_MS = 25;
const MAX_INTERVAL_MS = 2_147_483_647;

export const SHUTDOWN_SETTLE_MS = 250;

export const HEARTBEAT_RETRY_MIN_MS = 20_000;
export const HEARTBEAT_RETRY_MAX_MS = 40_000;

export function heartbeatRetryDelayMs(draw: () => number = Math.random): number {
  return Math.round(
    HEARTBEAT_RETRY_MIN_MS + draw() * (HEARTBEAT_RETRY_MAX_MS - HEARTBEAT_RETRY_MIN_MS)
  );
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

export const NO_NATIVE_SERVER =
  "this session has no server for Envoy's native path (envoy.nativeNatsUrls, ENVOY_NATIVE_NATS_URL), the only path on which this version receives messages";
const TOKEN_FROM_FILE =
  "this session's broker token comes from a file, and Envoy's native path takes only a token that the session trades itself";
const NO_NATS_CONNECTION = "this session opens no NATS connection";

interface InboundFault {
  readonly off: string;
  readonly noSessionNamed?: true;
  readonly chosen?: undefined;
}

export type EnvoyInbound =
  | { readonly servers: NatsServers }
  | InboundFault
  | { readonly off: string; readonly chosen: true };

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

function brokerAuthFault(
  env: EnvoyEnvironment,
  section: EnvoyFileSettings,
  filePath: string
): string | undefined {
  const named = nonEmpty(env.NATS_AUTH);
  const auth = named ?? section.natsAuth;
  if (auth === "broker") return undefined;
  const source = named === undefined ? `envoy.natsAuth in ${filePath}` : NATS_AUTH_VAR;
  return auth === undefined
    ? `neither ${NATS_AUTH_VAR} nor ${source} is broker, and only a session that signs in through the broker receives messages`
    : `${source} is not broker, and only a session that signs in through the broker receives messages`;
}

export async function envoySettings(
  env: EnvoyEnvironment,
  config: EnvoyConfig,
  options: {
    readonly nats?: boolean | undefined;
    readonly session?: BrokerSessionName | undefined;
    readonly codexThread?: string | undefined;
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
        const broker = brokerCredential(env, session);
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
  const nativeInbound = (): EnvoyInbound => {
    if (nativeServers === undefined) {
      return {
        off:
          section.natsSeed === undefined
            ? NO_NATIVE_SERVER
            : `${NO_NATIVE_SERVER}; ${config.path}: envoy.natsSeed signs in to no server of that path, so it is not read`,
      };
    }
    if (codexThread === undefined) {
      const fault =
        brokerAuthFault(env, section, config.path) ?? nativeListLeftOut(env, section, config.path);
      if (fault !== undefined) return { off: fault };
    }
    if (session === undefined) {
      return { off: messageFor(new NoSessionNamedError(NATS_AUTH_VAR)), noSessionNamed: true };
    }
    if (usesTokenFile(env)) return { off: TOKEN_FROM_FILE };
    const route = brokerRouteConfigured(env);
    return route.traded
      ? { servers: nativeServers }
      : { off: `${NATS_AUTH_VAR} is broker, but ${route.gap}` };
  };
  let inbound: EnvoyInbound;
  if (options.nats === false) inbound = { off: NO_NATS_CONNECTION };
  else if (choice?.value === "off") {
    inbound = {
      off: `${choice.source} is off: Envoy's program beside the agent receives them`,
      chosen: true,
    };
  } else if (choice !== undefined && choice.value !== "nats") {
    inbound = { off: `${choice.source} is neither nats nor off` };
  } else inbound = nativeInbound();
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
