import {
  InvalidArgumentError,
  type Msg,
  type MsgHdrs,
  type NatsConnection,
  PermissionViolationError,
  type Status,
} from "@nats-io/nats-core";
import type { NativeClock } from "../../src/native/clock";

interface Subscription {
  readonly parts: readonly string[];
  readonly callback: (error: Error | null, message: Msg) => void;
}

export class MemoryHub {
  readonly #clock: NativeClock;
  readonly #connections = new Set<MemoryConnection>();
  refuses: (subject: string) => boolean = () => false;
  refusesPublish: (subject: string) => boolean = () => false;
  dials = 0;
  mostBytes = Number.POSITIVE_INFINITY;
  readonly published: { subject: string; data: Uint8Array; reply?: string; headers?: MsgHdrs }[] =
    [];

  constructor(clock: NativeClock) {
    this.#clock = clock;
  }

  connect(): MemoryConnection & NatsConnection {
    const connection = new MemoryConnection(this);
    this.#connections.add(connection);
    this.dials += 1;
    return connection as MemoryConnection & NatsConnection;
  }

  get connected(): number {
    return this.#connections.size;
  }

  listens(subject: string): boolean {
    return [...this.#connections].some((connection) => connection.listens(subject));
  }

  later(run: () => void): void {
    this.#clock.setTimer(10, run);
  }

  leave(connection: MemoryConnection): void {
    this.#connections.delete(connection);
  }

  deliver(subject: string, data: Uint8Array, reply?: string, headers?: MsgHdrs): void {
    this.published.push({
      subject,
      data,
      ...(reply === undefined ? {} : { reply }),
      ...(headers === undefined ? {} : { headers }),
    });
    const parts = subject.split(".");
    this.later(() => {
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
  readonly #watchers = new Set<{ statuses: Status[]; next?: () => void }>();
  readonly #closed = Promise.withResolvers<undefined>();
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
    if (data.length > this.#hub.mostBytes)
      throw new InvalidArgumentError("the payload is too large");
    if (this.#hub.refusesPublish(subject)) {
      const quoted = JSON.stringify(subject);
      const error = new PermissionViolationError(
        `Permissions Violation for Publish to ${quoted}`,
        "publish",
        quoted.slice(1, -1)
      );
      this.#hub.later(() => this.#say({ type: "error", error }));
      return;
    }
    this.#hub.deliver(subject, data, options?.reply, options?.headers);
  }

  subscribe(subject: string, { callback }: Pick<Subscription, "callback">) {
    const subscription = { parts: subject.split("."), callback };
    this.#subscriptions.add(subscription);
    if (this.#hub.refuses(subject)) {
      this.#hub.later(() => {
        const error = new PermissionViolationError(
          `Permissions Violation for Subscription to "${subject}"`,
          "subscription",
          subject
        );
        this.#subscriptions.delete(subscription);
        callback(error, {} as Msg);
        this.#say({ type: "error", error });
      });
    }
    return { unsubscribe: () => this.#subscriptions.delete(subscription) };
  }

  listens(subject: string): boolean {
    return [...this.#subscriptions].some(({ parts }) => matches(parts, subject.split(".")));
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

  report(error: Error): void {
    this.#say({ type: "error", error });
  }

  async *status(): AsyncGenerator<Status> {
    const watcher: { statuses: Status[]; next?: () => void } = { statuses: [] };
    this.#watchers.add(watcher);
    try {
      while (!this.#isClosed) {
        const status = watcher.statuses.shift();
        if (status !== undefined) yield status;
        else {
          const { promise, resolve } = Promise.withResolvers<void>();
          watcher.next = resolve;
          await promise;
        }
      }
    } finally {
      this.#watchers.delete(watcher);
    }
  }

  flush(): Promise<void> {
    return Promise.resolve();
  }
  stats() {
    return { inMsgs: 0, outMsgs: 0, inBytes: 0, outBytes: 0 };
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
    for (const watcher of this.#watchers) watcher.next?.();
    this.#closed.resolve(undefined);
    return Promise.resolve();
  }

  #say(status: Status): void {
    for (const watcher of this.#watchers) {
      watcher.statuses.push(status);
      watcher.next?.();
    }
  }
}

function matches(pattern: readonly string[], parts: readonly string[]): boolean {
  for (const [i, token] of pattern.entries()) {
    if (token === ">") return parts.length > i;
    if (parts[i] === undefined || (token !== "*" && token !== parts[i])) return false;
  }
  return pattern.length === parts.length;
}
