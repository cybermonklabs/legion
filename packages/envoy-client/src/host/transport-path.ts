import { PATH_ASK_EVERY_MS } from "@legion/cipher-client/token-client";
import { PATH_ANOTHER_LIST } from "@legion/cipher-client/wire";
import type { DeliveryCapability } from "@legion/contracts";
import { inboundTimestamp } from "../delivery";
import { LoggableError, messageFor } from "../errors";
import { brokerRedialWaitMs, type NatsServers } from "../nats-connection";
import {
  type NatsToken,
  type NatsTokenFunctions,
  tokenNotReady,
  untilReplaced,
} from "../nats-credential";
import type { TakeOrder } from "./session-mail";

export interface NativePathCapabilities {
  readonly durableRecords: boolean;
  readonly confirmsDurableWrites: boolean;
  readonly removalRequestsAndReports: boolean;
  readonly library: {
    readonly roleMail: boolean;
    readonly sessionMailR7ToR11: boolean;
  };
  readonly takesBackQueued: boolean;
}

export interface TokenReplacement {
  readonly session: string;
  readonly answer?: unknown;
}

export interface TokenPathRequest {
  readonly paths: readonly ["native"];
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
  if (!capabilities.takesBackQueued) {
    return (
      "this host cannot take back a message already queued for agent input; " +
      "use a host that supports taking it back"
    );
  }
  return undefined;
}

export const canGoNative = (capabilities: NativePathCapabilities): boolean =>
  nativeUnavailable(capabilities) === undefined;

export const REPLACES_MAX = 16;
export function tokenPathRequest(input: {
  readonly firstConnectionStands: boolean;
  readonly replaced: readonly TokenReplacement[];
}): TokenPathRequest {
  const paths: TokenPathRequest["paths"] = ["native"];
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
  readonly tokens: NatsTokenFunctions;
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
      readonly kind: "connecting" | "connected" | "switching" | "close-failed" | "waiting-modes";
    }
  | { readonly kind: "unknown" | "unavailable"; readonly reason: string };

export function noPathYet(status: TransportPathStatus | undefined): LoggableError {
  const reason = status !== undefined && "reason" in status ? status.reason : undefined;
  const why = reason === undefined ? "" : `: ${reason}`;
  return new LoggableError(`this session has no path to Envoy yet${why}`);
}

export interface TransportPathOptions<Context> {
  readonly context: Context;
  readonly capabilities: NativePathCapabilities;
  readonly servers: NatsServers;
  readonly firstConnectionStands: boolean;
  readonly deliveryModes: DeliveryModes;
  readonly broker: TransportBroker;
  readonly startNative: (input: TransportFactoryInput<Context>) => Promise<TransportConnection>;
  readonly tell: (notice: PathNotice) => void;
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

type Choice =
  | { readonly kind: "path" }
  | Extract<TransportPathStatus, { readonly reason: string }>
  | { readonly kind: "waiting-modes" };

const SHORT_REASON = /^[a-z0-9_]{1,32}$/;

function unusable(missing: string, pathProblem: string): Choice {
  const said = SHORT_REASON.test(pathProblem) ? ` (${pathProblem})` : "";
  return { kind: "unknown", reason: `Envoy's sign-in does not say ${missing}${said}` };
}

const OLD_PATH =
  "this session stands on Envoy's old path, through the listener, which this version cannot read";

function choose(answer: NatsToken, takes: readonly DeliveryCapability[] | undefined): Choice {
  const { path, pathProblem, authority } = answer.token;
  if (path === "legacy") return { kind: "unavailable", reason: OLD_PATH };
  if (path !== "native") return unusable("on which path this session is", pathProblem);
  if (authority === null) return unusable("what this session may see", pathProblem);
  return takes === undefined ? { kind: "waiting-modes" } : { kind: "path" };
}

const ARRIVE_AGAIN = "Messages arrive again.";

function noMessagesNow(reason: string): string {
  return `No messages arrive now: ${reason}. The session asks again by itself.`;
}

function oldPathWords(session: string): string {
  return (
    `Receiving is off: ${OLD_PATH}. Have the session moved to the native path ` +
    `(\`envoy-admin session move ${session} --to native\`), or install the older version of this ` +
    "plugin. Sending still works. The session asks again by itself."
  );
}

const isAlive = ({ token }: NatsToken): boolean => token.expiresAt.getTime() > Date.now();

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
  const unavailable = nativeUnavailable(options.capabilities);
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

  const choiceOf = (answer: NatsToken): Choice => choose(answer, takes);

  const selects = (answer: NatsToken): boolean => choiceOf(answer).kind === "path";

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
      if (newest !== undefined && !selects(newest)) options.broker.drop(newest);
      void ask();
    });
  }

  function failed(error: unknown): void {
    if (life.signal.aborted) return;
    options.onError(error);
    retry(brokerRedialWaitMs(++failures, options.random ?? Math.random));
  }

  function tell({ kind, reason }: Extract<Choice, { readonly reason: string }>): void {
    const text =
      newest?.token.path === "legacy" ? oldPathWords(newest.session) : noMessagesNow(reason);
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
      options.broker.admitted();
    }
  }

  function take(answer: NatsToken): boolean {
    newest = answer;
    const isSelected = selects(answer);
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
        return take(answer)
          ? toPresent(answer)
          : untilReplaced(until, "this connection cannot use the session's token answer");
      },
      held: (session) => {
        if (ended.aborted) return undefined;
        const answer = broker.held(session);
        if (answer === undefined || !take(answer)) return undefined;
        return stood.has(answer.token.accessToken) && !isUp(active) ? undefined : toPresent(answer);
      },
      drop: (token) => {
        if (ended.aborted) return;
        broker.drop(token);
        if (newest !== undefined && !selects(newest)) broker.drop(newest);
      },
      stood: (token) => {
        if (ended.aborted) return;
        for (const [accessToken, previous] of stood) {
          if (previous.token.expiresAt.getTime() <= Date.now()) stood.delete(accessToken);
        }
        stood.set(token.token.accessToken, token);
        if (stoodInFor !== undefined) stood.set(stoodInFor.token.accessToken, stoodInFor);
        lastAdmitted = token;
      },
      refused: (token) => {
        if (ended.aborted) return;
        if (lastAdmitted?.token.accessToken === token.token.accessToken) lastAdmitted = undefined;
      },
    };
  }

  async function open(current: ActiveConnection): Promise<void> {
    const input: TransportFactoryInput<Context> = {
      context: options.context,
      servers: options.servers,
      signal: current.life.signal,
      tokens: functionsFor(current, options.broker),
      takes: () => takes ?? [],
      connection: (up) => report(current, up),
    };
    try {
      current.handle = await options.startNative(input);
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

  function connect(): void {
    const current: ActiveConnection = {
      life: new AbortController(),
      opening: Promise.resolve(),
      handle: undefined,
      up: false,
      closeFailed: false,
    };
    active = current;
    current.opening = open(current);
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
      const choice = newest && choiceOf(newest);
      if (choice === undefined) return;
      if (active === undefined) {
        if (choice.kind === "path") {
          clearRetry();
          connect();
          return;
        }
        retry(PATH_ASK_EVERY_MS);
        if (choice.kind !== "waiting-modes") tell(choice);
        return;
      }
      if (!active.life.signal.aborted) {
        if (choice.kind === "path") {
          clearRetry();
          return;
        }
        if (active.up && newest?.token.path !== "legacy") {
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
    try {
      newest = await newAnswer(options.broker, life.signal, true);
    } catch (error) {
      failed(error);
      return;
    }
    await settle();
  }

  return {
    start: async () => {
      if (started || life.signal.aborted) return;
      started = true;
      if (unavailable !== undefined) {
        options.tell({ kind: "unavailable", text: `No messages arrive: ${unavailable}.` });
        return;
      }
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
        const { life: own, up, closeFailed } = active;
        if (own.signal.aborted) return { kind: closeFailed ? "close-failed" : "switching" };
        return { kind: up ? "connected" : "connecting" };
      }
      if (life.signal.aborted) return { kind: "closed" };
      if (unavailable !== undefined) return { kind: "unavailable", reason: unavailable };
      const choice = newest && choiceOf(newest);
      if (choice !== undefined && choice.kind !== "path") return choice;
      const failure = options.broker.whyNone?.();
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
