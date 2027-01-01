import {
  decodeCiReference,
  type SessionReadOneRequest,
  type SessionReadOneResult,
} from "@legion/contracts/envoy-native";
import { contentOf } from "./copies";
import { wayOf } from "./handover-view";
import type { Ledger } from "./ledger";
import type { Message } from "./types";

const bytes = new TextEncoder();
const MOST_BYTES = 1_000_000;

/** @internal How long the service waits for the store of the CI events. */
export const READ_MS = 18_000;
/** @internal What a second read hears while the session's first one runs. */
export const READ_AGAIN_MS = 1_000;

function covers(topic: string, subject: string): boolean {
  const names = subject.split(".");
  const parts = topic.split(".");
  return (
    (parts.at(-1) === ">" ? parts.length <= names.length : parts.length === names.length) &&
    parts.every((part, i) => part === ">" || part === "*" || part === names[i])
  );
}

/** @internal One message of the log by its number, where it is the reference of a CI event. */
export class StoredRead {
  constructor(
    readonly ledger: Ledger,
    readonly session: string
  ) {}

  answer(request: SessionReadOneRequest): SessionReadOneResult {
    const { log_id, log_seq } = request;
    const copy = this.#copyOf(request);
    if (copy === "other" || copy === undefined) return { status: "not_for_you" };
    const message = copy === "ended" ? undefined : this.#message(request);
    if (message === undefined) return { status: copy === "none" ? "not_for_you" : "ended" };
    if (!this.#isReference(message) || (copy === "none" && !this.#follows(message)))
      return { status: "not_for_you" };
    const { event } = message;
    if (event === undefined || log_id !== this.ledger.state.log.id) return { status: "ended" };
    if (bytes.encode(event).length > MOST_BYTES) return { status: "too_large" };
    const content = contentOf({ ...message, body: event });
    return {
      status: "message",
      message: { log_seq, kind: "message", message_id: message.id, ...content },
    };
  }

  /** @internal What the copy that the request names says of the number. */
  #copyOf({ copy, log_id, log_seq }: SessionReadOneRequest) {
    if (copy === undefined) return "none";
    const { state, clock } = this.ledger;
    const isRead =
      copy.session === this.session ||
      wayOf(state, copy.session, clock.now()).end === this.session;
    if (!isRead) return "none";
    const entry = this.ledger.entries(copy.session).find(({ seq }) => seq === copy.seq);
    if (entry === undefined || this.ledger.gone(entry)) return "ended";
    return entry.log_id === log_id && entry.log_seq === log_seq ? "named" : "other";
  }

  #message({ log_id, log_seq }: SessionReadOneRequest): Message | undefined {
    return this.ledger.state.log.entries
      .flatMap((entry) => (entry.kind === "message" ? [entry.message] : []))
      .find((message) => message.log_id === log_id && message.log_seq === log_seq);
  }

  #isReference({ origin_subject, body }: Message): boolean {
    return decodeCiReference(origin_subject, body) !== undefined;
  }

  #follows({ origin_subject }: Message): boolean {
    const { topics = [] } = this.ledger.current(this.session)?.list ?? {};
    return topics.some((topic) => covers(topic, origin_subject));
  }
}
