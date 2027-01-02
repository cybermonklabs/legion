import { PATH_ASK_EVERY_MS, sleep } from "@legion/cipher-client/token-client";
import { PATH_ANOTHER_LIST, PATH_OLD_ENDED } from "@legion/cipher-client/wire";
import type { DeliveryCapability } from "@legion/contracts";
import { inboundTimestamp } from "../delivery";
import type { PathServers, RelayAlone } from "../envoy-settings";
import { LoggableError, messageFor } from "../errors";
import { brokerRedialWaitMs, type NatsServers } from "../nats-connection";
import {
  type NatsToken,
  type NatsTokenFunctions,
  tokenNotReady,
  untilReplaced,
} from "../nats-credential";
import type { OnPath } from "./path-loss";
import type { TakeOrder } from "./session-mail";

export type TransportPath = "relay" | "native";

export interface NativePathCapabilities {
  readonly durableRecords: boolean;
  readonly confirmsDurableWrites: boolean;
  readonly removalRequestsAndReports: boolean;
  readonly library: {
    readonly roleMail: boolean;
    readonly sessionMailR7ToR11: boolean;
  };
  readonly listenerSocket: boolean;
  readonly takesBackQueued: boolean;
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
  if (!capabilities.takesBackQueued) {
    return (
      "this host cannot take back a message already queued for agent input; " +
      "use relay delivery or a host that supports taking it back"
    );
  }
  return undefined;
}

const NO_NATIVE_SERVER =
  "this host has no server for Envoy's native path (envoy.nativeNatsUrls, ENVOY_NATIVE_NATS_URL)";

function nativeServers(
  capabilities: NativePathCapabilities,
  { native }: PathServers
): NatsServers | { readonly unavailable: string } {
  const unavailable = nativeUnavailable(capabilities);
  if (unavailable !== undefined) return { unavailable };
  return native ?? { unavailable: NO_NATIVE_SERVER };
}

export const REPLACES_MAX = 16;

export const canGoNative = (capabilities: NativePathCapabilities, servers: PathServers): boolean =>
  !("unavailable" in nativeServers(capabilities, servers));

export function tokenPathRequest(input: {
  readonly capabilities: NativePathCapabilities;
  readonly servers: PathServers;
  readonly firstConnectionStands: boolean;
  readonly replaced: readonly TokenReplacement[];
}): TokenPathRequest {
  const paths: TokenPathRequest["paths"] = canGoNative(input.capabilities, input.servers)
    ? ["legacy", "native"]
    : ["legacy"];
  if (input.firstConnectionStands) return { paths };
  const replaces: string[] = [];
  for (const replacement of input.replaced) {
    if (replacement.answer !== undefined) continue;
    replaces.push(replacement.session);
    if (replaces.length === REPLACES_MAX) break;
  }
  return replaces.length === 0 ? { paths } : { paths, replaces };
}

export type DeliveryModes =
  | { readonly kind: "pending" }
  | { readonly kind: "known"; readonly takes: readonly DeliveryCapability[] };

export interface TransportConnection {
  close(): Promise<void>;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: TakeOrder): void;
}

export interface TransportBroker extends NatsTokenFunctions {
  admitted(): void;
  whyNone?(): unknown;
}

export interface TransportFactoryInput<Context> {
  readonly servers: NatsServers;
  readonly signal: AbortSignal;
  readonly tokens: NatsTokenFunctions | undefined;
  readonly context: Context;
  readonly takes: () => readonly DeliveryCapability[];
  readonly connection: (up: boolean) => void;
}

export interface PathNotice {
  readonly kind: "unknown" | "unavailable" | "silent" | "recovered";
  readonly text: string;
}

export type TransportPathStatus =
  | { readonly kind: "disconnected"; readonly reason?: string | undefined }
  | { readonly kind: "closed" }
  | {
      readonly kind: "connecting" | "connected" | "switching" | "close-failed";
      readonly path: TransportPath;
    }
  | { readonly kind: "waiting-modes"; readonly path: "native" }
  | { readonly kind: "unknown" | "unavailable"; readonly reason: string };

export function noPathYet(status: TransportPathStatus | undefined): LoggableError {
  const reason = status !== undefined && "reason" in status ? status.reason : undefined;
  const why = reason === undefined ? "" : `: ${reason}`;
  return new LoggableError(`this session has no path to Envoy yet${why}`);
}

export interface TransportPathOptions<Context> {
  readonly context: Context;
  readonly capabilities: NativePathCapabilities;
  readonly servers: PathServers;
  readonly firstConnectionStands: boolean;
  readonly deliveryModes: DeliveryModes;
  readonly broker?: TransportBroker;
  readonly startRelay: (input: TransportFactoryInput<Context>) => Promise<TransportConnection>;
  readonly startNative: (input: TransportFactoryInput<Context>) => Promise<TransportConnection>;
  readonly tell: (notice: PathNotice) => void;
  readonly onPath: OnPath;
  readonly onError: (error: unknown) => void;
  readonly random?: () => number;
}

export interface TransportPathController {
  start(): Promise<void>;
  setDeliveryModes(modes: DeliveryModes): Promise<void>;
  status(): TransportPathStatus;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: TakeOrder): void;
  close(): Promise<void>;
}

interface ActiveConnection {
  readonly path: TransportPath;
  readonly life: AbortController;
  opening: Promise<void>;
  handle: TransportConnection | undefined;
  up: boolean;
  closeFailed: boolean;
}

interface TransportSilence {
  readonly since: number;
  readonly due: number;
  told: boolean;
  cancel: (() => void) | undefined;
}

interface PathChoice {
  readonly kind: "path";
  readonly path: TransportPath;
  readonly servers: NatsServers;
}

type Choice =
  | PathChoice
  | Extract<TransportPathStatus, { readonly kind: "waiting-modes" | "unknown" | "unavailable" }>;

function reportPath({ session, token: { path, pathPlace } }: NatsToken, onPath: OnPath): void {
  if (path === "native" || path === "legacy")
    onPath(session, path === "native" ? "native" : "relay", pathPlace);
}

const SHORT_REASON = /^[a-z0-9_]{1,32}$/;

function unusable(missing: string, pathProblem: string): Choice {
  const said = SHORT_REASON.test(pathProblem) ? ` (${pathProblem})` : "";
  return { kind: "unknown", reason: `Envoy's sign-in does not say ${missing}${said}` };
}

interface Ways {
  readonly relay: PathChoice;
  readonly native: NatsServers | { readonly unavailable: string };
}

function choose(
  answer: NatsToken,
  { relay, native }: Ways,
  takes: readonly DeliveryCapability[] | undefined
): Choice {
  const { path, pathProblem, authority } = answer.token;
  if (path === "legacy" || (path === "" && pathProblem === "")) return relay;
  if (path === "" && pathProblem === PATH_OLD_ENDED) return PATH_HAS_ENDED;
  if (path !== "native") return unusable("on which path this session is", pathProblem);
  if (authority === null) return unusable("what this session may see", pathProblem);
  if ("unavailable" in native) return { kind: "unavailable", reason: native.unavailable };
  return takes === undefined
    ? { kind: "waiting-modes", path: "native" }
    : { kind: "path", path: "native", servers: native };
}

const PATH_HAS_ENDED: Choice = {
  kind: "unknown",
  reason: `Envoy has ended the mail path of this session (${PATH_OLD_ENDED}), and only a new session gets messages`,
};

const ARRIVE_AGAIN = "Messages arrive again.";

function noMessagesNow(reason: string): string {
  return `No messages arrive now: ${reason}. The session asks again by itself.`;
}

const isAlive = ({ token }: NatsToken): boolean => token.expiresAt.getTime() > Date.now();

export function relayAlone(host: {
  readonly tell: (text: string) => void;
  readonly wasNative: () => Promise<boolean>;
  readonly onPath: OnPath;
  readonly waits: boolean;
}): RelayAlone {
  return ({ servers, nativeLeftOut, named, silent }) => {
    const ways: Ways = {
      relay: { kind: "path", path: "relay", servers },
      native: { unavailable: nativeLeftOut ?? NO_NATIVE_SERVER },
    };
    let standing: NatsToken | undefined;
    let told: { readonly session: string; readonly text: string } | undefined;
    let pathless: { readonly answer: NatsToken; readonly askedAgainAt: number } | undefined;
    let standIn: { readonly of: string; readonly token: NatsToken } | undefined;
    let refusedFor: string | undefined;
    const tell = (session: string, text: string): void => {
      if (told?.session === session && told.text === text) return;
      if (standing?.session === session && isAlive(standing)) return;
      told = { session, text };
      host.tell(text);
    };
    const isStandIn = (token: NatsToken): boolean =>
      standIn?.token.token.accessToken === token.token.accessToken;
    const silentFor = async (
      { session, token: { accessToken, path } }: NatsToken,
      signal: AbortSignal | undefined,
      waitForReady: boolean | undefined
    ): Promise<NatsToken | undefined> => {
      if (path !== "" || refusedFor === session) return undefined;
      if (standIn?.of === accessToken) return silent.held(session);
      if (await host.wasNative().catch(() => false)) return undefined;
      const token = await silent.trade(signal, waitForReady);
      standIn = { of: accessToken, token };
      return token;
    };
    return {
      async trade(signal, waitForReady) {
        for (;;) {
          if (pathless !== undefined && Date.now() >= pathless.askedAgainAt) {
            named.drop(pathless.answer);
            pathless = undefined;
          }
          const answer = await named.trade(signal, waitForReady);
          reportPath(answer, host.onPath);
          const choice = choose(answer, ways, undefined);
          if (!("reason" in choice)) {
            pathless = undefined;
            refusedFor = undefined;
            return answer;
          }
          const relayToken = await silentFor(answer, signal, waitForReady);
          if (relayToken !== undefined) return relayToken;
          if (pathless?.answer.token.accessToken !== answer.token.accessToken) {
            pathless = { answer, askedAgainAt: Date.now() + PATH_ASK_EVERY_MS };
          }
          tell(answer.session, noMessagesNow(choice.reason));
          const isWaiting = host.waits && waitForReady === true;
          if (isWaiting) await sleep(pathless.askedAgainAt - Date.now(), signal);
          if (!isWaiting || signal?.aborted === true) throw new LoggableError(choice.reason);
        }
      },
      held(session) {
        const answer = named.held(session);
        if (answer === undefined || !("reason" in choose(answer, ways, undefined))) return answer;
        return standIn?.of === answer.token.accessToken && refusedFor !== session
          ? silent.held(session)
          : undefined;
      },
      drop(token) {
        named.drop(token);
        silent.drop(token);
      },
      stood(token) {
        standing = token;
        if (isStandIn(token)) refusedFor = undefined;
        if (told?.session === token.session) host.tell(ARRIVE_AGAIN);
        told = undefined;
      },
      refused(token) {
        standing = undefined;
        if (isStandIn(token) && isAlive(token)) refusedFor = token.session;
      },
    };
  };
}

function hasAnotherListOfSameHolder({ token }: NatsToken): boolean {
  const { path, pathProblem, listDiffers } = token;
  return (
    path === "native" &&
    pathProblem === PATH_ANOTHER_LIST &&
    listDiffers !== "" &&
    !listDiffers.split(" ").includes("identity")
  );
}

function areOfSameHolder(one: NatsToken, other: NatsToken): boolean {
  return (
    one.session === other.session &&
    one.token.authority?.on_behalf_of === other.token.authority?.on_behalf_of
  );
}

function scheduleTimer(delayMs: number, run: () => void): () => void {
  const timer = setTimeout(run, delayMs);
  timer.unref?.();
  return () => clearTimeout(timer);
}

export function createTransportPath<Context>(
  options: TransportPathOptions<Context>
): TransportPathController {
  const ways: Ways = {
    relay: { kind: "path", path: "relay", servers: options.servers.relay },
    native: nativeServers(options.capabilities, options.servers),
  };
  let takes = options.deliveryModes.kind === "known" ? options.deliveryModes.takes : undefined;
  let active: ActiveConnection | undefined;
  let newest: NatsToken | undefined;
  const stood = new Map<string, NatsToken>();
  let lastAdmitted: NatsToken | undefined;
  let stoodInFor: NatsToken | undefined;
  let admitted = options.firstConnectionStands;
  let started = false;
  let tail = Promise.resolve();
  let closing: Promise<void> | undefined;
  let cancelRetry: (() => void) | undefined;
  let failures = 0;
  let takeOrder: TakeOrder | undefined;
  let downSince: number | undefined;
  let silence: TransportSilence | undefined;
  const life = new AbortController();
  const told = new Set<string>();

  const choiceOf = (answer: NatsToken): Choice => choose(answer, ways, takes);

  function selects(answer: NatsToken, path: TransportPath | undefined): boolean {
    const choice = choiceOf(answer);
    return choice.kind === "path" && (path === undefined || choice.path === path);
  }

  function isUp(connection: ActiveConnection | undefined): boolean {
    return connection?.up === true && !connection.life.signal.aborted;
  }

  function noTransport(): void {
    if (life.signal.aborted) return;
    const at = Date.now();
    downSince ??= at;
    silence ??= { since: downSince, due: at + 120_000, told: false, cancel: undefined };
    const episode = silence;
    if (episode.told || episode.cancel !== undefined) return;
    episode.cancel = scheduleTimer(Math.max(0, episode.due - at), () => {
      episode.cancel = undefined;
      if (told.size > 0 || active?.life.signal.aborted === false) return;
      episode.told = true;
      options.tell({
        kind: "silent",
        text: `No messages have reached this session since ${inboundTimestamp(episode.since)}. It tries again by itself.`,
      });
    });
  }

  function endSilence(): void {
    silence?.cancel?.();
    silence = undefined;
  }

  function clearRetry(): void {
    cancelRetry?.();
    cancelRetry = undefined;
  }

  function retry(delayMs: number): void {
    if (life.signal.aborted || cancelRetry !== undefined) return;
    cancelRetry = scheduleTimer(delayMs, () => {
      cancelRetry = undefined;
      if (active?.life.signal.aborted === true) {
        void settle();
        return;
      }
      if (newest !== undefined && !selects(newest, active?.path)) options.broker?.drop(newest);
      void ask();
    });
  }

  function failed(error: unknown): void {
    if (life.signal.aborted) return;
    options.onError(error);
    retry(brokerRedialWaitMs(++failures, options.random ?? Math.random));
  }

  function tell({ kind, reason }: Extract<Choice, { readonly reason: string }>): void {
    const text = noMessagesNow(reason);
    if (told.has(text)) return;
    told.add(text);
    options.tell({ kind, text });
  }

  function report(current: ActiveConnection, up: boolean): void {
    if (current.life.signal.aborted) return;
    current.up = up;
    if (!up) {
      downSince ??= Date.now();
      return;
    }
    told.clear();
    failures = 0;
    downSince = undefined;
    const wasTold = silence?.told === true;
    endSilence();
    if (wasTold) options.tell({ kind: "recovered", text: ARRIVE_AGAIN });
    if (!admitted) {
      admitted = true;
      options.broker?.admitted();
    }
  }

  function keep(answer: NatsToken): void {
    newest = answer;
    reportPath(answer, options.onPath);
  }

  function take(answer: NatsToken, path: TransportPath): boolean {
    keep(answer);
    const isSelected = selects(answer, path);
    if (isSelected) clearRetry();
    else void settle();
    return isSelected;
  }

  function toPresent(answer: NatsToken): NatsToken {
    if (lastAdmitted === undefined || isUp(active) || !hasAnotherListOfSameHolder(answer)) {
      return answer;
    }
    if (!isAlive(lastAdmitted) || !areOfSameHolder(lastAdmitted, answer)) return answer;
    stoodInFor = answer;
    return lastAdmitted;
  }

  function newAnswer(
    broker: TransportBroker,
    signal: AbortSignal,
    waitForReady: boolean | undefined
  ): Promise<NatsToken> {
    if (!isUp(active)) {
      for (const token of stood.values()) broker.drop(token);
      stood.clear();
    }
    return broker.trade(signal, waitForReady);
  }

  function functionsFor(current: ActiveConnection, broker: TransportBroker): NatsTokenFunctions {
    const { signal: ended } = current.life;
    return {
      tradeBeforeRedial: true,
      trade: async (signal, waitForReady) => {
        const until = signal === undefined ? ended : AbortSignal.any([ended, signal]);
        until.throwIfAborted();
        let answer: NatsToken;
        try {
          answer = await newAnswer(broker, until, waitForReady);
          until.throwIfAborted();
        } catch (error) {
          if (!until.aborted) options.onError(error);
          throw error;
        }
        return take(answer, current.path)
          ? toPresent(answer)
          : untilReplaced(until, "this connection cannot use the session's token answer");
      },
      held: (session) => {
        if (ended.aborted) return undefined;
        const answer = broker.held(session);
        if (answer === undefined || !take(answer, current.path)) return undefined;
        return stood.has(answer.token.accessToken) && !isUp(active) ? undefined : toPresent(answer);
      },
      drop: (token) => {
        if (ended.aborted) return;
        broker.drop(token);
        if (newest !== undefined && !selects(newest, current.path)) broker.drop(newest);
      },
      stood: (token) => {
        if (ended.aborted) return;
        for (const [accessToken, previous] of stood) {
          if (previous.token.expiresAt.getTime() <= Date.now()) stood.delete(accessToken);
        }
        stood.set(token.token.accessToken, token);
        if (stoodInFor !== undefined) stood.set(stoodInFor.token.accessToken, stoodInFor);
        if (current.path === "native") lastAdmitted = token;
      },
      refused: (token) => {
        if (ended.aborted) return;
        if (lastAdmitted?.token.accessToken === token.token.accessToken) lastAdmitted = undefined;
      },
    };
  }

  async function open(current: ActiveConnection, servers: NatsServers): Promise<void> {
    const input: TransportFactoryInput<Context> = {
      context: options.context,
      servers,
      signal: current.life.signal,
      tokens: options.broker && functionsFor(current, options.broker),
      takes: () => takes ?? [],
      connection: (up) => report(current, up),
    };
    try {
      current.handle = await (current.path === "native"
        ? options.startNative(input)
        : options.startRelay(input));
      if (current.life.signal.aborted) return;
      current.handle.onOrder((order, reply) =>
        isUp(current) ? takeOrder?.(order, reply) : undefined
      );
      if (silence?.told === false) endSilence();
    } catch (error) {
      if (current.life.signal.aborted) return;
      current.life.abort();
      failed(error);
      tail = tail.then(() => leave(current)).catch(failed);
    }
  }

  function connect({ path, servers }: PathChoice): void {
    if (path === "relay" && silence?.told === false) endSilence();
    const current: ActiveConnection = {
      path,
      life: new AbortController(),
      opening: Promise.resolve(),
      handle: undefined,
      up: false,
      closeFailed: false,
    };
    active = current;
    current.opening = open(current, servers);
  }

  async function leave(current: ActiveConnection): Promise<void> {
    if (active !== current) return;
    current.life.abort();
    current.closeFailed = false;
    noTransport();
    await current.opening;
    try {
      await current.handle?.close();
    } catch (error) {
      current.closeFailed = true;
      throw error;
    }
    active = undefined;
  }

  async function reconcile(): Promise<void> {
    while (!life.signal.aborted) {
      const choice: Choice | undefined =
        options.broker === undefined ? ways.relay : newest && choiceOf(newest);
      if (choice === undefined) return;
      if (active === undefined) {
        if (choice.kind === "path") {
          clearRetry();
          connect(choice);
          return;
        }
        retry(PATH_ASK_EVERY_MS);
        if (choice.kind !== "waiting-modes") tell(choice);
        return;
      }
      if (!active.life.signal.aborted) {
        if (choice.kind === "path" && choice.path === active.path) {
          clearRetry();
          return;
        }
        if (active.up && (choice.kind !== "path" || newest?.token.path === "")) {
          retry(PATH_ASK_EVERY_MS);
          return;
        }
      }
      clearRetry();
      try {
        await leave(active);
      } catch (error) {
        failed(error);
        return;
      }
    }
  }

  function settle(): Promise<void> {
    tail = tail.then(reconcile).catch(options.onError);
    return tail;
  }

  async function ask(): Promise<void> {
    if (options.broker !== undefined) {
      try {
        keep(await newAnswer(options.broker, life.signal, true));
      } catch (error) {
        failed(error);
        return;
      }
    }
    await settle();
  }

  return {
    start: async () => {
      if (started || life.signal.aborted) return;
      started = true;
      noTransport();
      await ask();
      await active?.opening;
    },
    setDeliveryModes: async (modes) => {
      if (life.signal.aborted || modes.kind === "pending") return;
      const wereKnown = takes !== undefined;
      takes = modes.takes;
      if (wereKnown || !started) return;
      await settle();
      await active?.opening;
    },
    status: () => {
      if (active !== undefined) {
        const { path, life: own, up, closeFailed } = active;
        if (own.signal.aborted) return { kind: closeFailed ? "close-failed" : "switching", path };
        return { kind: up ? "connected" : "connecting", path };
      }
      if (life.signal.aborted) return { kind: "closed" };
      const choice = newest && choiceOf(newest);
      if (choice !== undefined && choice.kind !== "path") return choice;
      const failure = options.broker?.whyNone?.();
      return failure === undefined
        ? { kind: "disconnected" }
        : { kind: "disconnected", reason: messageFor(tokenNotReady(failure)) };
    },
    sendFrame: (frame) => isUp(active) && (active?.handle?.sendFrame(frame) ?? false),
    onOrder: (take) => {
      takeOrder = take;
    },
    close: () => {
      if (closing !== undefined) return closing;
      life.abort();
      active?.life.abort();
      endSilence();
      clearRetry();
      const work = tail.then(async () => {
        if (active !== undefined) await leave(active);
      });
      closing = work;
      tail = work.catch((error: unknown) => {
        closing = undefined;
        options.onError(error);
      });
      return work;
    },
  };
}
