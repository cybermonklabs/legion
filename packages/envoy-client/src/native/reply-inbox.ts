import type { Msg, NatsConnection, Subscription } from "@nats-io/nats-core";

type Take = (body: Uint8Array) => void;

export class Listener {
  readonly #connection: Pick<NatsConnection, "subscribe">;
  readonly #subject: string;
  readonly #take: (message: Msg) => void;
  #subscription: Subscription | undefined;

  constructor(
    connection: Pick<NatsConnection, "subscribe">,
    subject: string,
    take: (message: Msg) => void
  ) {
    this.#connection = connection;
    this.#subject = subject;
    this.#take = take;
    this.listen();
  }

  listen(): void {
    this.#subscription ??= this.#connection.subscribe(this.#subject, {
      callback: (refusal, message) => {
        if (refusal === null) this.#take(message);
        else this.#subscription = undefined;
      },
    });
  }

  close(): void {
    this.#subscription?.unsubscribe();
  }
}

export class ReplyInbox {
  readonly #prefix: string;
  readonly #listener: Listener;
  readonly #open = new Map<string, Take>();

  constructor(connection: Pick<NatsConnection, "subscribe">, prefix: string) {
    this.#prefix = prefix;
    this.#listener = new Listener(connection, `${prefix}.*`, (message) => {
      if (message.headers?.hasError) return;
      this.#open.get(message.subject.slice(prefix.length + 1))?.(message.data);
    });
  }

  listen(): void {
    this.#listener.listen();
  }

  request(word: string, take: Take, publish: (address: string) => void): () => void {
    const drop = () => {
      this.#open.delete(word);
    };
    this.#open.set(word, take);
    try {
      publish(`${this.#prefix}.${word}`);
    } catch (error) {
      drop();
      throw error;
    }
    return drop;
  }

  close(): void {
    this.#open.clear();
    this.#listener.close();
  }
}

export function randomToken(): string {
  return crypto.randomUUID().replaceAll("-", "");
}
