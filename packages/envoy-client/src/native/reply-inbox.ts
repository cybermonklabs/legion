import type { MsgHdrs, NatsConnection, Subscription } from "@nats-io/nats-core";

type Take = (body: Uint8Array) => void;

export class ReplyInbox {
  readonly #connection: Pick<NatsConnection, "publish" | "subscribe">;
  readonly #prefix: string;
  readonly #subscription: Subscription;
  readonly #open = new Map<string, Take>();

  constructor(connection: Pick<NatsConnection, "publish" | "subscribe">, prefix: string) {
    this.#connection = connection;
    this.#prefix = `${prefix}.${randomToken()}`;
    this.#subscription = connection.subscribe(`${this.#prefix}.*`, {
      callback: (error, message) => {
        if (error !== null || message.headers?.hasError) return;
        this.#open.get(message.subject.slice(this.#prefix.length + 1))?.(message.data);
      },
    });
  }

  request(subject: string, payload: string, take: Take, headers?: MsgHdrs): () => void {
    const token = randomToken();
    const drop = () => {
      this.#open.delete(token);
    };
    this.#open.set(token, take);
    try {
      this.#connection.publish(subject, payload, {
        reply: `${this.#prefix}.${token}`,
        ...(headers === undefined ? {} : { headers }),
      });
    } catch (error) {
      drop();
      throw error;
    }
    return drop;
  }

  close(): void {
    this.#open.clear();
    this.#subscription.unsubscribe();
  }
}

export function randomToken(): string {
  return crypto.randomUUID().replaceAll("-", "");
}
