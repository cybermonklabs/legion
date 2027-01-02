import type { Msg, NatsConnection, Subscription } from "@nats-io/nats-core";

type Take = (body: Uint8Array) => unknown;

interface Open {
  readonly take: Take;
  readonly unserved?: (() => unknown) | undefined;
}

export class Listener {
  readonly #connection: Pick<NatsConnection, "subscribe">;
  readonly #subject: string;
  readonly #take: (message: Msg) => void;
  #subscription: Subscription | undefined;
  #closed = false;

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
    if (this.#closed) return;
    this.#subscription ??= this.#connection.subscribe(this.#subject, {
      callback: (refusal, message) => {
        if (refusal === null) this.#take(message);
        else this.#subscription = undefined;
      },
    });
  }

  close(): void {
    this.#closed = true;
    this.#subscription?.unsubscribe();
  }
}

export class ReplyInbox {
  readonly #prefix: string;
  readonly #listener: Listener;
  readonly #open = new Map<string, Open>();

  constructor(connection: Pick<NatsConnection, "subscribe">, prefix: string) {
    this.#prefix = prefix;
    this.#listener = new Listener(connection, `${prefix}.*`, (message) => {
      const word = message.subject.slice(prefix.length + 1);
      const open = this.#open.get(word);
      if (open === undefined) return;
      const { data, headers } = message;
      const isNoResponders = data.length === 0 && headers?.code === 503;
      const said = isNoResponders
        ? open.unserved
        : headers?.hasError
          ? undefined
          : () => open.take(data);
      if (said === undefined) return;
      queueMicrotask(() => {
        if (this.#open.get(word) !== open) return;
        if (said() !== false) this.#open.delete(word);
      });
    });
  }

  listen(): void {
    this.#listener.listen();
  }

  /** `unserved` answers where NATS says that no subscriber took the request; without it that says nothing. */
  request(
    word: string,
    take: Take,
    publish: (address: string) => void,
    unserved?: () => unknown
  ): () => void {
    const drop = () => {
      this.#open.delete(word);
    };
    this.#open.set(word, { take, unserved });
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
