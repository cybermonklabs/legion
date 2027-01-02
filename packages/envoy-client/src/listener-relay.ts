import { cutText } from "@legion/contracts/text-cut";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import type { RequestCredential } from "./bearer";
import { type BrokerSessionName, sessionName } from "./broker-credential";
import { deliverSubject } from "./consumer-delivery";
import { LoggableError, messageFor } from "./errors";
import type {
  InboundConnection,
  InboundMessage,
  InboundStatus,
  InboundSubscription,
} from "./inbound-connection";
import type { InboundUnavailable } from "./inbound-outage";
import { NATS_MAX_PINGS_OUT, NATS_PING_INTERVAL_MS } from "./nats-connection";
import { FOLLOW_DEADLINE_MS, TRADE_DEADLINE_MS } from "./nats-credential";
import type { RelayHeaders } from "./relay-frame";

export const RELAY_SUBPROTOCOL = "envoy-relay.v1";

const RELAY_STABLE_MS = 60_000;
const RELAY_LAST_WAIT_MS = 60_000;
const RELAY_FIRST_WAIT_MS = 1_000;
const RELAY_BROKER_FIRST_WAIT_MS = 5_000;
const RELAY_HANDSHAKE_MS = 20_000;

const CLOSE_EXPIRED = 4401;
const CLOSE_REFUSED = 4403;
const CLOSE_TRY_AGAIN_LATER = 1013;
const CLOSE_STOPPING = 1012;
const CLOSE_BAD_FRAME = 1008;
const RELAY_MAX_FRAME_BYTES = 2 * 1024 * 1024;
const AT_ONCE: ReadonlySet<number> = new Set([CLOSE_EXPIRED, CLOSE_STOPPING]);
const AT_ONCE_FIRST: ReadonlySet<number> = new Set([1001, 1006]);
const TOKEN_REFUSED: ReadonlySet<number> = new Set([401, 403]);
const UPGRADE_UNAVAILABLE = 503;
const UPGRADE_STATUS = /Expected 101 status code: (\d{3})\b/;
const SUBSCRIPTION_REFUSALS: Readonly<Record<string, true>> = {
  subject_not_granted: true,
  subscription_limit: true,
};

const ERR_CODES: Readonly<Record<string, true>> = {
  ...SUBSCRIPTION_REFUSALS,
  publish_not_granted: true,
  bad_frame: true,
};

const DRAIN_BOUND_MS = 1_000;

const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: Bun.WebSocketOptions
) => Bun.WebSocket;

export function relaySocketUrl(url: string, session: string): string {
  return `${withoutTrailingSlashes(url)}/v1/sessions/${encodeURIComponent(session)}/relay`;
}

export type RelayEnd =
  | { readonly closed: number }
  | { readonly refused: number | undefined; readonly after: number | undefined };

export type RelayRun = "token" | "broker" | "unopened" | `closed ${number}`;

export function relayRun(end: RelayEnd): RelayRun {
  if ("closed" in end) {
    if (end.closed === CLOSE_REFUSED) return "token";
    if (end.closed === CLOSE_TRY_AGAIN_LATER) return "broker";
    return `closed ${end.closed}`;
  }
  if (end.refused !== undefined && TOKEN_REFUSED.has(end.refused)) return "token";
  if (end.refused === UPGRADE_UNAVAILABLE && end.after === CLOSE_TRY_AGAIN_LATER) return "broker";
  return "unopened";
}

function tokenCaused(end: RelayEnd): boolean {
  return ("closed" in end && end.closed === CLOSE_EXPIRED) || relayRun(end) === "token";
}

export function relayReopenDelay(end: RelayEnd, streak: number): number {
  const doubling = (first: number, times: number): number =>
    Math.min(first * 2 ** times, RELAY_LAST_WAIT_MS);
  if ("closed" in end && AT_ONCE.has(end.closed)) return 0;
  if ("closed" in end && AT_ONCE_FIRST.has(end.closed)) {
    return streak === 0 ? 0 : doubling(RELAY_FIRST_WAIT_MS, streak - 1);
  }
  if (relayRun(end) === "broker") return doubling(RELAY_BROKER_FIRST_WAIT_MS, streak);
  return doubling(RELAY_FIRST_WAIT_MS, streak);
}

class Queue<T> implements AsyncIterable<T> {
  readonly #items: T[] = [];
  readonly #waiting: {
    readonly resolve: (result: IteratorResult<T>) => void;
    readonly reject: (error: Error) => void;
  }[] = [];
  #ended = false;
  #failed: Error | undefined;
  readonly #onReturn: () => void;

  constructor(onReturn: () => void) {
    this.#onReturn = onReturn;
  }

  push(item: T): void {
    if (this.#ended) return;
    const waiting = this.#waiting.shift();
    if (waiting === undefined) this.#items.push(item);
    else waiting.resolve({ done: false, value: item });
  }

  end(): void {
    if (this.#ended) return;
    this.#ended = true;
    for (const waiting of this.#waiting.splice(0))
      waiting.resolve({ done: true, value: undefined });
  }

  fail(error: Error): void {
    if (this.#ended) return;
    this.#ended = true;
    this.#failed = error;
    for (const waiting of this.#waiting.splice(0)) waiting.reject(error);
  }

  [Symbol.asyncIterator](): AsyncIterator<T> {
    return {
      next: () => {
        if (this.#items.length > 0) {
          return Promise.resolve({ done: false, value: this.#items.shift() as T });
        }
        if (this.#failed !== undefined) return Promise.reject(this.#failed);
        if (this.#ended) return Promise.resolve({ done: true, value: undefined });
        const { promise, resolve, reject } = Promise.withResolvers<IteratorResult<T>>();
        this.#waiting.push({ resolve, reject });
        return promise;
      },
      return: () => {
        this.#onReturn();
        this.end();
        return Promise.resolve({ done: true, value: undefined });
      },
    };
  }
}

export interface RelaySocketHeaders extends RelayHeaders {
  get(name: string): string;
  values(name: string): readonly string[];
}

export interface RelaySocketMessage extends InboundMessage {
  readonly headers: RelaySocketHeaders;
}

export interface RelaySocketSubscription extends InboundSubscription {
  [Symbol.asyncIterator](): AsyncIterator<RelaySocketMessage>;
}

class RelaySubscription implements RelaySocketSubscription {
  readonly sid: number;
  readonly subject: string;
  readonly #queue: Queue<RelaySocketMessage>;

  constructor(sid: number, subject: string, unsubscribe: () => void) {
    this.sid = sid;
    this.subject = subject;
    this.#queue = new Queue(unsubscribe);
    this.unsubscribe = unsubscribe;
  }

  readonly unsubscribe: () => void;

  push(message: RelaySocketMessage): void {
    this.#queue.push(message);
  }

  end(): void {
    this.#queue.end();
  }

  fail(error: Error): void {
    this.#queue.fail(error);
  }

  [Symbol.asyncIterator](): AsyncIterator<RelaySocketMessage> {
    return this.#queue[Symbol.asyncIterator]();
  }
}

function relayHeaders(raw: unknown): RelaySocketHeaders | undefined {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return undefined;
  const values = new Map<string, readonly string[]>();
  for (const [name, value] of Object.entries(raw)) {
    if (!Array.isArray(value) || !value.every((one) => typeof one === "string")) return undefined;
    values.set(name, value);
  }
  return {
    get: (name) => values.get(name)?.[0] ?? "",
    values: (name) => values.get(name) ?? [],
  };
}

function frameText(data: unknown): string {
  if (typeof data === "string") return data;
  if (data instanceof ArrayBuffer) return Buffer.from(data).toString("utf8");
  if (ArrayBuffer.isView(data)) {
    return Buffer.from(data.buffer, data.byteOffset, data.byteLength).toString("utf8");
  }
  return "";
}

export type RelayOutage = Pick<InboundUnavailable, "refused">;

export interface ListenerRelayOptions {
  readonly url: string;
  readonly session: BrokerSessionName;
  readonly credential: RequestCredential;
  readonly outage: RelayOutage;
  readonly log: (line: string) => void;
  readonly stopping?: () => boolean;
}

interface Pong {
  readonly seq: number;
  readonly resolve: () => void;
  readonly reject: (error: Error) => void;
}

interface SocketEnd {
  readonly end: RelayEnd;
  readonly why: string;
  readonly refusal: string | undefined;
  readonly failure: string;
}

export class ListenerRelay implements InboundConnection {
  readonly #options: ListenerRelayOptions;
  #outage: RelayOutage;
  #socket: Bun.WebSocket | undefined;
  #socketSession = "";
  #presented: Readonly<Record<string, string>> | undefined;
  #generation = 0;
  #everOpened = false;
  readonly #streaks = new Map<RelayRun, number>();
  #closedWith: number | undefined;
  #stableTimer: ReturnType<typeof setTimeout> | undefined;
  #reopenTimer: ReturnType<typeof setTimeout> | undefined;
  #livenessTimer: ReturnType<typeof setInterval> | undefined;
  #pingSeq = 0;
  readonly #sentSincePong = new Map<string, number>();
  #pongSeen = 0;
  #pongs: Pong[] = [];
  #openWaiters: { readonly resolve: () => void; readonly reject: (error: Error) => void }[] = [];
  #lastFailure = "";
  #loggedFailure = "";
  readonly #subs = new Map<number, RelaySubscription>();
  #nextSid = 0;
  readonly #statuses = new Set<Queue<InboundStatus>>();
  #closedForGood = false;
  readonly #closed = Promise.withResolvers<void>();
  readonly #logged = new Set<string>();

  constructor(options: ListenerRelayOptions) {
    this.#options = options;
    this.#outage = options.outage;
    this.#open();
  }

  reportOutagesTo(outage: RelayOutage): void {
    this.#outage = outage;
  }

  subscribe(subject: string): RelaySocketSubscription {
    if (this.#closedForGood) throw new LoggableError("the listener's relay socket is closed");
    this.#nextSid += 1;
    const sid = this.#nextSid;
    const subscription = new RelaySubscription(sid, subject, () => this.#unsubscribe(sid));
    this.#subs.set(sid, subscription);
    this.#send({ op: "sub", sid, subject });
    return subscription;
  }

  publish(subject: string, data?: Uint8Array): void {
    if (this.#closedForGood) throw new LoggableError("the listener's relay socket is closed");
    this.#send({
      op: "pub",
      subject,
      data: Buffer.from(data ?? new Uint8Array()).toString("base64"),
    });
  }

  async flush(): Promise<void> {
    const socket = await this.#openSocket();
    if (socket !== this.#socket) {
      throw new LoggableError("the listener's relay socket closed before the flush was sent");
    }
    this.#pingSeq += 1;
    const seq = this.#pingSeq;
    const answered = Promise.withResolvers<void>();
    this.#pongs.push({ seq, resolve: answered.resolve, reject: answered.reject });
    socket.ping(String(seq));
    await answered.promise;
  }

  isClosed(): boolean {
    return this.#closedForGood;
  }

  async drain(): Promise<void> {
    if (this.#closedForGood) return;
    for (const sid of [...this.#subs.keys()]) this.#unsubscribe(sid);
    const bound = Promise.withResolvers<void>();
    const timer = setTimeout(bound.resolve, DRAIN_BOUND_MS);
    await Promise.race([this.flush().catch(() => undefined), bound.promise]);
    clearTimeout(timer);
    await this.close();
  }

  async close(): Promise<void> {
    if (this.#closedForGood) return;
    this.#closedForGood = true;
    this.#generation += 1;
    this.#stopTimers();
    clearTimeout(this.#reopenTimer);
    const socket = this.#socket;
    this.#socket = undefined;
    socket?.close(1000, "the session closed its relay socket");
    for (const subscription of this.#subs.values()) subscription.end();
    this.#subs.clear();
    for (const status of this.#statuses) status.end();
    this.#statuses.clear();
    const closed = new LoggableError("the listener's relay socket is closed");
    for (const pong of this.#pongs.splice(0)) pong.reject(closed);
    for (const waiter of this.#openWaiters.splice(0)) waiter.reject(closed);
    this.#closed.resolve();
  }

  status(): AsyncIterable<InboundStatus> {
    const queue: Queue<InboundStatus> = new Queue(() => this.#statuses.delete(queue));
    if (this.#closedForGood) queue.end();
    else this.#statuses.add(queue);
    return queue;
  }

  closed(): Promise<void> {
    return this.#closed.promise;
  }

  async follow(boundMs: number = FOLLOW_DEADLINE_MS): Promise<void> {
    if (this.#closedForGood) throw new LoggableError("the listener's relay socket is closed");
    const session = sessionName(this.#options.session);
    if (session !== this.#socketSession) {
      this.#streaks.clear();
      this.#closedWith = undefined;
      this.#open();
    }
    const bound = AbortSignal.timeout(boundMs);
    await this.#openSocket(bound).catch((error: unknown) => {
      if (!bound.aborted) throw error;
      throw new LoggableError(
        `the listener's relay socket did not open as the session ${session} within ${Math.round(boundMs / 1000)} s${this.#failureSuffix()}`
      );
    });
  }

  async opened(signal?: AbortSignal): Promise<void> {
    await this.#openSocket(signal).catch((error: unknown) => {
      if (signal?.aborted !== true) throw error;
      throw new LoggableError(
        `the listener's relay socket for ${this.#socketSession} did not open${this.#failureSuffix()}`
      );
    });
  }

  #failureSuffix(): string {
    return this.#lastFailure === "" ? "" : `: ${this.#lastFailure}`;
  }

  #openSocket(signal?: AbortSignal): Promise<Bun.WebSocket> {
    const ready = (): Bun.WebSocket | undefined =>
      this.#socket?.readyState === WebSocket.OPEN &&
      this.#socketSession === sessionName(this.#options.session)
        ? this.#socket
        : undefined;
    const { promise, resolve, reject } = Promise.withResolvers<Bun.WebSocket>();
    if (this.#closedForGood) {
      reject(new LoggableError("the listener's relay socket is closed"));
      return promise;
    }
    if (signal?.aborted === true) {
      reject(signal.reason);
      return promise;
    }
    const now = ready();
    if (now !== undefined) {
      resolve(now);
      return promise;
    }
    const stop = () => {
      const index = this.#openWaiters.indexOf(waiter);
      if (index >= 0) this.#openWaiters.splice(index, 1);
      reject(signal?.reason);
    };
    const waiter = {
      resolve: () => {
        const socket = ready();
        if (socket === undefined) {
          this.#openWaiters.push(waiter);
          return;
        }
        signal?.removeEventListener("abort", stop);
        resolve(socket);
      },
      reject: (error: Error) => {
        signal?.removeEventListener("abort", stop);
        reject(error);
      },
    };
    this.#openWaiters.push(waiter);
    signal?.addEventListener("abort", stop, { once: true });
    return promise;
  }

  #send(frame: { readonly op: string } & Readonly<Record<string, unknown>>): void {
    const socket = this.#socket;
    if (socket?.readyState !== WebSocket.OPEN) return;
    // arch: sends id=listener-websocket-nats-relay in="Agents (their plugins and worker shim)" to="Envoy listener" via="WebSocket (ws or wss) bridge to NATS (Core)" crosses="Delivery subscriptions, messages, handling proofs, and receipts" direction="two-way" when="ENVOY_INBOUND=listener or envoy.inbound=listener"
    socket.send(JSON.stringify(frame));
    this.#sentSincePong.set(frame.op, this.#pingSeq);
  }

  #unsubscribe(sid: number): void {
    const subscription = this.#subs.get(sid);
    if (subscription === undefined) return;
    this.#subs.delete(sid);
    subscription.end();
    this.#send({ op: "unsub", sid });
  }

  #logOnce(key: string, line: string): void {
    if (this.#logged.has(key)) return;
    this.#logged.add(key);
    this.#options.log(line);
  }

  #emit(type: InboundStatus["type"]): void {
    for (const status of this.#statuses) status.push({ type });
  }

  #stopTimers(): void {
    clearTimeout(this.#stableTimer);
    clearInterval(this.#livenessTimer);
    this.#stableTimer = undefined;
    this.#livenessTimer = undefined;
  }

  #open(): void {
    if (this.#closedForGood) return;
    if (this.#options.stopping?.() === true) {
      void this.close();
      return;
    }
    clearTimeout(this.#reopenTimer);
    this.#reopenTimer = undefined;
    this.#generation += 1;
    const generation = this.#generation;
    const previous = this.#socket;
    this.#socket = undefined;
    this.#stopTimers();
    previous?.close(1000, "the session opens its relay socket again");
    const dropped = new LoggableError(
      "the listener's relay socket was opened again before it answered the flush"
    );
    for (const pong of this.#pongs.splice(0)) pong.reject(dropped);
    this.#sentSincePong.clear();
    const session = sessionName(this.#options.session);
    this.#socketSession = session;
    void this.#upgradeHeaders(session).then((upgrade) => {
      if (generation !== this.#generation) return;
      if ("failed" in upgrade) {
        this.#outage.refused(upgrade.error);
        const delay = this.#reopenAfter({ refused: undefined, after: this.#closedWith });
        this.#failed(session, upgrade.failed, delay);
        return;
      }
      this.#connect(generation, session, upgrade.headers);
    });
  }

  #failed(session: string, failure: string, delay: number): void {
    this.#lastFailure = failure;
    if (failure === this.#loggedFailure) return;
    this.#loggedFailure = failure;
    this.#options.log(
      `the listener's relay socket for ${session} could not be opened: ${failure}; it is tried again in ${delay} ms, the wait doubling to a minute while it fails`
    );
  }

  async #upgradeHeaders(
    session: string
  ): Promise<
    | { readonly headers: Readonly<Record<string, string>> }
    | { readonly failed: string; readonly error: unknown }
  > {
    try {
      if (session === "") {
        throw new LoggableError("this process names no session for its relay socket");
      }
      const headers = await this.#options.credential.headers(
        "GET",
        relaySocketUrl(this.#options.url, session),
        session,
        AbortSignal.timeout(TRADE_DEADLINE_MS)
      );
      return { headers };
    } catch (error) {
      return { failed: `its token could not be had (${messageFor(error)})`, error };
    }
  }

  #connect(generation: number, session: string, headers: Readonly<Record<string, string>>): void {
    this.#presented = headers;
    const target = relaySocketUrl(this.#options.url, session).replace(/^http/, "ws");
    let socket: Bun.WebSocket;
    try {
      // arch: sends id=agent-envoy-relay in="Agents (their plugins and worker shim)" to="Envoy listener" via="WebSocket (ws or wss)" crosses="Relay subscriptions, publish requests, messages, and acknowledgements" direction="two-way" when="ENVOY_INBOUND=listener or envoy.inbound=listener"
      socket = new BunWebSocket(target, { headers, protocols: RELAY_SUBPROTOCOL });
    } catch (error) {
      const delay = this.#reopenAfter({ refused: undefined, after: this.#closedWith });
      this.#failed(session, `the socket could not be made (${messageFor(error)})`, delay);
      return;
    }
    this.#socket = socket;
    let opened = false;
    let refusal: string | undefined;
    let failure = "";
    const handshake = setTimeout(() => {
      if (generation !== this.#generation || socket.readyState !== WebSocket.CONNECTING) return;
      refusal = `the upgrade was not answered within ${RELAY_HANDSHAKE_MS / 1000} s`;
      socket.close();
    }, RELAY_HANDSHAKE_MS);
    handshake.unref?.();
    socket.addEventListener("open", () => {
      clearTimeout(handshake);
      if (generation !== this.#generation) return;
      opened = true;
      this.#opened(generation, session, socket);
    });
    socket.addEventListener("error", (event: Event) => {
      if ("message" in event && typeof event.message === "string") failure = event.message;
    });
    // arch: receives id=daemon-agent-role-notice at="Agents (their plugins and worker shim)"
    socket.addEventListener("message", (event: Event) => {
      if (generation !== this.#generation) return;
      this.#message(session, "data" in event ? event.data : undefined);
    });
    socket.addEventListener("pong", (event: Event) => {
      if (generation !== this.#generation) return;
      this.#pong(frameText("data" in event ? event.data : undefined));
    });
    socket.addEventListener("close", (event) => {
      clearTimeout(handshake);
      const status = opened ? undefined : UPGRADE_STATUS.exec(failure)?.[1];
      this.#socketClosed(generation, session, socket, {
        end: opened
          ? { closed: event.code }
          : { refused: status === undefined ? undefined : Number(status), after: this.#closedWith },
        why: event.reason === "" ? `${event.code}` : `${event.code} ${event.reason}`,
        refusal,
        failure,
      });
    });
  }

  #opened(generation: number, session: string, socket: Bun.WebSocket): void {
    const reopened = this.#everOpened;
    this.#everOpened = true;
    this.#lastFailure = "";
    this.#loggedFailure = "";
    this.#stableTimer = setTimeout(() => {
      if (generation === this.#generation) this.#streaks.clear();
    }, RELAY_STABLE_MS);
    this.#stableTimer.unref?.();
    this.#closedWith = undefined;
    const pingsAtStart = this.#pingSeq;
    this.#pongSeen = Math.max(this.#pongSeen, pingsAtStart);
    this.#livenessTimer = setInterval(() => {
      if (generation !== this.#generation) return;
      if (this.#pingSeq - this.#pongSeen >= NATS_MAX_PINGS_OUT) {
        this.#lastFailure = `the socket answered no ping for ${Math.round((NATS_MAX_PINGS_OUT * NATS_PING_INTERVAL_MS) / 1000)} s`;
        this.#options.log(`the listener's relay socket for ${session}: ${this.#lastFailure}`);
        socket.terminate();
        return;
      }
      this.#pingSeq += 1;
      socket.ping(String(this.#pingSeq));
    }, NATS_PING_INTERVAL_MS);
    this.#livenessTimer.unref?.();
    for (const subscription of this.#subs.values()) {
      this.#send({ op: "sub", sid: subscription.sid, subject: subscription.subject });
    }
    for (const waiter of this.#openWaiters.splice(0)) waiter.resolve();
    if (reopened) this.#emit("reconnect");
  }

  #pong(text: string): void {
    const seq = Number(text);
    if (!Number.isInteger(seq) || seq <= 0) return;
    this.#pongSeen = Math.max(this.#pongSeen, seq);
    const answered = this.#pongs.filter((pong) => pong.seq <= seq);
    this.#pongs = this.#pongs.filter((pong) => pong.seq > seq);
    for (const pong of answered) pong.resolve();
    for (const [op, after] of this.#sentSincePong) {
      if (after < seq) this.#sentSincePong.delete(op);
    }
  }

  #message(session: string, raw: unknown): void {
    const bytes =
      typeof raw === "string"
        ? Buffer.byteLength(raw)
        : raw instanceof ArrayBuffer || ArrayBuffer.isView(raw)
          ? raw.byteLength
          : 0;
    if (bytes > RELAY_MAX_FRAME_BYTES) {
      this.#logOnce(
        `${session}\u0000size`,
        `the listener's relay socket for ${session} sent a frame past 2 MiB, which no relay frame is; it is dropped, and its message comes again after the consumer's ack wait`
      );
      return;
    }
    let frame: unknown;
    try {
      frame = JSON.parse(frameText(raw));
    } catch {
      this.#logOnce(
        `${session}\u0000json`,
        `the listener's relay socket for ${session} sent a frame that is no JSON`
      );
      return;
    }
    if (typeof frame !== "object" || frame === null || !("op" in frame)) return;
    if (frame.op === "msg" && "sid" in frame && "subject" in frame && "data" in frame) {
      const subscription = this.#subs.get(Number(frame.sid));
      if (subscription === undefined) return;
      const headers = "headers" in frame ? relayHeaders(frame.headers) : undefined;
      if (headers === undefined) {
        this.#logOnce(
          `${session}\u0000headers`,
          `the listener's relay socket for ${session} sent a msg whose headers are not a map of names to lists of strings; it is dropped`
        );
        return;
      }
      const reply = "reply" in frame && typeof frame.reply === "string" ? frame.reply : undefined;
      subscription.push({
        subject: String(frame.subject),
        data: Buffer.from(String(frame.data), "base64"),
        ...(reply === undefined ? {} : { reply }),
        headers,
      });
      return;
    }
    if (frame.op !== "err" || !("code" in frame)) return;
    const code = String(frame.code);
    const subscription = "sid" in frame ? this.#subs.get(Number(frame.sid)) : undefined;
    if (subscription !== undefined && SUBSCRIPTION_REFUSALS[code] === true) {
      this.#subs.delete(subscription.sid);
      const refused = new LoggableError(
        `the listener's relay socket refused the subject ${subscription.subject} (${code})`
      );
      subscription.fail(refused);
      this.#logOnce(
        `${session}\u0000${code}\u0000${subscription.subject}`,
        `the listener's relay socket for ${session} refused the subject ${subscription.subject} (${code}); that subscription is closed`
      );
      if (subscription.subject === deliverSubject(session)) this.#outage.refused(refused);
      return;
    }
    const known = ERR_CODES[code] === true;
    const shown = code.length > 64 ? `${cutText(code, 64)}…` : code;
    this.#logOnce(
      `${session}\u0000${known ? code : "another code"}`,
      known
        ? `the listener's relay socket for ${session} answered ${code}`
        : `the listener's relay socket for ${session} answered ${shown}, a code this client does not know; later unknown codes are not logged`
    );
  }

  #socketClosed(
    generation: number,
    session: string,
    socket: Bun.WebSocket,
    { end, why, refusal, failure }: SocketEnd
  ): void {
    if (this.#socket === socket) this.#socket = undefined;
    if (generation !== this.#generation || this.#closedForGood) return;
    this.#stopTimers();
    const dropped = new LoggableError(`the listener's relay socket closed (${why})`);
    for (const pong of this.#pongs.splice(0)) pong.reject(dropped);
    if ("closed" in end) this.#emit("disconnect");
    if (tokenCaused(end)) this.#options.credential.stale?.(session, this.#presented);
    const delay = this.#reopenAfter(end);
    if ("closed" in end) {
      this.#closedWith = end.closed;
      const closed =
        end.closed === CLOSE_BAD_FRAME
          ? `${why}: one of the frames sent since its last pong, ${[...this.#sentSincePong.keys()].join(", ") || "none"}`
          : why;
      this.#options.log(
        `the listener's relay socket for ${session} closed (${closed}); it opens again in ${delay} ms`
      );
      return;
    }
    const said = failure.replace(/^WebSocket connection to '[^']*' failed: /, "");
    this.#failed(
      session,
      end.refused !== undefined
        ? `the listener refused the upgrade with HTTP ${end.refused}`
        : (refusal ??
            `the socket closed before it opened (${why}${said === "" ? "" : `: ${said}`})`),
      delay
    );
  }

  #reopenAfter(end: RelayEnd): number {
    const run = relayRun(end);
    const streak = this.#streaks.get(run) ?? 0;
    this.#streaks.set(run, streak + 1);
    const delay = relayReopenDelay(end, streak);
    clearTimeout(this.#reopenTimer);
    this.#reopenTimer = setTimeout(() => this.#open(), delay);
    return delay;
  }
}

export async function connectListenerRelay(
  options: ListenerRelayOptions,
  signal?: AbortSignal
): Promise<ListenerRelay> {
  const relay = new ListenerRelay(options);
  try {
    await relay.opened(signal);
  } catch (error) {
    await relay.close();
    throw error;
  }
  return relay;
}
