import {
  type CanonicalScope,
  type EnvoyPresence,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import { type NativeClock, systemClock } from "./clock";
import { type FittedPresence, fittingPresence } from "./presence";
import { RoleLink } from "./role-link";
import { RoleMail, type RoleMailOptions, type RoleWire } from "./role-mail";

const AGAIN_FIRST_MS = 1_000;
const AGAIN_MAX_MS = 30_000;

export interface SignedIn {
  readonly connection: NatsConnection;
  readonly rights: CanonicalScope | undefined;
  readonly follow: (changed: () => void) => () => void;
}

export interface RoleLinksOptions {
  readonly session: string;
  readonly process: string;
  readonly signIn: () => Promise<SignedIn>;
  readonly presence: () => EnvoyPresence;
  readonly log: RoleMailOptions["log"];
  readonly clock?: NativeClock;
  readonly random?: () => number;
}

interface Current {
  readonly link: RoleLink;
  readonly context: string;
  readonly unfollow: () => void;
}

type Mail = Pick<RoleMail, "up" | "down" | "rights" | "noRights" | "push">;

export class RoleLinks implements RoleWire {
  readonly #options: RoleLinksOptions;
  readonly #clock: NativeClock;
  readonly #presence: () => FittedPresence;
  #mail: Mail | undefined;
  #current: Current | undefined;
  #connecting = false;
  #changed = false;
  #tries = 0;
  #isOver = false;
  #cancelAgain: (() => void) | undefined;

  constructor(options: RoleLinksOptions) {
    this.#options = options;
    this.#clock = options.clock ?? systemClock;
    this.#presence = fittingPresence(options.presence, options.log);
  }

  start(mail: Mail): void {
    this.#mail = mail;
    void this.#connect();
  }

  send: RoleWire["send"] = (request, answer) =>
    this.#current?.link.send(request, answer) ?? (() => {});

  beat: RoleWire["beat"] = (end, answer) => this.#current?.link.beat(end, answer) ?? (() => {});

  close = (): void => {
    this.#isOver = true;
    this.#cancelAgain?.();
    this.#leave();
  };

  #leave(): void {
    const { link, unfollow } = this.#current ?? {};
    this.#current = undefined;
    unfollow?.();
    link?.close().catch((error: unknown) => this.#warn("a connection did not close", error));
  }

  #warn(what: string, error: unknown): void {
    this.#options.log("warn", `${what}: ${String(error)}`);
  }

  async #connect(): Promise<void> {
    this.#changed = true;
    if (this.#connecting) return;
    this.#connecting = true;
    while (this.#changed && !this.#isOver) {
      this.#changed = false;
      try {
        this.#take(await this.#options.signIn());
        this.#tries = 0;
      } catch (error) {
        this.#warn("the session has no connection for its roles, and dials again", error);
        this.#changed = true;
        await this.#pause();
      }
    }
    this.#connecting = false;
  }

  #pause(): Promise<void> {
    const most = Math.min(AGAIN_FIRST_MS * 2 ** this.#tries, AGAIN_MAX_MS);
    this.#tries += 1;
    const random = this.#options.random ?? Math.random;
    const { promise, resolve } = Promise.withResolvers<void>();
    const cancel = this.#clock.setTimer((most / 2) * (1 + random()), resolve);
    this.#cancelAgain = () => {
      cancel();
      resolve();
    };
    return promise;
  }

  #take(signedIn: SignedIn): void {
    const { connection, rights, follow } = signedIn;
    if (this.#isOver || rights === undefined) {
      connection.close().catch((error: unknown) => this.#warn("a connection did not close", error));
      if (this.#isOver) return;
      if (this.#current !== undefined) this.#mail?.down();
      this.#leave();
      this.#mail?.noRights();
      return;
    }
    const { session, process, log } = this.#options;
    const isCurrent = () => this.#current?.link === link;
    const link: RoleLink = new RoleLink({
      connection,
      rights,
      session,
      process,
      presence: this.#presence,
      up: () => {
        if (isCurrent()) this.#mail?.up();
      },
      down: () => {
        if (isCurrent()) this.#mail?.down();
      },
      push: (role, epoch) => {
        if (isCurrent()) this.#mail?.push(role, epoch);
      },
      warn: (text) => log("warn", text),
    });
    void connection.closed().then(() => {
      if (!isCurrent()) return;
      this.#mail?.down();
      void this.#connect();
    });
    const before = this.#current;
    const context = tokenAnswerContextId(rights, session);
    this.#current = { link, context, unfollow: follow(() => void this.#connect()) };
    if (before === undefined || before.context === context) {
      if (before !== undefined) this.#mail?.down();
      this.#mail?.up();
    } else this.#mail?.rights();
    before?.unfollow();
    before?.link.close().catch((error: unknown) => this.#warn("a connection did not close", error));
  }
}

export function openRoleMail(
  options: Omit<RoleMailOptions, "wire"> & Pick<RoleLinksOptions, "signIn" | "presence">
): RoleMail {
  const links = new RoleLinks(options);
  const mail = new RoleMail({ ...options, wire: links });
  links.start(mail);
  return mail;
}
