import { readFileSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";
import { type ConnectionOptions, ErrorCode, type NatsConnection } from "nats";
import { NatsConnectionImpl } from "nats/lib/nats-base-client/nats";
import { hostPort } from "nats/lib/nats-base-client/servers";
import { newTransport, type Transport } from "nats/lib/nats-base-client/transport";
import { WsTransport } from "nats.ws/transport";
import { LoggableError, natsFailureReason } from "./errors";
import { natsAuthOptions } from "./nats-auth";
import {
  anotherListHeld,
  type BrokerNatsCredential,
  type FileNatsCredential,
  type NatsCredential,
  TRADE_DEADLINE_MS,
} from "./nats-credential";

export const NATS_PING_INTERVAL_MS = 10_000;
export const NATS_MAX_PINGS_OUT = 2;

export const NATS_DIAL_TIMEOUT_MS = 10_000;

const FULL_COMMIT = /^[0-9a-f]{40}$/;

const RELEASE_VERSION = /^\d+\.\d+\.\d+$/;

export function clientBuild(
  stampFile: string,
  release?: { readonly name: string; readonly version: string }
): string | undefined {
  let stamp = "";
  try {
    stamp = readFileSync(stampFile, "utf8").trim();
  } catch {}
  if (FULL_COMMIT.test(stamp)) return `legion@${stamp}`;
  if (release !== undefined && RELEASE_VERSION.test(release.version)) {
    return `${release.name}@${release.version}`;
  }
  return undefined;
}

export function clientConnectionName(name: string, build: string | undefined): string {
  return build === undefined ? name : `${name} ${build}`;
}

function wssServerUrl(source: string): string {
  const text = source.trim();
  const address = /^[a-z][a-z0-9+.-]*:\/\//i.test(text) ? text : `wss://${text}`;
  let url: URL;
  try {
    url = new URL(address);
  } catch {
    throw new LoggableError("a NATS WebSocket server address is invalid");
  }
  if (url.protocol !== "wss:" || url.username !== "" || url.password !== "" || url.hash !== "") {
    throw new LoggableError(
      "a NATS WebSocket server must use WSS without URL credentials or a fragment"
    );
  }
  return `wss://${url.hostname}:${url.port || "443"}${url.pathname}${url.search}`;
}

export function natsConnectionOptions(input: {
  readonly servers: readonly string[];
  readonly name: string;
  readonly credential: NatsCredential;
}): ConnectionOptions {
  const websocket = input.servers.some((server) => /^wss:\/\//i.test(server.trim()));
  if (websocket) {
    if (input.servers.some((server) => !/^wss:\/\//i.test(server.trim()))) {
      throw new LoggableError("NATS WebSocket servers cannot be mixed with other transports");
    }
    for (const server of input.servers) wssServerUrl(server);
  }
  const asksForTls = input.servers.some((server) => /(?:^|,)\s*tls:\/\//i.test(server));
  return {
    servers: [...input.servers],
    ...(websocket
      ? {
          resolve: false,
          ignoreClusterUpdates: true,
          urlParseFn: wssServerUrl,
          transportFactory: () => new WsTransport(),
        }
      : {}),
    ...(asksForTls ? { tls: {} } : {}),
    name: input.name,
    ...natsAuthOptions(input.credential),
    timeout: NATS_DIAL_TIMEOUT_MS,
    reconnect: true,
    maxReconnectAttempts: -1,
    pingInterval: NATS_PING_INTERVAL_MS,
    maxPingOut: NATS_MAX_PINGS_OUT,
    ...(input.credential.kind === "broker"
      ? {
          ignoreAuthErrorAbort: true,
          reconnectDelayHandler: brokerRedialDelays(input.credential.broker),
        }
      : { reconnectTimeWait: 2_000 }),
  };
}

export const BROKER_REDIAL_FIRST_MS = 4_000;
export const BROKER_REDIAL_CAP_MS = 20_000;

export const BROKER_REDIAL_OUTAGE_GAP_MS = 60_000;

export const BROKER_REDIAL_POLL_MS = 1_000;

const DUE_SLACK_MS = 50;

export function brokerRedialWaitBounds(wait: number): { lowestMs: number; highestMs: number } {
  const highestMs = Math.min(
    BROKER_REDIAL_CAP_MS,
    BROKER_REDIAL_FIRST_MS * 2 ** Math.min(wait - 1, 30)
  );
  return { lowestMs: highestMs / 2, highestMs };
}

export function brokerRedialWaitMs(wait: number, random: () => number): number {
  const { lowestMs, highestMs } = brokerRedialWaitBounds(wait);
  return Math.round(lowestMs + random() * (highestMs - lowestMs));
}

export type RedialCredential = Pick<
  BrokerNatsCredential,
  "needsReconnect" | "tokenGeneration" | "tokenSession" | "admissions" | "file"
>;

export function brokerRedialDelays(
  credential: RedialCredential | Pick<FileNatsCredential, "file" | "admissions">,
  random: () => number = Math.random,
  now: () => number = Date.now,
  pollMs: number = BROKER_REDIAL_POLL_MS
): () => number {
  let lastCall = Number.NEGATIVE_INFINITY;
  let dialedAt = 0;
  let dueAt = Number.NEGATIVE_INFINITY;
  let waits = 0;
  let rushed: number | undefined;
  let dialedSession: string | undefined;
  let rushedInWait = false;
  let admissions = credential.admissions().count;
  return () => {
    const at = now();
    if (at - lastCall > BROKER_REDIAL_OUTAGE_GAP_MS) {
      dueAt = Number.NEGATIVE_INFINITY;
      waits = 0;
    }
    lastCall = at;
    const admitted = credential.admissions();
    if (admitted.count !== admissions) {
      admissions = admitted.count;
      rushedInWait = false;
      if (admitted.dialedAt !== undefined && admitted.dialedAt > dialedAt) {
        dialedAt = admitted.dialedAt;
      }
    }
    const trade = credential.file ? undefined : credential;
    const unpresented = trade?.needsReconnect() ? trade.tokenGeneration() : undefined;
    const session = trade?.tokenSession();
    if (at < dueAt - DUE_SLACK_MS) {
      if (trade === undefined) return dueAt - dialedAt;
      const renewal = session === dialedSession;
      if (unpresented === undefined || unpresented === rushed || (rushedInWait && renewal)) {
        return Math.min(dueAt, at + pollMs) - dialedAt;
      }
      rushed = unpresented;
      rushedInWait = true;
      dialedSession = session;
      dialedAt = at;
      return 0;
    }
    if (unpresented !== undefined) rushed = unpresented;
    dialedSession = session;
    rushedInWait = false;
    waits += 1;
    dialedAt = at;
    dueAt = at + brokerRedialWaitMs(waits, random);
    return 0;
  };
}

export function natsDialedAddress(server: string): { host: string; port: number } | undefined {
  try {
    const { hostname, port } = hostPort(
      /^wss:\/\//i.test(server.trim()) ? wssServerUrl(server) : server
    );
    return { host: hostname.toLowerCase(), port };
  } catch {
    return undefined;
  }
}

export function natsServersForLog(setting: string, count: number): string {
  return count === 1 ? `the server ${setting} names` : `the ${count} servers ${setting} names`;
}

export function natsDialFailure(named: string, error: unknown, presenting?: string): string {
  const credential = presenting === undefined ? "" : ` presenting ${presenting}`;
  return `could not connect to NATS at ${named}${credential}: ${natsFailureReason(error)}`;
}

export interface NatsDialPlan {
  readonly firstDelayMs: number;
  readonly maxDelayMs: number;
  readonly budgetMs: number;
}

export const NATS_DIAL_PLAN: NatsDialPlan = {
  firstDelayMs: 250,
  maxDelayMs: 4_000,
  budgetMs: 25_000,
};

export function natsDialBudget(leftMs: number, afterDialMs: number, plan: NatsDialPlan): number {
  return Math.max(0, Math.min(plan.budgetMs, leftMs - afterDialMs));
}

export interface NatsDialClock {
  now(): number;
  sleep(ms: number): Promise<void>;
  arm(ms: number, expire: () => void): () => void;
}

const PROCESS_CLOCK: NatsDialClock = {
  now: () => performance.now(),
  sleep: (ms) => delay(ms),
  arm: (ms, expire) => {
    const timer = setTimeout(expire, ms);
    return () => clearTimeout(timer);
  },
};

export interface NatsDialHooks {
  readonly firstBoundMs?: number;
  readonly stopped?: () => boolean;
  readonly onRetry?: (error: unknown, delayMs: number, attempt: number) => void;
  readonly clock?: NatsDialClock;
  readonly onTokenDropped?: (error: unknown, attempt: number) => void;
  readonly credential?: NatsCredential;
  readonly random?: () => number;
  readonly delay?: (ms: number) => Promise<unknown>;
}

export const NATS_DIAL_TOKEN_DROPPED =
  "the hub refused the session's broker token twice, so the token was dropped and another trade started";

export const NATS_MIN_REDIAL_BOUND_MS = 500;

export class NatsDialBoundError extends LoggableError {}

class NatsListHeldError extends LoggableError {
  readonly code = ErrorCode.AuthorizationViolation;

  constructor(listDiffers: string) {
    super(`Authorization Violation: ${anotherListHeld(listDiffers)}`);
  }
}

const AUTHORIZATION_REFUSALS: Record<string, true> = {
  [ErrorCode.AuthorizationViolation]: true,
  [ErrorCode.AuthenticationExpired]: true,
  [ErrorCode.AccountExpired]: true,
};

const NEVER_CURED: Record<string, true> = {
  [ErrorCode.BadAuthentication]: true,
  [ErrorCode.BadCreds]: true,
  [ErrorCode.InvalidOption]: true,
  [ErrorCode.NotFunction]: true,
  [ErrorCode.ServerOptionNotAvailable]: true,
  [ErrorCode.WssRequired]: true,
  [ErrorCode.Tls]: true,
};

function redialCures(error: unknown, options: ConnectionOptions): boolean {
  if (error instanceof NatsDialBoundError) return true;
  const code = errorCode(error);
  if (code === undefined) return false;
  if (AUTHORIZATION_REFUSALS[code] === true) return options.ignoreAuthErrorAbort === true;
  return NEVER_CURED[code] !== true && !code.startsWith("ERR_");
}

function errorCode(error: unknown): string | undefined {
  return error instanceof Error && "code" in error && typeof error.code === "string"
    ? error.code
    : undefined;
}

interface BrokerDialRefusals {
  readonly refused: (errors: Iterable<unknown>) =>
    | {
        readonly waitMs: number;
        readonly droppedOn: unknown;
        readonly asksAgain: boolean;
        readonly listHeld: NatsListHeldError | undefined;
      }
    | undefined;
  readonly askAgain: (boundMs: number) => Promise<void>;
  readonly admitted: (dialedAt: number) => void;
}

function brokerDialRefusals(
  credential: NatsCredential | undefined,
  random: () => number
): BrokerDialRefusals | undefined {
  if (credential?.kind !== "broker") return undefined;
  const { broker } = credential;
  let refusedRounds = 0;
  return {
    refused: (errors) => {
      let refused = false;
      let droppedOn: unknown;
      let asksAgain = false;
      let listHeld: NatsListHeldError | undefined;
      for (const error of errors) {
        const code = errorCode(error);
        if (code === undefined || AUTHORIZATION_REFUSALS[code] !== true) continue;
        refused = true;
        const refusal = broker.refused(code);
        if (refusal?.listDiffers !== undefined) {
          listHeld = new NatsListHeldError(refusal.listDiffers);
        }
        if (refusal?.dropped === true) droppedOn = listHeld ?? error;
        if (refusal?.asksAgain === true) asksAgain = true;
      }
      if (!refused) return undefined;
      refusedRounds += 1;
      if (droppedOn !== undefined && !broker.file) {
        void broker.renew(AbortSignal.timeout(TRADE_DEADLINE_MS)).catch(() => {});
      }
      return {
        waitMs: brokerRedialWaitMs(refusedRounds, random),
        droppedOn,
        asksAgain,
        listHeld,
      };
    },
    askAgain: async (boundMs) => {
      if (broker.file) return;
      await broker.renew(AbortSignal.timeout(Math.min(TRADE_DEADLINE_MS, boundMs))).catch(() => {});
    },
    admitted: (dialedAt) => broker.admitted(dialedAt),
  };
}

export async function connectNats(
  connect: (options: ConnectionOptions) => Promise<NatsConnection>,
  options: ConnectionOptions,
  plan: NatsDialPlan,
  hooks: NatsDialHooks = {}
): Promise<NatsConnection> {
  const clock = hooks.clock ?? PROCESS_CLOCK;
  const started = clock.now();
  const elapsed = () => clock.now() - started;
  const timeout = options.timeout ?? NATS_DIAL_TIMEOUT_MS;
  const servers = Array.isArray(options.servers) ? Math.max(1, options.servers.length) : 1;
  const brokerRefusals = brokerDialRefusals(hooks.credential, hooks.random ?? Math.random);
  const wait = hooks.delay ?? ((ms: number) => clock.sleep(ms));
  let delayMs = plan.firstDelayMs;
  let failed: unknown;
  for (let attempt = 1; ; attempt += 1) {
    if (hooks.stopped?.() === true) {
      throw failed ?? new LoggableError("the NATS dial was stopped before it began");
    }
    const bound = Math.max(
      1,
      Math.round(
        Math.min(
          timeout,
          attempt === 1 ? (hooks.firstBoundMs ?? timeout) : plan.budgetMs - elapsed()
        )
      )
    );
    const dialedAt = Date.now();
    const dialErrors = new Set<unknown>();
    try {
      const nc = await boundedDial(
        connect,
        {
          ...collectingDialErrors(options, dialErrors),
          timeout: Math.min(bound, Math.max(NATS_MIN_REDIAL_BOUND_MS, Math.floor(bound / servers))),
        },
        bound,
        clock
      );
      restoreCallerOptions(nc, options, timeout);
      brokerRefusals?.admitted(dialedAt);
      return nc;
    } catch (thrown) {
      dialErrors.add(thrown);
      const refusal = brokerRefusals?.refused(dialErrors);
      const cured = [...dialErrors].some((one) => redialCures(one, options));
      const error = refusal?.listHeld ?? thrown;
      failed = error;
      if (refusal?.droppedOn !== undefined) hooks.onTokenDropped?.(refusal.droppedOn, attempt);
      const waitMs = refusal?.waitMs ?? delayMs;
      if (
        !cured ||
        elapsed() + waitMs + NATS_MIN_REDIAL_BOUND_MS > plan.budgetMs ||
        hooks.stopped?.() === true
      ) {
        throw error;
      }
      hooks.onRetry?.(error, waitMs, attempt);
      await wait(waitMs);
      if (refusal?.asksAgain === true) {
        await brokerRefusals?.askAgain(Math.max(0, plan.budgetMs - elapsed()));
      }
      if (plan.budgetMs - elapsed() < NATS_MIN_REDIAL_BOUND_MS) throw error;
      if (refusal === undefined) delayMs = Math.min(delayMs * 2, plan.maxDelayMs);
    }
  }
}

interface UntypedOptions {
  abandonSignal?: AbortSignal;
  transportFactory?: (() => Transport) | undefined;
}

function collectingDialErrors(
  options: ConnectionOptions & UntypedOptions,
  errors: Set<unknown>
): ConnectionOptions & UntypedOptions {
  const openTransport = options.transportFactory ?? newTransport;
  return {
    ...options,
    transportFactory: () => {
      const transport = openTransport();
      const close = transport.close.bind(transport);
      transport.close = (error) => {
        errors.add(error);
        return close(error);
      };
      return transport;
    },
  };
}

function restoreCallerOptions(
  nc: NatsConnection,
  { transportFactory }: ConnectionOptions & UntypedOptions,
  timeout: number
): void {
  if (!(nc instanceof NatsConnectionImpl)) return;
  const opened: ConnectionOptions & UntypedOptions = nc.options;
  opened.timeout = timeout;
  opened.transportFactory = transportFactory;
  delete opened.abandonSignal;
}

async function boundedDial(
  connect: (options: ConnectionOptions) => Promise<NatsConnection>,
  options: ConnectionOptions,
  boundMs: number,
  clock: NatsDialClock
): Promise<NatsConnection> {
  const abandon = new AbortController();
  const withAbandon: ConnectionOptions & UntypedOptions = {
    ...options,
    abandonSignal: abandon.signal,
  };
  const dialing = connect(withAbandon);
  const expired = Promise.withResolvers<never>();
  const disarm = clock.arm(boundMs, () => {
    abandon.abort();
    expired.reject(new NatsDialBoundError(`the NATS dial did not complete within ${boundMs} ms`));
  });
  try {
    return await Promise.race([dialing, expired.promise]);
  } catch (error) {
    dialing.then((late) => late.close()).catch(() => undefined);
    throw error;
  } finally {
    disarm();
  }
}
