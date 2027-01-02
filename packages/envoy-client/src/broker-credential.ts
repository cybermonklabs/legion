import { DeviceLoginIdentity } from "@legion/cipher-client/device-login";
import type { DpopKey } from "@legion/cipher-client/dpop";
import {
  BROKER_URL_VAR,
  BROKER_VARIABLES,
  type BrokerEnvironment,
  brokerTokenClient,
  IDENTITY_VAR,
  machineIdentity,
  type PathTrade,
  type ReadTrade,
  tokenFileClient,
  usesTokenFile,
} from "@legion/cipher-client/environment";
import { chooseSignIn, type SignInRecord } from "@legion/cipher-client/signins";
import type { BrokerToken, BrokerTokenClient } from "@legion/cipher-client/token-client";
import { BrokerRefusedError, isFinalRefusal } from "@legion/cipher-client/token-errors";
import { PROXY_APPROVE_NAME, SCOPE_APPROVE } from "@legion/cipher-client/wire";
import type { ApproveRoute, RequestCredential } from "./bearer";
import { LoggableError } from "./errors";
import { presentableCredentialFailure } from "./trade-failure";

export type BrokerSessionName = string | (() => string);

export function sessionName(naming: BrokerSessionName | undefined): string {
  if (naming === undefined) return "";
  return (typeof naming === "string" ? naming : naming()).trim();
}

export type BrokerRoute =
  | { readonly traded: true }
  | { readonly traded: false; readonly gap: string };

export function brokerRouteConfigured(env: BrokerEnvironment): BrokerRoute {
  if (usesTokenFile(env)) return { traded: true };
  if ((env[BROKER_URL_VAR] ?? "").trim() === "") {
    return { traded: false, gap: `${BROKER_URL_VAR} names no secrets broker to trade it at` };
  }
  if (machineIdentity(env) === undefined) {
    return { traded: false, gap: `${IDENTITY_VAR} names no identity this machine proves` };
  }
  return { traded: true };
}

export function brokerTradesDeviceLogin(env: BrokerEnvironment): boolean {
  return !usesTokenFile(env) && machineIdentity(env) instanceof DeviceLoginIdentity;
}

interface Made {
  readonly client: BrokerTokenClient | undefined;
  readonly signIn: string;
}

interface Held {
  making: Promise<Made> | undefined;
  made: Made | undefined;
  readonly refused: Map<string, unknown>;
}

const CLIENTS = new Map<string, Map<string, Held>>();

function closeAll(entries: Map<string, Held> | undefined): void {
  for (const held of entries?.values() ?? []) held.made?.client?.close();
}

export function forgetBrokerClients(): void {
  for (const entries of CLIENTS.values()) closeAll(entries);
  CLIENTS.clear();
}

export function forgetBrokerSession(session: string): void {
  const key = session.trim();
  closeAll(CLIENTS.get(key));
  CLIENTS.delete(key);
}

function signInName(record: Pick<SignInRecord, "person" | "thumbprint">): string {
  return `${record.person}\u0000${record.thumbprint}`;
}

interface ClientKey {
  readonly session: string;
  readonly variables: string;
}

function keyOf(
  env: BrokerEnvironment,
  own: string,
  read?: ReadTrade | undefined,
  path?: PathTrade | undefined
): ClientKey {
  const values: unknown[] = BROKER_VARIABLES.map((name) => env[name]);
  if (read !== undefined) values.push({ read: true, asOf: read.asOf ?? "" });
  if (path !== undefined) values.push({ paths: path.paths, replaces: path.replaces });
  return { session: own.trim(), variables: JSON.stringify(values) };
}

function entryFor(key: ClientKey): Held {
  let sessions = CLIENTS.get(key.session);
  if (sessions === undefined) {
    sessions = new Map();
    CLIENTS.set(key.session, sessions);
  }
  let entry = sessions.get(key.variables);
  if (entry === undefined) {
    entry = { making: undefined, made: undefined, refused: new Map() };
    sessions.set(key.variables, entry);
  }
  return entry;
}

async function make(
  env: BrokerEnvironment,
  own: string,
  read: ReadTrade | undefined,
  path: PathTrade | undefined
): Promise<Made> {
  const made = await brokerTokenClient(env, own, read, path);
  const signIn = made?.signIn;
  return { client: made?.client, signIn: signIn === undefined ? "" : signInName(signIn) };
}

async function clientFor(
  env: BrokerEnvironment,
  own: string,
  read: ReadTrade | undefined,
  path?: PathTrade | undefined
): Promise<{ readonly entry: Held; readonly made: Made }> {
  const key = keyOf(env, own, read, path);
  const entry = entryFor(key);
  if (entry.refused.size > 0) {
    const record = await chooseSignIn(env);
    const chosen = record === undefined ? "" : signInName(record);
    if (entry.refused.has(chosen)) throw entry.refused.get(chosen);
    if (entry.made !== undefined && entry.made.signIn !== chosen) {
      entry.made.client?.close();
      entry.making = undefined;
      entry.made = undefined;
    }
  }
  let making = entry.making;
  if (making === undefined) {
    const started = make(env, key.session, read, path);
    making = started;
    entry.making = started;
    started.then(
      (made) => {
        if (entry.making === started) entry.made = made;
      },
      () => {
        if (entry.making === started) entry.making = undefined;
      }
    );
  }
  return { entry, made: await making };
}

export interface TradedToken {
  readonly token: BrokerToken;
  readonly key: DpopKey;
  readonly session: string;
  readonly identity: string;
  readonly renewsAt?: number | undefined;
}

function untilAborted<T>(promise: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (signal === undefined) return promise;
  if (signal.aborted) {
    promise.catch(() => undefined);
    return Promise.reject(signal.reason);
  }
  return new Promise<T>((resolve, reject) => {
    const stop = () => reject(signal.reason);
    signal.addEventListener("abort", stop, { once: true });
    promise.then(
      (value) => {
        signal.removeEventListener("abort", stop);
        resolve(value);
      },
      (error: unknown) => {
        signal.removeEventListener("abort", stop);
        reject(error);
      }
    );
  });
}

interface TradeOptions {
  readonly signal?: AbortSignal | undefined;
  readonly waitForReady?: boolean | undefined;
  readonly read?: ReadTrade | undefined;
  readonly path?: PathTrade | undefined;
}

async function tokenFor(
  client: BrokerTokenClient,
  entry: Held,
  signIn: string,
  signal: AbortSignal | undefined,
  waitForReady = false
): Promise<BrokerToken> {
  try {
    return await client.token(signal, { waitForReady });
  } catch (error) {
    if (signIn !== "" && isFinalRefusal(error)) entry.refused.set(signIn, error);
    throw error;
  }
}

async function tokenForSession(
  env: BrokerEnvironment,
  own: string,
  { signal, waitForReady = false, read, path }: TradeOptions
): Promise<TradedToken> {
  if (usesTokenFile(env)) {
    signal?.throwIfAborted();
    const client = await untilAborted(tokenFileClient(env, own, read), signal);
    return {
      token: await client.token(signal),
      key: client.key,
      session: client.session,
      identity: JSON.stringify([client.session, keyOf(env, own, read).variables]),
    };
  }
  try {
    const { entry, made } = await untilAborted(clientFor(env, own, read, path), signal);
    const { client } = made;
    if (client === undefined) {
      throw new LoggableError(
        "AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY no longer name a broker and an identity to trade"
      );
    }
    const { session, variables } = keyOf(env, own, read, path);
    const token = await tokenFor(client, entry, made.signIn, signal, waitForReady);
    return {
      token,
      key: client.key,
      session: own,
      identity: JSON.stringify([session, variables, made.signIn]),
      renewsAt: client.renewalOf(token),
    };
  } catch (error) {
    throw presentableCredentialFailure(error, signal === undefined ? [] : [signal]);
  }
}

export function brokerTokenFor(
  env: BrokerEnvironment,
  session: BrokerSessionName | undefined,
  path?: PathTrade | undefined
): (signal?: AbortSignal, waitForReady?: boolean) => Promise<TradedToken> {
  return (signal, waitForReady) =>
    tokenForSession(env, sessionName(session), { signal, waitForReady, path });
}

export function heldTokenFor(
  env: BrokerEnvironment,
  own: string,
  path?: PathTrade | undefined
): TradedToken | undefined {
  const key = keyOf(env, own, undefined, path);
  const made = CLIENTS.get(key.session)?.get(key.variables)?.made;
  const client = made?.client;
  const token = client?.inHand();
  if (made === undefined || client === undefined || token === undefined) return undefined;
  return {
    token,
    key: client.key,
    session: own,
    identity: JSON.stringify([key.session, key.variables, made.signIn]),
    renewsAt: client.renewalOf(token),
  };
}

function dropHeld(key: ClientKey, token: string | undefined): void {
  CLIENTS.get(key.session)?.get(key.variables)?.made?.client?.drop(token);
}

export function dropTradedToken(
  env: BrokerEnvironment,
  traded: Pick<TradedToken, "session" | "token">,
  path?: PathTrade | undefined
): void {
  if (usesTokenFile(env)) return;
  dropHeld(keyOf(env, traded.session, undefined, path), traded.token.accessToken);
}

export function discardTradedToken(
  env: BrokerEnvironment,
  traded: Pick<TradedToken, "session" | "token">,
  path?: PathTrade | undefined
): void {
  if (usesTokenFile(env)) return;
  const { session, variables } = keyOf(env, traded.session, undefined, path);
  CLIENTS.get(session)?.get(variables)?.made?.client?.discard(traded.token.accessToken);
}

export interface PathTokens {
  trade(signal?: AbortSignal, waitForReady?: boolean): Promise<TradedToken>;
  held(session: string): TradedToken | undefined;
  drop(traded: Pick<TradedToken, "session" | "token">): void;
  discard(traded: Pick<TradedToken, "session" | "token">): void;
  admitted(): void;
  whyNone(): unknown;
}

export function pathTokens(env: BrokerEnvironment, own: string, path: PathTrade): PathTokens {
  const client = (): BrokerTokenClient | undefined => {
    const { session, variables } = keyOf(env, own, undefined, path);
    return CLIENTS.get(session)?.get(variables)?.made?.client;
  };
  return {
    trade: (signal, waitForReady) => tokenForSession(env, own, { signal, waitForReady, path }),
    held: (session) => heldTokenFor(env, session, path),
    drop: (traded) => dropTradedToken(env, traded, path),
    discard: (traded) => discardTradedToken(env, traded, path),
    admitted: () => client()?.admitted(),
    whyNone: () => client()?.whyNone(),
  };
}

export function brokerCredential(
  env: BrokerEnvironment,
  session?: BrokerSessionName | undefined,
  read?: ReadTrade | undefined,
  path?: PathTrade | undefined
): RequestCredential {
  let presented = "";
  const presentedAs = new WeakMap<
    object,
    { readonly identity: string; readonly key: ClientKey; readonly token: string }
  >();
  const own = (acting: string | undefined): string => (acting ?? "").trim() || sessionName(session);
  return {
    scheme: "DPoP",
    ...(usesTokenFile(env)
      ? { allowAnonymousFallback: false as const }
      : read?.asOf === undefined
        ? { mayReadPastTime: false as const }
        : {}),
    async headers(
      method: string,
      url: string,
      acting?: string,
      signal?: AbortSignal
    ): Promise<Readonly<Record<string, string>>> {
      const traded = await tokenForSession(env, own(acting), { signal, read, path });
      const { token, key, identity } = traded;
      presented = token.accessToken;
      const headers = {
        Authorization: `DPoP ${token.accessToken}`,
        DPoP: await key.proof({ method, url, accessToken: token.accessToken }),
      };
      presentedAs.set(headers, {
        identity,
        key: keyOf(env, traded.session, read, path),
        token: token.accessToken,
      });
      return headers;
    },
    identity: (headers) => presentedAs.get(headers)?.identity,
    stale(acting?: string, headers?: Readonly<Record<string, string>>): void {
      if (usesTokenFile(env)) return;
      const told = headers === undefined ? undefined : presentedAs.get(headers);
      dropHeld(told?.key ?? keyOf(env, own(acting), read, path), told?.token);
    },
    async approveRoute(signal?: AbortSignal): Promise<ApproveRoute | undefined> {
      if (usesTokenFile(env)) return undefined;
      const traded = await (async () => {
        const { entry, made } = await untilAborted(
          clientFor(env, own(undefined), read, path),
          signal
        );
        const { client, signIn } = made;
        if (client === undefined || signIn === "") return undefined;
        const { scope } = await tokenFor(client, entry, signIn, signal);
        return { client, scope };
      })().catch((error: unknown) => {
        throw presentableCredentialFailure(error, signal === undefined ? [] : [signal]);
      });
      if (traded === undefined) return undefined;
      const { client, scope } = traded;
      if (scope.split(" ").includes(SCOPE_APPROVE)) return undefined;

      const held = await client.proxyPlaceholder(signal).catch((error: unknown) => {
        if (!(error instanceof BrokerRefusedError)) throw error;
        throw new LoggableError(
          `${error.message.replace(/\.$/, "")}. No review was sent. A sign-in made with \`agent-secrets login --approve\` and confirmed in Dispatch sends reviews straight to Dispatch.`
        );
      });

      const approve = held.names[PROXY_APPROVE_NAME];
      if (approve === undefined) {
        throw new LoggableError(
          `the secrets broker answered a placeholder of Cipher's proxy that holds no ${PROXY_APPROVE_NAME}, so no review was sent`
        );
      }
      return {
        placeholder: held.placeholder,
        proxyPassword: held.proxyPassword,
        proxyUrl: held.proxyUrl,
        caCertificate: held.caCertificate,
        hosts: approve.hosts,
      };
    },
    secret: () => presented,
  };
}
