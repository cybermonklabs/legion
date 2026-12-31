import type { RoleReleaseMode } from "@legion/contracts/envoy-native";
import { LoggableError } from "../errors";
import { type NativeClock, systemClock } from "./clock";
import type { MailStatus, RoleName, SessionMailNotice, SessionNotice, TopicChange } from "./host";
import { MailHeartbeat } from "./mail-heartbeat";
import type { Ended, NativeMailOptions, RoleHolder } from "./mail-options";
import { MailRoles } from "./mail-roles";
import { MailWaiters } from "./mail-waiters";
import { uncovered } from "./mailbox";
import { END_MS, type EndTimes, endTimes, type RoleEvent } from "./role";
import type { RoleActor } from "./role-actor";
import {
  hasEnded,
  heartbeatFence,
  heartbeatMail,
  type SessionAct,
  type SessionEvent,
  status,
} from "./session";
import { SessionActor } from "./session-actor";
import type { SessionUnder } from "./session-rights";

export type { Ended, MailWire, NativeMailOptions, RoleHolder } from "./mail-options";

const TIME_FOR_ENDS_MS = 2_000;
const WAITS_FOR: Readonly<Record<string, string>> = {
  "sign-in": "a new token",
  answer: "an answer of the service",
  pause: "the end of a pause that the service named",
  "receipt-answer": "an answer to a receipt or a refusal",
  "receipt-pause": "the end of a pause of its receipts or refusals",
  "handled-before": "what the session before has handled",
  unknown: "a heartbeat that knows its mail",
  connection: "a connection",
  host: "its host",
};

/** Roles and optional session mail of one program, with one connection and heartbeat. */
export class NativeMail {
  readonly #options: NativeMailOptions;
  readonly #clock: NativeClock;
  readonly #waiters: MailWaiters;
  readonly #roles: MailRoles;
  readonly #heartbeat: MailHeartbeat;
  readonly #session: SessionActor | undefined;
  readonly #readiness = Promise.withResolvers<void>();
  readonly ready = this.#readiness.promise;
  #end: EndTimes | undefined;
  #roleEnd: EndTimes | undefined;
  #closing: Promise<void> | undefined;
  #presenceWanted = false;
  #ended = false;

  constructor(options: NativeMailOptions) {
    this.#options = options;
    this.#clock = options.clock ?? systemClock;
    const random = options.random ?? Math.random;
    this.#waiters = new MailWaiters(this.#clock);
    this.#roles = new MailRoles(
      options,
      this.#clock,
      random,
      this.#waiters,
      () => this.#roleEnd,
      this.#log
    );
    this.#heartbeat = new MailHeartbeat({
      clock: this.#clock,
      random,
      wire: options.wire,
      mail: () => {
        if (this.#session === undefined) return undefined;
        const { mailbox_id, at_host } = heartbeatMail(this.#session.session);
        return {
          mail: mailbox_id === undefined || at_host === undefined ? {} : { mailbox_id, at_host },
          ...(this.#roles.up
            ? { fence: heartbeatFence(this.#session.session, this.#clock.now()) }
            : {}),
        };
      },
      answered: (fence, answer) => {
        if (answer.result === "stands")
          this.#session?.on({ kind: "heartbeat", fence, mail: answer.mail });
      },
      regular: () => {
        const actors = this.#roles.hear({ kind: "beat" });
        this.#session?.hear({ kind: "beat" });
        for (const actor of actors) actor.act();
        this.#session?.act();
      },
      tell: (notice) => this.#tellSession(notice),
      log: this.#log,
      moved: () => {
        if (this.#heartbeat.state.ending === "done") this.#session?.on({ kind: "presence-ended" });
        this.#waiters.look();
      },
    });
    if (options.sessionMail !== undefined) {
      this.#session = new SessionActor({
        session: options.session,
        options: options.sessionMail,
        clock: this.#clock,
        random,
        host: options.host,
        send: options.wire.ask,
        moved: () => this.#waiters.look(),
        signInAgain: options.wire.signInAgain,
        beatBy: (at) => this.#heartbeat.on({ kind: "beat-by", at }),
        ready: () => this.#readiness.resolve(),
        endPresence: () => {
          this.#presenceWanted = true;
          this.#waiters.look();
        },
        line: (line) => this.#line(line),
        failed: (what, error) =>
          this.#log("error", `session mail: ${what} failed: ${String(error)}`),
      });
    } else this.#readiness.resolve();
  }

  want(role: RoleName, previous?: string): void {
    this.#roles.want(role, previous);
  }

  take(role: RoleName, seen?: bigint): void {
    this.#roles.take(role, seen);
  }

  release(role: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on"> {
    return this.#roles.release(role, mode);
  }

  holder(role: RoleName): Promise<RoleHolder> {
    return this.#roles.holder(role);
  }

  push(role: string, epoch: bigint): void {
    this.#roles.push(role, epoch);
  }

  change(changes: readonly TopicChange[]): void {
    this.#mailbox().on({ kind: "changes", changes });
  }

  status(): MailStatus {
    return status(this.#mailbox().session);
  }

  written(capabilities: readonly string[]): void {
    this.#session?.on({ kind: "capabilities", capabilities });
  }

  live(event: Extract<SessionEvent, { kind: "live" | "live-unreadable" }>): void {
    this.#session?.on(event);
  }

  up(under?: SessionUnder): void {
    this.#connected("up", under);
  }

  heartbeatUp(): void {
    this.#heartbeat.on({ kind: "up" });
  }

  down(): void {
    this.#roles.up = false;
    this.#tellAll({ kind: "down" }, { kind: "down" }, true);
  }

  rightsEnd(): void {
    this.#roles.up = false;
    this.#tellAll({ kind: "down" }, { kind: "rights-ended" });
  }

  rights(under?: SessionUnder): void {
    this.#connected("rights", under);
  }

  noRights(): void {
    this.#roles.up = false;
    this.#roles.hasRights = false;
    this.#tellAll({ kind: "no-rights" }, { kind: "no-rights" }, true);
    this.#tellSession({ kind: "no-rights" });
  }

  #connected(kind: "up" | "rights", under: SessionUnder | undefined): void {
    this.#roles.up = true;
    this.#roles.hasRights = true;
    const actors = this.#roles.hear({ kind });
    if (under !== undefined) {
      if (kind === "rights") this.#session?.hear({ kind, under });
      this.#session?.hear({ kind: "up", under });
    }
    this.#heartbeat.on({ kind: "up" });
    for (const actor of actors) actor.act();
    this.#session?.act();
  }

  #tellAll(role: RoleEvent, session: SessionEvent, beat = false): void {
    const actors = this.#roles.hear(role);
    this.#session?.hear(session);
    if (beat && (role.kind === "down" || role.kind === "no-rights"))
      this.#heartbeat.on({ kind: role.kind });
    for (const actor of actors) actor.act();
    this.#session?.act();
  }

  close(withinMs = END_MS): Promise<void> {
    return this.#stop("close", withinMs);
  }

  async end(withinMs = END_MS): Promise<Ended> {
    const stopped = this.#stop("end", withinMs);
    if (this.#session !== undefined && !this.#session.session.end?.forever)
      throw new LoggableError("the stop of this session has finished, so it can no longer end");
    await stopped;
    return { handled: this.#session === undefined ? [] : uncovered(this.#session.session.mailbox) };
  }

  #stop(kind: "close" | "end", withinMs: number): Promise<void> {
    if (this.#ended) return this.#closing ?? Promise.resolve();
    const end = endTimes(this.#clock.now(), withinMs);
    let actors: readonly RoleActor[] = [];
    if (this.#end === undefined || end.last < this.#end.last) {
      this.#end = end;
      this.#roleEnd =
        this.#session === undefined
          ? end
          : endTimes(this.#clock.now(), Math.max(0, withinMs - TIME_FOR_ENDS_MS));
      actors = this.#roles.hear({ kind: "end" });
    }
    this.#session?.hear({ kind, withinMs });
    for (const actor of actors) actor.act();
    this.#session?.act();
    this.#waiters.look();
    this.#closing ??= this.#close();
    return this.#closing;
  }

  async #close(): Promise<void> {
    if (this.#roles.hasRights && this.#heartbeat.state.beats > 0) {
      const last = () => this.#end?.last ?? 0;
      await this.#waiters.until(
        () =>
          this.#roles.done(!this.#heartbeat.state.up) &&
          (this.#session === undefined || this.#presenceWanted),
        () => this.#roleEnd?.last ?? last()
      );
      this.#roles.end();
      this.#heartbeat.on({ kind: "end" });
      await this.#waiters.until(
        () =>
          this.#heartbeat.state.ending === "done" &&
          (this.#session === undefined || hasEnded(this.#session.session, this.#clock.now())),
        last
      );
    }
    this.crash();
  }

  crash(): void {
    this.#ended = true;
    this.#roles.end();
    for (const drop of this.#session?.end() ?? []) drop();
    this.#heartbeat.stop();
    this.#roles.up = false;
    this.#waiters.look();
    this.#options.wire.close();
  }

  readonly #log: NativeMailOptions["log"] = (level, text) => {
    try {
      this.#options.log(level, text);
    } catch {
      return;
    }
  };

  #mailbox(): SessionActor {
    if (this.#session === undefined) throw new Error("this session has role mail alone");
    return this.#session;
  }

  #line({ what, since, moves, messageId }: Extract<SessionAct, { kind: "line" }>): void {
    const from = new Date(since).toISOString();
    if (moves === undefined) {
      const of = messageId === undefined ? "" : ` for message ${messageId}`;
      this.#log("warn", `session mail: ${what}${of} at ${from}`);
    } else if (moves)
      this.#log(
        "info",
        `session mail moves again. It waited for ${WAITS_FOR[what] ?? what} since ${from}`
      );
    else this.#log("warn", `session mail waits for ${WAITS_FOR[what] ?? what} since ${from}`);
  }

  #tellSession(notice: SessionNotice | SessionMailNotice): void {
    try {
      if (this.#options.sessionMail !== undefined) this.#options.host.tellSession(notice);
      else if (notice.kind.startsWith("presence-") || notice.kind === "no-rights")
        this.#options.host.tellSession(notice as SessionNotice);
    } catch (error) {
      this.#log("error", `a word to the host failed: ${String(error)}`);
    }
  }
}
