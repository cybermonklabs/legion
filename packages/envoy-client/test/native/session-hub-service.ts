import {
  type CanonicalScope,
  type NativeHeaders,
  sessionMailboxSubject,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { type JetStreamClient, jetstream } from "@nats-io/jetstream";
import { headers, type Msg, type NatsConnection } from "@nats-io/nats-core";
import { systemClock } from "../../src/native/clock";
import { envelopeText } from "./envelope-text";
import { wireOf } from "./session-mail/copies";
import { SessionService } from "./session-mail/service";
import type { Verb } from "./session-mail/types";

function wireHeaders(fields: NativeHeaders) {
  const made = headers();
  for (const [key, value] of fields) made.append(key, value);
  return made;
}

/** The stand-in of the read service and of fan-out for one session, over real connections and a real stream. */
export class SessionHubService {
  readonly service = new SessionService({
    now: () => Math.floor(systemClock.now()),
    setTimer: systemClock.setTimer,
  });
  readonly faults: string[] = [];
  readonly #session: string;
  readonly #answers: NatsConnection;
  readonly #stream: JetStreamClient;
  readonly #callers = new Map<string, string>();
  #written = 0;
  #last = 0n;
  #stored = 0;

  constructor(session: string, answers: NatsConnection, fanout: NatsConnection) {
    this.#session = session;
    this.#answers = answers;
    this.#stream = jetstream(fanout);
    answers.subscribe("envoy.catchup.v1.*.session.>", {
      callback: (error, message) => {
        if (error === null) this.#take(message);
        else this.faults.push(error.message);
      },
    });
  }

  /** The service knows the login of `program` with these rights from now on. */
  admit(program: string, rights: CanonicalScope): string {
    const context = tokenAnswerContextId(rights, this.#session);
    const before = this.#callers.get(context);
    if (before !== undefined) this.service.disconnect(before);
    const caller = this.service.connect({ session: this.#session, program, rights }, (frame) => {
      this.#write();
      if (frame.kind === "answer" && !this.#answers.isClosed())
        this.#answers.publish(frame.subject, frame.body, { headers: wireHeaders(frame.headers) });
    });
    this.#callers.set(context, caller);
    return caller;
  }

  store(text: string): void {
    this.#stored += 1;
    this.service.store(this.#session, {
      id: this.#stored.toString(16).padStart(64, "0"),
      body: envelopeText(text),
      project: "ACME",
    });
    this.#write();
  }

  /** Whatever has reached the service's server is heard after this. */
  flush(): Promise<void> {
    return this.#answers.flush();
  }

  holdFanout(isHeld: boolean): void {
    this.service.holdFanout(isHeld);
    this.#write();
  }

  calls(verb: Verb, from = 0) {
    return this.service.asked.slice(from).filter((call) => call.verb === verb);
  }

  isAllConfirmed(): boolean {
    return this.service.place(this.#session).seq >= this.#last;
  }

  #take(message: Msg): void {
    const [session, context = ""] = message.subject.split(".").slice(-2);
    const caller = this.#callers.get(context);
    if (session !== this.#session || caller === undefined) {
      this.faults.push(`a call of nobody: ${message.subject}`);
      return;
    }
    this.service.send(caller, {
      subject: message.subject,
      body: message.data,
      headers: [...(message.headers ?? [])].flatMap(([key, values]) =>
        values.map((value) => [key, value] as const)
      ),
      ...(message.reply ? { reply: message.reply } : {}),
    });
  }

  #write(): void {
    for (const entry of this.service.entries(this.#session, this.#written)) {
      this.#written += 1;
      this.#last = entry.seq;
      const { headers: fields, body } = wireOf("mailbox-1", this.#session, entry);
      this.#stream
        .publish(sessionMailboxSubject(this.#session, entry.context), body, {
          headers: wireHeaders(fields),
        })
        .then(
          ({ seq }) => {
            if (BigInt(seq) !== entry.seq) this.faults.push(`${entry.seq} is stored as ${seq}`);
          },
          (error: unknown) => this.faults.push(`${entry.seq} is not stored: ${String(error)}`)
        );
    }
  }
}
