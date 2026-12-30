import {
  type Msg,
  type MsgHdrs,
  type NatsConnection,
  PermissionViolationError,
  type Status,
} from "@nats-io/nats-core";
import type { NativeClock } from "../../src/native/clock";

const HOP_MS = 10;

interface Subscription {
  readonly parts: readonly string[];
  readonly callback: (error: Error | null, message: Msg) => void;
}

export class MemoryHub {
  readonly #clock: NativeClock;
  readonly #connections = new Set<MemoryConnection>();
  refuses: (subject: string) => boolean = () => false;

  constructor(clock: NativeClock) {
    this.#clock = clock;
  }

  connect(): MemoryConnection & NatsConnection {
    const connection = new MemoryConnection(this);
    this.#connections.add(connection);
    return connection as MemoryConnection & NatsConnection;
  }

  get connected(): number {
    return this.#connections.size;
  }

  later(run: () => void): void {
    this.#clock.setTimer(HOP_MS, run);
  }

  leave(connection: MemoryConnection): void {
    this.#connections.delete(connection);
  }

  deliver(subject: string, data: Uint8Array, reply?: string, headers?: MsgHdrs): void {
    const parts = subject.split(".");
    this.#clock.setTimer(HOP_MS, () => {
      for (const connection of this.#connections) {
        connection.take(parts, {
          subject,
          data,
          ...(reply === undefined ? {} : { reply }),
          ...(headers === undefined ? {} : { headers }),
          respond: (answer: string) => {
            if (reply !== undefined) connection.publish(reply, answer);
            return reply !== undefined;
          },
        } as Msg);
      }
    });
  }
}

export class MemoryConnection {
  readonly #hub: MemoryHub;
  readonly #subscriptions = new Set<Subscription>();
  readonly #statuses: Status[] = [];
  readonly #closed = Promise.withResolvers<undefined>();
  #next: (() => void) | undefined;
  #isUp = true;
  #isClosed = false;

  constructor(hub: MemoryHub) {
    this.#hub = hub;
  }

  publish(
    subject: string,
    payload: string | Uint8Array,
    options?: { readonly reply?: string; readonly headers?: MsgHdrs }
  ): void {
    if (this.#isClosed) throw new Error("the connection is closed");
    if (!this.#isUp) return;
    const data = typeof payload === "string" ? new TextEncoder().encode(payload) : payload;
    this.#hub.deliver(subject, data, options?.reply, options?.headers);
  }

  subscribe(subject: string, { callback }: Pick<Subscription, "callback">) {
    const subscription = { parts: subject.split("."), callback };
    this.#subscriptions.add(subscription);
    if (this.#hub.refuses(subject)) {
      this.#hub.later(() => {
        const text = `Permissions Violation for Subscription to "${subject}"`;
        const error = new PermissionViolationError(text, "subscription", subject);
        this.#subscriptions.delete(subscription);
        callback(error, {} as Msg);
        this.#say({ type: "error", error });
      });
    }
    return { unsubscribe: () => this.#subscriptions.delete(subscription) };
  }

  take(parts: readonly string[], message: Msg): void {
    if (!this.#isUp || this.#isClosed) return;
    for (const subscription of this.#subscriptions) {
      if (matches(subscription.parts, parts)) subscription.callback(null, message);
    }
  }

  break(): void {
    this.#isUp = false;
    this.#say({ type: "disconnect", server: "" });
  }

  comeBack(): void {
    this.#isUp = true;
    this.#say({ type: "reconnect", server: "" });
  }

  async *status(): AsyncGenerator<Status> {
    while (!this.#isClosed) {
      const status = this.#statuses.shift();
      if (status !== undefined) yield status;
      else {
        const { promise, resolve } = Promise.withResolvers<void>();
        this.#next = resolve;
        await promise;
      }
    }
  }

  flush(): Promise<void> {
    return Promise.resolve();
  }

  isClosed(): boolean {
    return this.#isClosed;
  }

  closed(): Promise<undefined> {
    return this.#closed.promise;
  }

  close(): Promise<void> {
    this.#isClosed = true;
    this.#hub.leave(this);
    this.#next?.();
    this.#closed.resolve(undefined);
    return Promise.resolve();
  }

  #say(status: Status): void {
    this.#statuses.push(status);
    this.#next?.();
  }
}

function matches(pattern: readonly string[], parts: readonly string[]): boolean {
  for (const [i, token] of pattern.entries()) {
    if (token === ">") return parts.length > i;
    if (parts[i] === undefined || (token !== "*" && token !== parts[i])) return false;
  }
  return pattern.length === parts.length;
}
