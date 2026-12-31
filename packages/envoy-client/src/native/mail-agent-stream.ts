import { agentStreamControlSubject, agentStreamFramesSubject } from "@legion/contracts";
import type { Msg } from "@nats-io/nats-core";
import type { MailLink } from "./mail-link";

export type TakeOrder = (
  order: Uint8Array,
  reply?: (answer: Uint8Array) => boolean
) => void | Promise<void>;

export class MailAgentStream {
  readonly #session: string;
  readonly #link: () => MailLink | undefined;
  readonly #failed: (error: unknown) => void;
  #take: TakeOrder | undefined;
  #heard: MailLink | undefined;

  constructor(session: string, link: () => MailLink | undefined, failed: (error: unknown) => void) {
    this.#session = session;
    this.#link = link;
    this.#failed = failed;
  }

  sendFrame(frame: Uint8Array): boolean {
    return this.#send(agentStreamFramesSubject(this.#session), frame);
  }

  onOrder(take: TakeOrder): void {
    this.#take = take;
    this.listen();
  }

  listen(): void {
    const link = this.#link();
    if (link === undefined || link === this.#heard || this.#take === undefined) return;
    this.#heard = link;
    link.listen(agentStreamControlSubject(this.#session), (message) => {
      if (this.#link() === link) void this.#hear(message);
    });
  }

  async #hear({ data, reply = "" }: Msg): Promise<void> {
    try {
      if (admitsReply(this.#session, reply))
        await this.#take?.(data, (answer) => this.#send(reply, answer));
      else await this.#take?.(data);
    } catch (error) {
      this.#failed(error);
    }
  }

  #send(subject: string, data: Uint8Array): boolean {
    return this.#link()?.publish(subject, data) ?? false;
  }
}

function admitsReply(session: string, subject: string): boolean {
  const parts = subject.split(".");
  const [root, , owner, ...rest] = parts;
  return root === "_INBOX" && owner === session && rest.length > 0 && !parts.includes("");
}
