import { readFileSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";
import {
  type ConnectionOptions,
  type NatsConnection,
  type WsConnectionOptions,
  wsconnect,
} from "@nats-io/nats-core";
import { NatsConnectionImpl, Servers, wsUrlParseFn } from "@nats-io/nats-core/internal";
import {
  LoggableError,
  NATS_NO_ECHO_TEXT,
  NATS_NO_TLS_TEXT,
  NATS_TLS_REQUIRED_TEXT,
  type NatsRefusal,
  natsFailureReason,
  natsRefusal,
} from "./errors";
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

/** The wait between two redials of a session plugin's connection that presents a seed or no
 *  credential (`reconnectTimeWait` in `natsConnectionOptions`). */
export const NATS_RECONNECT_WAIT_MS = 2_000;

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

const WSS_SERVER = /^wss:\/\//i;

function checkWssServer(server: string): void {
  let url: URL;
  let dialed: URL;
  try {
    url = new URL(server);
    dialed = new URL(wsUrlParseFn(server));
  } catch {
    throw new LoggableError("a NATS WebSocket server address is invalid");
  }
  if (url.protocol !== "wss:" || url.username !== "" || url.password !== "" || url.hash !== "") {
    throw new LoggableError(
      "a NATS WebSocket server must use WSS without URL credentials or a fragment"
    );
  }
  if (
    dialed.host !== url.host ||
    dialed.pathname !== url.pathname ||
    dialed.search !== url.search
  ) {
    throw new LoggableError("a NATS WebSocket server address must hold no second address");
  }
}

export function natsConnectionOptions(input: {
  readonly servers: readonly string[];
  readonly name: string;
  readonly credential: NatsCredential;
}): WsConnectionOptions {
  const servers = input.servers.map((server) => server.trim());
  const websocket = servers.some((server) => WSS_SERVER.test(server));
  if (websocket) {
    if (servers.some((server) => !WSS_SERVER.test(server))) {
      throw new LoggableError("NATS WebSocket servers cannot be mixed with other transports");
    }
    for (const server of servers) checkWssServer(server);
  }
  const asksForTls = servers.some((server) => /(?:^|,)\s*tls:\/\//i.test(server));
  return {
    servers,
    ...(websocket ? { wssOnly: true, ignoreClusterUpdates: true } : {}),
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
      : { reconnectTimeWait: NATS_RECONNECT_WAIT_MS }),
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

function nextBrokerRedialWait(waits: number, listHeld: boolean): number {
  return listHeld ? 1 : waits + 1;
}

export type RedialCredential = Pick<
  BrokerNatsCredential,
  "needsReconnect" | "tokenGeneration" | "tokenSession" | "admissions" | "listDiffers" | "file"
>;

export function brokerRedialDelays(
  credential: RedialCredential | Pick<FileNatsCredential, "file" | "admissions" | "listDiffers">,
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
    if (credential.listDiffers() !== undefined && dueAt - dialedAt > BROKER_REDIAL_FIRST_MS) {
      waits = 1;
      dueAt = dialedAt + brokerRedialWaitMs(waits, random);
    }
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
    waits = nextBrokerRedialWait(waits, credential.listDiffers() !== undefined);
    dialedAt = at;
    dueAt = at + brokerRedialWaitMs(waits, random);
    return 0;
  };
}

export function natsDialedAddress(setting: string): { host: string; port: number } | undefined {
  const server = setting.trim();
  try {
    const websocket = WSS_SERVER.test(server);
    if (websocket) checkWssServer(server);
    const list = new Servers({
      urlParseFn: websocket ? wsUrlParseFn : (entry: string) => entry,
    });
    list.setServers([server]);
    const { hostname, port } = list.getCurrentServer();
    return { host: hostname.toLowerCase(), port };
  } catch {
    return undefined;
  }
}

export interface NatsServers {
  readonly urls: readonly string[];
  readonly setting: string;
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

/** @internal The hub refuses the token, since another connection of the session holds another list of projects. */
export class NatsListHeldError extends LoggableError {
  override readonly name = "AuthorizationError";

  constructor(readonly listDiffers: string) {
    super(`Authorization Violation: ${anotherListHeld(listDiffers)}`);
  }
}

const AUTHORIZATION_REFUSALS: Partial<Record<NatsRefusal, true>> = {
  "Authorization Violation": true,
  "User Authentication Expired": true,
  "Account Authentication Expired": true,
};

const REDIALED_ERRORS: Record<string, true> = {
  ConnectionError: true,
  ClosedConnectionError: true,
  TimeoutError: true,
  ProtocolError: true,
};

const NEVER_CURED_TEXTS: Record<string, true> = {
  [NATS_NO_TLS_TEXT]: true,
  [NATS_NO_ECHO_TEXT]: true,
  [NATS_TLS_REQUIRED_TEXT]: true,
};

function redialCures(error: unknown, options: ConnectionOptions): boolean {
  if (error instanceof NatsDialBoundError) return true;
  const refusal = natsRefusal(error);
  if (refusal !== undefined) {
    return AUTHORIZATION_REFUSALS[refusal] !== true || options.ignoreAuthErrorAbort === true;
  }
  if (!(error instanceof Error)) return false;
  if (REDIALED_ERRORS[error.name] === true) {
    if (NEVER_CURED_TEXTS[error.message] === true) return false;
    if (error.cause instanceof SyntaxError) return false;
    const cause = errorCode(error.cause);
    return cause === undefined || !cause.startsWith("ERR_");
  }
  const code = errorCode(error);
  return code !== undefined && !code.startsWith("ERR_");
}

function errorCode(error: unknown): string | undefined {
  return error instanceof Error && "code" in error && typeof error.code === "string"
    ? error.code
    : undefined;
}

interface BrokerDialRound {
  readonly failed: (error: unknown) => { readonly droppedOn: unknown } | undefined;
  readonly ended: () =>
    | {
        readonly waitMs: number;
        readonly asksAgain: boolean;
        readonly listHeld: NatsListHeldError | undefined;
      }
    | undefined;
}

interface BrokerDialRefusals {
  readonly round: () => BrokerDialRound;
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
    round: () => {
      let refused = false;
      let asksAgain = false;
      let listHeld: NatsListHeldError | undefined;
      return {
        failed: (error) => {
          const said = natsRefusal(error);
          if (said === undefined || AUTHORIZATION_REFUSALS[said] !== true) return undefined;
          refused = true;
          const refusal = broker.refused(error);
          if (refusal?.listDiffers !== undefined) {
            listHeld = new NatsListHeldError(refusal.listDiffers);
          }
          if (refusal?.asksAgain === true) asksAgain = true;
          if (refusal?.dropped !== true || broker.file) return undefined;
          void broker.renew(AbortSignal.timeout(TRADE_DEADLINE_MS)).catch(() => {});
          return { droppedOn: listHeld ?? error };
        },
        ended: () => {
          if (!refused) return undefined;
          refusedRounds = nextBrokerRedialWait(refusedRounds, listHeld !== undefined);
          const waitMs = brokerRedialWaitMs(refusedRounds, random);
          const due = asksAgain && !broker.file ? broker.renewsAt?.() : undefined;
          const dueMs = due === undefined ? 0 : due.getTime() - Date.now();
          return { waitMs: dueMs > 0 ? Math.min(waitMs, dueMs) : waitMs, asksAgain, listHeld };
        },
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
  const dial = "wssOnly" in options && options.wssOnly === true ? wsconnect : connect;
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
    const failures = new Set<unknown>();
    const round = brokerRefusals?.round();
    let over = false;
    const dialFailed = (error: unknown) => {
      if (over || failures.has(error)) return;
      failures.add(error);
      const drop = round?.failed(error);
      if (drop !== undefined) hooks.onTokenDropped?.(drop.droppedOn, attempt);
    };
    try {
      const nc = await boundedDial(
        dial,
        {
          ...options,
          dialFailed,
          timeout: Math.min(bound, Math.max(NATS_MIN_REDIAL_BOUND_MS, Math.floor(bound / servers))),
        },
        bound,
        clock
      );
      restoreCallerOptions(nc, timeout);
      over = true;
      brokerRefusals?.admitted(dialedAt);
      return nc;
    } catch (thrown) {
      dialFailed(thrown);
      over = true;
      const refusal = round?.ended();
      const cured = [...failures].some((one) => redialCures(one, options));
      const error = refusal?.listHeld ?? thrown;
      failed = error;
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

function restoreCallerOptions(nc: NatsConnection, timeout: number): void {
  if (!(nc instanceof NatsConnectionImpl)) return;
  const opened: ConnectionOptions & PatchedOptions = nc.options;
  opened.timeout = timeout;
  delete opened.abandonSignal;
  delete opened.dialFailed;
}

interface PatchedOptions {
  abandonSignal?: AbortSignal;
  dialFailed?: (error: unknown) => void;
}

async function boundedDial(
  connect: (options: ConnectionOptions) => Promise<NatsConnection>,
  options: ConnectionOptions & PatchedOptions,
  boundMs: number,
  clock: NatsDialClock
): Promise<NatsConnection> {
  const abandon = new AbortController();
  const withAbandon: ConnectionOptions & PatchedOptions = {
    ...options,
    abandonSignal: abandon.signal,
  };
  // arch: sends id=agent-broker-nats-admission in="Agents (their plugins and worker shim)" to="Secrets broker" via="NATS (authorization callout)" crosses="Agent session credentials and the broker's access decision" direction="two-way" when="NATS_AUTH=broker or envoy.natsAuth=broker"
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
