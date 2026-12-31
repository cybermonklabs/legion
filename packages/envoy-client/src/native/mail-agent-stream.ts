import { agentStreamControlSubject, agentStreamFramesSubject } from "@legion/contracts";
import type { Msg } from "@nats-io/nats-core";
import type { MailLink } from "./mail-link";

export type TakeOrder = (order: Uint8Array, reply?: (answer: Uint8Array) => boolean) => void;

/** Carries the agent's live view on whichever connection stands. */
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

  /** Nobody is subscribed before the host takes orders, so that who asks hears at once that nobody answers. */
  listen(): void {
    const link = this.#link();
    if (link === undefined || link === this.#heard || this.#take === undefined) return;
    this.#heard = link;
    link.listen(agentStreamControlSubject(this.#session), (message) => {
      if (this.#link() === link) this.#hear(message);
    });
  }

  #hear({ data, reply = "" }: Msg): void {
    try {
      if (admitsReply(this.#session, reply))
        this.#take?.(data, (answer) => this.#send(reply, answer));
      else this.#take?.(data);
    } catch (error) {
      this.#failed(error);
    }
  }

  #send(subject: string, data: Uint8Array): boolean {
    return this.#link()?.publish(subject, data) ?? false;
  }
}

/** The server refuses an answer on any other subject, and the connection would read that as a word on its rights. */
function admitsReply(session: string, subject: string): boolean {
  const [root, , owner, ...rest] = subject.split(".");
  return root === "_INBOX" && owner === session && rest.length > 0;
}
