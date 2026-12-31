import { randomUUID } from "node:crypto";
import { createConnection, type Socket } from "node:net";
import {
  type AcpContentBlock,
  LAUNCHER_REPEAT_AFTER_MS,
  LAUNCHER_SOCKET_VARIABLE,
  LAUNCHER_STOP_TIMEOUT_MS,
  LAUNCHER_VERSION,
  type LauncherAgentIdentity,
  LauncherAgentIdentitySchema,
  type LauncherConversationOpen,
  LauncherConversationOpenSchema,
  type LauncherDeclareWaitAnswer,
  type LauncherEndedTurn,
  LauncherEndingNotedSchema,
  type LauncherEndReason,
  type LauncherExistingMessage,
  type LauncherMayStart,
  LauncherMayStartSchema,
  type LauncherMustWait,
  type LauncherProof,
  type LauncherRefusal,
  type LauncherStopOutcome,
  LauncherStopResultSchema,
  type LauncherTurnAnswer,
  LauncherTurnBusySchema,
  LauncherTurnRefusedSchema,
  LauncherTurnStartedSchema,
  type LauncherWaitAnswered,
  LauncherWaitAnsweredSchema,
  type LauncherWaitSaved,
} from "@legion/contracts/launcher";

export type {
  AcpContentBlock,
  LauncherAgentIdentity,
  LauncherConversationOpen,
  LauncherDeclareWaitAnswer,
  LauncherEndedTurn,
  LauncherEndReason,
  LauncherExistingMessage,
  LauncherMayStart,
  LauncherMustWait,
  LauncherProof,
  LauncherRefusal,
  LauncherStopOutcome,
  LauncherTurnAnswer,
  LauncherWaitAnswered,
  LauncherWaitSaved,
};
export { LAUNCHER_SOCKET_VARIABLE };

const RECONNECT_MS = 250;

export type ConversationState =
  | { readonly state: "not-open" }
  | {
      readonly state: "open";
      readonly conversation: string;
      readonly cwd: string;
      readonly turn?: string;
      readonly ended?: LauncherEndedTurn;
      readonly gap?: true;
    };

export interface LauncherWireLine {
  readonly id: string;
  readonly state?: string;
  readonly [field: string]: unknown;
}

interface PendingRequest {
  readonly id: string;
  readonly resolve: (line: LauncherWireLine) => void;
  readonly reject: (error: Error) => void;
}

interface StreamRequest {
  readonly id: string;
  readonly update: (line: LauncherWireLine) => void;
  readonly reject: (error: Error) => void;
}

export interface LauncherSocketCallbacks {
  readonly onDisconnected?: () => void;
  readonly onError?: (error: Error) => void;
}

export class LauncherSocket {
  private socket: Socket | undefined;
  private buffered = "";
  private ended = false;
  private readonly pending = new Map<string, PendingRequest>();
  private readonly streams = new Map<string, StreamRequest>();
  private reconnectTimer: ReturnType<typeof setTimeout> | undefined;
  private readonly callbacks: LauncherSocketCallbacks;

  constructor(
    readonly socketPath: string,
    callbacks: LauncherSocketCallbacks = {}
  ) {
    this.callbacks = callbacks;
  }

  connect(): void {
    if (this.ended) return;
    this.clearReconnect();
    const socket = createConnection(this.socketPath);
    this.socket = socket;
    this.buffered = "";
    socket.setEncoding("utf8");
    socket.on("data", (chunk: string) => {
      if (socket.destroyed) return;
      this.buffered += chunk;
      try {
        for (let end = this.buffered.indexOf("\n"); end >= 0; end = this.buffered.indexOf("\n")) {
          const text = this.buffered.slice(0, end);
          this.buffered = this.buffered.slice(end + 1);
          this.handleLine(text);
          if (socket.destroyed) return;
        }
      } catch (error) {
        this.fail(error instanceof Error ? error : new Error(String(error)));
      }
    });
    socket.on("end", () => {
      if (this.socket === socket) this.connectionLost();
    });
    socket.on("error", (error) =>
      this.fail(new Error(`launcher socket ${this.socketPath}: ${error.message}`))
    );
    socket.on("close", () => {
      if (this.socket === socket) this.connectionLost();
    });
  }

  private handleLine(text: string): void {
    let parsed: LauncherWireLine;
    try {
      parsed = JSON.parse(text) as LauncherWireLine;
    } catch {
      throw new Error(`launcher sent invalid JSON: ${text.slice(0, 200)}`);
    }
    const { id } = parsed;
    if (typeof id !== "string") throw new Error("launcher answer has no id");
    const pending = this.pending.get(id);
    if (pending !== undefined) {
      this.pending.delete(id);
      pending.resolve(parsed);
      return;
    }
    const stream = this.streams.get(id);
    if (stream !== undefined) {
      stream.update(parsed);
    }
  }

  send(request: Record<string, unknown>): Promise<LauncherWireLine> {
    if (this.ended) return Promise.reject(new Error("launcher socket is closed"));
    const id = request["id"] as string;
    const { promise, resolve, reject } = Promise.withResolvers<LauncherWireLine>();
    this.pending.set(id, { id, resolve, reject });
    this.writeRequest(request);
    return promise;
  }

  cancelPending(id: string): void {
    this.pending.delete(id);
  }

  rejectPending(id: string, error: Error): void {
    const entry = this.pending.get(id);
    if (entry !== undefined) {
      this.pending.delete(id);
      entry.reject(error);
    }
  }

  subscribe(
    request: Record<string, unknown>,
    update: (line: LauncherWireLine) => void
  ): () => void {
    if (this.ended) throw new Error("launcher socket is closed");
    const id = request["id"] as string;
    const reject = (error: Error): void => {
      update({ id, state: "error", error: error.message });
    };
    this.streams.set(id, { id, update, reject });
    this.writeRequest(request);
    return () => {
      this.streams.delete(id);
    };
  }

  private writeRequest(request: Record<string, unknown>): void {
    if (this.socket === undefined || this.socket.destroyed) {
      this.connect();
    }
    this.socket?.write(`${JSON.stringify(request)}\n`);
  }

  private connectionLost(): void {
    if (this.ended) return;
    this.socket = undefined;
    const error = new Error(`launcher socket ${this.socketPath} closed`);
    const oldPending = [...this.pending.values()];
    const oldStreams = [...this.streams.values()];
    this.pending.clear();
    this.streams.clear();
    for (const p of oldPending) p.reject(error);
    for (const s of oldStreams) s.reject(error);
    this.callbacks.onDisconnected?.();
    if (this.socket === undefined) this.scheduleReconnect();
  }

  private scheduleReconnect(): void {
    if (this.ended) return;
    this.clearReconnect();
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = undefined;
      if (!this.ended) this.connect();
    }, RECONNECT_MS);
  }

  private clearReconnect(): void {
    if (this.reconnectTimer !== undefined) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = undefined;
    }
  }

  private fail(error: Error): void {
    if (this.ended) return;
    this.socket?.destroy();
    this.socket = undefined;
    const oldPending = [...this.pending.values()];
    const oldStreams = [...this.streams.values()];
    this.pending.clear();
    this.streams.clear();
    for (const p of oldPending) p.reject(error);
    for (const s of oldStreams) s.reject(error);
    this.callbacks.onDisconnected?.();
    this.callbacks.onError?.(error);
    if (this.socket === undefined) this.scheduleReconnect();
  }

  destroy(): void {
    this.ended = true;
    this.clearReconnect();
    this.socket?.destroy();
    this.socket = undefined;
    const error = new Error("launcher socket destroyed");
    const oldPending = [...this.pending.values()];
    const oldStreams = [...this.streams.values()];
    this.pending.clear();
    this.streams.clear();
    for (const p of oldPending) p.reject(error);
    for (const s of oldStreams) s.reject(error);
  }

  get connected(): boolean {
    return this.socket !== undefined && !this.socket.destroyed;
  }

  get destroyed(): boolean {
    return this.ended;
  }
}

export type DeliveryState =
  | "idle"
  | "requesting"
  | "awaiting-turn"
  | "busy-waiting"
  | "confirmed"
  | "closing"
  | "stopped";

export interface TurnDeliveryOptions {
  readonly socket: LauncherSocket;
  readonly conversation: string;
  readonly messageId: string;
  readonly blocks: readonly AcpContentBlock[];
  readonly existing?: LauncherExistingMessage;
  readonly onConfirmed: (turn: string, proof: LauncherProof) => void;
  readonly onBusy: (turn: string) => void;
  readonly onRefused: (code: LauncherRefusal) => void;
  readonly onError: (error: Error) => void;
  readonly onAborted?: () => void;
  readonly signal?: AbortSignal;
  readonly silenceMs?: number;
}

export class TurnDelivery {
  private _state: DeliveryState = "idle";
  private silenceTimer: ReturnType<typeof setTimeout> | undefined;
  private readonly options: TurnDeliveryOptions;
  private aborted = false;
  private currentRequestId: string | undefined;
  private notified = false;
  private backoffResolve: (() => void) | undefined;
  private readonly abortHandler: (() => void) | undefined;

  constructor(options: TurnDeliveryOptions) {
    this.options = options;
    if (options.signal?.aborted) {
      this.aborted = true;
      this.notified = true;
      options.onAborted?.();
      return;
    }
    if (options.signal !== undefined) {
      this.abortHandler = () => this.teardown();
      options.signal.addEventListener("abort", this.abortHandler);
    }
  }

  get state(): DeliveryState {
    return this._state;
  }

  async request(): Promise<void> {
    while (!this.aborted && !this.options.socket.destroyed) {
      this._state = "requesting";
      this.cancelPendingQuietly();
      const id = randomUUID();
      this.currentRequestId = id;
      const ms = this.options.silenceMs ?? LAUNCHER_REPEAT_AFTER_MS;
      const { promise: timeout, resolve: onTimeout } = Promise.withResolvers<"timeout">();
      this.silenceTimer = setTimeout(() => {
        this.silenceTimer = undefined;
        onTimeout("timeout");
      }, ms);
      let answer: LauncherWireLine | "timeout";
      try {
        answer = await Promise.race([
          this.options.socket.send({
            v: LAUNCHER_VERSION,
            id,
            kind: "turn",
            conversation: this.options.conversation,
            message: this.options.messageId,
            blocks: this.options.blocks,
            ...(this.options.existing !== undefined ? { existing: this.options.existing } : {}),
          }),
          timeout,
        ]);
      } catch {
        this.clearSilence();
        if (this.aborted || this.options.socket.destroyed) break;
        this._state = "awaiting-turn";
        const { promise: backoff, resolve: wakeBackoff } = Promise.withResolvers<void>();
        this.backoffResolve = wakeBackoff;
        this.silenceTimer = setTimeout(() => {
          this.silenceTimer = undefined;
          this.backoffResolve = undefined;
          wakeBackoff();
        }, RECONNECT_MS);
        await backoff;
        continue;
      }
      this.clearSilence();
      if (this.aborted) break;
      if (answer === "timeout") {
        this._state = "awaiting-turn";
        continue;
      }
      this.notified = true;
      this.removeAbortListener();
      this.handleAnswer(answer);
      return;
    }
    this.cancelPendingQuietly();
    this.removeAbortListener();
    this.notifyAborted();
  }

  private handleAnswer(line: LauncherWireLine): void {
    try {
      const s = line.state as string;
      if (s === "started") {
        const parsed = LauncherTurnStartedSchema.parse(line);
        this._state = "confirmed";
        this.options.onConfirmed(parsed.turn, parsed.proof);
        return;
      }
      if (s === "busy") {
        const parsed = LauncherTurnBusySchema.parse(line);
        this._state = "busy-waiting";
        this.options.onBusy(parsed.turn);
        return;
      }
      if (s === "refused") {
        const parsed = LauncherTurnRefusedSchema.parse(line);
        if (parsed.code === "closing") this._state = "closing";
        if (parsed.code === "stopped") this._state = "stopped";
        this.options.onRefused(parsed.code);
        return;
      }
      this.options.onError(new Error(`launcher turn: unexpected state ${s}`));
    } catch (e) {
      this.options.onError(e instanceof Error ? e : new Error(String(e)));
    }
  }

  private clearSilence(): void {
    if (this.silenceTimer !== undefined) {
      clearTimeout(this.silenceTimer);
      this.silenceTimer = undefined;
    }
  }

  private cancelPendingQuietly(): void {
    if (this.currentRequestId !== undefined) {
      this.options.socket.cancelPending(this.currentRequestId);
      this.currentRequestId = undefined;
    }
  }

  private removeAbortListener(): void {
    if (this.abortHandler !== undefined && this.options.signal !== undefined) {
      this.options.signal.removeEventListener("abort", this.abortHandler);
    }
  }

  private teardown(): void {
    if (this.aborted) return;
    this.aborted = true;
    this.removeAbortListener();
    this.clearSilence();
    if (this.backoffResolve !== undefined) {
      const wake = this.backoffResolve;
      this.backoffResolve = undefined;
      wake();
    }
    if (this.currentRequestId !== undefined) {
      this.options.socket.rejectPending(
        this.currentRequestId,
        new Error("launcher delivery aborted")
      );
      this.currentRequestId = undefined;
    }
    this.notifyAborted();
  }

  private notifyAborted(): void {
    if (this.notified) return;
    this.notified = true;
    this.options.onAborted?.();
  }

  resume(): void {
    if (this.aborted) return;
    if (this._state === "stopped" || this._state === "busy-waiting") {
      if (this.options.signal?.aborted) {
        this.notified = false;
        this.teardown();
        return;
      }
      this._state = "awaiting-turn";
      this.notified = false;
      if (this.abortHandler !== undefined && this.options.signal !== undefined) {
        this.options.signal.addEventListener("abort", this.abortHandler);
      }
      void this.request();
    }
  }

  cancel(): void {
    this.teardown();
  }
}

export interface ConversationWatcherOptions {
  readonly socket: LauncherSocket;
  readonly after?: string;
  readonly onState: (state: ConversationState) => void;
  readonly onError: (error: Error) => void;
  readonly signal?: AbortSignal;
}

export class ConversationWatcher {
  private unsubscribe: (() => void) | undefined;
  private lastKnownTurn: string | undefined;
  private stopped = false;
  private reconnectTimer: ReturnType<typeof setTimeout> | undefined;
  private readonly options: ConversationWatcherOptions;
  private readonly abortHandler: (() => void) | undefined;

  constructor(options: ConversationWatcherOptions) {
    this.options = options;
    this.lastKnownTurn = options.after;
    if (options.signal?.aborted) {
      this.stopped = true;
      return;
    }
    if (options.signal !== undefined) {
      this.abortHandler = () => this.stop();
      options.signal.addEventListener("abort", this.abortHandler);
    }
    this.subscribe();
  }

  private subscribe(): void {
    if (this.stopped) return;
    const id = randomUUID();
    try {
      this.unsubscribe = this.options.socket.subscribe(
        {
          v: LAUNCHER_VERSION,
          id,
          kind: "conversation",
          ...(this.lastKnownTurn !== undefined ? { after: this.lastKnownTurn } : {}),
        },
        (line) => this.handleLine(line)
      );
    } catch {
      this.scheduleResubscribe();
    }
  }

  private handleLine(line: LauncherWireLine): void {
    try {
      const s = line.state as string;
      if (s === "error") {
        this.unsubscribe = undefined;
        this.scheduleResubscribe();
        return;
      }
      if (s === "not-open") {
        this.options.onState({ state: "not-open" });
        return;
      }
      if (s === "open") {
        const parsed = LauncherConversationOpenSchema.parse(line);
        if (parsed.ended !== undefined) this.lastKnownTurn = parsed.ended.turn;
        this.options.onState({
          state: "open",
          conversation: parsed.conversation,
          cwd: parsed.cwd,
          ...(parsed.turn !== undefined ? { turn: parsed.turn } : {}),
          ...(parsed.ended !== undefined ? { ended: parsed.ended } : {}),
          ...(parsed.gap !== undefined ? { gap: parsed.gap } : {}),
        });
        return;
      }
      this.options.onError(new Error(`conversation: unexpected state ${s}`));
    } catch (e) {
      this.options.onError(e instanceof Error ? e : new Error(String(e)));
    }
  }

  private scheduleResubscribe(): void {
    if (this.stopped) return;
    this.clearReconnect();
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = undefined;
      this.subscribe();
    }, RECONNECT_MS);
  }

  private clearReconnect(): void {
    if (this.reconnectTimer !== undefined) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = undefined;
    }
  }

  stop(): void {
    this.stopped = true;
    this.clearReconnect();
    this.unsubscribe?.();
    this.unsubscribe = undefined;
    if (this.abortHandler !== undefined && this.options.signal !== undefined) {
      this.options.signal.removeEventListener("abort", this.abortHandler);
    }
  }

  get lastTurn(): string | undefined {
    return this.lastKnownTurn;
  }
}

export type StopAnswer =
  | { readonly state: "stopped" }
  | { readonly state: "nothing" }
  | { readonly state: "not-known" };

export function requestStop(
  socket: LauncherSocket,
  conversation: string,
  turn: string,
  signal?: AbortSignal
): Promise<StopAnswer> {
  if (signal?.aborted) return Promise.reject(new Error("stop aborted"));
  const id = randomUUID();

  const { promise: timeout, resolve: resolveTimeout } = Promise.withResolvers<StopAnswer>();
  const timer = setTimeout(() => resolveTimeout({ state: "not-known" }), LAUNCHER_STOP_TIMEOUT_MS);

  const cleanup = (): void => {
    clearTimeout(timer);
    signal?.removeEventListener("abort", onAbort);
    socket.cancelPending(id);
  };
  const onAbort = (): void => {
    clearTimeout(timer);
    resolveTimeout({ state: "not-known" });
  };
  signal?.addEventListener("abort", onAbort);

  const request = socket
    .send({ v: LAUNCHER_VERSION, id, kind: "stop", conversation, turn })
    .then((line): StopAnswer => {
      const parsed = LauncherStopResultSchema.parse(line);
      return { state: parsed.state };
    });

  return Promise.race([request, timeout]).finally(cleanup);
}

export function requestAgent(socket: LauncherSocket): Promise<LauncherAgentIdentity> {
  const id = randomUUID();
  return socket
    .send({ v: LAUNCHER_VERSION, id, kind: "agent" })
    .then((line): LauncherAgentIdentity => {
      if (line.state !== "ok") throw new Error(`agent request refused: ${line.state}`);
      const identity = LauncherAgentIdentitySchema.parse(line);
      const hasTaskIssue = identity.task_issue !== undefined;
      const hasAttempt = identity.attempt !== undefined;
      const hasLaunch = identity.launch !== undefined;
      const hasBinding = identity.binding_id !== undefined;
      if (
        hasTaskIssue !== hasAttempt ||
        hasTaskIssue !== hasLaunch ||
        hasTaskIssue !== hasBinding
      ) {
        throw new Error(
          "agent identity: task_issue, attempt, launch and binding_id must come together or be absent together"
        );
      }
      return identity;
    });
}

export type StartTaskAnswer =
  | {
      readonly state: "may-start";
      readonly issue: string;
      readonly task: string;
      readonly attempt: string;
      readonly launch: number;
      readonly binding_id: string;
    }
  | { readonly state: "wait"; readonly reason: string }
  | { readonly state: "none" };

export function requestStartTask(socket: LauncherSocket): Promise<StartTaskAnswer> {
  const id = randomUUID();
  return socket
    .send({ v: LAUNCHER_VERSION, id, kind: "start-task" })
    .then((line): StartTaskAnswer => {
      const s = line.state as string;
      if (s === "may-start") {
        const parsed = LauncherMayStartSchema.parse(line);
        return {
          state: "may-start",
          issue: parsed.issue,
          task: parsed.task,
          attempt: parsed.attempt,
          launch: parsed.launch,
          binding_id: parsed.binding_id,
        };
      }
      if (s === "wait") {
        return { state: "wait", reason: line["reason"] as string };
      }
      if (s === "none") {
        return { state: "none" };
      }
      throw new Error(`start-task refused: ${s}${line["code"] ? ` (${line["code"]})` : ""}`);
    });
}

export type DeclareWaitAnswer =
  | { readonly state: "answered"; readonly status: number; readonly body: string }
  | { readonly state: "saved" };

export function requestDeclareWait(
  socket: LauncherSocket,
  key: string
): Promise<DeclareWaitAnswer> {
  const id = randomUUID();
  return socket
    .send({ v: LAUNCHER_VERSION, id, kind: "declare-wait", key })
    .then((line): DeclareWaitAnswer => {
      const s = line.state as string;
      if (s === "answered") {
        const parsed = LauncherWaitAnsweredSchema.parse(line);
        return { state: "answered", status: parsed.status, body: parsed.body };
      }
      if (s === "saved") {
        return { state: "saved" };
      }
      throw new Error(`declare-wait refused: ${s}${line["code"] ? ` (${line["code"]})` : ""}`);
    });
}

const ENDING_TIMEOUT_MS = 1_000;

export async function requestEnding(socket: LauncherSocket, reason: string): Promise<boolean> {
  const id = randomUUID();
  const timeout = Promise.withResolvers<false>();
  const timer = setTimeout(() => timeout.resolve(false), ENDING_TIMEOUT_MS);
  try {
    const noted = socket
      .send({ v: LAUNCHER_VERSION, id, kind: "ending", reason })
      .then((line) => LauncherEndingNotedSchema.safeParse(line).success);
    return await Promise.race([noted, timeout.promise]);
  } catch {
    return false;
  } finally {
    clearTimeout(timer);
    socket.cancelPending(id);
  }
}

export type LauncherDeliveryOutcome =
  | { readonly outcome: "confirmed"; readonly turn: string; readonly proof: LauncherProof }
  | { readonly outcome: "busy"; readonly turn: string }
  | { readonly outcome: "refused"; readonly code: string }
  | { readonly outcome: "closing" }
  | { readonly outcome: "stopped" };

export interface LauncherClientOptions {
  readonly socketPath: string;
  readonly signal?: AbortSignal;
  readonly onError?: (error: Error) => void;
  readonly onDisconnected?: () => void;
}

export interface LauncherClient {
  readonly socket: LauncherSocket;
  deliver(
    conversation: string,
    messageId: string,
    blocks: readonly AcpContentBlock[],
    existing?: LauncherExistingMessage
  ): Promise<LauncherDeliveryOutcome>;
  watchConversation(
    onState: (state: ConversationState) => void,
    after?: string
  ): ConversationWatcher;
  stop(conversation: string, turn: string): Promise<StopAnswer>;
  agent(): Promise<LauncherAgentIdentity>;
  startTask(): Promise<StartTaskAnswer>;
  declareWait(key: string): Promise<DeclareWaitAnswer>;
  /** Whether the launcher has written the reason. An older launcher gives no answer. */
  ending(reason: string): Promise<boolean>;
  destroy(): void;
}

export function createLauncherClient(options: LauncherClientOptions): LauncherClient {
  const socket = new LauncherSocket(options.socketPath, {
    ...(options.onError !== undefined ? { onError: options.onError } : {}),
    ...(options.onDisconnected !== undefined ? { onDisconnected: options.onDisconnected } : {}),
  });
  const watchers = new Set<ConversationWatcher>();
  let abortHandler: (() => void) | undefined;
  let destroyed = false;

  function teardownAll(): void {
    if (destroyed) return;
    destroyed = true;
    const active = [...watchers];
    watchers.clear();
    for (const w of active) w.stop();
    if (abortHandler !== undefined && options.signal !== undefined) {
      options.signal.removeEventListener("abort", abortHandler);
      abortHandler = undefined;
    }
    socket.destroy();
  }

  if (options.signal?.aborted) {
    destroyed = true;
    socket.destroy();
  } else {
    socket.connect();
    if (options.signal !== undefined) {
      abortHandler = () => teardownAll();
      options.signal.addEventListener("abort", abortHandler);
    }
  }

  return {
    socket,

    deliver(
      conversation: string,
      messageId: string,
      blocks: readonly AcpContentBlock[],
      existing?: LauncherExistingMessage
    ): Promise<LauncherDeliveryOutcome> {
      if (destroyed) return Promise.reject(new Error("launcher client destroyed"));
      const { promise, resolve, reject } = Promise.withResolvers<LauncherDeliveryOutcome>();
      const delivery = new TurnDelivery({
        socket,
        conversation,
        messageId,
        blocks,
        ...(existing !== undefined ? { existing } : {}),
        onConfirmed(turn, proof) {
          resolve({ outcome: "confirmed", turn, proof });
        },
        onBusy(turn) {
          resolve({ outcome: "busy", turn });
        },
        onRefused(code) {
          if (code === "closing") resolve({ outcome: "closing" });
          else if (code === "stopped") resolve({ outcome: "stopped" });
          else resolve({ outcome: "refused", code });
        },
        onError(error) {
          reject(error);
        },
        onAborted() {
          reject(new Error("launcher delivery aborted"));
        },
        ...(options.signal !== undefined ? { signal: options.signal } : {}),
      });
      void delivery.request();
      return promise;
    },

    watchConversation(
      onState: (state: ConversationState) => void,
      after?: string
    ): ConversationWatcher {
      if (destroyed) throw new Error("launcher client destroyed");
      const w = new ConversationWatcher({
        socket,
        ...(after !== undefined ? { after } : {}),
        onState,
        onError: options.onError ?? (() => {}),
        ...(options.signal !== undefined ? { signal: options.signal } : {}),
      });
      const protoStop = w.stop.bind(w);
      w.stop = () => {
        watchers.delete(w);
        protoStop();
      };
      watchers.add(w);
      return w;
    },

    stop(conversation: string, turn: string): Promise<StopAnswer> {
      if (destroyed) return Promise.reject(new Error("launcher client destroyed"));
      return requestStop(socket, conversation, turn, options.signal);
    },

    agent(): Promise<LauncherAgentIdentity> {
      if (destroyed) return Promise.reject(new Error("launcher client destroyed"));
      return requestAgent(socket);
    },

    startTask(): Promise<StartTaskAnswer> {
      if (destroyed) return Promise.reject(new Error("launcher client destroyed"));
      return requestStartTask(socket);
    },

    declareWait(key: string): Promise<DeclareWaitAnswer> {
      if (destroyed) return Promise.reject(new Error("launcher client destroyed"));
      return requestDeclareWait(socket, key);
    },

    ending(reason: string): Promise<boolean> {
      if (destroyed) return Promise.resolve(false);
      return requestEnding(socket, reason);
    },

    destroy(): void {
      teardownAll();
    },
  };
}
