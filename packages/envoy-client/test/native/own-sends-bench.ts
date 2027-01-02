import {
  type CanonicalScope,
  decodeRoleSendRequest,
  encodeRoleSendAnswer,
  NATS_MSG_ID_HEADER,
  type RoleSendAnswer,
} from "@legion/contracts/envoy-native";
import { headers, type Msg } from "@nats-io/nats-core";
import { MailLinks } from "../../src/native/mail-links";
import { OtherPathError } from "../../src/native/mail-path";
import type { SendAnswer, SendRequest } from "../../src/native/own-sends";
import { rightsTo, SESSION } from "./hub-bench";
import { type MemoryConnection, MemoryHub } from "./memory-nats";
import { HUB_PRESENCE } from "./role-link-cases";
import { Timeline } from "./role-mail-runs/timeline";

export const PEER = "01a2a80a-e8ad-7241-9081-1218b905fe01";
const STARTED_AT = 1_800_000_000_000;

export const toPeer = (text = "hello"): SendRequest => ({
  to: { kind: "agent", session: PEER },
  said: { text },
});
export const toReviewer = (text = "hello"): SendRequest => ({
  to: { kind: "role", project: "ACME", role: "reviewer" },
  said: { text },
});

export const toTeam = (topic = "notifications.team.ops.all"): SendRequest => ({
  to: { kind: "team", topic },
  said: { text: "hello" },
});

/** What the log or the role service does with one try: it stores the message or not, and answers or not. */
export type Turn =
  | "stores"
  | "stores in silence"
  | "is silent"
  | "nobody listens"
  | "is full"
  | { readonly fails: number };

interface Try {
  readonly at: number;
  readonly subject: string;
  readonly id: string;
  readonly body: string;
}

/** A session that sends over a stand-in hub with a stand-in of the log and of the role service. */
export class SendsBench {
  readonly clock = new Timeline(STARTED_AT, 20);
  readonly hub = new MemoryHub(this.clock);
  readonly tries: Try[] = [];
  readonly stored: string[] = [];
  readonly logs: string[] = [];
  readonly turns: Turn[] = [];
  otherwise: Turn = "stores";
  rights: CanonicalScope | undefined = rightsTo("ACME");
  isAllowed = false;
  isOnOldPath = false;
  isHubAway = false;
  connection: MemoryConnection | undefined;
  readonly links: MailLinks;
  #changed = () => {};
  readonly #server = this.hub.connect();

  constructor() {
    for (const subject of ["notifications.agent.*.*", "notifications.team.>"])
      this.#server.subscribe(subject, {
        callback: (_error, message) =>
          this.#take(message, message.headers?.get(NATS_MSG_ID_HEADER) ?? "", (sequence, repeat) =>
            JSON.stringify({
              stream: "ENVOY_NOTIFICATIONS",
              seq: sequence,
              ...(repeat && { duplicate: true }),
            })
          ),
      });
    this.#server.subscribe("envoy.roles.v1.send.session.*.*", {
      callback: (_error, message) => {
        const { publication_id } = decodeRoleSendRequest(message.data);
        const answer: RoleSendAnswer = {
          outcome: "stored",
          publication_id,
          event_id: "0123456789abcdef0123456789abcdef",
        };
        this.#take(message, publication_id, () => encodeRoleSendAnswer(answer));
      },
    });
    this.links = new MailLinks({
      session: SESSION,
      process: "p1",
      clock: this.clock,
      random: () => 0,
      presence: () => HUB_PRESENCE,
      log: (_level, text) => this.logs.push(text),
      need: "session-mail",
      signIn: async () => {
        if (this.isHubAway) throw new Error("no server answers");
        if (this.isOnOldPath) throw new OtherPathError({ kind: "old" });
        const connection = this.hub.connect();
        this.connection = connection;
        const { rights } = this;
        return {
          connection,
          rights,
          ownSends: () => this.isAllowed,
          current: () => rights === this.rights,
          follow: (changed) => {
            this.#changed = changed;
            return () => {};
          },
        };
      },
    });
  }

  start(): this {
    const nothing = () => {};
    this.links.start({
      up: nothing,
      down: nothing,
      heartbeatUp: nothing,
      rightsEnd: nothing,
      rights: nothing,
      noRights: nothing,
      push: nothing,
    });
    return this;
  }

  run(ms: number): Promise<void> {
    return this.clock.runUntil(this.clock.now() + ms);
  }

  async sent(request: SendRequest, within = 100): Promise<SendAnswer> {
    let answer: SendAnswer | undefined;
    void this.links.sends.send(request).then((value) => {
      answer = value;
    });
    await this.run(within);
    if (answer === undefined) throw new Error("the send has no answer");
    return answer;
  }

  change(rights: CanonicalScope | undefined): void {
    this.rights = rights;
    this.#changed();
  }

  seconds(): number[] {
    return this.tries.map(({ at }) => Math.floor((at - STARTED_AT) / 1_000));
  }

  #take(message: Msg, id: string, answer: (sequence: number, repeat: boolean) => string): void {
    const body = new TextDecoder().decode(message.data);
    this.tries.push({ at: this.clock.now(), subject: message.subject, id, body });
    const turn = this.turns.shift() ?? this.otherwise;
    const reply = message.reply ?? "";
    if (turn === "is silent") return;
    if (typeof turn === "object") {
      const failure = headers();
      failure.set("Nats-Service-Error-Code", String(turn.fails));
      this.#server.publish(reply, "", { headers: failure });
      return;
    }
    if (turn === "nobody listens") {
      this.#server.publish(reply, "", { headers: headers(503, "No Responders") });
      return;
    }
    if (turn === "is full") {
      const error = { code: 503, err_code: 10077, description: "maximum bytes exceeded" };
      this.#server.publish(reply, JSON.stringify({ error }));
      return;
    }
    const repeat = this.stored.includes(id);
    if (!repeat) this.stored.push(id);
    if (turn === "stores") {
      this.#server.publish(reply, answer(this.stored.indexOf(id) + 1, repeat));
    }
  }
}
