import { sessionReplyPrefix } from "@legion/contracts/envoy-native";
import type { Msg, MsgHdrs, NatsConnection, Subscription } from "@nats-io/nats-core";
import type { NativeClock } from "./clock";
import { zeroCounts } from "./counts";
import { type RandomBytes, randomId128 } from "./ids";

/**
 * The context inbox every request of a session context is answered on: the subject the session
 * account grants it, `sessionReplyPrefix(sid, ctx)`, which is also the connection's `inboxPrefix`.
 * The inbox holds one subscription under a private token of its own and gives each request a
 * reply subject under a second private token. A message on the inbox is read only when it arrives
 * on a pending request's reply subject, and then only by that request's reader, which takes it as
 * the request's one answer or drops it; a message on any other subject of the inbox, or after the
 * request ended, is dropped. Each drop is counted.
 *
 * Every wait for an answer is armed on the injected clock, so no request of the library waits on a
 * timer of its own.
 */

/** Why a message on the context inbox was dropped. */
export const INBOX_DROP_REASONS = [
  // Not under the inbox's own token, or under no pending request's reply token.
  "no_pending_request",
  // On a pending request's reply subject, but not the answer it waits for: a PubAck, another type,
  // no JSON.
  "undecodable_answer",
  // An answer of the right type naming another request id, or a context change's answer naming
  // another change id, which stands in a change's answer where a request id stands.
  "wrong_request_id",
] as const;
export type InboxDropReason = (typeof INBOX_DROP_REASONS)[number];

/** What a request's reader made of one message on its reply subject. */
export type InboxRead<T> =
  | { readonly value: T }
  | { readonly drop: Exclude<InboxDropReason, "no_pending_request"> };

/** What became of one request. */
export type InboxOutcome<T> =
  | { readonly type: "answer"; readonly value: T }
  /** No answer within its wait. */
  | { readonly type: "lost" }
  /** The server answered that nothing listens on the request's subject. */
  | { readonly type: "no_responders" }
  /** The inbox was closed first. */
  | { readonly type: "closed" };

/** The status a server's no-responders message carries. */
const NO_RESPONDERS_STATUS = 503;

interface Pending {
  readonly read: (message: Msg) => InboxRead<unknown>;
  readonly settle: (outcome: InboxOutcome<unknown>) => void;
}

export interface ContextInboxOptions {
  /** A connection whose `inboxPrefix` is `sessionReplyPrefix(session, context)`. */
  readonly connection: NatsConnection;
  readonly session: string;
  readonly context: string;
  readonly clock: NativeClock;
  readonly random: RandomBytes;
}

export class ContextInbox {
  private readonly connection: NatsConnection;
  private readonly clock: NativeClock;
  private readonly random: RandomBytes;
  /** `<context inbox>.<the inbox's private token>`. */
  private readonly prefix: string;
  private readonly subscription: Subscription;
  private readonly pending = new Map<string, Pending>();
  private readonly drops: Record<InboxDropReason, number>;
  private closed = false;

  /** Subscribes the inbox; the caller confirms it with the connection's flush. */
  constructor(options: ContextInboxOptions) {
    this.connection = options.connection;
    this.clock = options.clock;
    this.random = options.random;
    this.prefix = `${sessionReplyPrefix(options.session, options.context)}.${randomId128(options.random)}`;
    this.drops = zeroCounts(INBOX_DROP_REASONS);
    this.subscription = this.connection.subscribe(`${this.prefix}.*`, {
      callback: (error, message) => {
        if (error === null) this.receive(message);
      },
    });
  }

  /** How many of each drop it has counted. */
  counters(): Readonly<Record<InboxDropReason, number>> {
    return { ...this.drops };
  }

  /** Whether a message of `bytes`, its payload and header block together, fits the max payload of
   *  the server the connection holds now, past which nats.js refuses it before sending. */
  fits(bytes: number): boolean {
    const max = this.connection.info?.max_payload;
    return max === undefined || bytes <= max;
  }

  /**
   * Publishes `payload` on `subject` with a reply subject of its own and resolves with the first
   * message `read` takes, or as lost once `waitMs` of the injected clock pass. The publish is made
   * before this returns. A publish nats.js refuses before sending (a message past the server's
   * max payload, a closed connection) throws its error here, and leaves no request pending.
   */
  request<T>(
    subject: string,
    payload: string | Uint8Array,
    waitMs: number,
    read: (message: Msg) => InboxRead<T>,
    headers?: MsgHdrs
  ): Promise<InboxOutcome<T>> {
    if (this.closed) return Promise.resolve({ type: "closed" });
    const token = randomId128(this.random);
    const { promise, resolve } = Promise.withResolvers<InboxOutcome<T>>();
    const cancel = this.clock.setTimer(waitMs, () => {
      if (this.pending.delete(token)) resolve({ type: "lost" });
    });
    this.pending.set(token, {
      read,
      settle: (outcome) => {
        cancel();
        resolve(outcome as InboxOutcome<T>);
      },
    });
    try {
      this.connection.publish(subject, payload, {
        reply: `${this.prefix}.${token}`,
        ...(headers === undefined ? {} : { headers }),
      });
    } catch (error) {
      this.pending.delete(token);
      cancel();
      throw error;
    }
    return promise;
  }

  /** Ends every pending request as `closed` and unsubscribes the inbox. */
  close(): void {
    if (this.closed) return;
    this.closed = true;
    for (const [token, pending] of this.pending) {
      this.pending.delete(token);
      pending.settle({ type: "closed" });
    }
    this.subscription.unsubscribe();
  }

  private receive(message: Msg): void {
    const token = message.subject.slice(this.prefix.length + 1);
    const pending = this.pending.get(token);
    if (pending === undefined) {
      this.drops.no_pending_request += 1;
      return;
    }
    if (message.headers?.code === NO_RESPONDERS_STATUS && message.data.length === 0) {
      this.pending.delete(token);
      pending.settle({ type: "no_responders" });
      return;
    }
    const read = pending.read(message);
    if ("drop" in read) {
      this.drops[read.drop] += 1;
      return;
    }
    this.pending.delete(token);
    pending.settle({ type: "answer", value: read.value });
  }
}
