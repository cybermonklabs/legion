import type { RoleReleaseMode } from "@legion/contracts/envoy-native";
import { type NativeClock, systemClock } from "./clock";
import type { RoleName, SessionMailNotice, SessionNotice, TopicChange } from "./host";
import { MailHeartbeat } from "./mail-heartbeat";
import type { Ended, NativeMailOptions, RoleHolder } from "./mail-options";
import { MailRoles } from "./mail-roles";
import { MailWaiters } from "./mail-waiters";
import { END_MS, type EndTimes, endTimes, type RoleEvent } from "./role";
import { hasEnded, heartbeatFence, heartbeatMail, type SessionEvent, status } from "./session";
import { SessionActor } from "./session-actor";

export type { Ended, MailWire, NativeMailOptions, RoleHolder } from "./mail-options";
/** Current progress of this program's session-mail reading. */
export interface MailStatus {
  readonly number: { readonly seq: bigint; readonly log_seq: bigint; readonly log_id: string };
  readonly reach: bigint;
  readonly answered?: { readonly seq: bigint; readonly log_seq: bigint; readonly log_id: string };
  readonly movedAt?: number;
  readonly oldestOpen?: number;
  readonly handledAbove: number;
  readonly live: number;
  readonly page: number;
  readonly dropped: number;
  readonly reads: Readonly<Record<string, number>>;
}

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
  #forever = false;
  #presenceWanted = false;
  #isLast = false;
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
          ...(this.#roles.up ? { fence: heartbeatFence(this.#session.session) } : {}),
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
        beatBy: (at) => this.#heartbeat.on({ kind: "beat-by", at }),
        ready: () => this.#readiness.resolve(),
        endPresence: () => {
          this.#presenceWanted = true;
          this.#waiters.look();
        },
        line: (line) =>
          this.#log(
            line.moves ? "info" : "warn",
            `session mail ${line.moves ? "moves again" : `waits for ${line.what}`} since ${new Date(line.since).toISOString()}`
          ),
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
    if (this.#session === undefined) throw new Error("session mail is not enabled");
    this.#session.on({ kind: "changes", changes });
  }

  status(): MailStatus | undefined {
    return this.#session === undefined ? undefined : status(this.#session.session);
  }

  written(capabilities: readonly string[]): void {
    this.#session?.on({ kind: "capabilities", capabilities });
  }

  live(event: Extract<SessionEvent, { kind: "live" | "live-unreadable" }>): void {
    this.#session?.on(event);
  }

  up(): void {
    this.#connected("up");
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
    this.#tellAll({ kind: "down" }, { kind: "rights" });
  }

  rights(): void {
    this.#connected("rights");
  }

  noRights(): void {
    this.#roles.up = false;
    this.#roles.hasRights = false;
    this.#tellAll({ kind: "no-rights" }, { kind: "no-rights" }, true);
    this.#tellSession({ kind: "no-rights" });
  }

  #connected(kind: "up" | "rights"): void {
    this.#roles.up = true;
    this.#roles.hasRights = true;
    const actors = this.#roles.hear({ kind });
    if (kind === "rights") this.#session?.hear({ kind: "rights" });
    this.#session?.hear({ kind: "up" });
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
    if (this.#ended) return this.#closing ?? Promise.resolve();
    const end = endTimes(this.#clock.now(), withinMs);
    if (this.#end === undefined || end.last < this.#end.last) {
      this.#end = end;
      this.#roleEnd =
        this.#session === undefined
          ? end
          : endTimes(this.#clock.now(), Math.max(0, withinMs - 2000));
      const actors = this.#roles.hear({ kind: "end" });
      this.#session?.hear({ kind: "close", withinMs });
      for (const actor of actors) actor.act();
      this.#session?.act();
      this.#waiters.look();
    }
    this.#closing ??= this.#close();
    return this.#closing;
  }

  /** Ends the list too, also while a `close` is under way. After a finished `close` it stays. */
  async end(withinMs = END_MS): Promise<Ended> {
    this.#forever = true;
    const closed = this.close(withinMs);
    this.#endList();
    await closed;
    const state = this.#session?.session;
    return {
      handled:
        state === undefined
          ? []
          : [...state.mailbox.done]
              .filter(
                ([, done]) =>
                  done.byHost &&
                  (done.highest === 0n || done.highest > (state.mailbox.answered?.seq ?? 0n))
              )
              .map(([id]) => id),
    };
  }

  async #close(): Promise<void> {
    if (this.#roles.hasRights && this.#heartbeat.state.beats > 0) {
      const last = () => this.#end?.last ?? 0;
      const rolesBy = () => this.#roleEnd?.last ?? last();
      await this.#waiters.until(
        () =>
          this.#roles.done(!this.#heartbeat.state.up) &&
          (this.#session === undefined || this.#presenceWanted),
        rolesBy
      );
      this.#roles.end();
      this.#isLast = true;
      this.#endList();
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

  #endList(): void {
    if (!this.#isLast || !this.#forever || this.#ended) return;
    const last = this.#end?.last ?? 0;
    this.#session?.on({ kind: "end", withinMs: Math.max(0, last - this.#clock.now()) });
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
