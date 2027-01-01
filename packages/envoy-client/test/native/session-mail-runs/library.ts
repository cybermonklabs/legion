import { decodeEnvoyPresence, tokenAnswerContextId } from "@legion/contracts/envoy-native";
import type { NativeClock } from "../../../src/native/clock";
import { MailLink } from "../../../src/native/mail-link";
import type { SessionMailWire } from "../../../src/native/mail-options";
import { SignInRequests } from "../../../src/native/mail-sign-in";
import { NativeMail } from "../../../src/native/native-mail";
import { fittingPresence } from "../../../src/native/presence";
import type { SessionUnder } from "../../../src/native/session-rights";
import { scatteredFrom } from "../random";
import { RunConnection } from "./connection";
import { RunHost } from "./host";
import type { Order, Player } from "./lines";

type Of<Kind extends Order["do"]> = Extract<Order, { readonly do: Kind }>;

interface Current {
  readonly link: MailLink;
  readonly under: SessionUnder;
}

const bytes = (text: string): Uint8Array => Uint8Array.from(Buffer.from(text, "base64"));

/**
 * The library in one process of the session. The player stands in place of the NATS connection: how a connection that
 * stands, breaks or gets other rights reaches the mail is what `MailLinks` does, without its dials, since the player
 * says when a connection stands.
 */
export class Library {
  readonly host: RunHost;
  readonly #player: Player;
  readonly #start: Of<"start">;
  readonly #mail: NativeMail;
  readonly #signIns: SignInRequests;
  readonly #presence: ReturnType<typeof fittingPresence>;
  readonly #connections = new Map<number, RunConnection>();
  readonly #answers = new Map<number, (body: Uint8Array) => void>();
  #current: Current | undefined;
  #standing = Promise.withResolvers<void>();
  #isStanding = false;
  #isOver = false;

  constructor(start: Of<"start">, clock: NativeClock, player: Player) {
    this.#start = start;
    this.#player = player;
    this.host = new RunHost(player);
    const presence = decodeEnvoyPresence(start.presence);
    this.#presence = fittingPresence(
      () => presence,
      () => {}
    );
    const random = scatteredFrom(start.seed);
    this.#signIns = new SignInRequests(clock, random, () => this.#standing.promise, this.#broken);
    const { savedList, ...saved } = start.saved;
    this.#mail = new NativeMail({
      session: start.session,
      process: start.process,
      capabilities: () => [],
      log: () => {},
      clock,
      random,
      host: this.host,
      sessionMail: {
        ...saved,
        ...(savedList && {
          savedList: {
            ...savedList,
            at: { ...savedList.at, listSeq: BigInt(savedList.at.listSeq) },
          },
        }),
      },
      wire: this.#wire(),
    });
    this.#mail.down();
  }

  status(): unknown {
    return this.#mail.status();
  }

  take(order: Order): void {
    switch (order.do) {
      case "up":
        this.#up(order);
        break;
      case "down":
        this.#leaves();
        this.#mail.down();
        break;
      case "rights":
        this.#leaves();
        this.#mail.rightsEnd();
        break;
      case "live":
        this.#connections.get(order.conn)?.live(order.headers, bytes(order.body));
        break;
      case "answer":
        this.#answers.get(order.call)?.(bytes(order.body));
        break;
      case "change":
        this.#mail.change(order.changes);
        break;
      case "stop":
        this.#mail.close(order.within).catch(this.#broken);
        break;
      case "end":
        this.#mail.end(order.within).catch(this.#broken);
        break;
      case "word":
        this.host.word(order.give, order.word);
        break;
      case "saved":
        this.host.saved(order.save, order.failed);
        break;
      case "whole":
        this.host.named(order.whole, order.known ? order.changes : "not-known");
        break;
      default:
        this.#broken(`a library that runs has no order ${order.do}`);
    }
  }

  readonly #broken = (what: unknown): void =>
    this.#player.say({ do: "broken", text: String(what) });

  #wire(): SessionMailWire {
    const nothing = () => {};
    return {
      send: () => {
        this.#broken("a call for a role goes out");
        return nothing;
      },
      ask: (...call) => this.#current?.link.ask(...call) ?? nothing,
      beat: (...beat) => this.#current?.link.beat(...beat) ?? nothing,
      signInAgain: (done) => this.#signIns.ask(done),
      close: () => {
        this.#isOver = true;
        this.#signIns.close();
        const left = this.#current;
        this.#current = undefined;
        void left?.link.close();
      },
    };
  }

  #leaves(): void {
    if (!this.#isStanding) return;
    this.#isStanding = false;
    this.#standing = Promise.withResolvers<void>();
  }

  #up({ conn, rights, context }: Of<"up">): void {
    if (this.#isOver) return;
    const { session, process } = this.#start;
    const under = { context_id: tokenAnswerContextId(rights, session), rights };
    if (under.context_id !== context) this.#broken(`the rights have the context ${context}`);
    const connection = new RunConnection(session, context, ({ answer, ...request }) => {
      const call = this.#answers.size + 1;
      this.#answers.set(call, answer);
      this.#player.say({ do: "call", call, conn, ...request });
    });
    this.#connections.set(conn, connection);
    const isCurrent = () => current !== undefined && this.#current === current;
    const link = new MailLink({
      connection: connection.asNats(),
      rights,
      session,
      process,
      presence: this.#presence,
      written: (capabilities) => this.#mail.written(capabilities),
      up: () => {},
      down: () => {},
      push: () => this.#broken("a push for a role comes"),
      live: (event) => {
        if (isCurrent()) this.#mail.live(event);
      },
      warn: () => {},
    });
    const before = this.#current;
    const current: Current = { link, under };
    this.#current = current;
    if (before !== undefined && before.under.context_id !== context) this.#mail.rights(under);
    else {
      if (before !== undefined) this.#mail.down();
      this.#mail.up(under);
    }
    void before?.link.close();
    this.#isStanding = true;
    this.#standing.resolve();
  }
}
