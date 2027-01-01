import { sessionLiveSubject, sessionServiceReplyPrefix } from "@legion/contracts/envoy-native";
import {
  headers,
  type Msg,
  type MsgHdrs,
  type NatsConnection,
  type Status,
  type Subscription,
} from "@nats-io/nats-core";

const CALL = /^envoy\.catchup\.v1\.([a-z]+)\.session\.([^.]+)\.([^.]+)$/;

/** One request. The verb is the whole subject where that is none of a call, so that the player refuses it. */
export interface RunCall {
  readonly verb: string;
  readonly context: string;
  readonly body: string;
  readonly answer: (body: Uint8Array) => void;
}

/** What a link uses of a NATS connection. Here each request goes to the player, and each message comes from it. */
export class RunConnection {
  readonly #subscriptions = new Set<{
    readonly subject: string;
    readonly callback: Subscription["callback"];
  }>();

  readonly #replies: string;
  readonly #live: string;

  constructor(
    readonly session: string,
    context: string,
    readonly send: (call: RunCall) => void
  ) {
    this.#replies = sessionServiceReplyPrefix(session, context);
    this.#live = sessionLiveSubject(session, context);
  }

  /** This connection as a link takes it. */
  asNats(): NatsConnection {
    return this as unknown as NatsConnection;
  }

  publish(subject: string, body: string): void {
    const [, called = "", session, context = ""] = CALL.exec(subject) ?? [];
    const verb = session === this.session ? called : subject;
    const { request_id } = JSON.parse(body) as { readonly request_id: string };
    const address = `${this.#replies}.${request_id}`;
    this.send({ verb, context, body, answer: (answer) => this.#deliver(address, answer) });
  }

  subscribe(subject: string, { callback }: Pick<Subscription, "callback">): Partial<Subscription> {
    const subscription = { subject, callback };
    this.#subscriptions.add(subscription);
    return { unsubscribe: () => void this.#subscriptions.delete(subscription) };
  }

  /** A message on the session's live subject. */
  live(fields: Readonly<Record<string, readonly string[]>>, data: Uint8Array): void {
    const named = headers();
    for (const [name, values] of Object.entries(fields))
      for (const value of values) named.append(name, value);
    this.#deliver(this.#live, data, named);
  }

  #deliver(subject: string, data: Uint8Array, named?: MsgHdrs): void {
    const above = `${subject.slice(0, subject.lastIndexOf("."))}.*`;
    for (const subscription of [...this.#subscriptions])
      if (subscription.subject === subject || subscription.subject === above)
        subscription.callback(null, { subject, data, headers: named } as Msg);
  }

  async *status(): AsyncGenerator<Status> {}

  async close(): Promise<void> {}
}
