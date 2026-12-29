import { PATH_ASK_EVERY_MS } from "@legion/cipher-client/token-client";
import type { DeliveryCapability } from "@legion/contracts";
import { LoggableError } from "../errors";
import { brokerRedialWaitMs } from "../nats-connection";
import type { NatsToken, NatsTokenFunctions } from "../nats-credential";
import type { ListSessionsInput, SessionInfo } from "../transport";

export type TransportPath = "relay" | "native";

export interface NativePathCapabilities {
  readonly host: "pi" | "claude" | "codex";
  readonly durableRecords: boolean;
  readonly confirmsDurableWrites: boolean;
  readonly removalRequestsAndReports: boolean;
  readonly library: {
    readonly roleMail: boolean;
    readonly sessionMailR7ToR11: boolean;
  };
  readonly listenerSocket: boolean;
  readonly codexTakeBackApproved: boolean;
}

export interface TokenReplacement {
  readonly session: string;
  readonly answer?: unknown;
}

export interface TokenPathRequest {
  readonly paths: readonly ("legacy" | "native")[];
  readonly replaces?: readonly string[];
}

function nativeUnavailable(capabilities: NativePathCapabilities): string | undefined {
  if (!capabilities.durableRecords || !capabilities.confirmsDurableWrites) {
    return "this host cannot confirm durable writes of its message records";
  }
  if (!capabilities.removalRequestsAndReports) {
    return "this build cannot request and report subscription removals";
  }
  if (!capabilities.library.roleMail || !capabilities.library.sessionMailR7ToR11) {
    return "this build does not have all required native mail library parts";
  }
  if (capabilities.listenerSocket) return "this host receives mail on the listener's socket";
  if (capabilities.host === "codex" && !capabilities.codexTakeBackApproved) {
    return (
      "this Codex build cannot take back a message already queued for agent input; " +
      "use relay delivery or a host that supports taking it back"
    );
  }
  return undefined;
}

export function tokenPathRequest(input: {
  readonly capabilities: NativePathCapabilities;
  readonly firstConnectionStands: boolean;
  readonly replaced: readonly TokenReplacement[];
}): TokenPathRequest {
  const paths: TokenPathRequest["paths"] =
    nativeUnavailable(input.capabilities) === undefined ? ["legacy", "native"] : ["legacy"];
  if (input.firstConnectionStands) return { paths };
  const replaces: string[] = [];
  for (const replacement of input.replaced) {
    if (replacement.answer !== undefined) continue;
    replaces.push(replacement.session);
    if (replaces.length === 16) break;
  }
  return replaces.length === 0 ? { paths } : { paths, replaces };
}

export type DeliveryModes =
  | { readonly kind: "pending" }
  | { readonly kind: "known"; readonly takes: readonly DeliveryCapability[] };

export interface TransportConnection {
  close(): Promise<void>;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: (order: Uint8Array) => void): void;
}

export interface TransportBroker extends NatsTokenFunctions {
  admitted(): void;
}

export interface TransportFactoryInput<Context> {
  readonly signal: AbortSignal;
  readonly tokens: NatsTokenFunctions | undefined;
  readonly context: Context;
  readonly takes: () => readonly DeliveryCapability[];
  readonly connection: (up: boolean) => void;
}

export type PathNotice =
  | { readonly kind: "unknown" | "unavailable"; readonly text: string }
  | {
      readonly kind: "silent" | "recovered" | "ended";
      readonly text: string;
      readonly since: number;
      readonly at: number;
      readonly elapsedMs: number;
    };

export type TransportPathStatus =
  | { readonly kind: "disconnected" | "closed" }
  | {
      readonly kind: "connecting" | "connected" | "switching" | "close-failed";
      readonly path: TransportPath;
    }
  | { readonly kind: "waiting-modes"; readonly path: "native" }
  | { readonly kind: "unknown" | "unavailable"; readonly reason: string };

export interface TransportPathOptions<Context> {
  readonly context: Context;
  readonly capabilities: NativePathCapabilities;
  readonly firstConnectionStands: boolean;
  readonly deliveryModes: DeliveryModes;
  readonly broker?: TransportBroker;
  readonly startRelay: (input: TransportFactoryInput<Context>) => Promise<TransportConnection>;
  readonly startNative: (input: TransportFactoryInput<Context>) => Promise<TransportConnection>;
  readonly tell: (notice: PathNotice) => void;
  readonly onError: (error: unknown) => void;
  readonly scheduleRetry?: (delayMs: number, retry: () => void) => () => void;
  readonly now?: () => number;
  readonly random?: () => number;
}

export interface TransportPathController {
  start(): Promise<void>;
  setDeliveryModes(modes: DeliveryModes): Promise<void>;
  status(): TransportPathStatus;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: (order: Uint8Array) => void): void;
  close(): Promise<void>;
}

export interface TransportSessionList {
  readonly sessions: readonly SessionInfo[];
  readonly notice?: string;
}

export async function listTransportSessions(
  listener: { listSessions(input?: ListSessionsInput): Promise<readonly SessionInfo[]> },
  isNativeSession: (session: SessionInfo) => boolean,
  input?: ListSessionsInput
): Promise<TransportSessionList> {
  const sessions = await listener.listSessions(input);
  return sessions.some(isNativeSession)
    ? { sessions }
    : {
        sessions,
        notice: "A session missing from this list can still be live on native delivery.",
      };
}

interface ActiveConnection {
  readonly path: TransportPath;
  readonly life: AbortController;
  opening: Promise<TransportConnection | undefined>;
  connection: TransportConnection | undefined;
  up: boolean;
  leaving: boolean;
}

interface ConnectionSilence {
  readonly since: number;
  told: boolean;
  readonly cancel: () => void;
}

type Choice =
  | { readonly kind: "path"; readonly path: TransportPath }
  | { readonly kind: "unknown" | "unavailable"; readonly reason: string };

function choiceOf(snapshot: NatsToken): Choice {
  const { path, pathProblem, authority } = snapshot.token;
  if (path === "legacy" || (path === "" && pathProblem === "")) {
    return { kind: "path", path: "relay" };
  }
  if (path === "native" && authority !== null) return { kind: "path", path: "native" };
  return {
    kind: "unknown",
    reason:
      path === "native"
        ? "the native token answer has no session rights"
        : pathProblem || "the token answer names a path this build does not know",
  };
}

function scheduleTimer(delayMs: number, run: () => void): () => void {
  const timer = setTimeout(run, delayMs);
  timer.unref?.();
  return () => clearTimeout(timer);
}

function untilReplaced(signal: AbortSignal): Promise<never> {
  const { promise, reject } = Promise.withResolvers<never>();
  const end = () =>
    reject(new LoggableError("this connection cannot use the session's token answer"));
  if (signal.aborted) end();
  else signal.addEventListener("abort", end, { once: true });
  return promise;
}

export function createTransportPath<Context>(
  options: TransportPathOptions<Context>
): TransportPathController {
  let state: TransportPathStatus = { kind: "disconnected" };
  let active: ActiveConnection | undefined;
  let modes = options.deliveryModes;
  let knownTakes = modes.kind === "known" ? modes.takes : [];
  let admitted = options.firstConnectionStands;
  let started = false;
  let ended = false;
  let tail = Promise.resolve();
  let closing: Promise<void> | undefined;
  let cancelRetry: (() => void) | undefined;
  let pending: NatsToken | undefined;
  let revision = 0;
  let failures = 0;
  let takeOrder: ((order: Uint8Array) => void) | undefined;
  let silence: ConnectionSilence | undefined;
  const life = new AbortController();
  const told = new Set<string>();
  const schedule = options.scheduleRetry ?? scheduleTimer;
  const now = options.now ?? Date.now;

  function serial(run: () => Promise<void>): Promise<void> {
    const work = tail.then(run);
    tail = work.catch(options.onError);
    return work;
  }

  function noConnection(): void {
    if (ended || silence !== undefined) return;
    const since = now();
    const episode: ConnectionSilence = {
      since,
      told: false,
      cancel: scheduleTimer(120_000, () => {
        if (silence !== episode) return;
        episode.told = true;
        const at = now();
        options.tell({
          kind: "silent",
          since,
          at,
          elapsedMs: at - since,
          text: `No Envoy connection has stood for ${Math.floor((at - since) / 1_000)} seconds. Messages cannot arrive; the session keeps trying.`,
        });
      }),
    };
    silence = episode;
  }

  function finishSilence(kind: "recovered" | "ended"): void {
    const episode = silence;
    if (episode === undefined) return;
    silence = undefined;
    episode.cancel();
    if (!episode.told) return;
    const at = now();
    options.tell({
      kind,
      since: episode.since,
      at,
      elapsedMs: at - episode.since,
      text:
        kind === "recovered"
          ? `Envoy is connected again after ${Math.floor((at - episode.since) / 1_000)} seconds without a connection.`
          : `The session ended after ${Math.floor((at - episode.since) / 1_000)} seconds without an Envoy connection.`,
    });
  }

  function clearRetry(): void {
    cancelRetry?.();
    cancelRetry = undefined;
  }

  function retry(delayMs: number, force: boolean): void {
    if (ended || cancelRetry !== undefined) return;
    cancelRetry = schedule(delayMs, () => {
      cancelRetry = undefined;
      if (force && pending !== undefined) options.broker?.drop(pending);
      void read().catch(options.onError);
    });
  }

  function failed(error: unknown): void {
    if (ended) return;
    options.onError(error);
    if (active?.up !== true) {
      noConnection();
      if (active === undefined) state = { kind: "disconnected" };
    }
    retry(
      pending === undefined
        ? brokerRedialWaitMs(++failures, options.random ?? Math.random)
        : PATH_ASK_EVERY_MS,
      pending !== undefined
    );
  }

  function tell(choice: Extract<Choice, { kind: "unknown" | "unavailable" }>): void {
    const key = `${choice.kind}\u0000${choice.reason}`;
    if (told.has(key)) return;
    told.add(key);
    options.tell({
      kind: choice.kind,
      text: `No messages arrive now: ${choice.reason}. The session asks again by itself.`,
    });
  }

  function report(current: ActiveConnection, up: boolean): void {
    if (ended || active !== current || current.leaving) return;
    current.up = up;
    state = { kind: up ? "connected" : "connecting", path: current.path };
    if (up) {
      told.clear();
      failures = 0;
      finishSilence("recovered");
      if (!admitted) {
        admitted = true;
        options.broker?.admitted();
      }
    } else {
      noConnection();
    }
  }

  async function stopConnection(): Promise<void> {
    const previous = active;
    if (previous === undefined) return;
    previous.leaving = true;
    previous.up = false;
    previous.life.abort();
    noConnection();
    state = { kind: "switching", path: previous.path };
    const connection = await previous.opening;
    try {
      await connection?.close();
    } catch (error) {
      state = { kind: "close-failed", path: previous.path };
      throw error;
    }
    if (active === previous) active = undefined;
    state = { kind: "disconnected" };
  }

  function selected(snapshot: NatsToken, current: ActiveConnection): boolean {
    const choice = choiceOf(snapshot);
    return choice.kind === "path" && choice.path === current.path;
  }

  function functionsFor(current: ActiveConnection): NatsTokenFunctions | undefined {
    const broker = options.broker;
    if (broker === undefined) return undefined;
    return {
      tradeBeforeRedial: true,
      trade: async (signal, waitForReady) => {
        const signalFor = AbortSignal.any([
          current.life.signal,
          life.signal,
          ...(signal === undefined ? [] : [signal]),
        ]);
        signalFor.throwIfAborted();
        let snapshot: NatsToken;
        try {
          snapshot = await broker.trade(signalFor, waitForReady);
          signalFor.throwIfAborted();
        } catch (error) {
          if (!signalFor.aborted) options.onError(error);
          throw error;
        }
        if (active === current && !current.leaving && selected(snapshot, current)) {
          if (pending !== undefined) {
            pending = undefined;
            revision++;
            clearRetry();
          }
          return snapshot;
        }
        if (active === current && !current.leaving) void observe(snapshot).catch(options.onError);
        return untilReplaced(signalFor);
      },
      held: (session) => {
        if (ended || active !== current || current.leaving) return undefined;
        const snapshot = broker.held(session);
        return snapshot !== undefined && selected(snapshot, current) ? snapshot : undefined;
      },
      drop: (snapshot) => {
        if (ended || active !== current || current.leaving) return;
        report(current, false);
        broker.drop(snapshot);
        if (pending !== undefined) broker.drop(pending);
      },
    };
  }

  function connect(path: TransportPath): void {
    noConnection();
    const current: ActiveConnection = {
      path,
      life: new AbortController(),
      up: false,
      leaving: false,
      opening: Promise.resolve(undefined),
      connection: undefined,
    };
    active = current;
    state = { kind: "connecting", path };
    const input: TransportFactoryInput<Context> = {
      context: options.context,
      signal: current.life.signal,
      tokens: functionsFor(current),
      takes: () => knownTakes,
      connection: (up) => report(current, up),
    };
    current.opening = Promise.resolve()
      .then(() => (path === "native" ? options.startNative(input) : options.startRelay(input)))
      .then(
        (connection) => {
          current.connection = connection;
          connection.onOrder((order) => {
            if (!ended && active === current && current.up && !current.leaving) takeOrder?.(order);
          });
          return connection;
        },
        (error: unknown) => {
          if (active === current && !current.leaving) {
            active = undefined;
            failed(error);
          }
          return undefined;
        }
      );
  }

  async function apply(snapshot: NatsToken): Promise<void> {
    if (ended) return;
    const choice = choiceOf(snapshot);
    if (choice.kind === "path" && active?.path === choice.path && !active.leaving) {
      pending = undefined;
      clearRetry();
      return;
    }
    const unavailable =
      choice.kind === "path" && choice.path === "native"
        ? nativeUnavailable(options.capabilities)
        : undefined;
    const decision: Choice =
      unavailable === undefined ? choice : { kind: "unavailable", reason: unavailable };
    const waitingModes =
      decision.kind === "path" && decision.path === "native" && modes.kind === "pending";
    const pathlessNative =
      active?.path === "native" &&
      active.up &&
      snapshot.token.path === "" &&
      snapshot.token.pathProblem === "";
    if (active?.up && (decision.kind !== "path" || waitingModes || pathlessNative)) {
      retry(PATH_ASK_EVERY_MS, true);
      return;
    }
    await stopConnection();
    if (ended) return;
    if (waitingModes) {
      state = { kind: "waiting-modes", path: "native" };
      retry(PATH_ASK_EVERY_MS, true);
      return;
    }
    if (decision.kind !== "path") {
      state = { kind: decision.kind, reason: decision.reason };
      tell(decision);
      retry(PATH_ASK_EVERY_MS, true);
      return;
    }
    pending = undefined;
    clearRetry();
    connect(decision.path);
  }

  function observe(snapshot: NatsToken): Promise<void> {
    pending = snapshot;
    const seen = ++revision;
    return serial(async () => {
      if (seen !== revision || ended) return;
      try {
        await apply(snapshot);
      } catch (error) {
        options.onError(error);
        retry(brokerRedialWaitMs(++failures, options.random ?? Math.random), false);
      }
    });
  }

  async function read(): Promise<void> {
    if (ended) return;
    const broker = options.broker;
    if (broker === undefined) {
      await serial(async () => {
        if (!ended && active === undefined) connect("relay");
      });
      return;
    }
    try {
      const snapshot = await broker.trade(life.signal, true);
      if (!ended) await observe(snapshot);
    } catch (error) {
      failed(error);
    }
  }

  return {
    start: async () => {
      if (started || ended) return;
      started = true;
      noConnection();
      await read();
      await active?.opening;
    },
    setDeliveryModes: async (next) => {
      if (ended) return;
      modes = next;
      if (next.kind === "known") knownTakes = next.takes;
      if (started && next.kind === "known" && pending !== undefined && active?.path !== "native") {
        await observe(pending);
        await active?.opening;
      }
    },
    status: () => state,
    sendFrame: (frame) =>
      !ended && active?.up === true && !active.leaving
        ? (active.connection?.sendFrame(frame) ?? false)
        : false,
    onOrder: (take) => {
      takeOrder = take;
    },
    close: () => {
      if (closing !== undefined) return closing;
      ended = true;
      life.abort();
      finishSilence("ended");
      clearRetry();
      const work = serial(async () => {
        await stopConnection();
        state = { kind: "closed" };
      });
      closing = work;
      void work.catch(() => {
        if (closing === work) closing = undefined;
      });
      return work;
    },
  };
}
