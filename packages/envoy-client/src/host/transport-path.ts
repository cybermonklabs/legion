import { type BrokerToken, PATH_ASK_EVERY_MS } from "@legion/cipher-client/token-client";
import type { DeliveryCapability } from "@legion/contracts";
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
    return "native delivery on Codex awaits its take-back check or a person's decision";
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

export interface PathToken {
  readonly token: Pick<BrokerToken, "path" | "pathProblem" | "authority">;
}

export type DeliveryModes =
  | { readonly kind: "pending" }
  | { readonly kind: "known"; readonly takes: readonly DeliveryCapability[] };

export interface TransportConnection<Token extends PathToken> {
  readonly ready: Promise<void>;
  readonly closed: Promise<unknown>;
  close(): Promise<void>;
  updateToken(token: Token): void | Promise<void>;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: (order: Uint8Array) => void): void;
}

export interface TransportBroker<Token extends PathToken> {
  read(request: TokenPathRequest, signal: AbortSignal, fresh: boolean): Promise<Token>;
  admitted(): void;
}

export interface TransportListener {
  listSessions(input?: ListSessionsInput): Promise<readonly SessionInfo[]>;
}

export interface PathNotice {
  readonly kind: "unknown" | "unavailable";
  readonly text: string;
}

export type TransportPathStatus =
  | { readonly kind: "disconnected" | "closed" }
  | { readonly kind: "connecting" | "connected" | "switching"; readonly path: TransportPath }
  | { readonly kind: "waiting-modes"; readonly path: "native" }
  | { readonly kind: "unknown" | "unavailable"; readonly reason: string };

export interface TransportPathOptions<
  Token extends PathToken,
  Context,
  Listener extends TransportListener,
> {
  readonly context: Context;
  readonly capabilities: NativePathCapabilities;
  readonly firstConnectionStands: boolean;
  readonly replaced: readonly TokenReplacement[];
  readonly deliveryModes: DeliveryModes;
  readonly broker?: TransportBroker<Token>;
  readonly startRelay: (input: {
    readonly signal: AbortSignal;
    readonly token: Token | undefined;
    readonly context: Context;
  }) => Promise<TransportConnection<Token>>;
  readonly startNative: (input: {
    readonly token: Token;
    readonly signal: AbortSignal;
    readonly context: Context;
    readonly takes: readonly DeliveryCapability[];
  }) => Promise<TransportConnection<Token>>;
  readonly listener: Listener;
  readonly isNativeSession: (session: SessionInfo) => boolean;
  readonly tell: (notice: PathNotice) => void;
  readonly onError: (error: unknown) => void;
  readonly scheduleRetry?: (retry: () => void) => () => void;
}

export interface TransportSessionList {
  readonly sessions: readonly SessionInfo[];
  readonly notice?: string;
}

export interface TransportPathController<Listener extends TransportListener> {
  readonly listener: Listener;
  start(): Promise<void>;
  renew(): Promise<void>;
  reconnect(): Promise<void>;
  setDeliveryModes(modes: DeliveryModes): Promise<void>;
  status(): TransportPathStatus;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: (order: Uint8Array) => void): void;
  listSessions(input?: ListSessionsInput): Promise<TransportSessionList>;
  close(): Promise<void>;
}

interface ActiveConnection<Token extends PathToken> {
  readonly path: TransportPath;
  readonly connection: TransportConnection<Token>;
  delivering: boolean;
}

function schedulePathRetry(retry: () => void): () => void {
  const timer = setTimeout(retry, PATH_ASK_EVERY_MS);
  timer.unref();
  return () => clearTimeout(timer);
}

export function createTransportPath<
  Token extends PathToken,
  Context,
  Listener extends TransportListener,
>(options: TransportPathOptions<Token, Context, Listener>): TransportPathController<Listener> {
  let state: TransportPathStatus = { kind: "disconnected" };
  let active: ActiveConnection<Token> | undefined;
  let modes = options.deliveryModes;
  let firstConnectionStands = options.firstConnectionStands;
  let ended = false;
  const lifetime = new AbortController();
  let started = false;
  let tail = Promise.resolve();
  let closing: Promise<void> | undefined;
  let cancelRetry: (() => void) | undefined;
  let takeOrder: ((order: Uint8Array) => void) | undefined;
  const told = new Set<string>();
  const schedule = options.scheduleRetry ?? schedulePathRetry;

  function serial(run: () => Promise<void>): Promise<void> {
    const work = tail.then(run);
    tail = work.catch(() => {
      if (!ended) retry();
    });
    return work;
  }

  function clearRetry(): void {
    cancelRetry?.();
    cancelRetry = undefined;
  }

  function retry(): void {
    if (ended || cancelRetry !== undefined) return;
    cancelRetry = schedule(() => {
      cancelRetry = undefined;
      void serial(() => select("renew")).catch(options.onError);
    });
  }

  function tell(kind: PathNotice["kind"], reason: string, text: string): void {
    const key = `${kind}\u0000${reason}`;
    if (told.has(key)) return;
    told.add(key);
    options.tell({ kind, text });
  }

  async function stopConnection(): Promise<void> {
    const previous = active;
    if (previous === undefined) return;
    previous.delivering = false;
    state = { kind: "switching", path: previous.path };
    await previous.connection.close();
    if (active === previous) active = undefined;
    state = { kind: "disconnected" };
  }

  async function unknown(reason: string, missing: "path" | "rights"): Promise<void> {
    await stopConnection();
    if (ended) return;
    state = { kind: "unknown", reason };
    const what = missing === "path" ? "on which path this session is" : "what this session may see";
    tell(
      "unknown",
      reason,
      `No messages arrive now: Envoy's sign-in does not say ${what} (${reason}). ` +
        "The session asks again by itself."
    );
    retry();
  }

  async function unavailable(reason: string): Promise<void> {
    await stopConnection();
    if (ended) return;
    state = { kind: "unavailable", reason };
    tell(
      "unavailable",
      reason,
      `No messages arrive now: ${reason}. Neither transport was started.`
    );
    retry();
  }

  async function connect(path: TransportPath, token: Token | undefined): Promise<void> {
    if (active?.delivering && active.path === path && token !== undefined) {
      await active.connection.updateToken(token);
      return;
    }
    if (active?.delivering && active.path === path && token === undefined) return;
    await stopConnection();
    if (ended) return;
    if (path === "native" && modes.kind === "pending") {
      state = { kind: "waiting-modes", path };
      return;
    }
    state = { kind: "switching", path };
    let connection: TransportConnection<Token>;
    try {
      if (path === "native") {
        if (token === undefined || modes.kind !== "known") {
          throw new Error("native transport requires a token and known delivery modes");
        }
        connection = await options.startNative({
          token,
          context: options.context,
          takes: modes.takes,
          signal: lifetime.signal,
        });
      } else {
        connection = await options.startRelay({
          token,
          context: options.context,
          signal: lifetime.signal,
        });
      }
    } catch (error) {
      state = { kind: "disconnected" };
      throw error;
    }
    const current: ActiveConnection<Token> = { path, connection, delivering: !ended };
    active = current;
    let stood = false;
    connection.onOrder((order) => {
      if (!ended && active === current && current.delivering) takeOrder?.(order);
    });
    const disconnected = (): void => {
      if (ended || active !== current || !current.delivering) return;
      current.delivering = false;
      void serial(async () => {
        if (ended || active !== current) return;
        active = undefined;
        state = { kind: "disconnected" };
        if (stood) await select("reconnect");
        else retry();
      }).catch(options.onError);
    };
    void connection.closed.then(disconnected, (error: unknown) => {
      if (!ended && active === current) options.onError(error);
      disconnected();
    });
    if (!ended) state = { kind: "connecting", path };
    void connection.ready.then(
      () => {
        if (ended || active !== current || !current.delivering) return;
        stood = true;
        if (!firstConnectionStands) {
          firstConnectionStands = true;
          options.broker?.admitted();
        }
        state = { kind: "connected", path };
        told.clear();
      },
      (error: unknown) => {
        if (ended || active !== current || !current.delivering) return;
        options.onError(error);
        current.delivering = false;
        void serial(async () => {
          if (ended || active !== current) return;
          await stopConnection();
          retry();
        }).catch(options.onError);
      }
    );
  }

  async function select(why: "start" | "renew" | "reconnect"): Promise<void> {
    if (ended) return;
    clearRetry();
    if (options.broker === undefined) {
      await connect("relay", undefined);
      return;
    }
    const readingFor = active?.delivering ? active : undefined;
    let token: Token;
    try {
      token = await options.broker.read(
        tokenPathRequest({
          capabilities: options.capabilities,
          firstConnectionStands,
          replaced: options.replaced,
        }),
        lifetime.signal,
        readingFor === undefined
      );
    } catch (error) {
      if (ended) return;
      options.onError(error);
      if (!active?.delivering) state = { kind: "disconnected" };
      retry();
      return;
    }
    if (ended) return;
    if (readingFor !== undefined && !readingFor.delivering) return;
    const answer = token.token;
    const pathKnown =
      answer.path === "legacy" || (answer.path === "native" && answer.authority !== null);
    if (why === "renew" && active?.delivering && !pathKnown) {
      retry();
      return;
    }
    if (answer.path === "") {
      if (answer.pathProblem !== "") await unknown(answer.pathProblem, "path");
      else await connect("relay", token);
      return;
    }
    if (answer.path === "legacy") {
      await connect("relay", token);
      return;
    }
    if (answer.path !== "native") {
      await unknown("the token answer names a path this build does not know", "path");
      return;
    }
    if (answer.authority === null) {
      await unknown("the native token answer has no session rights", "rights");
      return;
    }
    const reason = nativeUnavailable(options.capabilities);
    if (reason !== undefined) {
      await unavailable(reason);
      return;
    }
    await connect("native", token);
  }

  const controller: TransportPathController<Listener> = {
    listener: options.listener,
    start: () => {
      if (started || ended) return tail;
      started = true;
      return serial(() => select("start"));
    },
    renew: () => serial(() => select("renew")),
    reconnect: () =>
      serial(async () => {
        if (ended) return;
        clearRetry();
        await stopConnection();
        await select("reconnect");
      }),
    setDeliveryModes: (next) =>
      serial(async () => {
        if (ended) return;
        const unchanged =
          modes.kind === next.kind &&
          (modes.kind === "pending" ||
            (next.kind === "known" &&
              modes.takes.length === next.takes.length &&
              modes.takes.every((mode) => next.takes.includes(mode))));
        if (unchanged) return;
        modes = next;
        if (active?.path === "relay") return;
        if (active?.path === "native") await stopConnection();
        if (started) await select("reconnect");
      }),
    status: () => state,
    sendFrame: (frame) =>
      !ended && active?.delivering === true ? active.connection.sendFrame(frame) : false,
    onOrder: (take) => {
      takeOrder = take;
    },
    listSessions: async (input) => {
      const sessions = await options.listener.listSessions(input);
      return sessions.some(options.isNativeSession)
        ? { sessions }
        : {
            sessions,
            notice: "A session missing from this list can still be live on native delivery.",
          };
    },
    close: () => {
      if (closing !== undefined) return closing;
      ended = true;
      lifetime.abort();
      clearRetry();
      if (active !== undefined) active.delivering = false;
      closing = serial(async () => {
        await stopConnection();
        state = { kind: "closed" };
      });
      return closing;
    },
  };
  return controller;
}
