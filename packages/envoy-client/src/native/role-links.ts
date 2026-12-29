import {
  type CanonicalScope,
  type EnvoyPresence,
  isNativeSessionId,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import type { NatsConnection } from "@nats-io/nats-core";
import { LoggableError, natsFailureReason } from "../errors";
import { type NativeClock, systemClock } from "./clock";
import { type FittedPresence, fittingPresence } from "./presence";
import { RoleLink } from "./role-link";
import { RoleMail, type RoleMailOptions } from "./role-mail";

const AGAIN_FIRST_MS = 2_000;
const AGAIN_MAX_MS = 30_000;
const STOOD_MS = 10_000;

const DIAL_MS = 20_000;
type RoleWire = RoleMailOptions["wire"];

export interface SignedIn {
  readonly connection: NatsConnection;
  readonly rights: CanonicalScope | undefined;
  /** Renews the connection's token and tells once its rights are others. Absent for a token that
   * can never state any. */
  readonly follow?: (changed: () => void) => () => void;
  readonly current: () => boolean;
}

export interface RoleLinksOptions {
  readonly session: string;
  readonly process: string;
  readonly signIn: (signal: AbortSignal) => Promise<SignedIn>;
  readonly presence: () => EnvoyPresence;
  readonly log: RoleMailOptions["log"];
  readonly clock?: NativeClock;
  readonly random?: () => number;
}

interface Current {
  readonly connection: NatsConnection;
  readonly link: RoleLink | undefined;
  readonly context: string | undefined;
  readonly since: number;
  readonly unfollow: (() => void) | undefined;
}

type Mail = Pick<
  RoleMail,
  "up" | "heartbeatUp" | "down" | "rightsEnd" | "rights" | "noRights" | "push"
>;

export class RoleLinks implements RoleWire {
  readonly #options: RoleLinksOptions;
  readonly #clock: NativeClock;
  readonly #presence: () => FittedPresence;
  #mail: Mail | undefined;
  #current: Current | undefined;
  #connecting = false;
  #changed = false;
  #rightsEnded = false;
  #tries = 0;
  #isOver = false;
  #cancelAgain: (() => void) | undefined;
  #cancelDial: (() => void) | undefined;
  #capabilities: readonly string[] = [];

  constructor(options: RoleLinksOptions) {
    this.#options = options;
    this.#clock = options.clock ?? systemClock;
    this.#presence = fittingPresence(options.presence, this.#log);
  }

  start(mail: Mail): void {
    this.#mail = mail;
    mail.down();
    void this.#connect();
  }

  capabilities = (): readonly string[] => this.#capabilities;

  send: RoleWire["send"] = (request, answer) =>
    this.#current?.link?.send(request, answer) ?? (() => {});

  beat: RoleWire["beat"] = (end, answer) => this.#current?.link?.beat(end, answer) ?? (() => {});

  close = (): void => {
    this.#isOver = true;
    this.#cancelAgain?.();
    this.#cancelDial?.();
    const left = this.#current;
    this.#current = undefined;
    if (left !== undefined) this.#leave(left);
  };

  #leave({ connection, link, unfollow }: Pick<Current, "connection" | "link" | "unfollow">): void {
    try {
      unfollow?.();
    } catch (error) {
      this.#warn("the renewal of a token did not stop", error);
    }
    this.#close(link ?? connection);
  }

  #close(open: { close(): Promise<void> }): void {
    open.close().catch((error: unknown) => this.#warn("a connection did not close", error));
  }

  readonly #log: RoleLinksOptions["log"] = (level, text) => {
    try {
      this.#options.log(level, text);
    } catch {
      return;
    }
  };

  #warn(what: string, error: unknown): void {
    this.#log("warn", `${what}: ${natsFailureReason(error)}`);
  }

  async #connect(isLost = false): Promise<void> {
    this.#changed = true;
    if (this.#connecting) return;
    this.#connecting = true;
    const { since = Number.NEGATIVE_INFINITY } = this.#current ?? {};
    if (this.#current !== undefined && this.#clock.now() - since >= STOOD_MS) this.#tries = 0;
    else if (isLost) await this.#pause();
    while (this.#changed && !this.#isOver) {
      this.#changed = false;
      let signedIn: SignedIn | undefined;
      try {
        signedIn = await this.#signIn();
        this.#take(signedIn);
      } catch (error) {
        if (signedIn !== undefined) this.#close(signedIn.connection);
        if (this.#isOver) break;
        this.#warn("the session has no connection for its roles, and dials again", error);
        this.#changed = true;
        await this.#pause();
      }
    }
    this.#connecting = false;
  }

  async #signIn(): Promise<SignedIn> {
    const expired = Promise.withResolvers<never>();
    const life = new AbortController();
    const expire = () => {
      life.abort();
      expired.reject(new LoggableError(`the role connection did not open within ${DIAL_MS} ms`));
    };
    this.#cancelDial = expire;
    const cancel = this.#clock.setTimer(DIAL_MS, expire);
    const signingIn = (async () => this.#options.signIn(life.signal))();
    signingIn.then(
      (signed) => {
        if (life.signal.aborted) void signed.connection.close();
      },
      () => {}
    );
    try {
      return await Promise.race([signingIn, expired.promise]);
    } finally {
      cancel();
      this.#cancelDial = undefined;
    }
  }

  #pause(): Promise<void> {
    const most = Math.min(AGAIN_FIRST_MS * 2 ** Math.min(this.#tries, 5), AGAIN_MAX_MS);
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
    if (connection.isClosed())
      throw new LoggableError("the role connection closed before it could be used");
    if (this.#isOver || !signedIn.current()) {
      this.#changed = true;
      this.#close(connection);
      return;
    }
    let current: Current | undefined;
    let isStale = false;
    const isCurrent = () => current !== undefined && this.#current === current;
    const link = rights && this.#linkOver(connection, rights, isCurrent);
    const unfollow = follow?.(() => {
      isStale = true;
      if (!isCurrent()) return;
      if (link !== undefined) {
        this.#rightsEnded = true;
        this.#mail?.rightsEnd();
      }
      void this.#connect();
    });
    if (isStale || this.#isOver) {
      this.#changed = true;
      this.#leave({ connection, link, unfollow });
      return;
    }
    const context = rights && tokenAnswerContextId(rights, this.#options.session);
    current = { connection, link, context, since: this.#clock.now(), unfollow };
    void connection.closed().then(() => {
      if (!isCurrent()) return;
      if (link !== undefined) this.#mail?.down();
      void this.#connect(true);
    });
    const before = this.#current;
    const isKept = link !== undefined || follow !== undefined;
    this.#current = isKept ? current : undefined;
    this.#rightsEnded = false;
    this.#tellMail(before, current);
    if (before !== undefined) this.#leave(before);
    if (!isKept) this.#leave(current);
  }

  #tellMail(before: Current | undefined, now: Current): void {
    if (now.link === undefined) {
      if (before !== undefined && before.link === undefined) return;
      if (before !== undefined) this.#mail?.down();
      if (!this.#isOver) this.#mail?.noRights();
    } else if (before !== undefined && before.context !== now.context) this.#mail?.rights();
    else {
      if (before !== undefined) this.#mail?.down();
      if (!this.#isOver) this.#up();
    }
  }

  #up(): void {
    if (this.#rightsEnded) this.#mail?.heartbeatUp();
    else this.#mail?.up();
  }

  #linkOver(
    connection: NatsConnection,
    rights: CanonicalScope,
    isCurrent: () => boolean
  ): RoleLink {
    const { session, process } = this.#options;
    return new RoleLink({
      connection,
      rights,
      session,
      process,
      presence: this.#presence,
      written: (capabilities) => {
        this.#capabilities = capabilities;
      },
      up: () => {
        if (isCurrent()) this.#up();
      },
      down: () => {
        if (isCurrent()) this.#mail?.down();
      },
      push: (role, epoch) => {
        if (isCurrent()) this.#mail?.push(role, epoch);
      },
      warn: (text) => this.#log("warn", text),
    });
  }
}

export function openRoleMail(
  options: Omit<RoleMailOptions, "wire" | "capabilities"> &
    Pick<RoleLinksOptions, "signIn" | "presence">
): RoleMail {
  if (!isNativeSessionId(options.session))
    throw new Error(`no native session can have the id ${JSON.stringify(options.session)}`);
  const links = new RoleLinks(options);
  const mail = new RoleMail({ ...options, wire: links, capabilities: links.capabilities });
  links.start(mail);
  return mail;
}
