import type { RoleReleaseMode } from "@legion/contracts/envoy-native";
import { LoggableError } from "../errors";
import { type NativeClock, systemClock } from "./clock";
import { uncoveredGiven } from "./given-again";
import type { MailStatus, RoleName, SessionNotice, TopicChange } from "./host";
import { MailHeartbeat } from "./mail-heartbeat";
import { failureText, logLine } from "./mail-log";
import type { Ended, NativeMailOptions, RoleHolder } from "./mail-options";
import { MailRoles } from "./mail-roles";
import { MailWaiters } from "./mail-waiters";
import { uncovered } from "./other-mailboxes";
import { END_MS, type EndTimes, endTimes, type RoleEvent } from "./role";
import type { RoleActor } from "./role-actor";
import {
  hasEnded,
  heartbeatFence,
  heartbeatMail,
  owesHandled,
  type SessionEvent,
  status,
} from "./session";
import { SessionActor } from "./session-actor";
import { isEndOpen, TIME_FOR_ENDS_MS } from "./session-ends";
import type { SessionUnder } from "./session-rights";

export type { Ended, MailWire, NativeMailOptions, RoleHolder } from "./mail-options";

const LATE_ENDS_MS = 30_000;
/** The longest that the session before takes from the opening of this one: its host has five seconds to stop, and then it ends. */
const ENDED_BEFORE_MS = 5_000 + END_MS + 1000;

export class NativeMail {
  readonly #options: NativeMailOptions;
  readonly #clock: NativeClock;
  readonly #openedAt: number;
  readonly #waiters: MailWaiters;
  readonly #roles: MailRoles;
  readonly #heartbeat: MailHeartbeat;
  readonly #session: SessionActor | undefined;
  readonly #readiness = Promise.withResolvers<void>();
  readonly ready = this.#readiness.promise;
  #end: EndTimes | undefined;
  #roleEnd: EndTimes | undefined;
  #closing: Promise<void> | undefined;
  #isReplaced = false;
  #presenceWanted = false;
  #ended = false;

  constructor(options: NativeMailOptions) {
    this.#options = options;
    this.#clock = options.clock ?? systemClock;
    this.#openedAt = this.#clock.now();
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
      readRoleMail: () => this.#roles.tell({ kind: "read-mail" }),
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
          if (this.#presenceWanted) this.#endPresence();
          this.#presenceWanted = true;
          this.#waiters.look();
        },
        line: (line) => logLine(this.#log, line),
        failed: (what, error) =>
          this.#log("error", `session mail: ${what} failed: ${failureText(error)}`),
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
    this.#heartbeat.take({ kind: "up" });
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
    this.#bar("no-rights");
    if (!this.#ended) this.#tellSession({ kind: "no-rights" });
  }

  pathUnknown(reason: string): void {
    if (!this.#ended) this.#session?.on({ kind: "path-unknown", reason });
  }

  oldPath(): void {
    if (this.#ended) this.crash();
    else this.#bar("old-path");
  }

  #bar(kind: "no-rights" | "old-path"): void {
    this.#roles.up = false;
    this.#roles.hasRights = false;
    this.#tellAll({ kind: "no-rights" }, { kind }, true);
  }

  /** @internal `differs` has the service's words for the parts in which the other connection's list is another one. */
  signInRefused(differs: string): void {
    if (this.#ended) return;
    const words = differs.split(" ");
    const first = (["projects", "access", "identity"] as const).find((one) => words.includes(one));
    this.#session?.on({
      kind: "sign-in-refused",
      ...(first === undefined ? {} : { differs: first }),
    });
  }

  #connected(kind: "up" | "rights", under: SessionUnder | undefined): void {
    this.#roles.up = true;
    this.#roles.hasRights = true;
    const actors = this.#roles.hear({ kind });
    if (under !== undefined) {
      if (kind === "rights") this.#session?.hear({ kind, under });
      this.#session?.hear({ kind: "up", under });
    }
    this.#heartbeat.take({ kind: "up" });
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
    return this.#stop({ kind: "close", withinMs });
  }

  async end(withinMs = END_MS, why?: "replaced"): Promise<Ended> {
    const stopped = this.#stop({ kind: "end", withinMs, isReplaced: why === "replaced" });
    if (this.#session !== undefined && !this.#session.session.end?.forever)
      throw new LoggableError("the stop of this session has finished, so it can no longer end");
    await stopped;
    if (this.#session === undefined) return { handled: [] };
    const { session } = this.#session;
    return { handled: [...uncovered(session), ...uncoveredGiven(session.again)] };
  }

  #stop(event: Extract<SessionEvent, { kind: "close" | "end" }>): Promise<void> {
    if (this.#ended) return this.#closing ?? Promise.resolve();
    const now = this.#clock.now();
    const last = Math.min(this.#end?.last ?? Infinity, now + event.withinMs);
    const isReplaced = event.kind === "end" && event.isReplaced === true;
    this.#isReplaced = isReplaced;
    let actors: readonly RoleActor[] = [];
    if (last !== this.#end?.last || isReplaced) {
      this.#end = endTimes(now, last - now, isReplaced);
      this.#roleEnd =
        this.#session === undefined
          ? this.#end
          : endTimes(now, Math.max(0, last - now - TIME_FOR_ENDS_MS), isReplaced);
      actors = this.#roles.hear({ kind: "end" });
    }
    this.#session?.hear(event);
    for (const actor of actors) actor.act();
    this.#session?.act();
    this.#waiters.look();
    this.#closing ??= this.#close();
    return this.#closing;
  }

  async #close(): Promise<void> {
    const last = () => this.#end?.last ?? 0;
    const hasBeaten = this.#roles.hasRights && this.#heartbeat.state.beats > 0;
    if (hasBeaten) {
      const rolesBy = () => this.#roleEnd?.last ?? last();
      await this.#waiters.until(() => this.#roles.done(!this.#heartbeat.state.up), rolesBy);
      this.#roles.end();
      if (this.#session !== undefined) {
        this.#session.on({ kind: "roles-ended" });
        await this.#waiters.until(() => this.#presenceWanted, rolesBy);
      }
      this.#endPresence();
      await this.#waiters.until(
        () =>
          this.#session === undefined
            ? this.#heartbeat.state.ending === "done"
            : hasEnded(this.#session.session, this.#clock.now()),
        last
      );
    }
    if (this.#owesHandled) {
      this.#heartbeat.stop();
      this.#options.wire.close();
      const by = () =>
        this.#isReplaced ? Math.max(last(), this.#openedAt + ENDED_BEFORE_MS) : last();
      if (!(await this.#waiters.until(() => !this.#owesHandled, by)))
        this.#log(
          "warn",
          "session mail: the session ended before handledBefore had its answer, so those ids are not passed on"
        );
    } else if (hasBeaten && this.#isEndOpen) {
      void this.#outlast();
      return;
    }
    this.crash();
  }

  #endPresence(): void {
    this.#heartbeat.on({ kind: "end", hurriesUntil: this.#session?.session.end?.last });
  }

  get #isEndOpen(): boolean {
    return (
      this.#roles.hasRights &&
      this.#session !== undefined &&
      isEndOpen(this.#session.session, this.#clock.now())
    );
  }

  /** The stop is over for the host, and only the connection stays for what is open about the ends. */
  async #outlast(): Promise<void> {
    this.#ended = true;
    this.#roles.end();
    const by = this.#clock.now() + LATE_ENDS_MS;
    await this.#waiters.until(
      () => !this.#isEndOpen,
      () => by
    );
    this.crash();
  }

  get #owesHandled(): boolean {
    return this.#session !== undefined && owesHandled(this.#session.session);
  }

  crash(): void {
    this.#ended = true;
    this.#roles.end();
    for (const drop of this.#session?.end() ?? []) drop();
    this.#heartbeat.stop();
    this.#roles.up = false;
    this.#readiness.resolve();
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

  #tellSession(notice: SessionNotice): void {
    try {
      this.#options.host.tellSession(notice);
    } catch (error) {
      this.#log("error", `a word to the host failed: ${failureText(error)}`);
    }
  }
}
