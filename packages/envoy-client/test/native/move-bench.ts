import { brokerSignIn } from "../../src/native/broker-sign-in";
import type { SessionMailHost } from "../../src/native/host";
import { openSessionMail } from "../../src/native/mail-open";
import type { SessionMail } from "../../src/native/mail-options";
import type { NatsToken } from "../../src/nats-credential";
import { rightsTo, SESSION } from "./hub-bench";
import { Bench } from "./mail-bench";
import { PATH_SERVERS, pathToken } from "./path-token";
import type { RecordedHost } from "./recorded-host";

interface Answer {
  readonly path: string;
  readonly problem?: string;
  readonly place?: number;
  readonly projects?: readonly string[];
  readonly renewsAtOnce?: true;
}

/** A session whose sign-in gets its path from the broker's answers. */
export class MoveBench extends Bench {
  readonly trades: number[] = [];
  says: Answer = { path: "native" };
  #held: NatsToken | undefined;

  /** The next program of the session, over what `record` has saved. `host` is what the library calls, where that is another. */
  over(record: RecordedHost, host: SessionMailHost = record): SessionMail {
    this.saved = record.options(this.clock.now());
    return this.session(host);
  }

  override session(host?: SessionMailHost): SessionMail {
    const opening = this.opening();
    const signIn = brokerSignIn({
      env: {},
      session: SESSION,
      servers: PATH_SERVERS.native,
      connectionName: "host",
      warn: (text) => this.logs.push(text),
      clock: this.clock,
      tokens: {
        held: () => this.#held,
        drop: (token) => {
          if (token === this.#held) this.#held = undefined;
        },
        trade: async () => {
          const { renewsAt = 0 } = this.#held ?? {};
          return this.#held === undefined || Date.now() >= renewsAt ? this.trade() : this.#held;
        },
      },
      dial: async ({ authenticator }) => {
        if (typeof authenticator === "function") await authenticator("nonce");
        return this.dial();
      },
    });
    return openSessionMail({ ...opening, host: host ?? opening.host, signIn });
  }

  /** The program's token client gets a new token, whoever asked for it. */
  trade(): NatsToken {
    this.trades.push(this.clock.now() - this.startedAt);
    const { path, problem, place = null, projects, renewsAtOnce } = this.says;
    const { token, renewsAt, ...rest } = pathToken(`token-${this.trades.length}`, path, problem);
    this.#held = {
      ...rest,
      token: {
        ...token,
        pathPlace: place,
        ...(projects === undefined ? {} : { authority: rightsTo(...projects) }),
      },
      renewsAt: renewsAtOnce ? Date.now() : renewsAt,
    };
    return this.#held;
  }
}
